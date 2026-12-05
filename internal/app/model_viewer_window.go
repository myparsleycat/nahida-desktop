package app

import (
	"context"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/ui"
)

// modelViewerWindows keeps one model viewer window per mod folder for --model-viewer launches; the mod list shows
// the viewer in a dialog instead. Its methods run on the UI thread.
type modelViewerWindows struct {
	shell    *ui.Shell
	icon     []byte
	font     string
	settings *setting.Setting
	log      *infra.Log
	// lastClosed runs after the last viewer window closed.
	lastClosed func()
	windows    map[*fairy.Window]modelViewerFolder
}

type modelViewerFolder struct {
	requested  string
	comparison string
}

func newModelViewerWindows(
	shell *ui.Shell,
	icon []byte,
	font string,
	settings *setting.Setting,
	log *infra.Log,
	lastClosed func(),
) *modelViewerWindows {
	return &modelViewerWindows{
		shell:      shell,
		icon:       icon,
		font:       font,
		settings:   settings,
		log:        log,
		lastClosed: lastClosed,
		windows:    map[*fairy.Window]modelViewerFolder{},
	}
}

// Open shows the viewer of the mod folder at path, focusing the window that already shows it.
func (m *modelViewerWindows) Open(path string) {
	for window, folder := range m.windows {
		if platform.SamePathFold(folder.requested, path) {
			showModelViewerWindow(window)
			return
		}
	}
	comparison := modelViewerFolderPath(path)
	for window, folder := range m.windows {
		if platform.SamePathFold(folder.comparison, comparison) {
			showModelViewerWindow(window)
			return
		}
	}

	zoom, err := m.settings.GetUIScale(context.Background())
	if err != nil {
		_ = infra.ReportError(m.log, err, "ModelViewerWindow", infra.Diagnostic{
			Operation: "create", Stage: "read-ui-scale",
		})
	}
	viewer := m.shell.NewModelViewer(path)
	dark, background, text := viewer.Colors()
	var window *fairy.Window
	window, err = fairy.NewWindow(fairy.Options{
		Title:      viewer.Title(),
		Width:      1200,
		Height:     800,
		MinWidth:   800,
		MinHeight:  600,
		Zoom:       zoom,
		Dark:       dark,
		Background: background,
		TextColor:  text,
		Font:       m.font,
		Icon:       m.icon,
		View:       viewer.View,
		OnClose: func() bool {
			if !viewer.ConfirmClose(window.Close) {
				return false
			}
			viewer.Close()
			delete(m.windows, window)
			if len(m.windows) == 0 && m.lastClosed != nil {
				m.lastClosed()
			}
			return true
		},
	})
	if err != nil {
		viewer.Close()
		_ = infra.ReportError(m.log, err, "ModelViewerWindow", infra.Diagnostic{
			Operation: "create", Fields: map[string]any{"modPath": path},
		})
		return
	}
	m.windows[window] = modelViewerFolder{requested: path, comparison: comparison}
	showModelViewerWindow(window)
}

// SetZoom applies the UI scale setting to the open viewer windows.
func (m *modelViewerWindows) SetZoom(scale float32) {
	for window := range m.windows {
		window.SetZoom(scale)
	}
}

func showModelViewerWindow(window *fairy.Window) {
	window.Show()
	platform.ForceForegroundWindow(window.HWND())
}

func modelViewerFolderPath(path string) string {
	if long, err := platform.LongPath(path); err == nil {
		path = long
	}
	return platform.TrimExtendedPathPrefix(path)
}

// modelViewerClosed ends a launch that only opened model viewers, unless the app keeps running in the
// background.
func (rt *runtime) modelViewerClosed() {
	if rt.window.native() != nil {
		return
	}
	background, err := rt.setting.GetRunInBackground(context.Background())
	if err != nil {
		_ = infra.ReportError(rt.log, err, "ModelViewerWindow", infra.Diagnostic{
			Operation: "close", Stage: "run-in-background",
		})
		return
	}
	if !background {
		rt.quit()
	}
}
