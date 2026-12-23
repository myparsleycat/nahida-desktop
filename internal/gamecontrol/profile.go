package gamecontrol

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type ProfileRequest struct {
	Session    string  `json:"session"`
	Trial      string  `json:"trial,omitempty" jsonschema:"Supply the active variable trial ID if profiling temporary changes"`
	Frames     uint16  `json:"frames,omitempty" jsonschema:"Sample count from 1 to 8192. Defaults to 300, or 8192 when duration_ms is set."`
	Warmup     uint16  `json:"warmup,omitempty" jsonschema:"Ignore this many initial intervals, up to 4096"`
	DurationMS uint32  `json:"duration_ms,omitempty" jsonschema:"Stop at this elapsed time in milliseconds after warmup, up to 120000, or earlier at the frame limit"`
	Threshold  float64 `json:"spike_ms,omitempty" jsonschema:"Count intervals exceeding this many milliseconds, default 33.333"`
	ThreadCPU  bool    `json:"thread_cpu,omitempty" jsonschema:"Measure aggregate kernel and user CPU time on the presenting thread when it stays the same"`
	Detail     bool    `json:"detail,omitempty" jsonschema:"Enable spike scopes and supported GPU timestamps temporarily. Adds overhead."`
}

type Timing struct {
	Frame  string  `json:"frame"`
	MS     float64 `json:"time_ms"`
	Draws  *uint32 `json:"observed_draw_scopes,omitempty"`
	Main   string  `json:"largest_render_scope,omitempty"`
	MainMS float64 `json:"largest_scope_ms,omitempty"`
}

type Metric struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Count   string   `json:"count"`
	TotalMS *float64 `json:"total_ms,omitempty"`
	Bytes   string   `json:"bytes,omitempty"`
}

type Statistics struct {
	FPS       float64  `json:"fps"`
	Mean      float64  `json:"mean_ms"`
	Median    float64  `json:"median_ms"`
	P90       float64  `json:"p90_ms"`
	P95       float64  `json:"p95_ms"`
	P99       float64  `json:"p99_ms"`
	Low       float64  `json:"one_percent_low_fps"`
	StdDev    float64  `json:"stddev_ms"`
	ThreadCPU *float64 `json:"mean_render_thread_cpu_ms,omitempty"`
	Spikes    int      `json:"spikes"`
	Worst     Timing   `json:"worst"`
}

type ProfileReport struct {
	ID            string         `json:"profile"`
	Phase         string         `json:"phase"`
	Recorded      uint16         `json:"recorded"`
	Warmed        uint16         `json:"warmed"`
	Settings      ProfileRequest `json:"settings"`
	Truncated     bool           `json:"truncated"`
	IncompleteGPU uint32         `json:"incomplete_gpu_reports"`
	Statistics    *Statistics    `json:"statistics,omitempty"`
	Frames        []Timing       `json:"-"`
	Metrics       []Metric       `json:"-"`
}

func (r *ProfileReport) Terminal() bool {
	return r.Phase == "complete" || r.Phase == "cancelled" || r.Phase == "expired"
}

type profileRun struct {
	lease
	settings ProfileRequest
	gate     chan struct{}
	final    atomic.Pointer[ProfileReport]
}

func (in ProfileRequest) flags() uint8 {
	var flags uint8
	if in.Detail {
		flags |= gamelink.ProfileDetail
	}
	if in.ThreadCPU {
		flags |= gamelink.ProfileThreadCPU
	}
	return flags
}

var errBadProfile = errors.New("PROTOCOL_ERROR: inconsistent profile data")

func (in *ProfileRequest) Normalize() error {
	if in.Frames == 0 {
		in.Frames = 300
		if in.DurationMS != 0 {
			in.Frames = 8192
		}
	}
	if in.Threshold == 0 {
		in.Threshold = 33.333
	}
	if in.Frames > 8192 || in.Warmup > 4096 || in.DurationMS > 120000 || in.Threshold <= 0 || in.Threshold > 180000 ||
		math.IsNaN(in.Threshold) {
		return errors.New("INVALID_ARGUMENT: invalid profile limits")
	}

	return nil
}

func (m *Monitor) StartProfile(ctx context.Context, owner string, in ProfileRequest) (ProfileReport, error) {
	var empty ProfileReport
	if err := in.Normalize(); err != nil {
		return empty, err
	}
	if _, err := m.games.resolve(in.Session, gamelink.CapabilityProfile); err != nil {
		return empty, err
	}
	release, err := m.acquireTrial(ctx, owner, in.Session, in.Trial)
	if err != nil {
		return empty, err
	}
	defer release()
	in.Trial = ""
	m.mu.Lock()
	var pending *profileRun
	for _, job := range m.profiles {
		if job.settings.Session == in.Session && job.final.Load() == nil {
			pending = job
			break
		}
	}
	m.mu.Unlock()
	if pending != nil {
		if _, err := m.readProfile(ctx, pending, gamelink.ProfileQuery); err != nil {
			return empty, err
		}
		if pending.final.Load() == nil {
			return empty, errors.New("BUSY: profile already running")
		}
	}

	job := &profileRun{lease: newLease(owner), settings: in, gate: make(chan struct{}, 1)}
	job.expires = time.Now().Add(30 * time.Minute)
	cmd := gamelink.Profile{
		Action:     gamelink.ProfileBegin,
		ID:         job.id,
		Frames:     in.Frames,
		Warmup:     in.Warmup,
		DurationMS: in.DurationMS,
	}
	cmd.Flags = in.flags()

	m.mu.Lock()
	if len(m.profiles) >= 16 {
		var oldest *profileRun
		for _, entry := range m.profiles {
			if entry.final.Load() != nil && (oldest == nil || entry.expires.Before(oldest.expires)) {
				oldest = entry
			}
		}
		if oldest == nil {
			m.mu.Unlock()
			return empty, errors.New("BUSY: profile limit reached")
		}
		delete(m.profiles, oldest.handle)
	}
	m.profiles[job.handle] = job
	m.mu.Unlock()
	reply, err := request[gamelink.ProfileState](ctx, m.games, in.Session, gamelink.CapabilityProfile, cmd)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && (reply.Phase != gamelink.ProfileWarmup || reply.Flags != cmd.Flags) {
		err = errBadProfile
	}
	if err != nil {
		m.mu.Lock()
		delete(m.profiles, job.handle)
		m.mu.Unlock()
		var remote *gamelink.RemoteError
		if !errors.As(err, &remote) {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if _, cancelErr := job.cancel(cleanup, m.games); cancelErr != nil {
				return empty, fmt.Errorf("CANCEL_UNCONFIRMED: %w", err)
			}
		}
		return empty, err
	}
	return ProfileReport{ID: job.handle, Phase: "warmup", Settings: in}, nil
}

func (job *profileRun) cancel(ctx context.Context, games *Controller) (gamelink.ProfileState, error) {
	return request[gamelink.ProfileState](
		ctx,
		games,
		job.settings.Session,
		gamelink.CapabilityProfile,
		gamelink.Profile{ID: job.id, Action: gamelink.ProfileCancel},
	)
}

func (m *Monitor) Profile(ctx context.Context, owner, session, handle string, action uint8) (ProfileReport, error) {
	m.mu.Lock()
	job := m.profiles[handle]
	m.mu.Unlock()
	if job == nil || !job.owned(owner, handle) || job.settings.Session != session || time.Now().After(job.expires) {
		return ProfileReport{}, errors.New("UNKNOWN_PROFILE")
	}
	if _, err := m.games.resolve(session, gamelink.CapabilityProfile); err != nil {
		return ProfileReport{}, err
	}
	return m.readProfile(ctx, job, action)
}

func (m *Monitor) readProfile(ctx context.Context, job *profileRun, action uint8) (ProfileReport, error) {
	var out ProfileReport
	select {
	case <-ctx.Done():
		return out, ctx.Err()
	case job.gate <- struct{}{}:
	}
	defer func() { <-job.gate }()
	if result := job.final.Load(); result != nil {
		return *result, nil
	}
	cmd := gamelink.Profile{ID: job.id, Action: action, Limit: 512}
	state, err := request[gamelink.ProfileState](ctx, m.games, job.settings.Session, gamelink.CapabilityProfile, cmd)
	if err != nil {
		return out, err
	}
	phases := [...]string{"idle", "warmup", "recording", "draining", "complete", "cancelled", "expired"}
	if state.Flags != job.settings.flags() || state.Phase == 0 || int(state.Phase) >= len(phases) ||
		state.Recorded > job.settings.Frames ||
		state.Warmed > job.settings.Warmup ||
		state.Offset != 0 ||
		len(state.Metrics) > 512 {
		return out, errBadProfile
	}
	out = ProfileReport{
		ID:            job.handle,
		Settings:      job.settings,
		Phase:         phases[state.Phase],
		Recorded:      state.Recorded,
		Warmed:        state.Warmed,
		Truncated:     state.Truncated,
		IncompleteGPU: state.IncompleteGPU,
	}
	if state.Phase < gamelink.ProfileComplete {
		return out, nil
	}
	if state.Phase == gamelink.ProfileComplete {
		if len(state.Samples) != min(int(state.Recorded), int(cmd.Limit)) {
			return out, errBadProfile
		}
		cmd.Action = gamelink.ProfileQuery

		// A page error leaves a confirmed terminal phase, but only a full report may be cached.
		for len(state.Samples) < int(state.Recorded) {
			cmd.Offset = uint16(len(state.Samples))
			page, err := request[gamelink.ProfileState](
				ctx,
				m.games,
				job.settings.Session,
				gamelink.CapabilityProfile,
				cmd,
			)
			if err != nil {
				return out, err
			}
			if page.Flags != state.Flags || page.Phase != state.Phase || page.Recorded != state.Recorded ||
				page.Offset != cmd.Offset ||
				len(page.Samples) != min(int(cmd.Limit), int(state.Recorded)-len(state.Samples)) {
				return out, errBadProfile
			}
			state.Samples = append(state.Samples, page.Samples...)
		}
		if err := out.summarize(state); err != nil {
			return out, err
		}
	}
	job.final.Store(&out)
	return out, nil
}

func (r *ProfileReport) summarize(state gamelink.ProfileState) error {
	names := make(map[uint16]string)
	kinds := [...]string{"render_scope", "worker_scope", "counter", "section_self", "gpu", "gpu_idle"}
	for _, item := range state.Metrics {
		if int(item.Kind) >= len(kinds) || len(item.Name) > 1024 {
			return errBadProfile
		}
		if item.Kind == 0 {
			names[item.Category] = item.Name
		}
		m := Metric{Kind: kinds[item.Kind], Name: item.Name, Count: strconv.FormatUint(item.Calls, 10)}
		if item.Kind != 2 {
			m.TotalMS = new(float64(item.TotalNS) / 1e6)
		}
		if item.Bytes > 0 {
			m.Bytes = strconv.FormatUint(item.Bytes, 10)
		}
		r.Metrics = append(r.Metrics, m)
	}
	slices.SortStableFunc(r.Metrics, func(a, b Metric) int {
		if a.TotalMS == nil && b.TotalMS == nil {
			return 0
		}
		if b.TotalMS == nil || a.TotalMS != nil && *a.TotalMS > *b.TotalMS {
			return -1
		}
		if a.TotalMS == nil || *a.TotalMS < *b.TotalMS {
			return 1
		}
		return 0
	})
	n := len(state.Samples)
	if n == 0 {
		return nil
	}
	times := make([]float64, n)
	r.Frames = make([]Timing, n)
	stats := new(Statistics)
	var total float64
	for i, s := range state.Samples {
		t := Timing{
			Frame:  strconv.FormatUint(s.Frame, 10),
			MS:     float64(s.IntervalNS) / 1e6,
			Main:   names[s.MainCategory],
			MainMS: float64(s.MainNS) / 1e6,
		}
		if r.Settings.Detail {
			t.Draws = new(s.Draws)
		}
		if t.MS > r.Settings.Threshold {
			stats.Spikes++
		}
		if t.MS > stats.Worst.MS {
			stats.Worst = t
		}
		total += t.MS
		times[i], r.Frames[i] = t.MS, t
	}
	if total == 0 {
		return errBadProfile
	}
	stats.Mean = total / float64(n)
	stats.FPS = 1000 / stats.Mean
	if state.CPUValid {
		stats.ThreadCPU = new(float64(state.CPUNS) / 1e6 / float64(n))
	}
	var variance float64
	for _, t := range times {
		delta := t - stats.Mean
		variance += delta * delta
	}
	stats.StdDev = math.Sqrt(variance / float64(n))
	slices.Sort(times)
	stats.Median = (times[(n-1)/2] + times[n/2]) / 2
	stats.P90, stats.P95, stats.P99 = times[(90*n-1)/100], times[(95*n-1)/100], times[(99*n-1)/100]
	tail := (n + 99) / 100
	var slow float64
	for _, t := range times[n-tail:] {
		slow += t
	}
	stats.Low = 1000 * float64(tail) / slow
	r.Statistics = stats
	return nil
}

func (m *Monitor) releaseProfiles(ctx context.Context, owner string, all bool) {
	m.mu.Lock()
	jobs := maps.Clone(m.profiles)
	m.mu.Unlock()
	for handle, job := range jobs {
		_, err := m.games.resolve(job.settings.Session, 0)
		if err == nil && !all && (owner == "" || owner != job.owner) && time.Now().Before(job.expires) {
			continue
		}
		if err == nil && job.final.Load() == nil {
			_, _ = job.cancel(ctx, m.games)
		}
		m.mu.Lock()
		delete(m.profiles, handle)
		m.mu.Unlock()
	}
}
