package ui

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestViewerFrameClockSkipsMissedSlots(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	clock := viewerFrameClock{}
	clock.advance(start)
	if got := clock.next.Sub(start); got != time.Second/60 {
		t.Fatalf("first frame interval = %v, want %v", got, time.Second/60)
	}

	clock.advance(start.Add(3*viewerFrameInterval + 5*time.Millisecond))
	if got := clock.next.Sub(start); got != 4*viewerFrameInterval {
		t.Errorf("next deadline after a stall = %v, want %v", got, 4*viewerFrameInterval)
	}
	next := clock.next
	clock.advance(next.Add(-2 * viewerFrameInterval))
	if !clock.next.Equal(next) {
		t.Errorf("next deadline after an early paint = %v, want %v", clock.next, next)
	}
}

func TestViewerViewportsShareFrameSlot(t *testing.T) {
	t.Parallel()
	next := time.Now().Add(time.Hour)
	clock := viewerFrameClock{next: next}
	viewer := &ModelViewer{}
	first := &viewerViewport{frames: &clock, drawn: true}
	second := &viewerViewport{frames: &clock, drawn: true}
	newLayer := &viewerViewport{frames: &clock}
	for _, viewport := range []*viewerViewport{first, second, newLayer} {
		t.Cleanup(viewport.cancelFrame)
		viewer.updateViewportOptions(nil, viewport, viewerDrawOptions{}, next)
	}
	if first.retain != 1 || second.retain != 1 || newLayer.retain != 0 || clock.timer != nil {
		t.Fatalf("retain versions = (%d, %d, %d), pending timer = %t, want (1, 1, 0) and no timer",
			first.retain, second.retain, newLayer.retain, clock.timer != nil)
	}
	first.didDraw(next)
	second.didDraw(next)
	if want := next.Add(viewerFrameInterval); !clock.next.Equal(want) {
		t.Errorf("next deadline after both layers draw = %v, want %v", clock.next, want)
	}

	viewer.revision++
	viewer.updateViewportOptions(nil, first, viewerDrawOptions{}, next)
	viewer.updateViewportOptions(nil, second, viewerDrawOptions{}, next)
	timer := clock.timer
	if timer == nil || first.retain != 1 || second.retain != 1 {
		t.Fatal("changes before the next slot must wait for the timer")
	}
	first.didDraw(next)
	if clock.timer != timer {
		t.Fatal("painting one layer early stopped the timer for the other layer")
	}
	second.didDraw(next)
	if clock.timer != nil {
		t.Fatal("painting the last pending layer did not stop the timer")
	}
}

func TestModelViewerOpeningKeepsTheLastSelection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a, b := filepath.Join(root, "A"), filepath.Join(root, "B")
	first := &ModelViewer{path: a, loading: true}
	if !first.blocksOpen(a, nil) || first.blocksOpen(b, nil) {
		t.Fatal("a second click on A should reuse its load, while B should replace it")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	first.openFailed = func(err error) { t.Errorf("the old viewer reported a late error: %v", err) }
	first.finishLoad(ctx, nil, errors.New("late failure"))
	first.finishLoad(ctx, &viewerScene{}, nil)
	if first.opened || first.scene != nil {
		t.Fatal("the cancelled viewer installed its late result")
	}

	second := &ModelViewer{path: b, opened: true}
	if !second.blocksOpen(a, nil) {
		t.Fatal("an open dialog allowed a background request to replace it")
	}
	first.blender = &viewerBlenderSource{link: 1}
	if !first.blocksOpen(b, &viewerBlenderSource{link: 1}) || first.blocksOpen(a, &viewerBlenderSource{link: 2}) ||
		first.blocksOpen(a, nil) {
		t.Fatal("Blender load identity should depend on the connection, independently of mod paths")
	}
}

func TestCaptureMenuOnlyOffersModPreviewForModFolders(t *testing.T) {
	t.Parallel()
	previewLabel := T("page.tools.model_viewer.menu.capture_set_preview")
	pngLabel := T("page.tools.model_viewer.menu.save_png")
	for _, tc := range []struct {
		name    string
		blender *viewerBlenderSource
	}{
		{name: "mod"},
		{name: "Blender", blender: &viewerBlenderSource{link: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &ModelViewer{scene: &viewerScene{}, blender: tc.blender}
			hasPreview, hasPNG := false, false
			for _, item := range v.captureMenuItems() {
				switch item.Label {
				case previewLabel:
					hasPreview = true
					if item.Disabled || item.OnClick == nil {
						t.Error("the mod preview action should be available")
					}
				case pngLabel:
					hasPNG = !item.Disabled && len(item.Submenu) > 0
				}
			}
			if hasPreview != (tc.blender == nil) {
				t.Error("only mod viewers should offer capture to the mod preview")
			}
			if !hasPNG {
				t.Error("PNG export should be available")
			}
		})
	}
}
