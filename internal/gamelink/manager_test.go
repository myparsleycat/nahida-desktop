package gamelink

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakeDLL serves one end of an in-memory pipe the way the DLL does.
type fakeDLL struct {
	pid      uint32
	versions [2]uint16
	conn     net.Conn
}

func (f *fakeDLL) serve(t *testing.T) {
	t.Helper()
	frame, err := ReadFrame(f.conn)
	if err != nil {
		return
	}
	hello, err := Decode(frame)
	if err != nil || hello.Type() != TypeHello {
		t.Errorf("first frame %v, %v", hello, err)
		return
	}
	if f.versions[0] > ProtocolVersion {
		f.send(frame.RequestID, ErrorReply{Code: ErrorUnsupportedVersion, Detail: "2-2"})
		_ = f.conn.Close()
		return
	}
	f.send(frame.RequestID, HelloReply{
		Version: ProtocolVersion, DLLVersion: "test", PID: f.pid, RenderAPI: RenderD3D11,
		Capabilities: CapabilityVars,
	})
	for {
		frame, err := ReadFrame(f.conn)
		if err != nil {
			return
		}
		switch frame.Type {
		case TypeSetVars:
			f.send(frame.RequestID, VarsApplied{Frame: 5})
			f.send(0, Event{Kind: EventReloaded, Frame: 6})
		case TypeReloadConfig:
			f.send(0, Event{Kind: EventReloaded, Frame: 6})
			f.send(frame.RequestID, ReloadQueued{Frame: 6})
			f.send(0, Event{Kind: EventReloaded, Frame: 6})
		default:
		}
	}
}

func (f *fakeDLL) send(id uint32, m Message) {
	frame, _ := Encode(id, m)
	data, _ := AppendFrame(nil, frame)
	_, _ = f.conn.Write(data)
}

func TestConnHandshakeChecksVersionAndPID(t *testing.T) {
	cases := map[string]struct {
		server fakeDLL
		want   error
	}{
		"newer DLL":    {fakeDLL{pid: 10, versions: [2]uint16{2, 2}}, ErrIncompatible},
		"another pid":  {fakeDLL{pid: 11, versions: [2]uint16{1, 1}}, ErrForeignServer},
		"same version": {fakeDLL{pid: 10, versions: [2]uint16{1, 1}}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client, server := net.Pipe()
			tc.server.conn = server
			go tc.server.serve(t)
			defer func() { _ = server.Close() }()

			conn, err := newConn(t.Context(), client, 10, nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("newConn error %v, want %v", err, tc.want)
			}
			if conn != nil {
				_ = conn.Close()
			}
		})
	}
}

type fakeProcesses struct {
	mu   sync.Mutex
	pids map[uint32]string
}

func (f *fakeProcesses) GameProcesses(context.Context, map[string][]string) (map[uint32]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pids := make(map[uint32]string, len(f.pids))
	for pid, importer := range f.pids {
		pids[pid] = importer
	}
	return pids, nil
}

func (f *fakeProcesses) set(pids map[uint32]string) {
	f.mu.Lock()
	f.pids = pids
	f.mu.Unlock()
}

func TestManagerFollowsGameProcesses(t *testing.T) {
	processes := &fakeProcesses{pids: map[uint32]string{20: "GIMI", 30: "GIMI"}}
	var servers sync.WaitGroup
	t.Cleanup(servers.Wait)
	manager := NewManager(Options{
		Processes:     processes,
		RetryInterval: 10 * time.Millisecond,
		IdleInterval:  10 * time.Millisecond,
		Dial: func(ctx context.Context, pid uint32, handler func(Message)) (*Conn, error) {
			client, server := net.Pipe()
			servers.Go(func() {
				(&fakeDLL{pid: pid, versions: [2]uint16{1, 1}, conn: server}).serve(t)
			})
			return newConn(ctx, client, pid, handler)
		},
	})
	type received struct {
		session SessionID
		msg     Message
	}
	messages := make(chan received, 4)
	manager.Subscribe(Subscriber{OnMessage: func(importer string, session SessionID, m Message) {
		if importer == "GIMI" {
			messages <- received{session: session, msg: m}
		}
	}})
	manager.Start(t.Context())
	t.Cleanup(manager.Shutdown)

	waitFor(t, func() bool {
		states := manager.States()
		return len(states) == 2 && states[0].Status == StatusConnected && states[1].Status == StatusConnected
	})
	for _, state := range manager.States() {
		reply, err := manager.Request(t.Context(), state.PID, ReloadConfig{})
		queued, ok := reply.(ReloadQueued)
		if err != nil || !ok || queued.Frame != 6 {
			t.Fatalf("ReloadConfig reply %#v, %v", reply, err)
		}
		var events [2]Event
		for i := range events {
			select {
			case got := <-messages:
				event, ok := got.msg.(Event)
				if got.session != state.Session || !ok || event.Kind != EventReloaded {
					t.Fatalf("request to session %v produced message from %v: %#v", state.Session, got.session, got.msg)
				}
				events[i] = event
			case <-time.After(time.Second):
				t.Fatal("no unsolicited message")
			}
		}
		if events[0].ReceiveSequence >= queued.ReceiveSequence || queued.ReceiveSequence >= events[1].ReceiveSequence {
			t.Fatalf("received events %+v and queued reply %+v out of order", events, queued)
		}
	}

	old := manager.States()[0].Session
	processes.set(nil)
	manager.Wake()
	waitFor(t, func() bool { return len(manager.States()) == 0 })
	if _, err := manager.Request(t.Context(), 20, SetVars{}); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Request after the game exited: %v", err)
	}
	processes.set(map[uint32]string{20: "GIMI"})
	manager.Wake()
	waitFor(t, func() bool {
		states := manager.States()
		return len(states) == 1 && states[0].Status == StatusConnected
	})
	if _, err := manager.RequestSession(t.Context(), old, SetVars{}); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("request for the previous connection reached the replacement: %v", err)
	}
	current := manager.States()[0].Session
	reply, err := manager.RequestSession(t.Context(), current, SetVars{})
	applied, ok := reply.(VarsApplied)
	if err != nil || !ok || applied.ReceiveSequence == 0 {
		t.Fatalf("request for the new connection: %#v, %v, want a sequenced VarsApplied", reply, err)
	}
	select {
	case got := <-messages:
		event, ok := got.msg.(Event)
		if !ok || got.session != current || event.ReceiveSequence <= applied.ReceiveSequence {
			t.Fatalf("event %#v from %v did not follow write %+v to %v", got.msg, got.session, applied, current)
		}
	case <-time.After(time.Second):
		t.Fatal("no reload event after SetVars reply")
	}
}

func TestManagerToggleLockSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = server.Close() }()
		dll := fakeDLL{pid: 10, conn: server}
		var published *ToggleLockSnapshot
		var manager *Manager
		manager = NewManager(Options{
			EventEmit: func(name string, _ ...any) {
				if name == EventToggleLocks {
					published = manager.States()[0].ToggleLocks
				}
			},
			Processes: &fakeProcesses{pids: map[uint32]string{10: "GIMI"}},
			Dial: func(ctx context.Context, pid uint32, handler func(Message)) (*Conn, error) {
				return newConn(ctx, client, pid, handler)
			},
		})
		restores := 0
		manager.Subscribe(Subscriber{RestoreToggleLocks: func(ctx context.Context, id SessionID) error {
			restores++
			_, err := manager.RequestSession(ctx, id, SetToggleLock{Directory: "Saved", Locked: true})
			return err
		}})
		manager.Start(t.Context())
		defer manager.Shutdown()
		hello, err := ReadFrame(server)
		if err != nil {
			t.Fatal(err)
		}
		dll.send(hello.RequestID, HelloReply{Version: ProtocolVersion, PID: 10, Capabilities: CapabilityToggleLock})
		synctest.Wait()
		if err := server.SetReadDeadline(time.Now().Add(3 * defaultRetryInterval)); err != nil {
			t.Fatal(err)
		}
		read := func(want MessageType) uint32 {
			t.Helper()
			frame, err := ReadFrame(server)
			if err != nil || frame.Type != want {
				t.Fatalf("expected %v, got %v, %v", want, frame.Type, err)
			}
			return frame.RequestID
		}
		dll.send(read(TypeGetToggleLocks), ErrorReply{Code: "BUSY"})
		dll.send(read(TypeGetToggleLocks), ToggleLocks{})
		dll.send(read(TypeSetToggleLock), ErrorReply{Code: "BUSY"})
		dll.send(read(TypeGetToggleLocks), ToggleLocks{})
		dll.send(read(TypeSetToggleLock), ToggleLockApplied{Directory: "Saved", Locked: true})
		synctest.Wait()
		if published == nil || len(published.Directories) != 1 || published.Directories[0] != "Saved" {
			t.Fatalf("lock not restored after transient errors: %+v", published)
		}
		dll.send(0, Event{Kind: EventReloaded})
		dll.send(read(TypeGetToggleLocks), ToggleLocks{})
		synctest.Wait()
		if restores != 2 {
			t.Fatalf("reapplied saved locks after in-session reload")
		}
		id := manager.States()[0].Session
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := manager.RequestSession(ctx, id, SetToggleLock{Directory: "Mods", Locked: true})
			done <- err
		}()
		write := read(TypeSetToggleLock)
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		dll.send(write, ToggleLockApplied{Directory: "Mods", Locked: true})
		synctest.Wait()
		if got := manager.States()[0].ToggleLocks; got == nil || len(got.Directories) != 1 ||
			got.Directories[0] != "Mods" {
			t.Fatalf("late lock reply was lost: %+v", got)
		}
		dll.send(read(TypeGetToggleLocks), ToggleLocks{Directories: []string{"Mods"}})
		synctest.Wait()
		locked := published
		if locked == nil || len(locked.Directories) != 1 || locked.Directories[0] != "Mods" {
			t.Fatalf("no lock notification after cancellation: %+v", locked)
		}
		dll.send(0, Event{Kind: EventReloaded})
		refresh := read(TypeGetToggleLocks)
		dll.send(0, Event{Kind: EventQueueOverflow})
		dll.send(0, Event{Kind: EventReloaded})
		dll.send(refresh, ErrorReply{Code: "BUSY"})
		synctest.Wait()
		if got := manager.States()[0].ToggleLocks; !got.Failed || len(got.Directories) != 1 {
			t.Fatalf("failed refresh discarded locks: %+v", got)
		}
		dll.send(read(TypeGetToggleLocks), ToggleLocks{})
		synctest.Wait()
		if published == nil || published.Failed || len(published.Directories) != 0 || len(locked.Directories) != 1 {
			t.Fatalf("invalid snapshots after reload: before %+v, after %+v", locked, published)
		}
	})
}

func TestManagerShutdownWaitsForMessageHandlers(t *testing.T) {
	for _, tc := range []struct {
		name        string
		gameStopped bool
	}{
		{name: "connected game"},
		{name: "stopped game", gameStopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered, release, completed := make(chan struct{}), make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				processes := &fakeProcesses{pids: map[uint32]string{20: "GIMI"}}
				manager := NewManager(Options{
					Processes: processes,
					Dial: func(ctx context.Context, pid uint32, handler func(Message)) (*Conn, error) {
						client, server := net.Pipe()
						go func() {
							defer func() { _ = server.Close() }()
							(&fakeDLL{pid: pid, versions: [2]uint16{1, 1}, conn: server}).serve(t)
						}()
						return newConn(ctx, client, pid, handler)
					},
				})
				manager.Subscribe(Subscriber{OnMessage: func(string, SessionID, Message) {
					close(entered)
					<-release
					close(completed)
				}})
				manager.Start(t.Context())
				defer manager.Shutdown()
				defer unblock()
				synctest.Wait()
				if _, err := manager.Request(t.Context(), 20, SetVars{}); err != nil {
					t.Fatal(err)
				}
				<-entered
				if tc.gameStopped {
					processes.set(nil)
					manager.Wake()
					synctest.Wait()
					if states := manager.States(); len(states) != 0 {
						t.Fatalf("stopped game still listed: %+v", states)
					}
				}

				shutdown := make(chan struct{})
				go func() {
					manager.Shutdown()
					close(shutdown)
				}()
				synctest.Wait()
				select {
				case <-shutdown:
					t.Error("Shutdown returned before the message handler completed")
				default:
				}

				unblock()
				<-shutdown
				select {
				case <-completed:
				default:
					t.Error("message handler still running after Shutdown")
				}
			})
		})
	}
}

func TestManagerWaitsForAnotherClientToReleaseThePipe(t *testing.T) {
	var held atomic.Bool
	held.Store(true)
	var servers sync.WaitGroup
	t.Cleanup(servers.Wait)
	manager := NewManager(Options{
		Processes:     &fakeProcesses{pids: map[uint32]string{20: "GIMI"}},
		RetryInterval: 10 * time.Millisecond,
		IdleInterval:  10 * time.Millisecond,
		Dial: func(ctx context.Context, pid uint32, handler func(Message)) (*Conn, error) {
			if held.Load() {
				return nil, ErrPipeBusy
			}
			client, server := net.Pipe()
			servers.Go(func() {
				(&fakeDLL{pid: pid, versions: [2]uint16{1, 1}, conn: server}).serve(t)
			})
			return newConn(ctx, client, pid, handler)
		},
	})
	changes := make(chan struct{}, 16)
	manager.Subscribe(Subscriber{OnChange: func() { changes <- struct{}{} }})
	manager.Start(t.Context())
	t.Cleanup(manager.Shutdown)

	status := func() Status {
		states := manager.States()
		if len(states) != 1 {
			return ""
		}
		return states[0].Status
	}
	waitFor(t, func() bool { return status() == StatusBusy })
	drained := len(changes)
	if drained < 2 {
		t.Fatalf("%d change notifications before busy, want the new link and the busy state", drained)
	}

	held.Store(false)
	waitFor(t, func() bool { return status() == StatusConnected })
	if len(changes) == drained {
		t.Fatal("no change notification for the connection")
	}
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestManagerRestoresToggleLocksAfterSubscriberRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = server.Close() }()
		dll := fakeDLL{pid: 10, conn: server}
		manager := NewManager(Options{
			Processes: &fakeProcesses{pids: map[uint32]string{10: "GIMI"}},
			Dial: func(ctx context.Context, pid uint32, handler func(Message)) (*Conn, error) {
				return newConn(ctx, client, pid, handler)
			},
		})
		manager.Subscribe(Subscriber{
			OnChange: func() {
				for _, state := range manager.States() {
					if state.Status == StatusConnected {
						if _, err := manager.RequestSession(t.Context(), state.Session, GetToggleLocks{}); err != nil {
							t.Error(err)
						}
					}
				}
			},
			RestoreToggleLocks: func(ctx context.Context, id SessionID) error {
				_, err := manager.RequestSession(ctx, id, SetToggleLock{Directory: "Saved", Locked: true})
				return err
			},
		})
		manager.Start(t.Context())
		defer manager.Shutdown()
		if err := server.SetReadDeadline(time.Now().Add(3 * defaultRetryInterval)); err != nil {
			t.Fatal(err)
		}
		for _, reply := range []Message{
			HelloReply{Version: ProtocolVersion, PID: 10, Capabilities: CapabilityToggleLock},
			ToggleLocks{},
			ToggleLockApplied{Directory: "Saved", Locked: true},
		} {
			frame, err := ReadFrame(server)
			if err != nil {
				t.Fatalf("waiting for request for %T: %v", reply, err)
			}
			dll.send(frame.RequestID, reply)
		}
		synctest.Wait()
		got := manager.States()[0].ToggleLocks
		if got == nil || len(got.Directories) != 1 || got.Directories[0] != "Saved" {
			t.Fatalf("lock not restored after initial subscriber read: %+v", got)
		}
	})
}
