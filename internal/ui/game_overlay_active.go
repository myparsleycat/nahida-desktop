package ui

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

const (
	gameOverlayOnScreenGroup   = ":on-screen:"
	gameOverlayActiveWindow    = 8
	gameOverlayRequestDuration = 3 * time.Second
)

type overlayConflict struct {
	kind     gamelink.OverrideKind
	hash     uint64
	mods     []mod.ModInfo
	iniPaths []string
}

type overlayActive struct {
	loaded   bool
	loading  bool
	snapshot *activeModsSnapshot
	resolvedActiveMods
}

func (o *GameOverlay) hasCapability(cap gamelink.Capability) bool {
	return o.linkFound && o.link.Status == gamelink.StatusConnected &&
		o.link.Info.Capabilities&cap != 0 && o.opts.Request != nil
}

func (o *GameOverlay) supportsActiveMods() bool {
	return o.hasCapability(gamelink.CapabilityActiveMods)
}

func (o *GameOverlay) isModActive(path string) bool {
	if len(o.active.modSet) == 0 {
		return false
	}
	return o.active.modSet[platform.PathFoldKey(path)]
}

type activeModsSnapshot struct {
	iniPaths  []string
	conflicts []gamelink.ActiveConflict
}

func snapshotActiveMods(reply gamelink.ActiveModsReply) *activeModsSnapshot {
	snapshot := &activeModsSnapshot{
		iniPaths: make([]string, 0, len(reply.Mods)), conflicts: slices.Clone(reply.Conflicts),
	}
	for _, item := range reply.Mods {
		snapshot.iniPaths = append(snapshot.iniPaths, item.IniPath)
	}
	slices.Sort(snapshot.iniPaths)
	slices.SortFunc(snapshot.conflicts, func(a, b gamelink.ActiveConflict) int {
		if order := cmp.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return cmp.Compare(a.Hash, b.Hash)
	})
	return snapshot
}

func (s *activeModsSnapshot) equal(other *activeModsSnapshot) bool {
	return s != nil && slices.Equal(s.iniPaths, other.iniPaths) &&
		slices.EqualFunc(s.conflicts, other.conflicts, func(a, b gamelink.ActiveConflict) bool {
			return a.Kind == b.Kind && a.Hash == b.Hash && slices.Equal(a.IniPaths, b.IniPaths)
		})
}

type resolvedActiveMods struct {
	mods      []mod.ModInfo
	modSet    map[string]bool
	conflicts []overlayConflict
}

func (o *GameOverlay) resolveActiveMods(
	ctx context.Context, importerFolder, modRoot string, reply gamelink.ActiveModsReply,
) (resolvedActiveMods, error) {
	out := resolvedActiveMods{modSet: map[string]bool{}}
	if modRoot == "" {
		return out, nil
	}

	logicalRoot, _ := gamelink.ImporterRelativePath(importerFolder, modRoot)
	var lookupErr error
	groupCache := map[string][]mod.ModInfo{}
	lookupMod := func(relIni string) (mod.ModInfo, bool) {
		absIni := resolveGameLinkModPath(importerFolder, modRoot, logicalRoot, relIni)
		if absIni == "" {
			return mod.ModInfo{}, false
		}
		dir := filepath.Dir(absIni)
		for current := dir; platform.SameOrChildPath(modRoot, current) && !platform.SamePathFold(modRoot, current); {
			parent := filepath.Dir(current)
			key := platform.PathFoldKey(parent)
			mods, cached := groupCache[key]
			if !cached {
				group, err := o.app.deps.Mod.GetMods(ctx, parent)
				if err == nil {
					mods = group.Mods
				} else if lookupErr == nil {
					lookupErr = fmt.Errorf("read mod folder %q: %w", parent, err)
				}
				groupCache[key] = mods
			}
			if info, ok := findModInfo(mods, current); ok {
				return info, true
			}
			if parent == current {
				break
			}
			current = parent
		}
		return mod.ModInfo{}, false
	}

	for _, item := range reply.Mods {
		info, ok := lookupMod(item.IniPath)
		if !ok {
			continue
		}
		key := platform.PathFoldKey(info.Path)
		if out.modSet[key] {
			continue
		}
		out.modSet[key] = true
		out.mods = append(out.mods, info)
	}

	for _, c := range reply.Conflicts {
		conflict := overlayConflict{kind: c.Kind, hash: c.Hash, iniPaths: c.IniPaths}
		seen := map[string]bool{}
		for _, relIni := range c.IniPaths {
			info, ok := lookupMod(relIni)
			if !ok {
				continue
			}
			key := platform.PathFoldKey(info.Path)
			if seen[key] {
				continue
			}
			seen[key] = true
			conflict.mods = append(conflict.mods, info)
		}
		if len(conflict.mods) >= 2 || len(conflict.iniPaths) >= 2 {
			out.conflicts = append(out.conflicts, conflict)
		}
	}
	return out, lookupErr
}

func resolveGameLinkModPath(importerFolder, modRoot, logicalRoot, path string) string {
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		if importerFolder == "" || !filepath.IsLocal(path) {
			return ""
		}
		path = filepath.Join(importerFolder, path)
	}
	if platform.SameOrChildPath(modRoot, path) {
		return filepath.Clean(path)
	}
	if logicalRoot == "" {
		return ""
	}
	relative, err := filepath.Rel(filepath.Join(importerFolder, logicalRoot), path)
	if err != nil || !filepath.IsLocal(relative) {
		return ""
	}
	return filepath.Join(modRoot, relative)
}

func (o *GameOverlay) onScreenSidebarButton() *fairy.El {
	if !o.supportsActiveMods() {
		return nil
	}
	t := kit.T()
	selected := o.mods.group == gameOverlayOnScreenGroup
	bg := fairy.Transparent
	if selected {
		bg = t.Accent
	}
	row := fairy.Row(
		fairy.Icon(lucide.Eye).Size(15, 15).Color(pick(selected, t.AccentForeground, t.Primary)).Shrink(0),
		fairy.Text(T("gameOverlay.active.title")).FontSize(13).LineHeight(18).Medium().Ellipsis().Grow(1).MinW(0),
	).PadXY(10, 7).Gap(8).Align(fairy.Center).Radius(6).Fill(bg).
		HoverFill(pick(selected, t.Accent, t.Accent.Alpha(0.6))).Cursor(fairy.CursorPointer).
		Focusable().Label(T("gameOverlay.active.title")).OnClick(func() {
		o.selectOnScreen()
	})
	if len(o.active.conflicts) > 0 {
		row.Child(kit.Badge(itoa(len(o.active.conflicts)), kit.Destructive, kit.Icon(lucide.TriangleAlert)))
	}
	if o.active.loaded {
		row.Child(kit.Badge(itoa(len(o.active.mods)), kit.Secondary))
	}
	return fairy.Box(row).PadEdges(6, 8, 2, 8).Shrink(0)
}

func (o *GameOverlay) selectOnScreen() {
	o.mods.group = gameOverlayOnScreenGroup
	o.mods.search = ""
	o.setDetail("")
	o.refreshLive()
}

func (o *GameOverlay) activeModsView() *fairy.El {
	t := kit.T()
	a := &o.active
	refreshLabel := T("gameOverlay.active.refresh")
	head := fairy.Row(
		fairy.Col(
			fairy.Text(T("gameOverlay.active.title")).FontSize(14).LineHeight(20).SemiBold(),
			fairy.Text(T("gameOverlay.active.description")).FontSize(12).LineHeight(16).Color(t.MutedForeground),
		).Gap(2).Grow(1).MinW(0),
		kit.IconButton(lucide.RefreshCw, o.activeModsChanged, kit.Ghost, kit.Small,
			kit.Tooltip(refreshLabel), kit.Disabled(a.loading)).Label(refreshLabel),
	).PadXY(14, 10).Gap(12).Align(fairy.Center).Shrink(0)

	if a.loading && !a.loaded {
		return fairy.Col(head, fairy.Box(kit.Spinner(20)).Grow(1).Center()).Color(t.Foreground)
	}

	body := fairy.Col().Gap(12).PadEdges(0, 14, 14, 14).ScrollY().Grow(1).MinH(0)
	if len(a.conflicts) > 0 {
		body.Child(o.conflictsSection(a.conflicts))
	}
	if len(a.mods) == 0 {
		if len(a.conflicts) == 0 {
			return fairy.Col(head, emptyState(T("gameOverlay.active.empty"))).Color(t.Foreground)
		}
		body.Child(fairy.Text(T("gameOverlay.active.empty")).FontSize(13).Color(t.MutedForeground))
	} else {
		list := fairy.Col().Gap(4)
		for _, info := range a.mods {
			list.Child(o.modRow(info))
		}
		body.Child(list)
	}
	return fairy.Col(head, body).Color(t.Foreground)
}

func (o *GameOverlay) conflictsSection(conflicts []overlayConflict) *fairy.El {
	t := kit.T()
	section := fairy.Col(
		fairy.Row(
			fairy.Icon(lucide.TriangleAlert).Size(15, 15).Color(t.Destructive).Shrink(0),
			fairy.Text(T("gameOverlay.active.conflictsTitle", "count", len(conflicts))).
				FontSize(13).LineHeight(18).SemiBold().Color(t.Destructive),
		).Gap(6).Align(fairy.Center),
	).Gap(8).Pad(10).Radius(8).Fill(t.Destructive.Alpha(0.08)).Border(1, t.Destructive.Alpha(0.25))

	for _, c := range conflicts {
		kindLabel := "TextureOverride"
		if c.kind == gamelink.OverrideShader {
			kindLabel = "ShaderOverride"
		}
		card := fairy.Col(
			fairy.Row(
				kit.Badge(kindLabel, kit.Outline),
				fairy.Text(fmt.Sprintf("0x%08x", c.hash)).Font(monoFont).FontSize(12).Color(t.MutedForeground),
			).Gap(6).Align(fairy.Center),
		).Gap(6).Pad(8).Radius(6).Fill(t.Popover.Alpha(0.7))

		if len(c.mods) > 0 {
			for _, info := range c.mods {
				modInfo := info
				busy := o.app.modOperations.toggling[modInfo.Path] != ""
				actionLabel := T("gameOverlay.active.disableMod")
				actionVariant := kit.Destructive
				if !modInfo.IsEnabled {
					actionLabel = T("gameOverlay.active.enableMod")
					actionVariant = kit.Ghost
				}
				card.Child(fairy.Row(
					fairy.Text(modInfo.Name).FontSize(12).LineHeight(16).Medium().Ellipsis().Grow(1).MinW(0),
					kit.Button(actionLabel, func() { o.toggleMod(modInfo, false) },
						actionVariant, kit.Small, kit.Disabled(busy)),
				).Gap(8).Align(fairy.Center))
			}
		} else {
			for _, p := range c.iniPaths {
				card.Child(fairy.Text(p).Font(monoFont).FontSize(11).Color(t.MutedForeground).Wrap())
			}
		}
		section.Child(card)
	}
	return section
}
