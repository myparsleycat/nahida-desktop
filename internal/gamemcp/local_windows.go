package gamemcp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/Microsoft/go-winio/pkg/process"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/platform"
)

const Builtin = "nahida"
const StdioFlag = "--xxmi-mcp"

type localEndpoint struct {
	server      *mcp.Server
	permissions Permissions
	resources   *resources
	listener    net.Listener
	cancel      context.CancelFunc
	workers     sync.WaitGroup
}

// SDK stream connections have no session ID. GameControl needs a distinct
// owner for each live stream and releases that owner's leases at disconnect.
type localTransport struct{ mcp.Transport }
type localConnection struct {
	mcp.Connection
	id string
}

func (c localConnection) SessionID() string { return c.id }

func (t localTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	c, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return localConnection{c, rand.Text()}, nil
}

func (s *Service) sharedMonitor() *gamecontrol.Monitor {
	if s.monitor == nil {
		s.monitor = s.games.Monitor(context.Background())
	}
	return s.monitor
}

func (s *Service) stopIdleMonitor() {
	if s.endpoint == nil && len(s.local) == 0 && s.monitor != nil {
		s.monitor.Close()
		s.monitor = nil
	}
}

func pipeName(id string) (string, error) {
	if _, err := uuid.Parse(id); err != nil || len(id) != 36 {
		return "", errors.New("invalid XXMI integration ID")
	}
	return `\\.\pipe\nahida-xxmi-mcp-` + id, nil
}

func (s *Service) OpenLocal(id string, permissions Permissions) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if old := s.local[id]; old != nil {
		if old.permissions == permissions {
			return nil
		}
		old.close()
		delete(s.local, id)
	}
	defer s.stopIdleMonitor()
	var listener net.Listener
	if id != Builtin {
		name, err := pipeName(id)
		if err != nil {
			return err
		}
		user, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return err
		}
		listener, err = winio.ListenPipe(name, &winio.PipeConfig{
			SecurityDescriptor: "D:P(A;;GRGW;;;" + user.User.Sid.String() + ")S:(ML;;NW;;;ME)",
			InputBufferSize:    64 << 10, OutputBufferSize: 64 << 10,
		})
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	server, res := newServer(ctx, permissions, s.games, s.sharedMonitor())
	ep := &localEndpoint{server: server, resources: res, permissions: permissions, cancel: cancel, listener: listener}
	if s.local == nil {
		s.local = make(map[string]*localEndpoint)
	}
	s.local[id] = ep
	if listener != nil {
		ep.workers.Go(func() { ep.accept(ctx) })
	}
	return nil
}

func (ep *localEndpoint) accept(ctx context.Context) {
	slots := make(chan struct{}, 16)
	for {
		conn, err := ep.listener.Accept()
		if err != nil {
			return
		}
		if err := verifyDesktop(conn, windows.GetNamedPipeClientProcessId); err != nil {
			_ = conn.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
			ep.workers.Go(func() {
				defer func() { <-slots }()
				defer func() { _ = conn.Close() }()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				_ = ep.server.Run(
					ctx,
					localTransport{&mcp.IOTransport{Reader: conn, Writer: conn, MaxLineLength: 1 << 20}},
				)
			})
		default:
			_ = conn.Close()
		}
	}
}

func (ep *localEndpoint) close() {
	ep.cancel()
	if ep.listener != nil {
		_ = ep.listener.Close()
	}
	for sess := range ep.server.Sessions() {
		_ = sess.Close()
	}
	ep.workers.Wait()
	if ep.resources != nil {
		ep.resources.clients.Wait()
	}
}

func (s *Service) CloseLocal(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ep := s.local[id]; ep != nil {
		ep.close()
		delete(s.local, id)
		s.stopIdleMonitor()
	}
}

func (s *Service) LocalStatus(id string) (bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ep := s.local[id]
	if ep == nil {
		return false, 0
	}
	count := 0
	for session := range ep.server.Sessions() {
		if session.InitializeParams() != nil {
			count++
		}
	}
	return true, count
}

func (s *Service) ConnectBuiltin(ctx context.Context) (*mcp.ClientSession, error) {
	s.mu.Lock()
	ep := s.local[Builtin]
	if ep == nil {
		s.mu.Unlock()
		return nil, nil
	}
	server, client := mcp.NewInMemoryTransports()
	session, err := ep.server.Connect(ctx, localTransport{server}, nil)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "nahida-agent", Version: platform.AppVersion}, nil).
		Connect(ctx, client, nil)
	if err != nil {
		_ = session.Close()
	}
	return cs, err
}

func dialLocal(ctx context.Context, id string) (net.Conn, error) {
	name, err := pipeName(id)
	if err != nil {
		return nil, err
	}
	conn, err := winio.DialPipeContext(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("open XXMI MCP in Nahida Desktop: %w", err)
	}
	if err := verifyDesktop(conn, windows.GetNamedPipeServerProcessId); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// Project configurations can be shared. Verify both the executable and
// account before forwarding any agent requests to the named pipe.
func verifyDesktop(conn net.Conn, getPID func(windows.Handle, *uint32) error) error {
	file, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("expected XXMI pipe")
	}
	var pid uint32
	if err := getPID(windows.Handle(file.Fd()), &pid); err != nil {
		return err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	peer, err := process.QueryFullProcessImageName(handle, 0)
	if err != nil {
		return err
	}
	if !platform.SamePathFold(peer, exe) {
		return errors.New("XXMI pipe belongs to a different executable")
	}
	var token windows.Token
	if err := windows.OpenProcessToken(handle, windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer func() { _ = token.Close() }()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	other, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	if !user.User.Sid.Equals(other.User.Sid) {
		return errors.New("XXMI pipe belongs to a different user")
	}
	return nil
}

func Relay(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dialLocal(ctx, id)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	done := make(chan error, 2)
	go func() { _, err := io.Copy(conn, os.Stdin); done <- err }()
	go func() { _, err := io.Copy(os.Stdout, conn); done <- err }()
	return <-done
}

func (s *Service) TestLocal(ctx context.Context, id string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var cs *mcp.ClientSession
	var err error
	if id == Builtin {
		cs, err = s.ConnectBuiltin(ctx)
	} else {
		conn, e := dialLocal(ctx, id)
		if e != nil {
			return 0, e
		}
		defer func() { _ = conn.Close() }()
		cs, err = mcp.NewClient(&mcp.Implementation{Name: "nahida-test", Version: platform.AppVersion}, nil).
			Connect(ctx, &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
	}
	if err != nil {
		return 0, err
	}
	if cs == nil {
		return 0, net.ErrClosed
	}
	defer func() { _ = cs.Close() }()
	result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "xxmi_get_access", Arguments: struct{}{}})
	if err != nil {
		return 0, err
	}
	if result.IsError {
		return 0, errors.New("XXMI permission check failed")
	}
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		return 0, err
	}
	return len(list.Tools), nil
}
