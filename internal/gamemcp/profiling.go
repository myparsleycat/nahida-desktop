package gamemcp

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

type profileQuery struct {
	listing
	Profile string `json:"profile" jsonschema:"Private ID from xxmi_start_profile"`
	WaitMS  int    `json:"wait_ms,omitempty" jsonschema:"Wait up to 45000 ms for a terminal phase, default zero"`
	View    string `json:"view,omitempty" jsonschema:"summary (default), frames, spikes or metrics. Pages and filter apply to the selected view."`
}
type profileResult struct {
	gamecontrol.ProfileReport
	Samples   *page[gamecontrol.Timing] `json:"samples,omitempty"`
	Breakdown *page[gamecontrol.Metric] `json:"breakdown,omitempty"`
}
type profileFinish struct {
	target
	Profile string `json:"profile"`
	Action  string `json:"action" jsonschema:"stop to keep the samples or cancel to discard the unfinished profile"`
}
type profilePair struct {
	target
	Before string `json:"before" jsonschema:"Baseline profile ID"`
	After  string `json:"after" jsonschema:"Comparison profile ID from the same game session"`
}
type profileComparison struct {
	Before       gamecontrol.Statistics `json:"before"`
	After        gamecontrol.Statistics `json:"after"`
	SameSettings bool                   `json:"same_settings"`
	BeforeFrames uint16                 `json:"before_frames"`
	AfterFrames  uint16                 `json:"after_frames"`
	MeanPercent  float64                `json:"mean_time_change_percent"`
	FPS          float64                `json:"fps_delta"`
	Median       float64                `json:"median_ms_delta"`
	P90          float64                `json:"p90_ms_delta"`
	P95          float64                `json:"p95_ms_delta"`
	P99          float64                `json:"p99_ms_delta"`
	Low          float64                `json:"one_percent_low_fps_delta"`
	StdDev       float64                `json:"stddev_ms_delta"`
	SpikeRate    float64                `json:"spike_percentage_point_delta"`
}

func (r *resources) waitProfile(ctx context.Context, owner string, in profileQuery) (gamecontrol.ProfileReport, error) {
	var last gamecontrol.ProfileReport
	err := poll(ctx, in.WaitMS, 200*time.Millisecond, func(ctx context.Context) (bool, error) {
		report, err := r.monitor.Profile(ctx, owner, in.Session, in.Profile, gamelink.ProfileQuery)
		if report.ID != "" {
			last = report
		}
		return report.Terminal(), err
	})
	return last, err
}

func (r *resources) getProfile(ctx context.Context, owner string, in profileQuery) (profileResult, error) {
	var out profileResult
	if in.WaitMS < 0 || in.WaitMS > 45000 {
		return out, errors.New("INVALID_ARGUMENT: wait_ms must be 0..45000")
	}
	report, err := r.waitProfile(ctx, owner, in)
	out.ProfileReport = report
	if errors.Is(err, errWaitExpired) && report.ID != "" && !report.Terminal() {
		err = nil
	}
	if err != nil {
		return out, err
	}

	switch in.View {
	case "", "summary":
		return out, nil
	case "frames", "spikes":
		samples, err := paginate(in.listing, out.Frames, func(s gamecontrol.Timing) bool {
			return (in.View != "spikes" || s.MS > out.Settings.Threshold) && in.matches(s.Frame, s.Main)
		})
		out.Samples = &samples
		return out, err
	case "metrics":
		metrics, err := paginate(
			in.listing,
			out.Metrics,
			func(m gamecontrol.Metric) bool { return in.matches(m.Kind, m.Name) },
		)
		out.Breakdown = &metrics
		return out, err
	default:
		return out, errors.New("INVALID_ARGUMENT: expected summary, frames, spikes or metrics")
	}
}

func (r *resources) finishProfile(
	ctx context.Context,
	owner string,
	in profileFinish,
) (gamecontrol.ProfileReport, error) {
	action := gamelink.ProfileStop
	switch in.Action {
	case "stop":
	case "cancel":
		action = gamelink.ProfileCancel
	default:
		return gamecontrol.ProfileReport{}, errors.New("INVALID_ARGUMENT: expected stop or cancel")
	}
	return r.monitor.Profile(ctx, owner, in.Session, in.Profile, action)
}

func (r *resources) compareProfiles(ctx context.Context, owner string, in profilePair) (profileComparison, error) {
	var out profileComparison
	a, err := r.monitor.Profile(ctx, owner, in.Session, in.Before, gamelink.ProfileQuery)
	if err != nil {
		return out, err
	}
	b, err := r.monitor.Profile(ctx, owner, in.Session, in.After, gamelink.ProfileQuery)
	if err != nil {
		return out, err
	}
	if a.Statistics == nil || b.Statistics == nil {
		return out, errors.New("NOT_READY: both profiles must be complete and contain samples")
	}
	s, t := a.Statistics, b.Statistics
	out = profileComparison{
		Before:       *s,
		After:        *t,
		SameSettings: a.Settings == b.Settings,
		BeforeFrames: a.Recorded,
		AfterFrames:  b.Recorded,
		MeanPercent:  (t.Mean/s.Mean - 1) * 100,
		FPS:          t.FPS - s.FPS,
		Median:       t.Median - s.Median,
		P90:          t.P90 - s.P90,
		P95:          t.P95 - s.P95,
		P99:          t.P99 - s.P99,
		Low:          t.Low - s.Low,
		StdDev:       t.StdDev - s.StdDev,
		SpikeRate:    100 * (float64(t.Spikes)/float64(b.Recorded) - float64(s.Spikes)/float64(a.Recorded)),
	}
	return out, nil
}

func (r *resources) bindProfiling(server *mcp.Server) {
	ownedTool(
		r,
		server,
		"xxmi_start_profile",
		"Start one bounded measurement per game. Measures intervals at the active Present boundary. Choose thread_cpu for coarse thread CPU and detail for CPU scopes and asynchronous GPU timing. Keep scene and settings stable. Results expire in 30 minutes.",
		false,
		r.monitor.StartProfile,
	)
	ownedTool(
		r,
		server,
		"xxmi_get_profile",
		"Read warmup, recording, draining or final status. View frames, spikes or metrics. CPU scopes are elapsed times and may overlap. GPU covers D3D11 frame actions or reported D3D12/Vulkan queue work, not full GPU frames. Missing counters are unknown. Counts of draw scopes cover instrumented paths only.",
		true,
		r.getProfile,
	)
	ownedTool(
		r,
		server,
		"xxmi_finish_profile",
		"Stop early or cancel. A detailed stop may drain late GPU results for eight more Presents. Check xxmi_get_profile for completion.",
		false,
		r.finishProfile,
	)
	ownedTool(
		r,
		server,
		"xxmi_compare_profiles",
		"Compare two complete profiles. Changes are after minus before. Check settings, sample counts and standard deviations before interpreting differences. One percent low is reciprocal of the slowest one percent mean interval.",
		true,
		r.compareProfiles,
	)
}
