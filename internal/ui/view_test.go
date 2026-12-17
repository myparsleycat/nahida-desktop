package ui

import (
	"testing"

	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/xxmi"
)

func TestMainWindowCloseConfirmsUnsavedChanges(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*Shell){
		"importer": func(s *Shell) {
			s.xxmi.page = "GIMI"
			s.xxmi.importer.key = "GIMI"
			s.xxmi.importer.d3dx = map[string]string{"Rendering.hunting": "1"}
		},
		"OptiScaler": func(s *Shell) {
			s.xxmi.page = xxmiOptiScalerPage
			s.xxmi.optiEditor = &optiScalerEditor{key: "WWMI"}
			s.xxmi.optiEditor.set(xxmi.OptiDX12, "fsr31")
		},
		"wallpaper sequence": func(s *Shell) {
			s.mods.viewer = &ModelViewer{maker: &wallpaperMaker{dirty: true}}
		},
		"Touch Profile tools page": func(s *Shell) {
			s.tools.touch = newTouchProfile("tools.touch")
			s.tools.touch.draft = &tools.TouchDraft{}
		},
		"Touch Profile mod dialog": func(s *Shell) {
			draft := newTouchProfile("mod.touch")
			draft.edited = true
			s.tools.touchDialog = &draft
		},
		"Fix Tool preset": func(s *Shell) {
			s.tools.fixTool.presetName = "Draft"
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := &App{deps: Deps{Events: NewEvents()}}
			s := a.NewShell()
			if !s.ConfirmClose(func() { t.Fatal("clean window asked for confirmation") }) {
				t.Fatal("clean window refused to close")
			}
			edit(s)
			closed := false
			closeWindow := func() { closed = s.ConfirmClose(func() { t.Fatal("confirmed close asked again") }) }
			if s.ConfirmClose(closeWindow) {
				t.Fatal("dirty window closed without confirmation")
			}
			if s.ConfirmClose(closeWindow) || len(s.confirms.items) != 1 {
				t.Fatal("repeated close requests must wait for the same confirmation")
			}
			answer := func(confirmed bool) {
				confirm := s.confirms.items[0]
				s.confirms.remove(confirm.id)
				confirm.OnResult(confirmed)
			}
			answer(false)
			if closed || s.ConfirmClose(closeWindow) {
				t.Fatal("cancelling the close did not keep the unsaved changes")
			}
			answer(true)
			if !closed {
				t.Fatal("confirming the close did not release the window")
			}
		})
	}
}

func TestMainWindowCloseResetsBrowsingState(t *testing.T) {
	t.Parallel()
	a := &App{deps: Deps{Events: NewEvents()}}
	s := a.NewShell()
	s.drive.drive.folder, s.drive.drive.search = "old-folder", "old-search"
	s.drive.drive.selected = []string{"old-selection"}
	s.drive.share.folder = "old-share"
	s.gameBanana.mod = &gbSelection{id: 42}
	s.transfers.tab, s.transfers.search = "upload", "old-filter"

	s.Close()
	s = a.NewShell()
	t.Cleanup(s.Close)

	if v := &s.drive.drive; v.folder != "" || v.search != "" || len(v.selected) != 0 {
		t.Errorf("drive retained folder %q, search %q or selection %v", v.folder, v.search, v.selected)
	}
	if folder := s.driveFolder(&s.drive.share); folder != shareRootID {
		t.Errorf("shared drive folder = %q, want %q", folder, shareRootID)
	}
	if s.gameBanana.mod != nil {
		t.Error("GameBanana retained its mod details")
	}
	if ts := &s.transfers; ts.tab != "all" || ts.search != "" {
		t.Errorf("transfers retained tab %q and search %q", ts.tab, ts.search)
	}
}
