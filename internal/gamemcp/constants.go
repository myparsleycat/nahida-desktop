package gamemcp

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
)

type constantQuery struct {
	target
	frameanalysis.ConstantOptions
	Before   gamecontrol.ConstantRef  `json:"before"`
	After    gamecontrol.ConstantRef  `json:"after"`
	Baseline *gamecontrol.ConstantRef `json:"baseline,omitempty" jsonschema:"Second unchanged A capture"`
	Repeat   *gamecontrol.ConstantRef `json:"repeat,omitempty" jsonschema:"Second changed B capture"`
	Restored *gamecontrol.ConstantRef `json:"restored,omitempty" jsonschema:"Capture after returning to A"`
	Stages   []string                 `json:"stages,omitempty" jsonschema:"Limit all-slot comparisons to vs, hs, ds, gs, ps or cs"`
}

func (in *constantQuery) normalize() error {
	if in.Limit == 0 {
		in.Limit = 64
	}
	if in.Count == 0 {
		in.Count = 4096
	}
	if in.Offset < 0 || in.Limit < 1 || in.Limit > 200 || in.Count > 4096 || in.First > ^uint32(0)-in.Count ||
		in.RelativeTolerance < 0 || in.AbsoluteTolerance < 0 {
		return errors.New("INVALID_ARGUMENT: check range, tolerance and page size")
	}
	switch in.Interpretation {
	case "":
		in.Interpretation = "float4"
	case "auto":
		in.Interpretation = "raw"
	case "float32", "float4", "matrix4x4", "int32", "uint32", "raw":
	default:
		return errors.New("INVALID_ARGUMENT: unknown CB interpretation")
	}
	if in.Interpretation == "raw" || in.Interpretation == "int32" || in.Interpretation == "uint32" {
		if in.RelativeTolerance != 0 || in.AbsoluteTolerance != 0 || in.DetectMatrices {
			return errors.New(
				"INVALID_ARGUMENT: tolerances and matrix detection require a floating point interpretation",
			)
		}
	}
	stages := []string{"vs", "hs", "ds", "gs", "ps", "cs"}
	for _, stage := range in.Stages {
		if !slices.Contains(stages, stage) {
			return errors.New("INVALID_ARGUMENT: invalid shader stage")
		}
	}
	if len(in.Stages) > 6 || len(in.Stages) > 0 && in.Before.Slot != "" {
		return errors.New("INVALID_ARGUMENT: choose stages or a slot")
	}
	seen := make(map[gamecontrol.DrawRef]bool)
	for _, ref := range []*gamecontrol.ConstantRef{&in.Before, &in.After, in.Baseline, in.Repeat, in.Restored} {
		if ref == nil {
			continue
		}
		if seen[ref.DrawRef] && ref != &in.After {
			return errors.New("INVALID_ARGUMENT: repeat samples require distinct draws")
		}
		seen[ref.DrawRef] = true
		if ref.Slot == "" {
			ref.Slot = in.Before.Slot
			if ref == in.Repeat {
				ref.Slot = in.After.Slot
			}
		}
		if ref.Slot != "" {
			stage, n, ok := strings.Cut(ref.Slot, "-cb")
			slot, err := strconv.ParseUint(n, 10, 10)
			if in.Before.Slot == "" || !ok || !slices.Contains(stages, stage) || err != nil ||
				n != strconv.FormatUint(slot, 10) {
				return errors.New("INVALID_ARGUMENT: expected matching CB selection or explicit slot pair")
			}
		}
	}
	return nil
}

func (r *resources) diffCB(ctx context.Context, owner string, in constantQuery) (frameanalysis.ConstantDiff, error) {
	var empty frameanalysis.ConstantDiff
	if err := in.normalize(); err != nil {
		return empty, err
	}
	data := make(map[*gamecontrol.ConstantRef]map[string]frameanalysis.ConstantBuffer)
	for _, ref := range []*gamecontrol.ConstantRef{&in.Before, &in.After, in.Baseline, in.Repeat, in.Restored} {
		if ref == nil {
			continue
		}
		buffers, err := r.monitor.ConstantBuffers(ctx, owner, in.Session, *ref, in.Stages, in.First, in.Count)
		if err != nil {
			return empty, err
		}
		data[ref] = buffers
	}
	slots := []string{in.Before.Slot}
	if in.Before.Slot == "" {
		slots = slices.Collect(maps.Keys(data[&in.Before]))
		slots = slices.AppendSeq(slots, maps.Keys(data[&in.After]))
		slices.Sort(slots)
		slots = slices.Compact(slots)
		if len(slots) == 0 {
			return empty, errors.New("MISSING_SAMPLE: no CB bindings. Capture cb with format buf")
		}
	}
	out := frameanalysis.ConstantDiff{
		Interpretation: in.Interpretation,
		First:          in.First,
		Buffers:        []frameanalysis.ConstantSummary{},
		Changes:        []frameanalysis.ComponentChange{},
	}
	for _, slot := range slots {
		sample := func(ref *gamecontrol.ConstantRef) *frameanalysis.ConstantBuffer {
			if ref == nil {
				return nil
			}
			key := ref.Slot
			if key == "" {
				key = slot
			}
			b, ok := data[ref][key]
			if !ok {
				b.Source = frameanalysis.ConstantSource{Slot: key, Missing: "NOT_OBSERVED"}
			}
			return &b
		}
		s := frameanalysis.ConstantSamples{
			Before:   *sample(&in.Before),
			After:    *sample(&in.After),
			Baseline: sample(in.Baseline),
			Repeat:   sample(in.Repeat),
			Restored: sample(in.Restored),
		}
		if err := out.Compare(ctx, s, in.ConstantOptions); err != nil {
			return empty, err
		}
	}
	return out, nil
}
