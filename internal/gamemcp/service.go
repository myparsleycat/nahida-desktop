package gamemcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/platform"
)

const profileKey = "xxmi.mcp.local"

type Permissions struct {
	Read     bool `json:"read"`
	Control  bool `json:"control"`
	Screen   bool `json:"screen"`
	Analysis bool `json:"analysis"`
	Profile  bool `json:"profile"`
}

type Config struct {
	Enabled     bool
	Host        string
	Port        int
	Permissions Permissions
}

func (c Config) address() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

func (c Config) URL() string {
	return (&url.URL{Scheme: "http", Host: c.address(), Path: "/mcp"}).String()
}

func (c Config) validate() error {
	if c.Host != "127.0.0.1" && c.Host != "::1" {
		return errors.New("MCP requires a loopback address")
	}
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("MCP port must be between 1 and 65535")
	}
	return nil
}

type profile struct {
	Config Config
	Token  string
}

type Status struct {
	Config  Config
	Running bool
	Clients []string
	Failure string
}

type Service struct {
	mu         sync.Mutex
	store      db.AppStateStore
	games      *gamecontrol.Controller
	stopFaults func()
	profile    profile
	endpoint   *endpoint
	monitor    *gamecontrol.Monitor
	local      map[string]*localEndpoint
	failure    error
	closed     bool
}

func New(store db.AppStateStore, games *gamecontrol.Controller) *Service {
	return &Service{store: store, games: games, profile: profile{Config: Config{
		Host: "127.0.0.1", Port: 17842, Permissions: Permissions{Read: true},
	}}}
}

func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if s.stopFaults == nil {
		s.stopFaults = s.games.WatchGPUFaults(ctx)
	}
	value, err := s.store.GetValue(ctx, profileKey)
	if err != nil {
		s.failure = err
		return err
	}
	if value == nil {
		return nil
	}
	raw, err := platform.NewCrypto().DecryptString(*value)
	var saved profile
	if err != nil || json.Unmarshal([]byte(raw), &saved) != nil || saved.Config.validate() != nil || saved.Token == "" {
		s.failure = errors.New("cannot load the local MCP profile")
		return s.failure
	}
	return s.apply(ctx, saved)
}

func (s *Service) Configure(ctx context.Context, config Config, rotate bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if err := config.validate(); err != nil {
		return err
	}
	next := profile{Config: config, Token: s.profile.Token}
	if rotate || next.Token == "" {
		next.Token = rand.Text()
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	// Persist the listener policy and its credential together, outside editable settings.
	encrypted, err := platform.NewCrypto().EncryptString(string(data))
	if err != nil {
		return fmt.Errorf("protect local MCP profile: %w", err)
	}
	if err := s.store.Upsert(ctx, profileKey, encrypted, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("save local MCP profile: %w", err)
	}
	return s.apply(ctx, next)
}

func (s *Service) apply(ctx context.Context, next profile) error {
	defer s.stopIdleMonitor()
	if s.endpoint != nil {
		s.endpoint.close()
		s.endpoint = nil
	}
	s.profile, s.failure = next, nil
	if !next.Config.Enabled {
		return nil
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", next.Config.address())
	if err != nil {
		s.failure = fmt.Errorf("listen for MCP: %w", err)
		return s.failure
	}
	s.endpoint = s.serve(listener, next)
	return nil
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := Status{Config: s.profile.Config}
	if s.failure != nil {
		status.Failure = s.failure.Error()
	}
	if ep := s.endpoint; ep != nil {
		select {
		case <-ep.done:
			status.Failure = ep.err.Error()
		default:
			status.Running = true
			for session := range ep.server.Sessions() {
				if params := session.InitializeParams(); params != nil && params.ClientInfo != nil {
					status.Clients = append(status.Clients, params.ClientInfo.Name)
				}
			}
			sort.Strings(status.Clients)
		}
	}
	return status
}

func (s *Service) Token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.profile.Token
}

func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.stopFaults != nil {
		s.stopFaults()
		s.stopFaults = nil
	}
	if s.endpoint != nil {
		s.endpoint.close()
		s.endpoint = nil
	}
	s.profile.Token = ""
	for id, ep := range s.local {
		ep.close()
		delete(s.local, id)
	}
	s.stopIdleMonitor()
}
