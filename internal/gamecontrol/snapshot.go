package gamecontrol

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"slices"
	"strconv"
	"strings"
	"time"

	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
)

type SnapshotOptions struct {
	Variables   []string `json:"variables,omitempty" jsonschema:"Up to 128 variable names to read"`
	ActiveMods  bool     `json:"active_mods,omitempty" jsonschema:"Save INIs active within the last 60 frames"`
	Diagnostics bool     `json:"diagnostics,omitempty" jsonschema:"Save diagnostics of the most recent configuration load"`
	Screen      bool     `json:"screen,omitempty" jsonschema:"Save a game window PNG up to 1920 pixels and 2 MiB"`
}

type SnapshotInfo struct {
	ID             string  `json:"snapshot"`
	Trigger        Event   `json:"trigger"`
	Started        int64   `json:"started_ms"`
	Finished       int64   `json:"finished_ms"`
	ActiveFrame    string  `json:"active_mods_frame,omitempty"`
	ReloadFrame    string  `json:"reload_frame,omitempty"`
	ScreenStarted  int64   `json:"screen_requested_ms,omitempty"`
	ScreenFinished int64   `json:"screen_received_ms,omitempty"`
	ScreenError    string  `json:"screen_error,omitempty"`
	Width          int     `json:"width,omitempty"`
	Height         int     `json:"height,omitempty"`
	Scale          float64 `json:"scale,omitempty"`
	Entries        int     `json:"entries"`
}

type StateEntry struct {
	Kind      string   `json:"kind"`
	Name      string   `json:"name"`
	Value     *float32 `json:"value,omitempty"`
	Missing   bool     `json:"missing,omitempty"`
	NonFinite bool     `json:"non_finite,omitempty"`
	Level     string   `json:"level,omitempty"`
	Section   string   `json:"section,omitempty"`
	Line      uint32   `json:"line,omitempty"`
	Message   string   `json:"message,omitempty"`
}

type Snapshot struct {
	lease
	session string
	options SnapshotOptions
	region  image.Rectangle
	Info    SnapshotInfo
	Rows    []StateEntry
	PNG     []byte
}

func DiagnosticLevel(level gamelink.DiagnosticLevel) string {
	switch level {
	case gamelink.DiagnosticInfo:
		return "info"
	case gamelink.DiagnosticNotice:
		return "notice"
	case gamelink.DiagnosticWarning:
		return "warning"
	case gamelink.DiagnosticError:
		return "error"
	default:
		return "unknown"
	}
}

func (m *Monitor) SaveSnapshot(
	ctx context.Context,
	owner string,
	event Event,
	opts SnapshotOptions,
	region image.Rectangle,
) (SnapshotInfo, error) {
	session := event.Session
	var empty SnapshotInfo
	s := &Snapshot{lease: newLease(owner), session: session, options: opts, region: region}
	s.Info = SnapshotInfo{ID: s.handle, Trigger: event, Started: time.Now().UnixMilli()}
	if opts.Screen {
		select {
		case <-ctx.Done():
			return empty, ctx.Err()
		case m.imageGate <- struct{}{}:
		}
		s.Info.ScreenStarted = time.Now().UnixMilli()
		result, err := m.games.Capture(ctx, session, region, 1920, 2<<20)
		<-m.imageGate
		if err != nil {
			s.Info.ScreenError = err.Error()
		} else {
			s.Info.ScreenFinished = time.Now().UnixMilli()
			s.Info.Width, s.Info.Height, s.Info.Scale = result.Width, result.Height, result.Scale
			s.PNG = result.PNG
		}
	}
	if len(opts.Variables) > 0 {
		reply, err := m.games.Variables(ctx, session, opts.Variables)
		if err != nil {
			return empty, err
		}
		if len(reply.Values) != len(opts.Variables) {
			return empty, errors.New("PROTOCOL_ERROR: incomplete variable snapshot")
		}
		for i, v := range reply.Values {
			if !strings.EqualFold(v.Name, opts.Variables[i]) {
				return empty, errors.New("PROTOCOL_ERROR: unexpected variable")
			}
			entry := StateEntry{Kind: "variable", Name: opts.Variables[i], Missing: !v.Exists}
			if v.Exists {
				entry.Value = FiniteValue(v.Value)
				entry.NonFinite = entry.Value == nil
			}
			s.Rows = append(s.Rows, entry)
		}
	}
	if opts.ActiveMods {
		reply, err := m.games.ActiveMods(ctx, session, 60)
		if err != nil {
			return empty, err
		}
		s.Info.ActiveFrame = strconv.FormatUint(reply.Frame, 10)
		for _, v := range reply.Mods {
			s.Rows = append(s.Rows, StateEntry{Kind: "active_mod", Name: v.IniPath})
		}
	}
	if opts.Diagnostics {
		reply, err := m.games.Diagnostics(ctx, session)
		if err != nil {
			return empty, err
		}
		s.Info.ReloadFrame = strconv.FormatUint(reply.ReloadFrame, 10)
		for _, d := range reply.Diagnostics {
			s.Rows = append(
				s.Rows,
				StateEntry{
					Kind:    "diagnostic",
					Name:    d.IniPath,
					Level:   DiagnosticLevel(d.Level),
					Section: d.Section,
					Line:    d.Line,
					Message: d.Message,
				},
			)
		}
	}
	budget := 1 << 20
	for _, e := range s.Rows {
		budget -= len(e.Name) + len(e.Message) + len(e.Section) + 128
		if budget < 0 {
			return empty, errors.New("SNAPSHOT_TOO_LARGE: select fewer components")
		}
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if _, err := m.games.resolve(session, 0); err != nil {
		return empty, err
	}
	s.Info.Entries = len(s.Rows)
	s.Info.Finished = time.Now().UnixMilli()
	s.expires = time.Now().Add(15 * time.Minute)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.snapshots) >= 12 {
		var oldest *Snapshot
		for _, candidate := range m.snapshots {
			if oldest == nil || candidate.expires.Before(oldest.expires) {
				oldest = candidate
			}
		}
		delete(m.snapshots, oldest.handle)
	}
	m.snapshots[s.handle] = s
	return s.Info, nil
}

func (m *Monitor) Snapshot(owner, session, id string) (*Snapshot, error) {
	m.mu.Lock()
	s := m.snapshots[id]
	m.mu.Unlock()
	if s == nil || s.session != session || !s.owned(owner, id) || time.Now().After(s.expires) {
		return nil, errors.New("UNKNOWN_SNAPSHOT")
	}
	if _, err := m.games.resolve(session, 0); err != nil {
		return nil, err
	}
	return s, nil
}

type StateChange struct {
	Before *StateEntry `json:"before,omitempty"`
	After  *StateEntry `json:"after,omitempty"`
}

func (s *Snapshot) Changes(after *Snapshot) ([]StateChange, error) {
	if s.options.ActiveMods != after.options.ActiveMods || s.options.Diagnostics != after.options.Diagnostics ||
		!slices.Equal(s.options.Variables, after.options.Variables) {
		return nil, errors.New("INCOMPATIBLE_SNAPSHOTS: use the same state selections and variable order")
	}
	var changes []StateChange
	n := len(s.options.Variables)
	for i := range n {
		a, b := &s.Rows[i], &after.Rows[i]
		if a.Missing != b.Missing || a.NonFinite != b.NonFinite ||
			a.Value != nil && b.Value != nil && *a.Value != *b.Value {
			changes = append(changes, StateChange{Before: a, After: b})
		}
	}
	counts := make(map[StateEntry]int)
	for _, e := range after.Rows[n:] {
		counts[e]++
	}
	for i := n; i < len(s.Rows); i++ {
		e := &s.Rows[i]
		if counts[*e] > 0 {
			counts[*e]--
		} else {
			changes = append(changes, StateChange{Before: e})
		}
	}
	for i := n; i < len(after.Rows); i++ {
		e := &after.Rows[i]
		if counts[*e] > 0 {
			counts[*e]--
			changes = append(changes, StateChange{After: e})
		}
	}
	return changes, nil
}

func (m *Monitor) CompareScreens(
	ctx context.Context,
	a, b *Snapshot,
	region image.Rectangle,
	channel string,
) (frameanalysis.Difference, error) {
	var empty frameanalysis.Difference
	if len(a.PNG) == 0 || len(b.PNG) == 0 || a.Info.Width != b.Info.Width || a.Info.Height != b.Info.Height ||
		a.region != b.region ||
		a.Info.Scale != b.Info.Scale {
		return empty, errors.New("INCOMPATIBLE_SCREENS: both images must have the same size, scale and crop")
	}
	bounds := image.Rect(0, 0, a.Info.Width, a.Info.Height)
	if region.Empty() {
		region = bounds
	}
	if !region.In(bounds) {
		return empty, errors.New("INVALID_ARGUMENT: comparison region outside the saved image")
	}
	select {
	case <-ctx.Done():
		return empty, ctx.Err()
	case m.imageGate <- struct{}{}:
	}
	defer func() { <-m.imageGate }()
	var pixels [2][]byte
	for i, s := range []*Snapshot{a, b} {
		img, err := png.Decode(bytes.NewReader(s.PNG))
		if err != nil {
			return empty, err
		}
		if img.Bounds() != bounds {
			return empty, errors.New("SIZE_MISMATCH: corrupt window snapshot")
		}
		rgba := image.NewNRGBA(region)
		draw.Draw(rgba, region, img, region.Min, draw.Src)
		pixels[i] = rgba.Pix
	}
	return frameanalysis.ComparePixels(ctx, pixels[0], pixels[1], channel)
}
