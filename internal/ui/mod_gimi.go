package ui

import (
	"context"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/tools"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
	glossmask "nahida.live/desktop/internal/tools/gloss_mask"
	lightmapblend "nahida.live/desktop/internal/tools/lightmap_blend"
	normalmap "nahida.live/desktop/internal/tools/normal_map"
	stfixlink "nahida.live/desktop/internal/tools/stfix_link"
)

const gimiPrefix = "page.tools.gimi."

// gimiErrors are the messages of the errors the Genshin Impact tools report for a user to act on.
var gimiErrors = map[string]string{
	gimifx.ErrorNotGIMI:          gimiPrefix + "error.not_gimi",
	gimifx.ErrorStale:            gimiPrefix + "error.stale",
	gimifx.ErrorInvalid:          gimiPrefix + "error.invalid",
	normalmap.ErrorNoDiffuse:     gimiPrefix + "error.no_diffuse",
	stfixlink.ErrorUnusual:       gimiPrefix + "error.unusual",
	lightmapblend.ErrorEmptyMask: gimiPrefix + "error.empty_mask",
	lightmapblend.ErrorMask:      gimiPrefix + "error.mask",
	lightmapblend.ErrorTexture:   gimiPrefix + "error.texture",
	glossmask.ErrorMesh:          gimiPrefix + "error.mesh",
	glossmask.ErrorEmpty:         gimiPrefix + "error.empty_area",
}

func gimiError(err error) string {
	message := err.Error()
	for code, key := range gimiErrors {
		if strings.Contains(message, code) {
			return T(key)
		}
	}
	return message
}

// gimiTool is one Genshin Impact tool in the shared dialog. Its state belongs to the UI thread.
type gimiTool interface {
	// name is the tool's part of the text keys and of the operations in the log.
	name() string
	// inspect reads the mod in the background and returns what shows the result.
	inspect(ctx context.Context, t *tools.Tools, modPath string) (show func(), err error)
	empty() bool
	dirty() bool
	body(s *Shell, d *gimiDraft) *fairy.El
	actions(s *Shell, d *gimiDraft) []*fairy.El
	// runtime is the state of the shader mod the tool installs, or empty.
	runtime() string
}

// gimiDraft is a Genshin Impact tool open for one mod.
type gimiDraft struct {
	modPath, modName string
	tool             gimiTool
	loading, loaded  bool
	busy             bool
	err              error
	cancel           context.CancelFunc
}

type gimiPartID struct{ path, part string }

func (s *Shell) isGimiGame() bool {
	game := s.gameConfig()
	return game != nil && strings.EqualFold(deref(game.Importer), gimifx.Importer)
}

func (s *Shell) gimiToolItems(path, name string) []kit.MenuItem {
	open := func(tool func() gimiTool) func() { return func() { s.openGimiTool(path, name, tool()) } }
	return []kit.MenuItem{
		{
			Label: T("page.tools.gloss_mask.title"), Icon: lucide.Sparkle,
			OnClick: func() { s.openGlossMask(path, name) },
		},
		{
			Label: T("page.tools.normal_map.title"), Icon: lucide.Shirt,
			OnClick: open(func() gimiTool { return newNormalMapTool() }),
		},
		{
			Label: T(outlineTintPrefix + "title"), Icon: lucide.Palette,
			OnClick: open(func() gimiTool { return &outlineTintTool{} }),
		},
		{
			Label: T("page.tools.lightmap_blend.title"), Icon: lucide.Blend,
			OnClick: open(func() gimiTool { return newLightmapBlendTool() }),
		},
		{
			Label: T("page.tools.stfix_link.title"), Icon: lucide.Layers2,
			OnClick: open(func() gimiTool { return &stfixLinkTool{} }),
		},
		{
			Label: T("page.tools.mipmaps.title"), Icon: lucide.Image,
			OnClick: open(func() gimiTool { return &mipmapTool{} }),
		},
		{
			Label: T("page.tools.face_hash.title"), Icon: lucide.Smile,
			OnClick: open(func() gimiTool { return &faceHashTool{} }),
		},
	}
}

func (s *Shell) openGimiTool(path, name string, tool gimiTool) {
	d := &gimiDraft{modPath: path, modName: name, tool: tool}
	s.mods.gimi = d
	s.inspectGimi(d)
}

func (s *Shell) inspectGimi(d *gimiDraft) {
	d.loading = true
	s.background(func(ctx context.Context) {
		show, err := d.tool.inspect(ctx, s.deps.Tools, d.modPath)
		fairy.Go(func() {
			d.loading = false
			if err != nil {
				s.modError(err, d.tool.name()+"-inspect", map[string]any{"path": d.modPath})
				d.err = err
				return
			}
			d.err, d.loaded = nil, true
			show()
		})
	})
}

// runGimi changes the mod in the background and shows the result. done is the message of a success.
func (s *Shell) runGimi(d *gimiDraft, operation, done string,
	change func(ctx context.Context, t *tools.Tools) (show func(), err error),
) {
	if d.busy || d.loading {
		return
	}
	d.busy = true
	s.background(func(ctx context.Context) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		fairy.Go(func() { d.cancel = cancel })
		show, err := change(ctx, s.deps.Tools)
		fairy.Go(func() {
			d.busy, d.cancel = false, nil
			if err != nil {
				if !infra.IsCancellationError(err) {
					s.modError(err, d.tool.name()+"-"+operation, map[string]any{"path": d.modPath})
					s.toasts.Show(kit.ToastError, gimiError(err), "")
				}
				s.inspectGimi(d)
				return
			}
			show()
			s.toasts.Show(kit.ToastSuccess, done, "")
		})
	})
}

func (s *Shell) requestCloseGimi() {
	d := s.mods.gimi
	if d == nil || d.busy {
		return
	}
	s.mods.gimi = nil
}

func (s *Shell) gimiDialog(cx *fairy.Cx) {
	d := s.mods.gimi
	if d == nil {
		return
	}
	t := kit.T()
	prefix := "page.tools." + d.tool.name() + "."
	body := fairy.Col(
		fairy.Text(d.modName).FontSize(14).Color(t.MutedForeground).Ellipsis(),
	).Gap(16)
	actions := []*fairy.El{kit.Button(T("g.close"), s.requestCloseGimi, kit.Ghost, kit.Disabled(d.busy))}
	if d.busy && d.cancel != nil {
		actions[0] = kit.Button(T("g.cancel"), d.cancel, kit.Ghost)
	}
	switch {
	case d.err != nil:
		body.Child(xxmiAlert(lucide.TriangleAlert, true, "", gimiError(d.err)))
	case !d.loaded:
		body.Child(gimiLoading("mod.gimi.loading"))
	case d.tool.empty():
		body.Child(fairy.Text(T(prefix + "empty")).FontSize(14).Wrap())
	default:
		body.Child(d.tool.body(s, d))
		if state := d.tool.runtime(); state != "" && state != modruntime.StateCurrent &&
			state != modruntime.StateForeign {
			body.Child(liquidHint(T(gimiPrefix + "install")))
		}
		actions = append(actions, d.tool.actions(s, d)...)
	}
	width := float32(672)
	if wide, ok := d.tool.(interface{ width() float32 }); ok {
		width = wide.width()
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:           T(prefix + "title"),
		Description:     T(prefix + "description"),
		Body:            body,
		Width:           width,
		Actions:         actions,
		OnClose:         s.requestCloseGimi,
		HideCloseButton: d.busy,
		Key:             "mod.gimi." + d.tool.name(),
	})
}

func gimiLoading(id string) *fairy.El {
	t := kit.T()
	return fairy.Box(kit.LatticeStatus(kit.LatticeStatusProps{
		ID: id, Status: kit.LatticeScanning, Label: T("g.loading"), Grid: 4, Color: t.MutedForeground,
		Size: 16, FontSize: 14,
	}).Color(t.MutedForeground)).PadXY(0, 24).Center()
}

// gimiRow is a selectable row with a title and a detail line. onFocus is nil for a row that only has its check box.
func gimiRow(checked, disabled, focused bool, title, detail, status string, onCheck func(bool), onFocus func(),
) *fairy.El {
	t := kit.T()
	text := fairy.Col(fairy.Text(title).FontSize(14).Medium().Ellipsis().TooltipWhenTruncated()).
		Gap(2).Grow(1).MinW(0)
	if detail != "" {
		text.Child(fairy.Text(detail).FontSize(12).Color(t.MutedForeground).Ellipsis().TooltipWhenTruncated())
	}
	row := fairy.Row(kit.Checkbox(checked, onCheck, kit.Disabled(disabled)).Label(title).Shrink(0), text).
		Gap(8).Align(fairy.Center).PadXY(12, 8).Radius(6).HoverFill(hoverFill(t)).Animate(motion.Fast)
	if status != "" {
		row.Child(fairy.Text(status).FontSize(12).Color(t.MutedForeground).Shrink(0))
	}
	if focused {
		row.Fill(t.Muted)
	}
	switch {
	case onFocus != nil:
		row.Cursor(fairy.CursorPointer).OnClick(onFocus)
	case !disabled:
		row.Cursor(fairy.CursorPointer).OnClick(func() { onCheck(!checked) })
	}
	return row
}

func gimiPartDetail(part gimifx.PartInfo) string {
	detail := []string{part.Section}
	if part.Condition != "" {
		detail = append(detail, part.Condition)
	}
	return strings.Join(append(detail, T(gimiPrefix+"line", "line", part.Line)), " · ")
}
