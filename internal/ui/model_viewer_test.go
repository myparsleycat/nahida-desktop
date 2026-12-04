package ui

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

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
