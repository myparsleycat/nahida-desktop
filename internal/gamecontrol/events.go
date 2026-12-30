package gamecontrol

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type Event struct {
	Sequence uint64   `json:"sequence"`
	TimeMS   int64    `json:"time_ms"`
	Kind     string   `json:"kind"`
	Session  string   `json:"session"`
	Frame    string   `json:"frame,omitempty"`
	Name     string   `json:"name,omitempty"`
	Source   string   `json:"source,omitempty"`
	Previous *float32 `json:"previous,omitempty"`
	Value    *float32 `json:"value,omitempty"`
}

type EventBatch struct {
	Events   []Event `json:"events"`
	Cursor   uint64  `json:"cursor"`
	Lost     bool    `json:"lost"`
	TimedOut bool    `json:"timed_out"`
}

type EventFilter struct {
	Session string   `json:"session,omitempty" jsonschema:"Game session. Omit only for connection events across games."`
	Kinds   []string `json:"kinds" jsonschema:"Any of connected, disconnected, variable, key_bindings, active_mods, reloaded, diagnostics, trial_ended, toggle_blocked, hunting, analysis"`
	Names   []string `json:"names,omitempty" jsonschema:"For variable events choose up to 128 names. Omit for changes caused by keys only."`
	Value   *float32 `json:"value,omitempty" jsonschema:"Match variable events with this new value"`
}

type subscription struct {
	samplers []*sampler
	start    uint64
	filter   EventFilter
	owner    string
	names    map[string]bool
	mu       sync.Mutex
	history  [256]Event
	sequence uint64
	lastLoss uint64
	expires  time.Time
	wake     chan struct{}
}

func (s *subscription) publish(e Event) {
	if e.Session != s.filter.Session && s.filter.Session != "" {
		return
	}
	if e.Kind != "gap" && !slices.Contains(s.filter.Kinds, e.Kind) {
		return
	}
	if e.Kind == "variable" {
		if len(s.names) == 0 && e.Source != "key" {
			return
		}
		if len(s.names) > 0 && !s.names[strings.ToLower(e.Name)] {
			return
		}
		if s.filter.Value != nil && (e.Value == nil || *e.Value != *s.filter.Value) {
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sequence++
	e.Sequence = s.sequence
	if e.Kind == "gap" {
		s.lastLoss = e.Sequence
	}
	s.history[(e.Sequence-1)%uint64(len(s.history))] = e
	close(s.wake)
	s.wake = make(chan struct{})
}

func (s *subscription) read(
	ctx context.Context,
	after uint64,
	limit int,
	wait time.Duration,
	collect bool,
) (EventBatch, error) {
	var out EventBatch
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	done := wait == 0
	for {
		s.mu.Lock()
		wake := s.wake
		if wake == nil {
			s.mu.Unlock()
			return out, errSubscription
		}
		if after > s.sequence {
			s.mu.Unlock()
			return out, errors.New("INVALID_ARGUMENT: cursor is ahead of events")
		}
		if done || (!collect && s.sequence > after) || s.sequence-after >= uint64(limit) {
			out.Lost = s.lastLoss > after
			if s.sequence-after > uint64(len(s.history)) {
				out.Lost = true
				after = s.sequence - uint64(len(s.history))
			}
			n := min(int(s.sequence-after), limit)
			out.Events = make([]Event, n)
			for i := range out.Events {
				out.Events[i] = s.history[(after+uint64(i))%uint64(len(s.history))]
			}
			out.Cursor = after + uint64(n)
			out.TimedOut = wait > 0 && n == 0
			s.mu.Unlock()
			return out, nil
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-deadline.C:
			done = true
		case <-wake:
		}
	}
}

var errSubscription = errors.New("UNKNOWN_SUBSCRIPTION: expired or not owned by this client")

type Monitor struct {
	inbox       chan incoming
	sequence    atomic.Uint64
	overflow    atomic.Bool
	listening   atomic.Bool
	games       *Controller
	mu          sync.Mutex
	subs        map[string]*subscription
	trials      map[string]trial
	profiles    map[string]*profileRun
	diagnostics map[string]lease

	shaderSessions  map[string]lease
	shaderStores    map[shaderOwner]*shaderStore
	shaderTransfers map[string]bool

	pendingStops []stopRequest
	snapshots    map[string]*Snapshot
	holds        map[string]lease
	hunts        map[string]lease
	captures     map[string]captureLease
	history      map[string]captureRecord
	indexGate    chan struct{}
	imageGate    chan struct{}
	connected    map[string]bool
	watches      map[string]watchState
	watchGate    chan struct{}
	samplers     map[sampleKey]*sampler
	workers      sync.WaitGroup
	cancel       context.CancelFunc
	unsubscribe  func()
	done         chan struct{}
	dispatchDone chan struct{}
}

type incoming struct {
	order uint64
	event Event
}

func (c *Controller) Monitor(ctx context.Context) *Monitor {
	ctx, cancel := context.WithCancel(ctx)
	m := &Monitor{
		games:       c,
		subs:        make(map[string]*subscription),
		trials:      make(map[string]trial),
		profiles:    make(map[string]*profileRun),
		diagnostics: make(map[string]lease),

		shaderSessions:  make(map[string]lease),
		shaderStores:    make(map[shaderOwner]*shaderStore),
		shaderTransfers: make(map[string]bool),

		snapshots:    make(map[string]*Snapshot),
		holds:        make(map[string]lease),
		hunts:        make(map[string]lease),
		captures:     make(map[string]captureLease),
		history:      make(map[string]captureRecord),
		indexGate:    make(chan struct{}, 1),
		imageGate:    make(chan struct{}, 1),
		watches:      make(map[string]watchState),
		watchGate:    make(chan struct{}, 1),
		cancel:       cancel,
		done:         make(chan struct{}),
		samplers:     make(map[sampleKey]*sampler),
		inbox:        make(chan incoming, 1024),
		dispatchDone: make(chan struct{}),
	}
	go m.dispatch(ctx)
	m.unsubscribe = c.links.Subscribe(gamelink.Subscriber{OnChange: m.connections, OnMessage: m.receive})
	m.connections()
	go m.run(ctx)
	return m
}

func (m *Monitor) connections() {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := make(map[string]bool)
	for _, s := range m.games.links.States() {
		if s.Status == gamelink.StatusConnected {
			current[m.games.sessionID(s.Session)] = true
		}
	}
	for id := range current {
		if !m.connected[id] {
			m.send(Event{Session: id, Kind: "connected"})
		}
	}
	for id := range m.connected {
		if !current[id] {
			m.send(Event{Session: id, Kind: "disconnected"})
			for key, worker := range m.samplers {
				if key.session == id {
					worker.stop()
				}
			}
		}
	}
	m.connected = current
}

func (m *Monitor) send(e Event) {
	e.TimeMS = time.Now().UnixMilli()
	for _, s := range m.subs {
		s.publish(e)
	}
}

func FiniteValue(v float32) *float32 {
	if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
		return nil
	}
	return &v
}

func (m *Monitor) enqueue(e Event) {
	e.TimeMS = time.Now().UnixMilli()
	item := incoming{m.sequence.Add(1), e}
	select {
	case m.inbox <- item:
	default:
		m.overflow.Store(true)
	}
}

func (m *Monitor) dispatch(ctx context.Context) {
	defer close(m.dispatchDone)
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-m.inbox:
			m.mu.Lock()
			overflow := m.overflow.Swap(false)
			for _, s := range m.subs {
				if overflow {
					s.publish(Event{Kind: "gap", Session: s.filter.Session, TimeMS: time.Now().UnixMilli()})
				}
				if item.order > s.start {
					s.publish(item.event)
				}
			}
			m.mu.Unlock()
		}
	}
}

func (m *Monitor) receive(_ string, id gamelink.SessionID, msg gamelink.Message) {
	if event, ok := msg.(gamelink.Event); ok &&
		(event.Kind == gamelink.EventTrialEnded || event.Kind == gamelink.EventReloaded) {
		m.games.trialEnded(m.games.sessionID(id), event.ReceiveSequence)
	}
	if !m.listening.Load() {
		return
	}
	switch msg.(type) {
	case gamelink.VarChanged, gamelink.Event:
	default:
		return
	}
	session := m.games.sessionID(id)
	switch v := msg.(type) {
	case gamelink.VarChanged:
		source := "unknown"
		switch v.Source {
		case gamelink.VarChangeKey:
			source = "key"
		case gamelink.VarChangeScript:
			source = "script"
		case gamelink.VarChangeDesktop:
			source = "desktop"
		}
		for i, c := range v.Changes {
			if i >= 256 || len(c.Name) > 1024 {
				m.enqueue(Event{Session: session, Kind: "gap"})
				break
			}
			m.enqueue(
				Event{
					Session:  session,
					Kind:     "variable",
					Source:   source,
					Frame:    strconv.FormatUint(v.Frame, 10),
					Name:     c.Name,
					Previous: FiniteValue(c.OldValue),
					Value:    FiniteValue(c.NewValue),
				},
			)
		}
	case gamelink.Event:
		e := Event{Session: session, Frame: strconv.FormatUint(v.Frame, 10)}
		switch v.Kind {
		case gamelink.EventReloaded:
			e.Kind = "reloaded"
			m.enqueue(e)
			e.Kind = "diagnostics"
		case gamelink.EventQueueOverflow:
			e.Kind = "gap"
		case gamelink.EventTrialEnded:
			e.Kind = "trial_ended"
		case gamelink.EventHuntingChanged:
			e.Kind = "hunting"
		case gamelink.EventAnalysisChanged:
			e.Kind = "analysis"
		case gamelink.EventToggleLockBlocked:
			e.Kind = "toggle_blocked"
		default:
			return
		}
		m.enqueue(e)
	}
}

func (m *Monitor) Subscribe(ctx context.Context, owner string, f EventFilter) (string, error) {
	if len(f.Kinds) == 0 || len(f.Kinds) > 16 ||
		(!slices.Contains(f.Kinds, "variable") && (len(f.Names) > 0 || f.Value != nil)) {
		return "", errors.New("INVALID_ARGUMENT: choose event kinds and use names or value only for variable events")
	}
	var caps gamelink.Capability
	for _, k := range f.Kinds {
		switch k {
		case "connected", "disconnected":
		case "variable":
			caps |= gamelink.CapabilitySharedWatch
		case "active_mods":
			caps |= gamelink.CapabilityActiveMods
		case "key_bindings":
			caps |= gamelink.CapabilityKeyBindings
		case "reloaded", "diagnostics":
			caps |= gamelink.CapabilityReload
		case "trial_ended":
			caps |= gamelink.CapabilityTrial
		case "hunting":
			caps |= gamelink.CapabilityHunting
		case "analysis":
			caps |= gamelink.CapabilityAnalysis
		case "toggle_blocked":
			caps |= gamelink.CapabilityToggleLock
		default:
			return "", errors.New("INVALID_ARGUMENT: unknown event kind")
		}
	}
	if f.Session != "" || caps != 0 {
		if _, err := m.games.resolve(f.Session, caps); err != nil {
			return "", err
		}
	}
	sub := &subscription{
		owner:   owner,
		filter:  f,
		wake:    make(chan struct{}),
		expires: time.Now().Add(5 * time.Minute),
		names:   make(map[string]bool),
	}
	for _, name := range f.Names {
		sub.names[strings.ToLower(name)] = true
	}
	handle := rand.Text()
	m.mu.Lock()
	if len(m.subs) >= 32 {
		m.mu.Unlock()
		return "", errors.New("BUSY: subscription limit reached")
	}
	sub.start = m.sequence.Load()
	m.subs[handle] = sub
	for _, kind := range []string{"active_mods", "key_bindings"} {
		if !slices.Contains(f.Kinds, kind) {
			continue
		}
		key := sampleKey{f.Session, kind}
		worker := m.samplers[key]
		if worker == nil {
			call, stop := context.WithCancel(context.Background())
			worker = &sampler{key: key, stop: stop, ready: make(chan struct{})}
			m.samplers[key] = worker
			m.workers.Go(func() { m.sample(call, worker) })
		}
		worker.users++
		sub.samplers = append(sub.samplers, worker)
	}
	m.listening.Store(true)
	m.mu.Unlock()
	for _, worker := range sub.samplers {
		select {
		case <-ctx.Done():
			m.remove(owner, handle)
			return "", ctx.Err()
		case <-worker.ready:
			if worker.err != nil {
				m.remove(owner, handle)
				return "", worker.err
			}
		}
	}
	if caps&gamelink.CapabilitySharedWatch != 0 {
		if err := m.syncWatch(ctx, f.Session); err != nil {
			m.remove(owner, handle)
			return "", err
		}
	}
	return handle, nil
}

func (m *Monitor) Read(
	ctx context.Context,
	owner, handle string,
	after uint64,
	limit int,
	wait time.Duration,
	collect bool,
) (EventBatch, error) {
	if limit < 1 || limit > 128 || wait < 0 || wait > 45*time.Second {
		return EventBatch{}, errors.New("INVALID_ARGUMENT: limit 1..128 and wait_ms 0..45000")
	}
	m.mu.Lock()
	sub := m.subs[handle]
	if sub == nil || sub.owner != owner {
		m.mu.Unlock()
		return EventBatch{}, errSubscription
	}
	sub.expires = time.Now().Add(5 * time.Minute)
	m.mu.Unlock()
	return sub.read(ctx, after, limit, wait, collect)
}

func (m *Monitor) remove(owner, handle string) *subscription {
	m.mu.Lock()
	defer m.mu.Unlock()
	sub := m.subs[handle]
	if sub == nil || sub.owner != owner {
		return nil
	}
	delete(m.subs, handle)
	m.listening.Store(len(m.subs) > 0)
	for _, worker := range sub.samplers {
		worker.users--
		if worker.users == 0 {
			worker.stop()
			delete(m.samplers, worker.key)
		}
	}
	sub.mu.Lock()
	close(sub.wake)
	sub.wake = nil
	sub.mu.Unlock()
	return sub
}

func (m *Monitor) Unsubscribe(ctx context.Context, owner, handle string) error {
	sub := m.remove(owner, handle)
	if sub == nil {
		return errSubscription
	}
	if slices.Contains(sub.filter.Kinds, "variable") {
		return m.syncWatch(ctx, sub.filter.Session)
	}
	return nil
}
