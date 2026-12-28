package frameanalysis

import (
	"slices"
	"sort"
	"strings"
)

// Links describe observed bindings in recording order. They do not imply GPU execution.
type Link struct {
	Resource uint64 `json:"resource_id"`
	Pass     int    `json:"pass"`
	Producer string `json:"producer_draw"`
	Consumer string `json:"consumer_draw"`
	Output   string `json:"output"`
	Input    string `json:"input"`
	VS       string `json:"vs,omitempty"`
	CS       string `json:"cs,omitempty"`
}

type passStats struct {
	indexed, small, blended, issued                                            int
	images, depthReads, mrtReads                                               int
	sampleDepth, reusedDepth, sampled, sampledColor, vertexOutput, vertexInput bool
}

type imageKey struct {
	id                uint64
	mip, layer, plane uint32
}

type writer struct {
	draw       *Draw
	pass       int
	slot       string
	start, end uint64
}

type passGraph struct {
	images  map[imageKey]writer
	buffers map[uint64][]writer
}

// Reusing the same compute shader can still start a new stage when the
// dispatch consumes an earlier result from the current pass.
func (g *passGraph) readsPass(id int, d *Draw) bool {
	if d.pass == nil || d.Skipped {
		return false
	}
	for _, v := range d.pass.views {
		if !strings.HasPrefix(v.Slot, "cs-t") {
			continue
		}
		if v.Bytes == 0 {
			if g.images[imageKey{v.Resource, v.Mip, v.Layer, v.Plane}].pass == id {
				return true
			}
			continue
		}
		for _, w := range g.buffers[v.Resource] {
			if w.start >= v.Offset+v.Bytes {
				break
			}
			if w.end > v.Offset && w.pass == id {
				return true
			}
		}
	}
	return false
}

func (g *passGraph) observe(rows []Pass, d *Draw) {
	p := &rows[len(rows)-1]
	p.Partial = p.Partial || d.pass == nil || d.pass.partial
	if d.Skipped {
		return
	}
	stats := &p.stats
	stats.issued++
	if strings.HasPrefix(d.Kind, "DrawIndexed") {
		stats.indexed++
	}
	if d.VertexCount != nil && *d.VertexCount >= 3 && *d.VertexCount <= 6 {
		stats.small++
	}
	if d.pass == nil {
		*g = passGraph{}
		return
	}
	if d.pass.blended {
		stats.blended++
	}
	if g.images == nil {
		g.images = make(map[imageKey]writer)
		g.buffers = make(map[uint64][]writer)
	}
	var reads, depth, mrt int
	var seen map[imageKey]bool
	var colorInputs map[int]int
	for _, v := range d.pass.views {
		if !strings.HasPrefix(v.Slot, "vb") && !strings.Contains(v.Slot, "-t") {
			continue
		}
		if v.Bytes != 0 {
			for _, w := range g.buffers[v.Resource] {
				if w.start >= v.Offset+v.Bytes {
					break
				}
				if w.end <= v.Offset || w.pass == p.ID {
					continue
				}
				source := &rows[w.pass-1]
				if strings.HasPrefix(v.Slot, "vb") || strings.HasPrefix(v.Slot, "vs-t") {
					source.stats.vertexOutput = true
					stats.vertexInput = true
				}
				link(source, p, w, d, v)
			}
			continue
		}
		key := imageKey{v.Resource, v.Mip, v.Layer, v.Plane}
		w, ok := g.images[key]
		if !ok || w.pass == p.ID {
			continue
		}
		source := &rows[w.pass-1]
		link(source, p, w, d, v)
		if seen[key] {
			continue
		}
		if seen == nil {
			seen = make(map[imageKey]bool)
		}
		seen[key] = true
		source.stats.sampled = true
		reads++
		if w.slot == "oD" {
			source.stats.sampleDepth = true
			depth++
		} else if strings.HasPrefix(w.slot, "o") {
			source.stats.sampledColor = true
			if source.colors() >= 2 {
				if colorInputs == nil {
					colorInputs = make(map[int]int)
				}
				colorInputs[w.pass]++
				mrt = max(mrt, colorInputs[w.pass])
			}
		}
	}
	stats.images = max(stats.images, reads)
	stats.depthReads = max(stats.depthReads, depth)
	stats.mrtReads = max(stats.mrtReads, mrt)
	if d.pass.partial {
		// A missing output can overwrite any previous writer.
		clear(g.images)
		clear(g.buffers)
	}
	for _, v := range d.pass.views {
		if !strings.HasPrefix(v.Slot, "o") && !strings.Contains(v.Slot, "-u") && v.Slot != "skin" {
			continue
		}
		w := writer{d, p.ID, v.Slot, v.Offset, v.Offset + v.Bytes}
		if v.Bytes != 0 {
			writers := g.buffers[v.Resource]
			// Bound fragmentation on logs with many partial writes to one allocation.
			if len(writers) >= 128 {
				writers = nil
				p.Partial = true
			}
			i := sort.Search(len(writers), func(i int) bool { return writers[i].end > w.start })
			j := i
			for j < len(writers) && writers[j].start < w.end {
				j++
			}
			var parts [3]writer
			replacement := parts[:0]
			if i < j && writers[i].start < w.start {
				left := writers[i]
				left.end = w.start
				replacement = append(replacement, left)
			}
			replacement = append(replacement, w)
			if i < j && writers[j-1].end > w.end {
				right := writers[j-1]
				right.start = w.end
				replacement = append(replacement, right)
			}
			g.buffers[v.Resource] = slices.Replace(writers, i, j, replacement...)
		} else {
			key := imageKey{v.Resource, v.Mip, v.Layer, v.Plane}
			if prev, ok := g.images[key]; ok && prev.pass != p.ID && v.Slot == "oD" && prev.slot == "oD" &&
				p.colors() > 0 {
				rows[prev.pass-1].stats.reusedDepth = true
			}
			g.images[key] = w
		}
	}
}

func link(from, to *Pass, w writer, d *Draw, v passView) {
	from.ConsumerCount++
	to.InputCount++
	if len(from.Consumers) >= 8 && len(to.Inputs) >= 8 {
		return
	}
	vs, _ := d.Binding("vs")
	cs, _ := w.draw.Binding("cs")
	edge := Link{
		Producer: w.draw.ID,
		Consumer: d.ID,
		Output:   w.slot,
		Input:    v.Slot,
		Resource: v.Resource,
		VS:       vs.Hash,
		CS:       cs.Hash,
	}
	if len(from.Consumers) < 8 {
		edge.Pass = to.ID
		from.Consumers = append(from.Consumers, edge)
	}
	if len(to.Inputs) < 8 {
		edge.Pass = from.ID
		to.Inputs = append(to.Inputs, edge)
	}
}

func (p *Pass) colors() int {
	n := len(p.Targets)
	for _, t := range p.Targets {
		if t.Slot == "oD" {
			return n - 1
		}
	}
	return n
}

func (p *Pass) classify() {
	s := p.stats
	p.Confidence = "unknown"
	if s.issued == 0 {
		p.Evidence = []string{"no_issued_calls"}
		return
	}
	colors := p.colors()
	depth := colors < len(p.Targets)
	geometry := s.indexed > 0 && s.indexed*2 >= s.issued
	fullscreen := s.small*2 >= s.issued
	blended := s.blended*2 >= s.issued
	switch {
	case p.Pipeline == "compute" && p.Skinning == s.issued:
		p.Kind = "skinning"
		p.Confidence = "high"
		p.Evidence = []string{"runtime_skinning"}
		if s.vertexOutput {
			p.Evidence = append(p.Evidence, "buffer_bound_by_geometry")
		}
		return
	case p.Pipeline == "compute" && s.vertexOutput:
		p.Kind = "skinning"
		p.Evidence = []string{"compute_output_bound_by_geometry"}
	case s.mrtReads >= 2 && (fullscreen || p.Pipeline == "compute"):
		p.Kind = "lighting"
		p.Evidence = []string{"multiple_mrt_inputs", "screen_or_compute"}
	case p.Pipeline == "compute" && s.images > 0 && s.sampled:
		p.Kind = "post_process"
		p.Evidence = []string{"compute_image_chain"}
	case p.Pipeline == "compute":
		p.Evidence = []string{"insufficient_compute_evidence"}
		return
	case depth && colors == 0 && geometry:
		if s.sampleDepth && s.reusedDepth {
			p.Evidence = []string{"ambiguous_depth_usage"}
			return
		}
		if s.sampleDepth && p.Targets[0].Width > 0 && p.Targets[0].Width == p.Targets[0].Height {
			p.Kind = "shadow"
			p.Evidence = []string{"depth_only", "square_target", "later_shader_binding"}
		} else if s.reusedDepth {
			p.Kind = "depth_prepass"
			p.Evidence = []string{"depth_only", "depth_rebound_with_color"}
		}
	case colors >= 2 && geometry && s.sampledColor:
		p.Kind = "gbuffer"
		p.Evidence = []string{"indexed_geometry", "multiple_targets", "later_shader_binding"}
	case colors == 1 && geometry && blended && depth:
		p.Kind = "transparent"
		p.Evidence = []string{"blended_geometry", "depth_attached"}
	case colors == 1 && geometry && blended && !depth && !p.Partial && !s.sampled && !s.vertexInput:
		p.Kind = "ui"
		p.Evidence = []string{"blended_geometry", "no_observed_depth_or_consumer"}
	case colors == 1 && fullscreen && s.images > 0 && !blended:
		p.Kind = "post_process"
		p.Evidence = []string{"screen_primitive", "prior_image_binding"}
	case colors == 1 && geometry && depth && !blended && (s.depthReads > 0 || s.vertexInput):
		p.Kind = "forward"
		p.Evidence = []string{"indexed_geometry", "single_color_depth", "prior_resource_binding"}
	}
	if p.Kind == "unknown" {
		p.Evidence = []string{"insufficient_graphics_evidence"}
	} else {
		p.Confidence = "medium"
		if p.Partial || p.Kind == "ui" || p.Kind == "skinning" {
			p.Confidence = "low"
		}
	}
}
