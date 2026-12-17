package ui

import (
	"context"
	"math"
	"runtime"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// Fairy builds virtual rows after the page. Collect the whole build, including the hovered preset, before dispatch.
func (s *Shell) postModelPreviewPump() {
	p := &s.mods.modelPreviews
	if p.pumpPosted {
		return
	}
	p.pumpPosted = true
	fairy.GoQuiet(func() {
		p.pumpPosted = false
		s.pumpModelPreviews()
	})
}

func (p *modelPreviews) rowBounds(index int) (float32, float32) {
	cols := p.columns
	if cols == 0 {
		cols = max(1, int((p.width-2*modGridPadding+modCardGap)/(p.cellWidth+modCardGap)))
	}
	top := modGridPadding + float32(index/cols)*(modCardHeight+modCardGap) - p.scroll
	return top, top + modCardHeight
}

func (p *modelPreviews) wanted(job *modelPreviewJob) bool {
	if job.build != p.build {
		return false
	}
	if job.preset != nil || p.height == 0 {
		return true
	}
	top, bottom := p.rowBounds(job.index)
	return top <= p.height+modCardHeight+modCardGap && bottom >= -modCardHeight-modCardGap
}

func (p *modelPreviews) next(hover string, now time.Time, lookup bool) *modelPreviewJob {
	var next *modelPreviewJob
	var bestPriority int
	var bestCost float64
	for _, job := range p.queue {
		if job.lookup != lookup {
			continue
		}
		priority := 2
		top, bottom := p.rowBounds(job.index)
		switch {
		case job.preset != nil:
			priority = 0
		case job.info.Path == hover:
			priority = 1
		case p.height > 0 && (top >= p.height || bottom <= 0):
			priority = 3
			if p.up && top >= p.height || !p.up && bottom <= 0 {
				priority = 4
			}
		}
		// Prefer nearby, cheap cards within a priority class. Aging eventually outweighs both terms.
		distance := math.Abs(float64(top+bottom-p.height)) / float64(2*modCardHeight)
		cost := distance + math.Min(job.info.Size/(256<<20), 2) - now.Sub(job.queued).Seconds()
		if next == nil || priority < bestPriority ||
			priority == bestPriority && (cost < bestCost || cost == bestCost && job.index < next.index) {
			next, bestPriority, bestCost = job, priority, cost
		}
	}
	return next
}

func (s *Shell) pumpModelPreviews() {
	p := &s.mods.modelPreviews
	for key, job := range p.queue {
		if !p.wanted(job) {
			delete(p.queue, key)
		}
	}
	for job := range p.running {
		if !p.wanted(job) {
			job.stop()
		}
	}
	if len(p.queue) == 0 {
		return
	}
	for viewer := range s.viewers {
		if viewer.loading && !viewer.closed && !viewer.isWallpaperPlayback() {
			return
		}
	}
	if p.running == nil {
		p.running = make(map[*modelPreviewJob]struct{})
		p.gpu = make(chan struct{}, 1)
	}

	// A slow cache miss must not block other cards that only need a PNG read.
	lookups := 0
	for job := range p.running {
		if job.lookup {
			lookups++
		}
	}
	now := time.Now()
	for lookups < 4 {
		job := p.next(s.mods.hover, now, true)
		if job == nil {
			break
		}
		s.startModelPreview(job)
		lookups++
	}

	// Each load also parallelizes mesh extraction. Leave room for the foreground viewer and large image decodes.
	limit := min(4, max(1, runtime.GOMAXPROCS(0)/2))
	renders := len(p.running) - lookups
	if len(p.queue) == 0 || renders >= limit {
		return
	}
	available := platform.AvailableMemory()
	for renders < limit {
		job := p.next(s.mods.hover, now, false)
		if job == nil {
			return
		}
		if renders > 0 && available < (1<<30)+uint64(renders)*(512<<20)+uint64(min(job.info.Size, 1<<30)) {
			return
		}
		s.startModelPreview(job)
		renders++
	}
}

func (s *Shell) startModelPreview(job *modelPreviewJob) {
	p := &s.mods.modelPreviews
	delete(p.queue, job.key)
	p.running[job] = struct{}{}
	ctx, cancel := context.WithCancel(s.ctx)
	job.cancel = cancel
	job.listingSeq = s.mods.listingSeq
	go s.runModelPreview(ctx, job)
}

func (s *Shell) runModelPreview(parent context.Context, job *modelPreviewJob) {
	defer job.cancel()
	ctx, cancel := context.WithTimeout(parent, modelPreviewTimeout)
	defer cancel()
	var err error
	if ready := s.deps.Ready; ready != nil {
		err = ready(ctx)
	}
	var entry *modelPreviewImage
	if err == nil && job.lookup {
		pixels := s.deps.Tools.CachedModelPreview(ctx, job.key, modelPreviewSize)
		if pixels != nil {
			entry = &modelPreviewImage{image: fairy.NewImage(pixels)}
		} else if err = ctx.Err(); err == nil {
			fairy.GoQuiet(func() {
				p := &s.mods.modelPreviews
				delete(p.running, job)
				if !job.stopped && p.wanted(job) {
					job.lookup = false
					p.queue[job.key] = job
				}
				s.pumpModelPreviews()
			})
			return
		}
	} else if err == nil {
		entry, err = s.renderModelPreview(ctx, &s.mods.modelPreviews, job)
	}
	if err != nil && parent.Err() == nil && !infra.IsCancellationError(err) {
		_, service, operation := job.diagnostics()
		fields := map[string]any{"modName": job.info.Name, "modPath": job.info.Path}
		if job.preset != nil {
			fields["presetId"], fields["presetName"] = job.preset.ID, job.preset.Name
		}
		err = infra.ReportError(s.deps.Log, err, service, infra.Diagnostic{Operation: operation, Fields: fields})
	}
	fairy.Go(func() { s.finishModelPreview(job, entry, err) })
}

func (job *modelPreviewJob) stop() {
	if !job.stopped {
		job.stopped = true
		job.cancel()
	}
}

func (p *modelPreviews) cancelRunning() {
	for job := range p.running {
		job.stop()
	}
	clear(p.queue)
}
