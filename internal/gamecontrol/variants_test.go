package gamecontrol

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

type sweepFixture struct {
	frame         uint64
	index         int32
	values        [2]float32
	capture       func()
	seen          [][2]float32
	trial         uint64
	conditional   bool
	transition    time.Duration
	readyAt       time.Time
	loseReply     bool
	lostOperation uint64
	lostResult    gamelink.BindingTriggered
}

func (f *sweepFixture) States() []gamelink.State {
	return []gamelink.State{
		{
			Session: gamelink.SessionID{PID: 1, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info: gamelink.HelloReply{
				Capabilities: gamelink.CapabilityKeyBindings | gamelink.CapabilityTrial |
					gamelink.CapabilityTriggerBinding | gamelink.CapabilitySweepBindings | gamelink.CapabilityBindingResult,
			},
		},
	}
}
func (f *sweepFixture) Subscribe(gamelink.Subscriber) func() { return func() {} }

func (f *sweepFixture) RequestSession(
	ctx context.Context,
	_ gamelink.SessionID,
	msg gamelink.Message,
) (gamelink.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.frame++
	switch m := msg.(type) {
	case gamelink.GetSweepBindings:
		return gamelink.SweepBindingsReply{
			Frame: f.frame,
			Bindings: []gamelink.KeyBinding{
				{
					ID:            5,
					Section:       "KeySet",
					IniPath:       `Mods\Set\mod.ini`,
					Transitioning: time.Now().Before(f.readyAt),
					Kind:          gamelink.KeyBindingCycle,
					ConditionMet:  true,
					Conditional:   &f.conditional,
					CurrentIndex:  f.index,
					Vars: []gamelink.KeyBindingVar{
						{Name: "$a", CurrentValue: f.values[0], CycleValues: []float32{0, 1, 2}},
						{Name: "$b", CurrentValue: f.values[1], CycleValues: []float32{0, 2, 4}},
					},
				},
			},
		}, nil
	case gamelink.BeginTrial:
		if len(m.Vars) != 2 || m.Vars[0].Name != "$a" || m.Vars[1].Name != "$b" || f.trial != 0 {
			return nil, errors.New("invalid trial")
		}
		f.trial = m.ID
		f.values = [2]float32{m.Vars[0].Value, m.Vars[1].Value}
		return gamelink.TrialState{ID: m.ID, Frame: f.frame, Status: gamelink.TrialActive}, nil
	case gamelink.EndTrial:
		if m.ID != f.trial {
			return nil, errors.New("wrong trial")
		}
		f.trial = 0
		result := gamelink.TrialState{ID: m.ID, Frame: f.frame, Status: gamelink.TrialEnded}
		if f.values[0] == 99 {
			result.Preserved = []string{"$a"}
		} else {
			f.values[0] = 0
		}
		f.values[1] = 0
		return result, nil
	case gamelink.TriggerBinding:
		if m.Action == gamelink.BindingCheck && m.Operation == f.lostOperation && m.ID == 5 {
			return f.lostResult, nil
		}
		if m.ExpectedIndex != f.index {
			return nil, errors.New("wrong position")
		}
		switch m.Action {
		case gamelink.BindingNext:
			f.index++
		case gamelink.BindingPrevious:
			f.index--
		default:
			return nil, errors.New("wrong direction")
		}
		f.readyAt = time.Now().Add(f.transition)
		f.values = [2]float32{float32(f.index), 2 * float32(f.index)}
		reply := gamelink.BindingTriggered{Frame: f.frame, Before: m.ExpectedIndex, After: f.index}
		if f.loseReply && f.lostOperation == 0 {
			f.lostOperation, f.lostResult = m.Operation, reply
			return nil, context.DeadlineExceeded
		}
		return reply, nil
	}
	return nil, errors.New("unexpected request")
}

func (f *sweepFixture) CaptureGameWindow(
	ctx context.Context,
	pid uint32,
	_ image.Rectangle,
	_, _ int,
) (platform.CaptureResult, error) {
	f.seen = append(f.seen, f.values)
	if f.capture != nil {
		f.capture()
	}
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 160, 90))); err != nil {
		return platform.CaptureResult{}, err
	}
	return platform.CaptureResult{Window: platform.WindowInfo{PID: pid}, PNG: data.Bytes()}, ctx.Err()
}

func TestSweepLinkedValues(t *testing.T) {
	f := &sweepFixture{conditional: true}
	games := New(f, f, nil)
	id := games.Sessions()[0].ID
	opts := SweepOptions{
		Targets:      []SweepTarget{{IniPath: "mods/Set/./mod.ini", Section: "KeySet"}},
		Individual:   true,
		SettleFrames: 1,
		SettleMS:     1,
	}
	f.capture = func() {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := games.SetVariables(ctx, id, nil); err == nil || !strings.Contains(err.Error(), "BUSY") {
			t.Fatalf("competing writer: %v", err)
		}
	}
	result, images, err := games.Sweep(t.Context(), id, opts, image.Rectangle{})
	if err != nil || !result.Restored || result.StopReason != "" ||
		!slices.Equal(f.seen, [][2]float32{{0, 0}, {1, 2}, {2, 4}}) ||
		len(images) != 4 ||
		f.values != [2]float32{} ||
		f.trial != 0 {
		t.Fatalf("sweep: %+v, seen %v, %v", result, f.seen, err)
	}
	sheet, err := png.Decode(bytes.NewReader(images[0]))
	if err != nil || sheet.Bounds().Dx() < 320 || sheet.Bounds().Dy() < 180 {
		t.Fatal("incomplete sheet", err)
	}
}

func TestSweepConditionalBinding(t *testing.T) {
	f := &sweepFixture{conditional: true}
	games := New(f, f, nil)
	id := games.Sessions()[0].ID
	opts := SweepOptions{
		Targets:      []SweepTarget{{BindingID: BindingID(id, 5)}},
		Mode:         "binding",
		Strategy:     "explicit",
		Variants:     [][]int{{1}},
		SettleFrames: 1,
		SettleMS:     1,
	}
	_, _, err := games.Sweep(t.Context(), id, opts, image.Rectangle{})
	if err == nil || !strings.Contains(err.Error(), "INELIGIBLE_BINDING") || len(f.seen) != 0 {
		t.Fatalf("conditional binding was not rejected before capture: %+v, %v", f, err)
	}
}

func TestSweepRestoreAfterSettleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &sweepFixture{transition: 1500 * time.Millisecond}
		games := New(f, f, nil)
		id := games.Sessions()[0].ID
		opts := SweepOptions{
			Targets:     []SweepTarget{{BindingID: BindingID(id, 5)}},
			Mode:        "binding",
			Strategy:    "explicit",
			Variants:    [][]int{{1}},
			MaxSettleMS: 500,
		}

		report, _, err := games.Sweep(t.Context(), id, opts, image.Rectangle{})
		if err != nil || report.StopReason == "" || len(f.seen) != 0 || !report.Restored ||
			f.index != 0 || f.values != [2]float32{} || time.Now().Before(f.readyAt) {
			t.Fatalf("timeout: %+v, %+v, %v", report, f, err)
		}
	})
}

func TestSweepLostBindingReply(t *testing.T) {
	f := &sweepFixture{loseReply: true}
	games := New(f, f, nil)
	id := games.Sessions()[0].ID
	result, _, err := games.Sweep(t.Context(), id, SweepOptions{
		Targets: []SweepTarget{{BindingID: BindingID(id, 5)}},
		Mode:    "binding", Strategy: "explicit", Variants: [][]int{{1}},
	}, image.Rectangle{})
	if err != nil || !result.Restored || result.StopReason == "" || len(f.seen) != 0 || f.index != 0 {
		t.Fatalf("lost reply: %+v, index %d, %v", result, f.index, err)
	}
}

func TestSweepRestore(t *testing.T) {
	for _, mode := range []string{"binding", "trial"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f := &sweepFixture{capture: cancel}
			games := New(f, f, nil)
			id := games.Sessions()[0].ID
			opts := SweepOptions{
				Targets:      []SweepTarget{{BindingID: BindingID(id, 5)}},
				Mode:         mode,
				Strategy:     "explicit",
				Variants:     [][]int{{2}},
				SettleFrames: 1,
				SettleMS:     1,
			}
			result, _, err := games.Sweep(ctx, id, opts, image.Rectangle{})
			if err != nil || !result.Restored || result.StopReason == "" || f.index != 0 || f.trial != 0 ||
				f.values != [2]float32{} ||
				!slices.Equal(f.seen, [][2]float32{{2, 4}}) {
				t.Fatalf("cancel: %+v, %+v, %v", result, f, err)
			}
			f.capture = func() { f.values[0] = 99 }
			result, _, err = games.Sweep(t.Context(), id, opts, image.Rectangle{})
			if err != nil || result.Restored || !strings.Contains(result.StopReason, "RESTORE_UNCONFIRMED") ||
				f.values[0] != 99 ||
				f.trial != 0 {
				t.Fatalf("external edit: %+v, %+v, %v", result, f, err)
			}
		})
	}
}
