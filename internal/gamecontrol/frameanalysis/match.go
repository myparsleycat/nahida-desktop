package frameanalysis

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"
)

type MatchEvidence struct {
	DHashDistance       *int     `json:"dhash_distance,omitempty"`
	FingerprintDistance *int     `json:"fingerprint_distance,omitempty"`
	Matches             []string `json:"matches,omitempty"`
	Differences         []string `json:"differences,omitempty"`
	Weight              int      `json:"available_weight"`
}
type HashCandidate struct {
	Hash     string         `json:"hash"`
	Draw     string         `json:"draw"`
	Slot     string         `json:"slot"`
	Score    float64        `json:"score"`
	Evidence *MatchEvidence `json:"evidence,omitempty"`
}
type HashMatch struct {
	Hash       string          `json:"old_hash"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status"`
	Candidates []HashCandidate `json:"candidates,omitempty"`
}

func overlap(a, b []string) bool {
	for _, v := range a {
		if slices.Contains(b, v) {
			return true
		}
	}
	return false
}

func (r *ResourceFeatures) parseSignatures() {
	if r.DHash != "" {
		r.dhash, _ = ParseSignature(r.DHash)
	}
	if r.Fingerprint != "" {
		r.fingerprint, _ = ParseSignature(r.Fingerprint)
	}
}

func similarity(a, b *ResourceFeatures, sameAPI bool, details bool) HashCandidate {
	var points float64
	var e MatchEvidence
	add := func(name string, weight int, value float64) {
		e.Weight += weight
		points += float64(weight) * value
		if !details {
			return
		}
		if value == 1 {
			e.Matches = append(e.Matches, name)
		} else {
			e.Differences = append(e.Differences, name)
		}
	}
	compare := func(name string, w int, match bool) {
		if match {
			add(name, w, 1)
		} else {
			add(name, w, 0)
		}
	}
	if len(a.Slots) > 0 && len(b.Slots) > 0 && a.Kind != "shader" {
		compare("slot", 8, overlap(a.Slots, b.Slots))
	}
	if len(a.Related) > 0 && len(b.Related) > 0 {
		compare("related_hash", 12, overlap(a.Related, b.Related))
	}
	switch a.Kind {
	case "texture":
		if a.Width > 0 && b.Width > 0 {
			compare("dimensions", 10, a.Width == b.Width && a.Height == b.Height)
		}
		if a.Format != "" && b.Format != "" {
			compare("format", 6, a.Format == b.Format)
		}
		if a.Mips != 0 && b.Mips != 0 {
			compare("mips", 4, a.Mips == b.Mips)
		}
		if a.DDS == b.DDS {
			if a.DHash != "" && b.DHash != "" {
				d, _ := a.dhash.Distance(b.dhash)
				if details {
					e.DHashDistance = &d
				}
				add("dhash", 25, 1-float64(d)/64)
			}
			if (a.Mip == nil && b.Mip == nil) || (a.Mip != nil && b.Mip != nil && *a.Mip == *b.Mip) {
				if a.fingerprint.rgba != nil && b.fingerprint.rgba != nil {
					d, _ := a.fingerprint.Distance(b.fingerprint)
					if details {
						e.FingerprintDistance = &d
					}
					add("fingerprint", 35, 1-float64(d)/(64*255))
				}
			}
		}
	case "vb", "ib":
		if a.Stride > 0 && b.Stride > 0 {
			compare("stride", 12, a.Stride == b.Stride)
		}
		if a.Bytes > 0 && b.Bytes > 0 {
			compare("bytes", 10, a.Bytes == b.Bytes)
		}
		if a.Count != 0 && b.Count != 0 {
			compare("draw_count", 12, a.Count == b.Count)
		}
		if a.First != nil && b.First != nil {
			compare("first", 4, *a.First == *b.First)
		}
		if a.Kind == "ib" && a.Format != "" && b.Format != "" {
			compare("index_format", 10, a.Format == b.Format)
		}
		if a.Layout != "" && b.Layout != "" {
			compare("layout", 16, a.Layout == b.Layout)
		}
		if a.Attributes != "" && b.Attributes != "" {
			compare("uv_weights", 8, a.Attributes == b.Attributes)
		}
		if n := len(a.Geometry); n > 0 && n == len(b.Geometry) {
			var sum float64
			for i, x := range a.Geometry {
				y := b.Geometry[i]
				sum += max(0, 1-math.Abs(x-y)/max(0.001, math.Abs(x), math.Abs(y)))
			}
			add("geometry", 18, sum/float64(n))
		}
	case "shader":
		if a.Usage != nil && b.Usage != nil {
			compare("shader_format", 8, a.Format == b.Format)
			if a.Signature != "" && b.Signature != "" {
				compare("signature", 30, a.Signature == b.Signature)
			}
			if a.Declarations != "" && b.Declarations != "" {
				compare("declarations", 28, a.Declarations == b.Declarations)
			}
			compare("samples_discards", 10, a.Usage.Samples == b.Usage.Samples && a.Usage.Discards == b.Usage.Discards)
			x, y := float64(a.Usage.Operations), float64(b.Usage.Operations)
			add("operations", 12, min(x, y)/max(1, x, y))
		}
	}
	if details && !sameAPI {
		e.Differences = append(e.Differences, "api")
	}
	// A slot and dimensions alone must not outrank a nearly identical fingerprint.
	score := math.Round(1000*points/float64(max(60, e.Weight))) / 10
	c := HashCandidate{Hash: b.Hash, Slot: b.Slot, Draw: b.Draw, Score: score}
	if details {
		c.Evidence = &e
	}
	return c
}

func reliable(kind string, c HashCandidate) bool {
	e := c.Evidence
	if c.Score < 75 || e.Weight < 45 {
		return false
	}
	switch kind {
	case "texture":
		return e.FingerprintDistance != nil && *e.FingerprintDistance < 1800 ||
			e.DHashDistance != nil && *e.DHashDistance < 9 && slices.Contains(e.Matches, "related_hash")
	case "shader":
		return !slices.Contains(e.Differences, "api") && slices.Contains(e.Matches, "shader_format") &&
			(slices.Contains(e.Matches, "signature") || slices.Contains(e.Matches, "declarations"))
	default:
		return slices.Contains(e.Matches, "geometry") || slices.Contains(e.Matches, "layout") ||
			slices.Contains(e.Matches, "related_hash") && slices.Contains(e.Matches, "draw_count")
	}
}

func (inv Inventory) Hashes() []string {
	hashes := make([]string, 0, len(inv.Resources))
	for _, r := range inv.Resources {
		hashes = append(hashes, r.Hash)
	}
	slices.Sort(hashes)
	return slices.Compact(hashes)
}

func (r *ResourceFeatures) group() string {
	if r.Kind == "shader" {
		return r.Slot
	}
	return r.Kind
}

type rankedResource struct {
	index int
	score float64
}

func (idx *Index) Match(
	ctx context.Context,
	before, after Inventory,
	hashes []string,
	topK int,
	evidence bool,
	read ReadBuffer,
) ([]HashMatch, []string, error) {
	if topK < 1 || topK > 10 || len(hashes) > 200 {
		return nil, nil, errors.New("INVALID_ARGUMENT: check top_k or page size")
	}
	old := map[string][]*ResourceFeatures{}
	for i := range before.Resources {
		r := &before.Resources[i]
		old[r.Hash] = append(old[r.Hash], r)
		if r.Original != "" && r.Original != r.Hash {
			old[r.Original] = append(old[r.Original], r)
		}
	}
	groups := map[string][]int{}
	current := map[string]bool{}
	for i := range after.Resources {
		r := &after.Resources[i]
		r.parseSignatures()
		groups[r.group()] = append(groups[r.group()], i)
		current[r.Hash] = true
		current[r.Original] = true
	}
	out := make([]HashMatch, len(hashes))
	sameAPI := before.API == after.API
	if !sameAPI {
		after.issue("DIFFERENT_RENDER_API")
	}
	shortlists := make([][]rankedResource, len(hashes))
	for i, h := range hashes {
		if len(h) != 8 && len(h) != 16 || hexValue(h, len(h)) == "" {
			return nil, nil, errors.New("INVALID_ARGUMENT: expected 8 or 16 hexadecimal digits")
		}
		h = strings.ToLower(h)
		result := &out[i]
		result.Hash = h
		switch {
		case current[h] && sameAPI:
			result.Status = "unchanged"
			continue
		case len(old[h]) == 0:
			result.Status = "insufficient_evidence"
			continue
		case len(old[h]) > 1:
			result.Status = "ambiguous"
			continue
		}
		a := old[h][0]
		a.parseSignatures()
		result.Kind = a.Kind
		indices := groups[a.group()]
		if len(indices) == 0 {
			result.Status = "not_observed"
			if len(h) == 16 && len(after.Resources) > 0 {
				for _, r := range after.Resources {
					if r.Kind == "shader" {
						result.Status = "incompatible"
						break
					}
				}
			}
			continue
		}
		const shortlistSize = 40
		var best []rankedResource
		var truncated bool
		for j, index := range indices {
			if j%256 == 0 && ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			b := &after.Resources[index]
			ranked := rankedResource{index, similarity(a, b, sameAPI, false).Score}
			if len(best) >= shortlistSize && ranked.score < best[shortlistSize-1].score {
				continue
			}
			at, _ := slices.BinarySearchFunc(best, ranked, func(x, y rankedResource) int {
				if v := cmp.Compare(y.score, x.score); v != 0 {
					return v
				}
				return cmp.Compare(after.Resources[x.index].Hash, after.Resources[y.index].Hash)
			})

			// A shared metadata score cannot distinguish DDS files until Enrich reads them.
			best = slices.Insert(best, at, ranked)
			if len(best) > shortlistSize && best[shortlistSize].score < best[shortlistSize-1].score {
				best = best[:shortlistSize]
				truncated = false
			} else if len(best) > maxDetailFiles {
				best = best[:maxDetailFiles]
				truncated = true
			}
		}
		if truncated {
			after.issue("SHORTLIST_TIE")
			if best[0].score == best[len(best)-1].score {
				result.Status = "ambiguous"
			}
		}
		shortlists[i] = best
	}

	// Share the file budget across hashes before exploring lower-ranked ties.
	selected := map[int]bool{}
	var details []int
	for rank := range maxDetailFiles {
		for _, best := range shortlists {
			if rank >= len(best) {
				continue
			}
			v := best[rank]
			if !selected[v.index] {
				details = append(details, v.index)
				selected[v.index] = true
			}
		}
	}
	if err := idx.Enrich(ctx, &after, details, read); err != nil {
		return nil, nil, err
	}
	for i, best := range shortlists {
		if len(best) == 0 {
			continue
		}
		result := &out[i]
		a := old[result.Hash][0]
		for _, v := range best {
			b := &after.Resources[v.index]
			if b.DDS {
				b.parseSignatures()
			}
			c := similarity(a, b, sameAPI, true)
			result.Candidates = append(result.Candidates, c)
		}
		slices.SortFunc(result.Candidates, func(x, y HashCandidate) int {
			if v := cmp.Compare(y.Score, x.Score); v != 0 {
				return v
			}
			return cmp.Compare(x.Hash, y.Hash)
		})
		ranked := result.Candidates
		switch {
		case !reliable(a.Kind, ranked[0]):
			result.Status = "insufficient_evidence"
		case result.Status == "ambiguous" || len(ranked) > 1 && ranked[0].Score-ranked[1].Score < 5:
			result.Status = "ambiguous"
		default:
			result.Status = "candidate"
		}
		result.Candidates = ranked[:min(topK, len(ranked))]
		if !evidence {
			for j := range result.Candidates {
				result.Candidates[j].Evidence = nil
			}
		}
	}
	return out, after.Issues, ctx.Err()
}
