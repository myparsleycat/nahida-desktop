package ui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	togglepersist "nahida.live/desktop/internal/tools/toggle_persist"
)

const (
	gameOverlayKeysSearchKey = "game-overlay.keys-search"
	gameOverlayTabKeys       = "keys"
	toggleChangeNoticeSlot   = "var-change"
)

type overlayKeys struct {
	owners     map[string]mod.INIOwner
	loaded     bool
	loading    bool
	activeOnly bool
	search     string
	bindings   []gamelink.KeyBinding
	lockBusy   map[string]bool
}

func (o *GameOverlay) supportsKeyBindings() bool {
	return o.hasCapability(gamelink.CapabilityKeyBindings)
}

func (o *GameOverlay) supportsToggleLock() bool {
	return o.hasCapability(gamelink.CapabilityToggleLock)
}

// VarChanged updates the open toggle view and can show a HUD notice when an in-game key changes a variable.
func (o *GameOverlay) VarChanged(msg gamelink.VarChanged) {
	if len(msg.Changes) == 0 {
		return
	}
	changed := o.syncToggleChanges(msg)
	if changed && o.panel && o.tab == gameOverlayTabMods && o.opts.RequestFrame != nil {
		o.opts.RequestFrame()
	}
	showNotice := o.notices && o.toggleChangeNotices
	if o.panel || !showNotice || msg.Source != gamelink.VarChangeKey {
		return
	}
	var parts []string
	for _, change := range msg.Changes {
		label := shortVarName(change.Name)
		val := formatOverlayFloat(change.NewValue)
		if change.CycleMax != nil {
			val += "/" + formatOverlayFloat(*change.CycleMax)
		}
		if label != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", label, val))
		}
		if len(parts) >= 3 {
			break
		}
	}
	if len(parts) > 0 {
		o.notifySlot(toggleChangeNoticeSlot, kit.ToastInfo, strings.Join(parts, "  ·  "))
	}
}

func (o *GameOverlay) syncToggleChanges(msg gamelink.VarChanged) bool {
	if o.mods.detail == "" {
		return false
	}
	g := &o.toggles
	if !g.reading && len(g.values) == 0 {
		return false
	}
	values := make(map[string]togglepersist.LiveToggleValue, len(msg.Changes))
	for _, change := range msg.Changes {
		key := strings.ToLower(change.Name)
		values[key] = togglepersist.LiveToggleValue{
			Key: key, Value: change.NewValue, ReceiveSequence: msg.ReceiveSequence,
		}
	}
	return g.applyChanges(values)
}

func applyToggleChanges(
	toggles map[string]map[string]togglepersist.LiveToggleValue, values map[string]togglepersist.LiveToggleValue,
) bool {
	changed := false
	for _, vars := range toggles {
		for name, toggle := range vars {
			if value, ok := values[toggle.Key]; ok && value.ReceiveSequence >= toggle.ReceiveSequence {
				vars[name] = value
				changed = changed || math.Float32bits(toggle.Value) != math.Float32bits(value.Value)
			}
		}
	}
	return changed
}

func shortVarName(full string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(full), "$")
	if i := strings.LastIndexAny(trimmed, `\/`); i >= 0 && i+1 < len(trimmed) {
		return trimmed[i+1:]
	}
	return trimmed
}

func shortSectionName(section string) string {
	if i := strings.LastIndex(section, `\`); i >= 0 && i+1 < len(section) {
		return section[i+1:]
	}
	return section
}

func formatOverlayFloat(v float32) string {
	return strconv.FormatFloat(float64(v), 'f', -1, 32)
}

func equalKeyBindings(a, b []gamelink.KeyBinding) bool {
	return slices.EqualFunc(a, b, func(a, b gamelink.KeyBinding) bool {
		return a.Section == b.Section && a.IniPath == b.IniPath && a.Kind == b.Kind &&
			a.ToggleLocked == b.ToggleLocked && slices.Equal(a.Keys, b.Keys) && slices.Equal(a.BackKeys, b.BackKeys) &&
			slices.EqualFunc(a.Vars, b.Vars, func(a, b gamelink.KeyBindingVar) bool {
				return a.Name == b.Name && math.Float32bits(a.CurrentValue) == math.Float32bits(b.CurrentValue) &&
					slices.EqualFunc(a.CycleValues, b.CycleValues, func(a, b float32) bool {
						return math.Float32bits(a) == math.Float32bits(b)
					})
			})
	})
}

func (o *GameOverlay) setKeyLock(dir string, wantLocked bool) {
	if !o.supportsToggleLock() || o.link.ToggleLocks == nil || o.link.ToggleLocks.Failed {
		return
	}
	k := &o.keys
	if k.lockBusy == nil {
		k.lockBusy = map[string]bool{}
	}
	key := strings.ToLower(dir)
	if k.lockBusy[key] {
		return
	}
	k.lockBusy[key] = true
	session := o.link.Session

	o.background(func(ctx context.Context) {
		reqCtx, cancel := context.WithTimeout(ctx, gameOverlayRequestDuration)
		err := o.app.deps.Mod.SetOverlayToggleLock(
			reqCtx,
			session,
			gamelink.SetToggleLock{Directory: dir, Locked: wantLocked},
		)
		cancel()
		o.post(func() {
			if session != o.link.Session {
				return
			}
			delete(k.lockBusy, key)
			if err != nil {
				o.report(err, "set-toggle-lock", map[string]any{"directory": dir, "locked": wantLocked})
				label := "gameOverlay.keys.lockFailed"
				if errors.Is(err, mod.ErrToggleLockNotConfirmed) {
					label = modToggleLockText + "unconfirmed"
				}
				o.toasts.Show(kit.ToastError, T(label), "")
			}
		})
	})
}

func (o *GameOverlay) keysView() *fairy.El {
	t := kit.T()
	if !o.supportsKeyBindings() {
		return emptyState(T("gameOverlay.keys.unsupported"))
	}
	k := &o.keys
	placeholder := T("gameOverlay.keys.search")
	searchRow := fairy.Row(
		fairy.Icon(lucide.Search).Size(16, 16).Color(t.MutedForeground),
		fairy.Input(k.search, func(v string) { k.search = v }).Key(gameOverlayKeysSearchKey).
			FontSize(14).LineHeight(20).Placeholder(placeholder).PlaceholderColor(t.MutedForeground).
			Label(placeholder).Grow(1).MinW(0),
	).H(32).PadXY(10, 0).Gap(8).Align(fairy.Center).FocusWithin()
	if k.search != "" {
		clearLabel := T("g.clear")
		searchRow.Child(kit.IconButton(lucide.X, func() { k.search = "" }, kit.XS,
			kit.Tooltip(clearLabel)).Label(clearLabel))
	}
	search := kit.FieldBox(searchRow).Grow(1).MinW(0)

	activeToggle := fairy.Row(
		kit.Switch(k.activeOnly, func(on bool) {
			k.activeOnly = on
			k.loaded, k.bindings = false, nil
			o.refreshLive()
		}).Label(T("gameOverlay.keys.activeOnly")),
		fairy.Text(T("gameOverlay.keys.activeOnly")).FontSize(12).LineHeight(16).Color(t.MutedForeground),
	).Gap(6).Align(fairy.Center).Shrink(0)

	refreshLabel := T("gameOverlay.active.refresh")
	head := fairy.Row(
		search,
		activeToggle,
		kit.IconButton(lucide.RefreshCw, o.refreshLive, kit.Ghost, kit.Small,
			kit.Tooltip(refreshLabel), kit.Disabled(k.loading)).Label(refreshLabel),
	).PadXY(14, 10).Gap(12).Align(fairy.Center).Shrink(0)

	if k.loading && !k.loaded {
		return fairy.Col(head, fairy.Box(kit.Spinner(20)).Grow(1).Center()).Color(t.Foreground)
	}

	filtered := o.filteredKeyBindings()
	if len(filtered) == 0 {
		msg := T("gameOverlay.keys.empty")
		if strings.TrimSpace(k.search) != "" {
			msg = T("gameOverlay.mods.noMatch")
		} else if k.activeOnly {
			msg = T("gameOverlay.keys.emptyActive")
		}
		return fairy.Col(head, emptyState(msg)).Color(t.Foreground)
	}

	list := fairy.Col().Gap(6).PadEdges(0, 14, 14, 14).ScrollY().Grow(1).MinH(0)
	for _, b := range filtered {
		list.Child(o.keyBindingRow(b))
	}
	return fairy.Col(head, list).Color(t.Foreground)
}

func (o *GameOverlay) filteredKeyBindings() []gamelink.KeyBinding {
	query := strings.ToLower(strings.TrimSpace(o.keys.search))
	if query == "" {
		return o.keys.bindings
	}
	var out []gamelink.KeyBinding
	for _, b := range o.keys.bindings {
		if strings.Contains(strings.ToLower(b.Section), query) ||
			strings.Contains(strings.ToLower(b.IniPath), query) ||
			containsQuery(b.Keys, query) || containsQuery(b.BackKeys, query) ||
			containsVarQuery(b.Vars, query) {
			out = append(out, b)
		}
	}
	return out
}

func containsQuery(items []string, query string) bool {
	for _, s := range items {
		if strings.Contains(strings.ToLower(s), query) {
			return true
		}
	}
	return false
}

func containsVarQuery(vars []gamelink.KeyBindingVar, query string) bool {
	for _, v := range vars {
		if strings.Contains(strings.ToLower(v.Name), query) {
			return true
		}
	}
	return false
}

func keyKindLabel(kind gamelink.KeyBindingKind) string {
	switch kind {
	case gamelink.KeyBindingHold:
		return T("gameOverlay.keys.kind.hold")
	case gamelink.KeyBindingToggle:
		return T("gameOverlay.keys.kind.toggle")
	case gamelink.KeyBindingCycle:
		return T("gameOverlay.keys.kind.cycle")
	default:
		return T("gameOverlay.keys.kind.activate")
	}
}

func (o *GameOverlay) keyBindingRow(b gamelink.KeyBinding) *fairy.El {
	t := kit.T()
	title := shortSectionName(b.Section)
	subtitle := b.IniPath
	if subtitle == "" {
		subtitle = "d3dx.ini"
	}

	keyRow := fairy.Row().Gap(4).Wrap().Align(fairy.Center)
	for _, k := range b.Keys {
		keyRow.Child(kit.Badge(k, kit.Secondary))
	}
	for _, k := range b.BackKeys {
		keyRow.Child(kit.Badge("← "+k, kit.Outline))
	}
	keyRow.Child(kit.Badge(keyKindLabel(b.Kind), kit.Outline))
	if b.ToggleLocked {
		keyRow.Child(kit.Badge(T("gameOverlay.keys.locked"), kit.Destructive, kit.Icon(lucide.Lock)))
	}

	left := fairy.Col(
		fairy.Row(
			fairy.Text(title).FontSize(13).LineHeight(18).Medium().Ellipsis().MinW(0),
			fairy.Text(subtitle).FontSize(11).LineHeight(16).Color(t.MutedForeground).Ellipsis().MinW(0),
		).Gap(8).Align(fairy.Center),
		keyRow,
	).Gap(4).Grow(1).MinW(0)

	if len(b.Vars) > 0 {
		var parts []string
		for _, v := range b.Vars {
			text := fmt.Sprintf("$%s = %s", shortVarName(v.Name), formatOverlayFloat(v.CurrentValue))
			if len(v.CycleValues) > 1 {
				vals := make([]string, 0, min(len(v.CycleValues), 8))
				for _, cv := range v.CycleValues[:min(len(v.CycleValues), 8)] {
					vals = append(vals, formatOverlayFloat(cv))
				}
				if len(v.CycleValues) > 8 {
					vals = append(vals, "…")
				}
				text += " [" + strings.Join(vals, ", ") + "]"
			}
			parts = append(parts, text)
		}
		left.Child(fairy.Text(strings.Join(parts, "  ·  ")).Font(monoFont).FontSize(11).LineHeight(15).
			Color(t.MutedForeground).Wrap())
	}

	row := fairy.Row(left).PadXY(12, 8).Gap(10).Align(fairy.Center).Radius(8).Fill(t.Muted.Alpha(0.45))
	if o.supportsToggleLock() {
		if dir := filepath.Dir(b.IniPath); filepath.IsLocal(dir) && dir != "." {
			row.Child(o.keyLockButton(b, dir))
		}
	}
	return row
}

func (o *GameOverlay) keyLockButton(binding gamelink.KeyBinding, dir string) *fairy.El {
	locks := o.link.ToggleLocks
	target := o.keys.owners[binding.IniPath].Directory
	folderOnly := target == ""
	if folderOnly {
		target = dir
	}
	busy := o.keys.lockBusy[strings.ToLower(target)] || locks == nil || locks.Failed
	if !binding.ToggleLocked {
		lock := func() { o.setKeyLock(target, true) }
		if folderOnly {
			label := T("gameOverlay.keys.lockFolder")
			button := kit.IconButton(lucide.LockOpen, nil, kit.Ghost, kit.Small,
				kit.Tooltip(label+"\n"+target), kit.Disabled(busy)).Label(label)
			return kit.DropdownMenu(
				"game-overlay.key-lock:"+binding.Section,
				button,
				[]kit.MenuItem{
					{Label: target, Icon: lucide.FolderLock, OnClick: lock},
				},
				kit.MaxWidth(360),
				kit.AlignEnd,
			)
		}
		label := T("gameOverlay.keys.lockAction")
		return kit.IconButton(lucide.LockOpen, lock, kit.Ghost, kit.Small,
			kit.Tooltip(label+"\n"+target), kit.Disabled(busy)).Label(label)
	}
	label := T("gameOverlay.keys.unlockAction")
	var items []kit.MenuItem
	if locks == nil {
		return kit.IconButton(lucide.Lock, nil, kit.Ghost, kit.Small, kit.Disabled(true), kit.Tooltip(label)).
			Label(label)
	}
	wholeMod := false
	for _, locked := range locks.Directories {
		if platform.SameOrChildPath(locked, dir) {
			wholeMod = wholeMod || platform.SameOrChildPath(locked, target)
			pending := o.keys.lockBusy[strings.ToLower(locked)]
			items = append(items, kit.MenuItem{
				Label: locked, Icon: lucide.Lock, Disabled: pending,
				Preview: func() *fairy.El { return fairy.Text(T(modToggleLockText + "unlock-folder")).W(240).Pad(8) },
				OnClick: func() { o.setKeyLock(locked, false) },
			})
		}
	}
	if !folderOnly && !wholeMod {
		items = append(items, kit.MenuItem{Label: T(modToggleLockText + "lock-all"), Icon: lucide.Lock,
			OnClick: func() { o.setKeyLock(target, true) }})
	}
	button := kit.IconButton(lucide.Lock, nil, kit.Ghost, kit.Small, kit.Tooltip(label),
		kit.Disabled(busy || len(items) == 0)).Label(label)
	return kit.DropdownMenu("game-overlay.key-lock:"+binding.Section, button, items, kit.MaxWidth(240), kit.AlignEnd)
}
