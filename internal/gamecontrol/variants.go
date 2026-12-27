package gamecontrol

import (
	"context"
	"errors"
	"fmt"
	"image"
	"maps"
	"slices"
	"strconv"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type Variant struct {
	Indices []int              `json:"indices"`
	Frame   string             `json:"frame"`
	Values  map[string]float32 `json:"values"`
}

type SweepReport struct {
	Sections   []string  `json:"sections"`
	Variants   []Variant `json:"variants"`
	Restored   bool      `json:"restored"`
	StopReason string    `json:"stop_reason,omitempty"`
}

type variantSweep struct {
	games   *Controller
	session string
	opts    SweepOptions
	axes    []sweepAxis
	region  image.Rectangle
}

type observedVariant struct {
	frame  uint64
	values map[string]float32
}

func (c *Controller) Sweep(
	ctx context.Context,
	session string,
	o SweepOptions,
	region image.Rectangle,
) (SweepReport, [][]byte, error) {
	report := SweepReport{Variants: []Variant{}}
	if err := o.validate(); err != nil {
		return report, nil, err
	}
	required := gamelink.CapabilityTrial
	if o.Mode == "binding" {
		required = gamelink.CapabilityTriggerBinding | gamelink.CapabilityBindingResult
	}
	if _, err := c.resolve(session, required|gamelink.CapabilityKeyBindings); err != nil {
		return report, nil, err
	}
	release, err := c.acquire(ctx, session, 0)
	if err != nil {
		return report, nil, err
	}
	defer release()
	c.mu.Lock()
	c.writers[session].sweeping = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.writers[session].sweeping = false; c.mu.Unlock() }()

	ctx, cancel := context.WithTimeout(ctx, 48*time.Second)
	defer cancel()
	reply, err := c.Bindings(ctx, session, gamelink.GetKeyBindings{})
	if err != nil {
		return report, nil, err
	}
	axes, err := o.axes(session, reply.Bindings)
	if err != nil {
		return report, nil, err
	}
	rows, err := o.plan(axes)
	if err != nil {
		return report, nil, err
	}
	s := variantSweep{c, session, o, axes, region}
	for _, a := range axes {
		report.Sections = append(report.Sections, a.key.Section)
	}
	var images [][]byte
	for _, row := range rows {
		sample, data, restored, err := s.sample(ctx, row)
		report.Restored = restored
		if err != nil {
			report.StopReason = err.Error()
			break
		}
		report.Variants = append(report.Variants, sample)
		images = append(images, data)
	}
	if len(images) == 0 {
		return report, nil, nil
	}
	sheet, err := contactSheet(images, report.Variants, o.ThumbnailEdge)
	if err != nil {
		return report, nil, err
	}
	if !o.Individual {
		images = nil
	}
	return report, append([][]byte{sheet}, images...), nil
}

func (a sweepAxis) value(v gamelink.KeyBindingVar, index int) float32 {
	if index == a.initial {
		return v.CurrentValue
	}
	if a.key.Kind == gamelink.KeyBindingToggle {
		return v.CycleValues[0]
	}
	return v.CycleValues[index]
}

var errVariantChanged = errors.New("STATE_CHANGED: binding or variable changed during sweep")

func (s *variantSweep) observe(ctx context.Context, state []int, minimum uint64) (observedVariant, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.opts.MaxSettleMS)*time.Millisecond)
	defer cancel()
	for {
		reply, err := s.games.Bindings(ctx, s.session, gamelink.GetKeyBindings{})
		if err != nil {
			return observedVariant{}, err
		}
		ready := reply.Frame >= minimum
		values := make(map[string]float32)
		for i, a := range s.axes {
			k, err := s.opts.Targets[i].find(s.session, reply.Bindings)
			if err != nil {
				return observedVariant{}, err
			}
			if k.ID != a.key.ID || k.ToggleLocked || len(k.Vars) != len(a.key.Vars) || k.Kind != a.key.Kind {
				return observedVariant{}, errVariantChanged
			}
			if k.Transitioning {
				ready = false
				continue
			}
			if s.opts.Mode == "binding" {
				index := int(k.CurrentIndex)
				if k.Kind == gamelink.KeyBindingToggle {
					index++
				}
				if state[i] != index {
					return observedVariant{}, errVariantChanged
				}
			}
			for j, original := range a.key.Vars {
				v := k.Vars[j]
				if v.Name != original.Name || !slices.Equal(v.CycleValues, original.CycleValues) ||
					FiniteValue(v.CurrentValue) == nil {
					return observedVariant{}, errVariantChanged
				}
				if a.key.Kind == gamelink.KeyBindingToggle && a.initial == 1 && state[i] == 0 {
					// The INI describes only the on value. Pin the first observed off value for rollback checks.
					if len(s.axes[i].off) == j {
						s.axes[i].off = append(s.axes[i].off, v.CurrentValue)
					} else if s.axes[i].off[j] != v.CurrentValue {
						return observedVariant{}, errVariantChanged
					}
				} else if v.CurrentValue != a.value(original, state[i]) {
					return observedVariant{}, errVariantChanged
				}
				values[v.Name] = v.CurrentValue
			}
		}
		if ready {
			return observedVariant{reply.Frame, values}, nil
		}
		select {
		case <-ctx.Done():
			return observedVariant{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *variantSweep) move(ctx context.Context, state []int, i, target int) (uint64, error) {
	a := s.axes[i]
	var frame uint64
	for state[i] != target {
		if _, err := s.observe(ctx, state, 0); err != nil {
			return 0, err
		}
		action := gamelink.BindingNext
		index := state[i]
		step := 1
		if target < index {
			step = -1
			action = gamelink.BindingPrevious
		}
		if a.key.Kind == gamelink.KeyBindingToggle {
			action = gamelink.BindingPress
			index--
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		// Once sent, wait for confirmation even if capture was cancelled. Rollback needs the accepted step.
		query := gamelink.TriggerBinding{
			ID: a.key.ID, Action: action, ExpectedIndex: int32(index), Operation: operationID(),
		}
		result, err := request[gamelink.BindingTriggered](
			context.WithoutCancel(ctx), s.games, s.session, gamelink.CapabilityTriggerBinding, query,
		)
		if errors.Is(err, errGameTimeout) {
			confirmed, checkErr := s.games.bindingResult(ctx, s.session, query)
			if checkErr != nil {
				return 0, errors.Join(err, checkErr)
			}
			if target != a.initial {
				state[i] += step
				return 0, err
			}
			result, err = confirmed, nil
		}
		if err != nil {
			return 0, err
		}
		state[i] += step
		frame = result.Frame
	}
	return frame, nil
}

func (s *variantSweep) sample(ctx context.Context, row []int) (sample Variant, data []byte, restored bool, err error) {
	base := make([]int, len(s.axes))
	for i, a := range s.axes {
		base[i] = a.initial
	}
	before, err := s.observe(ctx, base, 0)
	if err != nil {
		return sample, nil, false, err
	}
	start := before.frame
	state := slices.Clone(base)
	var trialID uint64
	defer func() {
		const restoreTimeout = 8 * time.Second
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		defer cancel()

		// A timed-out capture can leave a transition in progress. Give the inverse
		// action and the final observation the shared restoration deadline.
		restore := *s
		restore.opts.MaxSettleMS = int(restoreTimeout / time.Millisecond)
		var undo error
		if trialID != 0 {
			var end gamelink.TrialState
			end, undo = s.games.stopTrial(cleanup, s.session, trialID)
			if undo == nil && (end.Status != gamelink.TrialEnded || len(end.Preserved) > 0) {
				undo = fmt.Errorf("trial status %d, preserved %v", end.Status, end.Preserved)
			}
		} else if s.opts.Mode == "binding" {
			for i := len(state) - 1; i >= 0; i-- {
				// A manual edit to one binding must not prevent restoring independent bindings.
				axis := restore
				axis.axes = s.axes[i : i+1]
				axis.opts.Targets = s.opts.Targets[i : i+1]
				_, moveErr := axis.move(cleanup, state[i:i+1], 0, base[i])
				undo = errors.Join(undo, moveErr)
			}
		}
		if undo == nil {
			_, undo = restore.observe(cleanup, base, 0)
		}
		restored = undo == nil
		if undo != nil {
			err = errors.Join(err, fmt.Errorf("RESTORE_UNCONFIRMED: %w", undo))
		}
	}()
	if s.opts.Mode == "trial" {
		var assignments []gamelink.Assign
		for i, a := range s.axes {
			if row[i] == base[i] {
				continue
			}
			for _, v := range a.key.Vars {
				assignments = append(assignments, gamelink.Assign{Name: v.Name, Value: a.value(v, row[i])})
			}
		}
		if len(assignments) > 0 {
			trial, e := s.games.startTrial(ctx, s.session, assignments, 15000)
			if e != nil {
				return sample, nil, false, e
			}
			trialID, start = trial.ID, trial.Frame
		}
	} else {
		for i, n := range row {
			if state[i] == n {
				continue
			}
			start, err = s.move(ctx, state, i, n)
			if err != nil {
				return sample, nil, false, err
			}
		}
	}
	select {
	case <-ctx.Done():
		return sample, nil, false, ctx.Err()
	case <-time.After(time.Duration(s.opts.SettleMS) * time.Millisecond):
	}
	settling, stop := context.WithTimeout(ctx, time.Duration(s.opts.MaxSettleMS-s.opts.SettleMS)*time.Millisecond)
	current, err := s.observe(settling, row, start+uint64(s.opts.SettleFrames))
	stop()
	if err != nil {
		return sample, nil, false, err
	}
	capture, e := s.games.Capture(
		ctx,
		s.session,
		s.region,
		s.opts.ThumbnailEdge,
		min(768<<10, (4<<20)/s.opts.MaxVariants),
	)
	if e != nil {
		return sample, nil, false, e
	}
	after, e := s.observe(ctx, row, 0)
	if e != nil {
		return sample, nil, false, e
	}
	if !maps.Equal(current.values, after.values) {
		return sample, nil, false, errVariantChanged
	}
	return Variant{row, strconv.FormatUint(current.frame, 10), current.values}, capture.PNG, false, nil
}
