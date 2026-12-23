package gamemcp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
)

type condition struct {
	gamecontrol.Condition
	Draw *frameanalysis.Query `json:"draw,omitempty" jsonschema:"For kind draw, search the new analysis window for the first matching call"`
}
type collection struct {
	target
	gamecontrol.SnapshotOptions
	Region   *crop                       `json:"region,omitempty" jsonschema:"Screen capture rectangle in client pixels"`
	When     *condition                  `json:"when,omitempty" jsonschema:"Omit for immediate collection. Conditional windows never retrieve past frames."`
	WaitMS   int                         `json:"wait_ms,omitempty" jsonschema:"Condition deadline in ms, default 10000, maximum 40000. Incomplete trigger windows are cancelled."`
	Analysis *analysisStart              `json:"analysis,omitempty" jsonschema:"Same session and options as xxmi_start_analysis. For draw conditions this defines the search window, otherwise starts after the match."`
	Profile  *gamecontrol.ProfileRequest `json:"profile,omitempty" jsonschema:"Same session and options as xxmi_start_profile. For frame_time this defines the window and spike_ms threshold, otherwise starts after the match."`
}

type collected struct {
	Status          string                     `json:"status"`
	Trigger         *gamecontrol.Event         `json:"trigger,omitempty"`
	Snapshot        *gamecontrol.SnapshotInfo  `json:"state,omitempty"`
	Analysis        *analysisResult            `json:"analysis,omitempty"`
	AnalysisStarted string                     `json:"analysis_start_frame,omitempty"`
	Draw            *frameanalysis.Draw        `json:"draw,omitempty"`
	Profile         *gamecontrol.ProfileReport `json:"profile,omitempty"`
	Spike           *gamecontrol.Timing        `json:"spike,omitempty"`
	Issues          []string                   `json:"issues,omitempty"`
}

func (in collection) validate(p Permissions) error {
	c := in.When
	if in.WaitMS < 0 || in.WaitMS > 40000 || c == nil && in.WaitMS > 0 || in.Region != nil && !in.Screen {
		return errors.New("INVALID_ARGUMENT: check wait_ms, when and screen")
	}
	if (len(in.Variables) > 0 || in.ActiveMods || in.Diagnostics) && !p.Read || in.Screen && !p.Screen ||
		in.Analysis != nil && !p.Analysis ||
		in.Profile != nil && !p.Profile {
		return errors.New("PERMISSION_DENIED: check xxmi_get_access")
	}
	if len(in.Variables) > 0 {
		if err := validateNames(in.Variables); err != nil {
			return err
		}
	}
	if in.Analysis != nil {
		if in.Analysis.Session != in.Session {
			return errors.New("INVALID_ARGUMENT: analysis session mismatch")
		}
		if _, err := in.Analysis.request(); err != nil {
			return err
		}
	}
	if in.Profile != nil {
		if in.Profile.Session != in.Session {
			return errors.New("INVALID_ARGUMENT: profile session mismatch")
		}
		if err := in.Profile.Normalize(); err != nil {
			return err
		}
	}
	if c == nil {
		return nil
	}
	if c.Kind != "draw" && c.Kind != "frame_time" && !p.Read {
		return errors.New("PERMISSION_DENIED: read")
	}
	if len(c.Name) > 4096 || strings.ContainsRune(c.Name, 0) || c.Value != nil && c.Kind != "variable" ||
		c.Level != "" && c.Kind != "diagnostic" ||
		c.Draw != nil && c.Kind != "draw" ||
		c.NewOnly && c.Kind != "active_mod" && c.Kind != "diagnostic" {
		return errors.New("INVALID_ARGUMENT: inconsistent condition")
	}
	switch c.Kind {
	case "variable":
		return validateNames([]string{c.Name})
	case "active_mod":
		if c.Name != "" {
			return nil
		}
	case "diagnostic":
		if slices.Contains([]string{"", "info", "notice", "warning", "error"}, c.Level) {
			return nil
		}
	case "draw":
		if c.Draw != nil && in.Analysis != nil && c.Name == "" {
			return c.Draw.Normalize()
		}
	case "frame_time":
		if in.Profile != nil && c.Name == "" {
			return nil
		}
	}
	return errors.New("INVALID_ARGUMENT: specify the matching condition and required window")
}

func (r *resources) collect(ctx context.Context, owner string, in collection) (collected, error) {
	var out collected
	if err := in.validate(r.permissions); err != nil {
		return out, err
	}
	rect, err := in.Region.rectangle()
	if err != nil {
		return out, err
	}
	if in.WaitMS == 0 {
		in.WaitMS = 10000
	}
	event := gamecontrol.Event{Kind: "immediate", Session: in.Session, TimeMS: time.Now().UnixMilli()}
	if c := in.When; c != nil {
		switch c.Kind {
		case "draw":
			err = r.drawWindow(ctx, owner, in, &out)
			if err != nil || out.Draw == nil {
				return out, err
			}
			event.Kind, event.Source, event.Name = "draw", "capture_relative", out.Draw.ID
			event.TimeMS = time.Now().UnixMilli()
			in.Analysis = nil
		case "frame_time":
			err = r.timeWindow(ctx, owner, in, &out)
			if err != nil || out.Spike == nil {
				return out, err
			}
			event.Kind, event.Source, event.Frame = "frame_time", "interval_end", out.Spike.Frame
			event.TimeMS = time.Now().UnixMilli()
			in.Profile = nil
		default:
			event, err = r.monitor.WaitForState(
				ctx,
				owner,
				in.Session,
				c.Condition,
				time.Duration(in.WaitMS)*time.Millisecond,
			)
			if err != nil {
				return out, err
			}
			if event.Kind == "" {
				out.Status = "timed_out"
				return out, nil
			}
		}
	}
	out.Trigger = &event
	out.Status = "matched"
	if in.Analysis != nil {
		job, err := r.startAnalysis(ctx, owner, *in.Analysis)
		if err != nil {
			out.Issues = append(out.Issues, "analysis: "+err.Error())
		} else {
			out.Analysis = &job
			out.AnalysisStarted = job.Frame
		}
	}
	info, err := r.monitor.SaveSnapshot(ctx, owner, event, in.SnapshotOptions, rect)
	if err != nil {
		out.Issues = append(out.Issues, "snapshot: "+err.Error())
	} else {
		out.Snapshot = &info
		if info.ScreenError != "" {
			out.Issues = append(out.Issues, "screen: "+info.ScreenError)
		}
	}
	if in.Profile != nil {
		job, err := r.monitor.StartProfile(ctx, owner, *in.Profile)
		if err != nil {
			out.Issues = append(out.Issues, "profile: "+err.Error())
		} else {
			out.Profile = &job
		}
	}
	if err := ctx.Err(); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if in.Analysis != nil && out.Analysis != nil {
			_, stopErr := r.cancelAnalysis(cleanup, owner, captureID{target: in.target, Capture: out.Analysis.Capture})
			err = errors.Join(err, stopErr)
		}
		if in.Profile != nil && out.Profile != nil {
			_, stopErr := r.monitor.Profile(cleanup, owner, in.Session, out.Profile.ID, gamelink.ProfileCancel)
			err = errors.Join(err, stopErr)
		}
		return out, err
	}
	if len(out.Issues) > 0 || out.Analysis != nil && out.Analysis.Phase == "partial" {
		out.Status = "partial"
	}
	return out, nil
}

var errWaitExpired = errors.New("TIMEOUT: wait_ms elapsed before the result was available")

func poll(ctx context.Context, waitMS int, interval time.Duration, query func(context.Context) (bool, error)) error {
	if waitMS == 0 {
		_, err := query(ctx)
		return err
	}
	wait, cancel := context.WithTimeoutCause(ctx, time.Duration(waitMS)*time.Millisecond, errWaitExpired)
	defer cancel()
	for {
		done, err := query(wait)
		if wait.Err() != nil && (err == nil || errors.Is(err, context.DeadlineExceeded)) {
			return context.Cause(wait)
		}
		if err != nil || done {
			return err
		}
		select {
		case <-wait.Done():
			return context.Cause(wait)
		case <-time.After(interval):
		}
	}
}

func (r *resources) drawWindow(ctx context.Context, owner string, in collection, out *collected) error {
	job, err := r.startAnalysis(ctx, owner, *in.Analysis)
	if err != nil {
		return err
	}
	out.AnalysisStarted = job.Frame
	result, err := r.getAnalysis(ctx, owner, analysisQuery{target: in.target, Capture: job.Capture, WaitMS: in.WaitMS})
	if errors.Is(err, errWaitExpired) {
		result, err = job, nil
	}
	if err != nil || result.Phase == "recording" || result.Phase == "saving" {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		stopped, stopErr := r.cancelAnalysis(cleanup, owner, captureID{target: in.target, Capture: job.Capture})
		if stopErr != nil {
			return errors.Join(err, stopErr)
		}
		if err != nil {
			return err
		}
		out.Status = "timed_out"
		out.Analysis = &stopped
		return nil
	}
	out.Analysis = &result
	if result.Phase != "complete" && result.Phase != "partial" {
		out.Status = result.Phase
		return nil
	}
	index, err := r.monitor.Index(ctx, owner, in.Session, result.Capture)
	if err != nil {
		out.Status = "inconclusive"
		out.Issues = []string{err.Error()}
		return nil
	}
	matches, err := index.Search(ctx, *in.When.Draw)
	if err != nil {
		return err
	}
	if len(matches) == 0 {
		out.Status = "no_match"
		if result.Phase == "partial" {
			out.Status = "inconclusive"
		}
		return nil
	}
	out.Draw = matches[0]
	return nil
}

func (r *resources) timeWindow(ctx context.Context, owner string, in collection, out *collected) error {
	job, err := r.monitor.StartProfile(ctx, owner, *in.Profile)
	if err != nil {
		return err
	}
	result, err := r.waitProfile(
		ctx,
		owner,
		profileQuery{listing: listing{target: in.target}, Profile: job.ID, WaitMS: in.WaitMS},
	)
	if result.ID == "" {
		result = job
	}
	out.Profile = &result
	if err != nil {
		var stopErr error
		if !result.Terminal() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			var stopped gamecontrol.ProfileReport
			stopped, stopErr = r.monitor.Profile(cleanup, owner, in.Session, job.ID, gamelink.ProfileCancel)
			if stopErr == nil {
				out.Profile = &stopped
			}
		}
		if !errors.Is(err, errWaitExpired) {
			return errors.Join(err, stopErr)
		}
		out.Status = "timed_out"
		if stopErr != nil {
			out.Issues = append(out.Issues, "profile: "+stopErr.Error())
		}
		return nil
	}
	if result.Phase != "complete" {
		out.Status = result.Phase
		return nil
	}
	for i, t := range result.Frames {
		if t.MS > result.Settings.Threshold {
			out.Spike = &result.Frames[i]
			return nil
		}
	}
	out.Status = "no_match"
	return nil
}
