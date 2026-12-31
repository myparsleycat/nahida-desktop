package ui

import (
	"testing"

	"nahida.live/desktop/internal/agent"
	"nahida.live/desktop/internal/agent/integration"
	"nahida.live/desktop/internal/gamemcp"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/tools/body_shape/sculpt"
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
		"mod runtime settings": func(s *Shell) {
			s.xxmi.page = "GIMI"
			s.xxmi.importer.key = "GIMI"
			s.xxmi.importer.runtimes.drafts = map[string]map[string]string{
				"orfix": {"enabled": "1"},
			}
		},
		"OptiScaler": func(s *Shell) {
			s.xxmi.page = xxmiOptiScalerPage
			s.xxmi.optiEditor = &optiScalerEditor{key: "WWMI"}
			s.xxmi.optiEditor.set(xxmi.OptiDX12, "fsr31")
		},
		"proxy settings": func(s *Shell) {
			s.settings.network.useProxy(setting.ProxySettings{Type: "http", Host: "127.0.0.1", Port: 8080})
			s.settings.network.draft.Host = "127.0.0.2"
		},
		"agent provider settings during connection test": func(s *Shell) {
			saved := agent.AgentSettingsView{Provider: "openai", Model: "gpt-4o"}
			draft := saved
			draft.Model = "gpt-5"
			s.settings.agent.setSaved(saved)
			s.settings.agent.settings = &draft
			s.settings.agent.apiKeyAction = "keep"
			s.settings.agent.busy = true
		},
		"game MCP settings": func(s *Shell) {
			s.settings.agent.gameMCP.load(gamemcp.Status{Config: gamemcp.Config{Host: "127.0.0.1", Port: 3100}})
			s.settings.agent.gameMCP.draft.Enabled = true
		},
		"XXMI integration settings during connection test": func(s *Shell) {
			s.settings.agent.link.loaded = true
			s.settings.agent.link.busy = true
			s.settings.agent.link.initial = integration.Config{Location: integration.Location{Client: gamemcp.Builtin}}
			s.settings.agent.link.draft = integration.Config{
				Location: integration.Location{Client: gamemcp.Builtin},
				MCP:      true,
			}
		},
		"feedback draft": func(s *Shell) {
			s.settings.feedback.body = "Bug report draft"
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
	s.drive.drive.addSelection("old-selection")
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

func TestNavigationGuardsUnsavedChanges(t *testing.T) {
	t.Parallel()
	answerConfirm := func(t *testing.T, s *Shell, confirmed bool) {
		t.Helper()
		if len(s.confirms.items) != 1 {
			t.Fatalf("confirmations = %d, want 1", len(s.confirms.items))
		}
		confirm := s.confirms.items[0]
		s.confirms.remove(confirm.id)
		confirm.OnResult(confirmed)
	}

	t.Run("XXMI save in progress guards page switch", func(t *testing.T) {
		t.Parallel()
		s := (&App{deps: Deps{Events: NewEvents()}}).NewShell()
		p := &s.xxmi.importer
		s.xxmi.page, p.key, p.saving = "GIMI", "GIMI", true
		p.d3dx = map[string]string{"Rendering.hunting": "1"}
		s.openXXMIPage("WWMI")
		answerConfirm(t, s, false)
		p.saving = false
		if s.xxmi.page != "GIMI" || p.d3dx["Rendering.hunting"] != "1" {
			t.Fatal("cancelled navigation lost the pending importer edit")
		}
	})

	t.Run("discard custom provider before switching back", func(t *testing.T) {
		t.Parallel()
		s := &Shell{}
		sec := &s.settings.agent
		sec.catalog = &agent.AgentProviderCatalogView{Providers: []agent.AgentProviderView{{ID: "openai"}}}
		sec.setSaved(agent.AgentSettingsView{Provider: "openai", Model: "saved"})
		sec.settings = &agent.AgentSettingsView{Provider: "custom", Model: "discarded"}
		s.selectAgentProvider("openai")
		sec.discardProvider()
		s.selectAgentProvider("custom")
		if sec.settings.Model != "saved" {
			t.Fatalf("custom model after discard = %q", sec.settings.Model)
		}
	})

	t.Run("XXMI mod runtime drafts guard page switch", func(t *testing.T) {
		t.Parallel()
		a := &App{deps: Deps{Events: NewEvents()}}
		s := a.NewShell()
		s.router = NewRouter(RouteXXMI)
		s.xxmi.page = "GIMI"
		s.xxmi.importer.key = "GIMI"
		s.xxmi.importer.runtimes.drafts = map[string]map[string]string{
			"orfix": {"enabled": "1"},
		}
		s.xxmi.importer.d3dx = map[string]string{"Rendering.hunting": "1"}
		s.xxmi.importer.discard()
		if !s.hasUnsavedRuntimeSettings(&s.xxmi.importer) {
			t.Fatal("discarding importer edits also discarded runtime settings")
		}

		s.openXXMIPage("WWMI")
		if s.xxmi.page != "GIMI" {
			t.Fatalf("page switched to %q without confirmation", s.xxmi.page)
		}
		answerConfirm(t, s, false)
		if s.xxmi.page != "GIMI" || len(s.xxmi.importer.runtimes.drafts) == 0 {
			t.Fatal("cancelling leave dropped runtime drafts or switched page")
		}

		s.openXXMIPage("WWMI")
		answerConfirm(t, s, true)
		if s.xxmi.page != "WWMI" {
			t.Fatalf("page = %q, want WWMI", s.xxmi.page)
		}
		if len(s.xxmi.importer.runtimes.drafts) != 0 {
			t.Fatal("confirming leave did not discard runtime drafts")
		}
	})

	t.Run("settings section switch guards and preserves dirty agent draft", func(t *testing.T) {
		t.Parallel()
		a := &App{deps: Deps{Events: NewEvents()}}
		s := a.NewShell()
		s.router = NewRouter(RouteSetting)
		s.settings.section = sectionAgent
		saved := agent.AgentSettingsView{Provider: "openai", Model: "gpt-4o"}
		draft := saved
		draft.Model = "gpt-5"
		s.settings.agent.setSaved(saved)
		s.settings.agent.settings = &draft

		// Re-entering sectionAgent while dirty must not wipe edits.
		s.openSettings(sectionAgent)
		if s.settings.agent.settings == nil || s.settings.agent.settings.Model != "gpt-5" {
			t.Fatal("openSettings(sectionAgent) wiped dirty agent settings")
		}

		s.switchSettingsSection(sectionGeneral)
		if s.settings.section != sectionAgent {
			t.Fatalf("section switched to %q without confirmation", s.settings.section)
		}
		answerConfirm(t, s, false)
		if s.settings.section != sectionAgent || s.settings.agent.settings.Model != "gpt-5" {
			t.Fatal("cancelling leave did not preserve agent section edits")
		}

		s.switchSettingsSection(sectionGeneral)
		answerConfirm(t, s, true)
		if s.settings.section != sectionGeneral {
			t.Fatalf("section = %q, want %q", s.settings.section, sectionGeneral)
		}
		if s.settings.agent.dirty(false) {
			t.Fatal("confirming leave did not discard agent edits")
		}
	})

	t.Run("cancel tool switch cancels wallpaper file request", func(t *testing.T) {
		t.Parallel()
		s := (&App{deps: Deps{Events: NewEvents()}}).NewShell()
		s.router = NewRouter(RouteTools)
		s.tools.active = toolTouchProfile
		s.tools.touch.edited = true
		const file = "scene.nhdwp"
		s.OpenWallpaperFile(file)
		answerConfirm(t, s, false)
		if s.tools.wallpaper.pendingFile != "" || s.tools.active != toolTouchProfile {
			t.Fatal("cancelled wallpaper request survived the tool switch")
		}
		s.OpenWallpaperFile(file)
		answerConfirm(t, s, true)
		if s.tools.wallpaper.pendingFile != file || s.tools.active != toolWallpaper {
			t.Fatal("confirmed wallpaper request did not reach the editor")
		}
	})

	t.Run("live wallpaper guards leave except during mod pick", func(t *testing.T) {
		t.Parallel()
		a := &App{deps: Deps{Events: NewEvents()}}
		s := a.NewShell()
		s.router = NewRouter(RouteTools)
		s.tools.active = toolWallpaper
		s.tools.wallpaper.preset.Name = "Edited"

		s.tools.wallpaper.pickingMod = true
		s.navigate(RouteMod)
		if s.router.Current() != RouteMod || len(s.confirms.items) != 0 {
			t.Fatalf("mod pick navigation blocked: route=%q confirms=%d", s.router.Current(), len(s.confirms.items))
		}

		s.tools.wallpaper.pickingMod = false
		s.router = NewRouter(RouteTools)
		s.navigate(RouteMod)
		if s.router.Current() != RouteTools {
			t.Fatalf("route switched to %q without confirmation", s.router.Current())
		}
		answerConfirm(t, s, true)
		if s.router.Current() != RouteMod {
			t.Fatalf("route = %q, want %q", s.router.Current(), RouteMod)
		}
		if s.tools.wallpaper.dirty() {
			t.Fatal("confirming leave did not reset dirty wallpaper draft")
		}
	})

	t.Run("body shape and touch profile dialogs confirm close when dirty", func(t *testing.T) {
		t.Parallel()
		a := &App{deps: Deps{Events: NewEvents()}}
		s := a.NewShell()
		body := newBodyShapeEditor(s, "dialog")
		body.mesh = &sculpt.LoadedMesh{}
		body.metrics.MovedVertices = 12
		s.tools.bodyShapeDialog = body

		s.requestCloseBodyShapeDialog()
		if s.tools.bodyShapeDialog == nil {
			t.Fatal("dirty body shape dialog closed without confirmation")
		}
		answerConfirm(t, s, false)
		if s.tools.bodyShapeDialog == nil {
			t.Fatal("cancelling close closed body shape dialog")
		}
		s.requestCloseBodyShapeDialog()
		answerConfirm(t, s, true)
		if s.tools.bodyShapeDialog != nil {
			t.Fatal("confirming close did not close body shape dialog")
		}

		tp := newTouchProfile("mod.touch")
		tp.edited = true
		s.tools.touchDialog = &tp
		s.requestCloseTouchProfileDialog()
		if s.tools.touchDialog == nil {
			t.Fatal("dirty touch profile dialog closed without confirmation")
		}
		answerConfirm(t, s, true)
		if s.tools.touchDialog != nil {
			t.Fatal("confirming close did not close touch profile dialog")
		}
	})
}
