//go:build docs_screenshots

package ui

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/xxmi"
)

func RenderDocumentation(ctx context.Context, dir string) error {
	font, err := RegisterFonts()
	if err != nil {
		return err
	}
	for _, lang := range languages {
		SetLanguage(lang)
		locale := lang
		if lang == "zh" {
			locale = "zh-CN"
		}
		folder := filepath.Join(dir, locale)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return err
		}
		for _, name := range []string{
			"mod-manager", "mod-grid", "mod-menu", "preset", "mod-settings", "add-game", "xxmi", "settings",
		} {
			shell := documentationShell(ctx, font, lang, name)
			img, err := shell.documentationImage(ctx, name)
			shell.Close()
			if err != nil {
				return fmt.Errorf("%s/%s: %w", locale, name, err)
			}
			if shell.pageFailure != nil {
				return fmt.Errorf("%s/%s: %s", locale, name, shell.pageFailure.message)
			}
			path := filepath.Join(folder, name+".png")
			err = platform.WriteFileAtomicFunc(path, 0o644, func(w io.Writer) error {
				return png.Encode(w, img)
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Shell) documentationImage(ctx context.Context, name string) (image.Image, error) {
	view := func(cx *fairy.Cx) *fairy.El { return s.View(cx).Font(s.font) }
	const width, height, scale = 1120, 700, 1.5
	if name != "mod-menu" && name != "mod-grid" {
		return fairy.RenderViewImageContext(ctx, view, width, height, scale)
	}

	var img *image.RGBA
	var readErr error
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var stop func() bool
	err := fairy.Main(func() error {
		stop = context.AfterFunc(ctx, fairy.Quit)
		var w *fairy.Window
		var err error
		var waiting, settled bool
		w, err = fairy.NewWindow(fairy.Options{
			Headless: true, Width: width, Height: height, View: view,
			OnFrame: func(frame fairy.Frame) {
				if s.pageFailure != nil {
					fairy.Quit()
					return
				}
				if frame.Width != width*scale || frame.Height != height*scale {
					return
				}
				if name == "mod-grid" && len(s.modCardShown) != len(s.mods.listing.Mods) {
					return
				}
				// The context menu requests the row's source when it opens.
				if name == "mod-menu" && s.mods.gameBanana.path != s.mods.listing.Mods[0].Path {
					return
				}
				// Both the INI list and the context menu fade in after their first layout.
				if !settled {
					if !waiting {
						waiting = true
						time.AfterFunc(300*time.Millisecond, func() { w.Post(func() { settled = true }) })
					}
					return
				}
				img = image.NewRGBA(image.Rect(0, 0, frame.Width, frame.Height))
				readErr = w.ReadFrame(img.Pix)
				fairy.Quit()
			},
		})
		if err != nil {
			return err
		}
		w.SetHeadlessSize(width*scale, height*scale, 96*scale)
		if name == "mod-menu" {
			// Right-click the first mod row in physical pixels.
			w.InjectButton(1, true, 520*scale, 145*scale)
			w.InjectButton(1, false, 520*scale, 145*scale)
		}
		return nil
	})
	if stop != nil {
		stop()
	}
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return img, readErr
}

func documentationShell(ctx context.Context, font, lang, name string) *Shell {
	app := &App{
		ctx: ctx, font: font, themeChoice: setting.ThemeDark, blur: true, sessionKnown: true,
		deps: Deps{
			Events: NewEvents(),
			// A screenshot must never start a background query against the user's installation.
			Ready:     func(context.Context) error { return context.Canceled },
			AppStatus: platform.AppStatus{SupportsAutostart: true, SupportsWindowBackdrop: true},
		},
		preferences: newSettingValues(),
	}
	values := app.preferences.values
	s := app.NewShell()
	s.dark = true

	switch name {
	case "settings":
		s.router = NewRouter(RouteSetting)
		for _, key := range generalSettingKeys {
			values[key] = false
		}
		values[setting.KeyGeneralNameSortPolicy] = setting.NameSortNaturalIgnoreSpacing
		values[setting.KeyGeneralLanguage] = lang
		values[setting.KeyGeneralTheme] = setting.ThemeDark
		values[setting.KeyGeneralDefaultStartPage] = string(RouteMod)
		values[setting.KeyGeneralLogLevel] = "warn"
		values[setting.KeyGeneralUIScale] = "100"
		values[setting.KeyGeneralGameOverlayHotkey] = "Ctrl+Shift+F12"
		values[setting.KeyGeneralAutoUpdateMode] = "auto"
		values[setting.KeyGeneralBackdropBlur] = true
		values[setting.KeyGeneralRunInBackground] = true
		values[setting.KeyGeneralTitlebarActivityBadgeClickNavigate] = true
		values[setting.KeyGeneralGameOverlayNotices] = true
		values[setting.KeyGeneralGameOverlayReloadOnClose] = true
		return s
	case "xxmi":
		s.router = NewRouter(RouteXXMI)
		values[setting.KeyXXMIAutoUpdate] = "auto"
		values[setting.KeyXXMIIncludePrereleases] = false
		values[setting.KeyXXMILaunchGuard] = true
		values[setting.KeyXXMILaunchGuardDcr] = true
		values[setting.KeyXXMILaunchGuardSmoothMotion] = true
		values[setting.KeyXXMILaunchGuardLogging] = true
		values[setting.KeyXXMILaunchGuardTextures] = true
		values[setting.KeyXXMILaunchGuardShaderCache] = true
		s.xxmi.overview.set(
			xxmi.Overview{
				LauncherMode:       xxmi.LauncherBuiltin,
				Root:               `C:\Games\XXMI`,
				SharedLibsProvider: "myparsleycat",
				LibsProviders:      []string{"SpectrumQT", "myparsleycat"},
			},
		)
		s.xxmi.showUninstalled = true
		s.xxmi.icons.set(nil)
		s.xxmi.launcher.set(nil)
		return s
	case "mod-manager", "mod-grid", "mod-menu", "preset", "mod-settings", "add-game":
		values[setting.KeyGeneralNameSortPolicy] = setting.NameSortNaturalIgnoreSpacing
	default:
		panic("unknown documentation screen: " + name)
	}
	values[setting.KeyModSidebarLayout] = "list"
	values[setting.KeyModGridLayoutMode] = "responsive"
	values[setting.KeyModGridResponsiveBaseWidth] = 400
	values[setting.KeyModGridFixedCardWidth] = 360
	values[setting.KeyModGridFixedColumnCount] = 4
	if name == "mod-settings" {
		s.router = NewRouter(RouteSetting)
		s.settings.section = sectionMod
		s.settings.compression = &mod.CompressionState{
			Method:       "zstd",
			ThresholdMiB: 1,
			CanConfigure: true,
			CanToggle:    true,
		}
		values[setting.KeyModArchiveExtractPathMode] = "flatten_single_root"
		values[setting.KeyModDeleteArchiveAfterExtract] = true
		values[setting.KeyModMoveFolderInsteadOfCopy] = true
		values[setting.KeyModAutoInspectFix] = true
		values[setting.KeyModCopyShaderFixesOnEnable] = true
		values[setting.KeyModDisabledPrefixStyle] = "space"
		values[setting.KeyModSearchModPreview] = false
		values[setting.KeyModTogglePresetStore] = ""
		values[setting.KeyModAutoResolveDownloadTarget] = false
		values[setting.KeyModAutoResolveDownloadTargetSources] = []string{"gamebanana"}
		values[setting.KeyModGridModelPreview] = true
		return s
	}
	values[setting.KeyModCharacterSidebarWidth] = int(modSidebarWidthDefault)
	values[setting.KeyModSidebarSearchParents] = true
	values[setting.KeyModSidebarStickyParents] = true
	m := &s.mods
	m.started, m.gamesLoaded, m.list, m.listingFull = true, true, true, true
	importer := "GIMI"
	if name == "add-game" {
		version := "1.0"
		s.xxmi.overview.set(
			xxmi.Overview{
				Configured: true,
				Importers:  []xxmi.EnabledImporter{{Key: importer, InstalledVersion: &version}},
			},
		)
		s.openAddGame()
		s.setGameImporter(m.gameDraft, importer)
		m.gameDraft.name = "Genshin Impact"
		return s
	}

	game := "Genshin Impact"
	titles := []string{
		"Amber - Winter", "Lisa - Classic", "Noelle - Summer",
		"Amber - Autumn", "Lisa - Spring", "Noelle - Festival",
	}
	if name == "mod-grid" || name == "mod-menu" {
		s.deps.Tools = &tools.Tools{}
	}
	if name == "mod-grid" {
		values[setting.KeyModGridResponsiveBaseWidth] = 360
		m.list = false
		importer, game = "ZZMI", "Zenless Zone Zero"
		titles = []string{"Ellen", "Miyabi"}
	}
	m.gameID = strings.ToLower(importer)
	root := filepath.Join(`C:\Games\XXMI`, importer, "Mods")
	m.games = []mod.GameConfig{{ID: m.gameID, Game: game, ModFolderPath: root, Importer: &importer}}
	for _, name := range []string{"Character", "Effects", "Environment", "Interface"} {
		m.characters = append(
			m.characters,
			mod.FolderGroup{Name: name, Path: filepath.Join(root, name), IsEnabled: true},
		)
	}
	group := &m.characters[0]
	for i, title := range titles {
		enabled := i < len(titles)/2
		modified := time.Date(2026, time.June, 2+i, 14, 10+i*5, 0, 0, time.Local)
		info := mod.ModInfo{
			ID:        title,
			Name:      title,
			Path:      filepath.Join(group.Path, title),
			IsEnabled: enabled,
			Size:      float64((22 + i*7) << 20),
			Mtime:     float64(modified.UnixMilli()),
		}
		if name == "mod-grid" {
			file := filepath.Join("internal/ui/assets/character_outfits/zzmi", strings.ToLower(title)+"-outfit-1.webp")
			info.Preview = &file
			next, back := "vk_right", "vk_left"
			info.Inis = []mod.IniResult{
				{
					Name:         title + ".ini",
					Path:         filepath.Join(info.Path, title+".ini"),
					HasToggleKey: true,
					ToggleKeys: []mod.ToggleKey{
						{SectionName: "KeyOutfit", Key: &next, Back: &back, Values: []string{"0", "1", "2"}},
					},
				},
			}
		}
		group.Mods = append(group.Mods, info)
		if enabled {
			group.EnabledModCount++
		}
	}
	group.ModCount = len(group.Mods)
	m.group, m.listing = group, group
	if name == "preset" {
		desc := strings.Join(titles[:group.EnabledModCount], ", ")
		m.presets = []mod.Preset{{ID: "winter", GameID: m.gameID, Name: "Winter", Description: &desc}}
		s.openPresetDialog("winter")
	}
	return s
}
