package computeanim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"slices"
)

// plan is an analyzed mod: its INIs, the tracks that convert and the parts
// that keep swapping frames.
type plan struct {
	mod           *modINIs
	rewrittenINIs map[*iniFile][]byte
	dropped       map[string]string
	importer      string
	tracks        []*track
	kept          []Kept
	// files is the scan hash of the folder the plan was made from.
	files string
}

// analyzeMod finds and checks every track of the mod at root.
func analyzeMod(ctx context.Context, root, importer string, report reportFunc) (*plan, error) {
	mod, err := loadMod(ctx, root)
	if err != nil {
		return nil, err
	}
	candidates, kept := discover(mod, importer)
	p := &plan{mod: mod, importer: importer, kept: kept}
	for index, t := range candidates {
		progress := report.track(index+1, len(candidates))
		if progress != nil {
			progress(StageAnalyze, 0, 0)
		}
		reason, detail, err := t.analyze(ctx, progress)
		if err != nil {
			return nil, fmt.Errorf("analyze %s in %s: %w", t.comp, t.file.Rel, err)
		}
		if reason != "" {
			p.kept = append(
				p.kept,
				Kept{Part: t.file.Rel + ": " + t.position.variants[0][0], Reason: reason, Detail: detail},
			)
			continue
		}
		p.tracks = append(p.tracks, t)
	}
	for _, t := range settleCountClaims(p.tracks) {
		p.tracks = slices.DeleteFunc(p.tracks, func(other *track) bool { return other == t })
		p.kept = append(p.kept, Kept{
			Part: t.file.Rel + ": " + t.position.variants[0][0], Reason: ReasonVertexCountAmbiguous,
			Detail: "shared vertex count line",
		})
	}
	if err := p.prepareOutput(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *plan) summaries() []TrackSummary {
	out := make([]TrackSummary, 0, len(p.tracks))
	for _, t := range p.tracks {
		summary := TrackSummary{
			ID:        t.id,
			INI:       t.file.Rel,
			Component: t.comp,
			Clock:     "$" + t.clock.Variable,
			Frames:    len(t.counts),
			Intervals: len(t.motion),
			Warnings:  slices.Clone(t.warnings),
		}
		if t.unify != nil {
			summary.Vertices, summary.Moving = t.unify.count, len(t.unify.animated)
		} else {
			summary.Vertices, summary.Moving = maxInt(t.counts), t.threads()
			for _, step := range t.motion {
				start := t.clock.Start + step.frame
				moving := len(step.data) / motionStride
				n := len(summary.Ranges)
				if n == 0 || summary.Ranges[n-1].End != start || summary.Ranges[n-1].Shared != step.shared {
					summary.Ranges = append(summary.Ranges, MotionRange{
						Start: start, End: start + 1, MinMoving: moving, MaxMoving: moving, Shared: step.shared,
					})
					continue
				}
				r := &summary.Ranges[n-1]
				r.End++
				r.MinMoving = min(r.MinMoving, moving)
				r.MaxMoving = max(r.MaxMoving, moving)
			}
		}
		out = append(out, summary)
	}
	return out
}

// digest names the plan's decisions and the files they read, so a changed
// mod is noticed between analysis and conversion.
func (p *plan) digest(files string) string {
	h := sha256.New()
	for i, s := range p.summaries() {
		_, _ = fmt.Fprintf(
			h,
			"track %s %s %s %d %d %d %d\n",
			s.ID,
			s.INI,
			s.Clock,
			s.Frames,
			s.Vertices,
			s.Moving,
			s.Intervals,
		)
		sources := p.tracks[i].motionSources
		for _, path := range slices.Sorted(maps.Keys(sources)) {
			sum := sources[path]
			_, _ = h.Write(sum[:])
		}
	}
	for _, k := range p.kept {
		_, _ = fmt.Fprintf(h, "kept %s %s %s\n", k.Part, k.Reason, k.Detail)
	}
	_, _ = fmt.Fprintln(h, files)
	return hex.EncodeToString(h.Sum(nil))
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
