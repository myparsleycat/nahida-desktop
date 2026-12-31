package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	togglepersist "nahida.live/desktop/internal/tools/toggle_persist"
)

// gameOverlaySegmentLimit is the most values a toggle shows as segments; more use a select.
const gameOverlaySegmentLimit = 6

// overlayToggles is the state of the toggles view of one mod: the values the game holds and the mod's toggle
// presets.
type overlayToggles struct {
	// Values are indexed by INI path and lowercase declared name without `$`.
	values      map[string]map[string]togglepersist.LiveToggleValue
	reading     bool
	readSeq     int
	readChanges map[string]togglepersist.LiveToggleValue
	// Pending values are displayed until the game confirms the write.
	pending map[string]float32

	presets       []mod.TogglePreset
	presetsLoaded bool
	presetsSeq    int
	presetBusy    string
}

// overlayToggle is a variable a [Key] section of a mod INI cycles.
type overlayToggle struct {
	ini string
	// name is the declared name without `$`.
	name   string
	values []string
	keys   []string
}

func (tg overlayToggle) id() string { return strings.ToLower(tg.ini) + "|" + strings.ToLower(tg.name) }

// modToggles lists the variables the mod's key sections cycle, once each.
func modToggles(info mod.ModInfo) []overlayToggle {
	var toggles []overlayToggle
	seen := map[string]bool{}
	for _, ini := range info.Inis {
		if unloadedINI(info.Path, ini.Path) {
			continue
		}
		for _, key := range ini.ToggleKeys {
			name := strings.TrimPrefix(strings.TrimSpace(key.Variable), "$")
			if name == "" {
				continue
			}
			tg := overlayToggle{ini: ini.Path, name: name, values: key.Values}
			if key.Key != nil {
				tg.keys = keyLabelsOf(*key.Key)
			}
			if seen[tg.id()] {
				continue
			}
			seen[tg.id()] = true
			toggles = append(toggles, tg)
		}
	}
	return toggles
}

// unloadedINI reports whether 3DMigoto skips the INI at path below the mod at modPath, because a folder on the way
// or the file itself carries the DISABLED prefix.
func unloadedINI(modPath, path string) bool {
	rel, err := filepath.Rel(modPath, path)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), func(name string) bool {
		return strings.HasPrefix(strings.ToLower(name), "disabled")
	})
}

func (o *GameOverlay) setDetail(path string) {
	o.mods.detail = path
	o.mods.detailSeq++
	o.resetToggles()
	if path != "" {
		o.loadTogglePresets(path)
	}
}

func (o *GameOverlay) openToggles(info mod.ModInfo) {
	o.setDetail(info.Path)
	o.readToggleValues()
}

func (o *GameOverlay) closeToggles() {
	o.setDetail("")
}

// resetToggles clears the toggles view and drops the reads still running for the previous mod.
func (o *GameOverlay) resetToggles() {
	o.toggles = overlayToggles{readSeq: o.toggles.readSeq + 1, presetsSeq: o.toggles.presetsSeq + 1}
}

// readToggleValues reads the values of the open mod's toggles from the game.
func (o *GameOverlay) readToggleValues() {
	g := &o.toggles
	g.readSeq++
	g.readChanges = nil
	info, ok := o.findMod(o.mods.detail)
	if !o.panel || o.mods.detail == "" || !ok || !info.IsEnabled || o.linkStatus() != overlayLinked {
		g.values, g.reading = nil, false
		return
	}
	var inis []string
	for _, tg := range modToggles(info) {
		if !slices.ContainsFunc(inis, func(ini string) bool { return platform.SamePathFold(ini, tg.ini) }) {
			inis = append(inis, tg.ini)
		}
	}
	seq, session := g.readSeq, o.link.Session
	g.reading = true
	o.backgroundRead(func(ctx context.Context) {
		values := map[string]map[string]togglepersist.LiveToggleValue{}
		var failed error
		for _, ini := range inis {
			read, linked, err := o.app.deps.Tools.ReadModTogglesInSession(ctx, session, ini)
			if err != nil {
				failed = err
				continue
			}
			if linked {
				values[ini] = read
			}
		}
		o.post(func() {
			if seq != g.readSeq {
				return
			}
			g.finishRead(values)
			if failed != nil {
				o.report(failed, "read-toggles", map[string]any{"modPath": info.Path})
				o.toasts.Show(kit.ToastError, T("gameOverlay.toggles.readFailed"), "")
			}
		})
	})
}

func (g *overlayToggles) finishRead(values map[string]map[string]togglepersist.LiveToggleValue) {
	applyToggleChanges(values, g.readChanges)
	g.values, g.reading, g.readChanges = values, false, nil
}

func (g *overlayToggles) applyChanges(values map[string]togglepersist.LiveToggleValue) bool {
	if g.reading && len(values) != 0 {
		if g.readChanges == nil {
			g.readChanges = make(map[string]togglepersist.LiveToggleValue, len(values))
		}
		for key, value := range values {
			if previous, ok := g.readChanges[key]; !ok || value.ReceiveSequence >= previous.ReceiveSequence {
				g.readChanges[key] = value
			}
		}
	}
	return applyToggleChanges(g.values, values)
}

func (o *GameOverlay) loadTogglePresets(modPath string) {
	g := &o.toggles
	g.presetsSeq++
	seq := g.presetsSeq
	o.background(func(ctx context.Context) {
		list, err := o.app.deps.Mod.GetTogglePresets(ctx, modPath)
		o.post(func() {
			if seq != g.presetsSeq {
				return
			}
			if err != nil {
				showTogglePresetError(&o.toasts, err)
				return
			}
			g.presets, g.presetsLoaded = list.Presets, true
		})
	})
}

func (o *GameOverlay) TogglePresetsChanged() {
	if o.panel && o.mods.detail != "" {
		o.loadTogglePresets(o.mods.detail)
	}
}

// setToggle sets one variable in the game. The value shows at once and returns to the game's value when the
// game does not take it.
func (o *GameOverlay) setToggle(tg overlayToggle, value string) {
	g := &o.toggles
	id := tg.id()
	_, pending := g.pending[id]
	number, err := strconv.ParseFloat(strings.TrimSpace(value), 32)
	if err != nil || pending || o.nativeReloading {
		return
	}
	name := strings.ToLower(tg.name)
	if _, loaded := g.values[tg.ini][name]; !loaded {
		return
	}
	if g.pending == nil {
		g.pending = map[string]float32{}
	}
	requested := float32(number)
	g.pending[id] = requested
	state := map[string]any{tg.name: requested}
	session, detailSeq := o.link.Session, o.mods.detailSeq
	writeOverlayToggles(o, func(ctx context.Context) (togglepersist.GameApplyResult, error) {
		return o.app.deps.Tools.ApplyModTogglesInSession(ctx, session, tg.ini, state)
	}, func(result togglepersist.GameApplyResult, err error) {
		if session != o.link.Session {
			return
		}
		applied := err == nil && len(result.Applied) > 0
		if applied {
			g.applyChanges(result.SessionValues)
			if o.liveOverrides[tg.ini] == nil {
				o.liveOverrides[tg.ini] = map[string]struct{}{}
			}
			o.liveOverrides[tg.ini][name] = struct{}{}
		}
		if o.mods.detailSeq != detailSeq {
			return
		}
		delete(g.pending, id)
		if applied {
			return
		}
		if err != nil {
			o.report(err, "set-toggle", map[string]any{"iniPath": tg.ini, "variable": tg.name})
			o.toasts.Show(kit.ToastError, T("gameOverlay.toggles.applyFailed"), "")
			return
		}
		o.toasts.Show(kit.ToastWarning, T("gameOverlay.toggles.notLoaded"), "")
	})
}

func writeOverlayToggles[T any](o *GameOverlay, write func(context.Context) (T, error), complete func(T, error)) {
	o.toggleWrites++
	o.workers.Go(func() {
		var result T
		ctx := o.ctx
		err := ctx.Err()
		if err == nil && o.app.deps.Ready != nil {
			err = o.app.deps.Ready(ctx)
		}
		if err == nil {
			result, err = write(ctx)
		}
		o.post(func() {
			complete(result, err)
			o.toggleWriteFinished()
		})
	})
}

func (o *GameOverlay) toggleWriteFinished() {
	o.toggleWrites--
	if o.toggleWrites == 0 {
		o.opts.RequestReload()
	}
}

type OverlayToggleSnapshot map[string]map[string]float32

// ReloadSnapshot captures a reader for the variables changed through the overlay, or returns nil
// until pending toggle writes have settled.
func (o *GameOverlay) ReloadSnapshot() func(context.Context) OverlayToggleSnapshot {
	if o.toggleWrites != 0 {
		return nil
	}
	session := o.link.Session
	tracked := make(map[string][]string, len(o.liveOverrides))
	for ini, names := range o.liveOverrides {
		for name := range names {
			tracked[ini] = append(tracked[ini], name)
		}
	}
	return func(ctx context.Context) OverlayToggleSnapshot {
		snapshot := make(OverlayToggleSnapshot)
		for ini, names := range tracked {
			if ctx.Err() != nil {
				break
			}
			readCtx, cancel := context.WithTimeout(ctx, gameOverlaySnapshotTimeout)
			values, linked, err := o.app.deps.Tools.ReadModTogglesInSession(readCtx, session, ini)
			cancel()
			if err != nil {
				o.post(func() {
					o.report(err, "snapshot-toggles", map[string]any{"iniPath": ini, "variables": names})
				})
				continue
			}
			if !linked {
				o.post(func() { delete(o.liveOverrides, ini) })
				continue
			}
			for _, name := range names {
				if value, ok := values[name]; ok {
					if snapshot[ini] == nil {
						snapshot[ini] = map[string]float32{}
					}
					snapshot[ini][name] = value.Value
				}
			}
		}
		return snapshot
	}
}

func (o *GameOverlay) restoreLiveOverrides(overrides OverlayToggleSnapshot, restored func()) {
	session := o.link.Session
	o.workers.Go(func() {
		ctx := o.ctx
		defer o.post(func() {
			o.readToggleValues()
			if restored != nil {
				restored()
			}
		})
		if o.app.deps.Ready != nil && o.app.deps.Ready(ctx) != nil {
			return
		}
		for ini, values := range overrides {
			if ctx.Err() != nil {
				return
			}
			state := make(map[string]any, len(values))
			for name, value := range values {
				state[name] = value
			}
			result, err := o.app.deps.Tools.ApplyModTogglesInSession(ctx, session, ini, state)
			if err != nil {
				o.post(func() { o.report(err, "restore-toggles", map[string]any{"iniPath": ini}) })
			} else if result.Games == 0 {
				o.post(func() { delete(o.liveOverrides, ini) })
			}
		}
	})
}

func (o *GameOverlay) applyTogglePreset(info mod.ModInfo, preset mod.TogglePreset) {
	g := &o.toggles
	if g.presetBusy != "" || o.nativeReloading {
		return
	}
	g.presetBusy = preset.ID
	session := o.link.Session
	writeOverlayToggles(o, func(ctx context.Context) (togglepersist.StateApplyResult, error) {
		return o.app.deps.Mod.ApplyTogglePresetInSession(ctx, info.Path, preset.ID, session)
	}, func(result togglepersist.StateApplyResult, err error) {
		g.presetBusy = ""
		if err != nil {
			showTogglePresetError(&o.toasts, err)
			return
		}
		showToggleApplyResult(&o.toasts, result)
		if len(result.Written) > 0 && len(result.Applied) == 0 {
			o.modsNeedReload()
		}
		o.readToggleValues()
	})
}

func (o *GameOverlay) togglesView(info mod.ModInfo) *fairy.El {
	t := kit.T()
	g := &o.toggles
	head := fairy.Row(
		kit.IconButton(lucide.ChevronLeft, o.closeToggles, kit.Ghost, kit.Small,
			kit.Tooltip(T("gameOverlay.toggles.back"))).Label(T("gameOverlay.toggles.back")),
		fairy.Text(info.Name).FontSize(14).Medium().Ellipsis().MinW(0).Grow(1).TooltipWhenTruncated(),
	).PadXY(8, 8).Gap(6).Align(fairy.Center).Shrink(0).BorderEdges(0, 0, 1, 0, t.Border)

	toggles := modToggles(info)
	body := fairy.Col().Gap(4).PadXY(12, 10)
	if note := o.toggleNote(info, len(toggles)); note != "" {
		body.Child(fairy.Row(
			fairy.Icon(lucide.Info).Size(14, 14).Shrink(0),
			fairy.Text(note).FontSize(12).LineHeight(16).MinW(0),
		).Gap(6).Align(fairy.Start).PadXY(10, 8).Radius(8).Fill(t.Muted).Color(t.MutedForeground))
	}
	live := info.IsEnabled && o.linkStatus() == overlayLinked
	for _, tg := range toggles {
		body.Child(o.toggleRow(tg, live))
	}
	if g.presetsLoaded && len(g.presets) > 0 {
		presets := fairy.Row().Wrap().Gap(6)
		for _, preset := range g.presets {
			presets.Child(kit.Button(preset.Name, func() { o.applyTogglePreset(info, preset) }, kit.Ghost, kit.Small,
				kit.Disabled(o.nativeReloading || g.presetBusy != "" && g.presetBusy != preset.ID),
				kit.Loading(g.presetBusy == preset.ID)))
		}
		body.Child(
			fairy.Text(T("gameOverlay.toggles.presets")).FontSize(12).Medium().Color(t.MutedForeground).
				MarginEdges(10, 0, 2, 0),
			presets,
		)
	}
	return fairy.Col(head, body.ScrollY().Grow(1).MinH(0))
}

// toggleNote explains why the toggles cannot be changed in the game, or is empty when they can.
func (o *GameOverlay) toggleNote(info mod.ModInfo, toggles int) string {
	switch {
	case toggles == 0:
		return T("gameOverlay.toggles.none")
	case !info.IsEnabled:
		return T("gameOverlay.toggles.disabled")
	}
	switch o.linkStatus() {
	case overlayConnecting:
		return T("gameOverlay.toggles.connecting")
	case overlayUnsupported:
		return T("gameOverlay.toggles.unsupported")
	case overlayNotLinked:
		return T("gameOverlay.toggles.notLinked")
	}
	if !o.toggles.reading && o.toggles.values != nil && len(o.toggles.values) == 0 {
		return T("gameOverlay.toggles.notLinked")
	}
	return ""
}

func (o *GameOverlay) toggleRow(tg overlayToggle, live bool) *fairy.El {
	t := kit.T()
	g := &o.toggles
	label := fairy.Row(fairy.Text(tg.name).FontSize(13).LineHeight(18).Ellipsis().MinW(0).TooltipWhenTruncated()).
		Gap(4).
		Align(fairy.Center).
		Grow(1).
		MinW(0)
	for _, key := range tg.keys {
		label.Child(kit.Badge(key, kit.Outline))
	}

	value, loaded := g.values[tg.ini][strings.ToLower(tg.name)]
	pendingValue, pending := g.pending[tg.id()]
	current := ""
	if pending {
		current = strconv.FormatFloat(float64(pendingValue), 'g', -1, 32)
	} else if loaded {
		current = strconv.FormatFloat(float64(value.Value), 'g', -1, 32)
	}
	enabled := live && loaded && !pending && !o.nativeReloading
	items := make([]kit.Item, 0, len(tg.values))
	for _, v := range tg.values {
		items = append(items, kit.Item{Value: v, Label: v, Disabled: !enabled})
	}
	if loaded && !slices.Contains(tg.values, current) {
		items = append(items, kit.Item{Value: current, Label: current, Disabled: true})
	}

	var control *fairy.El
	switch {
	case live && !loaded && !g.reading && g.values != nil:
		control = fairy.Text(T("gameOverlay.toggles.notLoaded")).FontSize(12).Color(t.MutedForeground).
			Ellipsis().MaxW(220)
	case len(items) == 0:
		control = fairy.Text(current).FontSize(13).Color(t.MutedForeground)
	case len(items) <= gameOverlaySegmentLimit:
		control = kit.Segmented(current, items, func(v string) { o.setToggle(tg, v) })
	default:
		control = kit.Select("game-overlay.toggle:"+tg.id(), current, items, func(v string) { o.setToggle(tg, v) },
			kit.Small, kit.Disabled(!enabled), kit.Width(gameOverlayToggleWidth))
	}
	return fairy.Row(label, control).Key(fmt.Sprint("game-overlay.toggle:", tg.id())).MinH(40).PadXY(4, 4).
		Gap(12).Align(fairy.Center)
}
