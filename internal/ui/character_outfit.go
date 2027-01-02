package ui

import (
	"embed"
	"path"
	"slices"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/mod/character"
)

//go:embed assets/character_outfits
var characterOutfits embed.FS

type outfitPickerState struct {
	open      bool
	width     float32
	query     string
	highlight int
	byPointer bool
	scroll    bool
}

func (s *App) characterCombobox(
	cx *fairy.Cx,
	key, game, selected string,
	onChange func(string),
	disabled bool,
	label, placeholder string,
) *fairy.El {
	key += "." + game
	items, hasOutfits := s.cachedCharacterItems(game)
	options := []kit.Option{kit.Disabled(disabled), kit.Label(label), kit.Placeholder(placeholder)}
	if !hasOutfits {
		return kit.Combobox(key, selected, items, onChange, options...).MinW(0)
	}

	state := fairy.Local[outfitPickerState]("character-outfit:" + key)
	var selectedLabel string
	if index := slices.IndexFunc(items, func(item kit.Item) bool { return item.Value == selected }); index >= 0 {
		selectedLabel = items[index].Label
	}
	trigger := kit.SelectTrigger(selectedLabel, options...).Key(key).Role(fairy.RoleComboBox).MinW(0).
		OnLayout(func(width, _ float32) bool {
			changed := state.width != width
			state.width = width
			return changed
		})
	if disabled {
		state.open = false
		return trigger
	}

	close := func() { state.open = false }
	open := func() {
		state.open, state.query, state.highlight, state.byPointer, state.scroll = true, "", 0, false, true
	}
	choose := func(index int) {
		close()
		if value := items[index].Value; value != selected {
			onChange(value)
		}
	}
	query := strings.ToLower(strings.TrimSpace(state.query))
	if query != "" {
		filtered := make([]kit.Item, 0, len(items))
		for _, item := range items {
			if strings.Contains(strings.ToLower(item.Label), query) ||
				strings.Contains(strings.ToLower(item.Description), query) {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	state.highlight = min(state.highlight, len(items)-1)
	window := fairy.CurrentWindow()
	rowKey := func(index int) string { return key + ".row." + items[index].Value }
	keys := func(event keyboard.KeyEvent) bool {
		if !state.open {
			if event.Is(keyboard.KeyDown, 0) || event.Is(keyboard.KeySpace, 0) || event.Is(keyboard.KeyEnter, 0) {
				open()
				return true
			}
			return false
		}
		switch {
		case event.Is(keyboard.KeyDown, 0):
			state.highlight = min(state.highlight+1, len(items)-1)
		case event.Is(keyboard.KeyUp, 0):
			if state.highlight < 0 {
				state.highlight = len(items) - 1
			} else {
				state.highlight = max(state.highlight-1, 0)
			}
		case event.Is(keyboard.KeyEnter, 0):
			if state.highlight >= 0 {
				choose(state.highlight)
			}
			return true
		case event.Is(keyboard.KeyEscape, 0):
			close()
			return true
		default:
			return false
		}
		state.byPointer = false
		if state.highlight >= 0 {
			window.ScrollIntoView(rowKey(state.highlight))
		}
		return true
	}
	trigger.OnClick(func() {
		if state.open {
			close()
		} else {
			open()
		}
	}).OnKey(keys).Expanded(state.open)
	if !state.open {
		return trigger
	}

	theme := kit.T()
	input := fairy.Input(state.query, func(query string) {
		state.query, state.highlight, state.byPointer, state.scroll = query, 0, false, true
	}).Placeholder(kit.Messages.Search).PlaceholderColor(theme.MutedForeground).MinW(0).Grow(1).
		Label(kit.Messages.Search).AutoFocus().FocusReturn(key).OnInputKey(keys)
	if state.scroll && state.highlight >= 0 {
		window.ScrollIntoView(rowKey(state.highlight))
	}
	state.scroll = false
	search := kit.FieldBox(fairy.Row(fairy.Icon(lucide.Search).Size(16, 16).Color(theme.MutedForeground), input).
		Gap(8).Align(fairy.Center).H(32).Shrink(0).PadXY(10, 0).Margin(4).FocusWithin(), kit.Ghost)
	list := fairy.Col().Key(key + ".list").Pad(4).MaxH(240).MinW(0).ScrollY().Role(fairy.RoleList)
	for i, item := range items {
		mark := fairy.Box().Size(16, 16)
		if item.Value == selected {
			mark = fairy.Icon(lucide.Check).Size(16, 16)
		}
		row := fairy.Row(fairy.Text(item.Label).Grow(1).MinW(0).Ellipsis().TooltipWhenTruncated(), mark.Shrink(0)).
			Key(rowKey(i)).Label(item.Label).Role(fairy.RoleListItem).Selected(item.Value == selected).
			Align(fairy.Center).H(32).PadXY(8, 0).Gap(8).Radius(theme.RadiusMd()).Cursor(fairy.CursorPointer).
			OnClick(func() { choose(i) }).OnPointerMove(func(fairy.PointerEvent) bool {
			changed := state.highlight != i
			state.highlight, state.byPointer = i, true
			return changed
		}).OnHover(func(inside bool) bool {
			if !inside && state.byPointer && state.highlight == i {
				state.highlight = -1
				return true
			}
			return false
		})
		if state.highlight == i {
			row.Fill(theme.Foreground.Alpha(0.1)).ActiveDescendant()
		}
		list.Child(row)
	}
	if len(items) == 0 {
		list.Child(fairy.Text(kit.Messages.NoResults).Color(theme.MutedForeground).TextAlign(fairy.TextCenter).Pad(8))
	}
	panel := theme.Surface(fairy.Col(search, list), theme.Popover).Color(theme.PopoverForeground).
		W(state.width).Radius(theme.RadiusLg()).Ring(1, theme.Foreground.Alpha(0.1)).OnKey(keys)
	if state.highlight >= 0 {
		if entry, ok := character.Lookup(game, items[state.highlight].Value); ok && entry.Outfit {
			const gap, padding = 8, 4
			viewWidth, _ := cx.Size()
			// Leave room for the card on at least one side of the list, including the window margin.
			width := min(180, (viewWidth-state.width)/2-gap-2*padding-4)
			if width >= 80 {
				panel.Child(fairy.Box().Absolute().Inset(0).PassThrough().Role(fairy.RoleHidden).
					Popover(characterOutfitPreview(game, entry, width), fairy.PopoverOptions{
						Side: fairy.SideRight, Gap: gap, HideIfOverlap: true,
					}),
				)
			}
		}
	}
	return trigger.Popover(panel, fairy.PopoverOptions{OnDismiss: close})
}

func characterOutfitPreview(game string, entry character.Character, width float32) *fairy.El {
	height := width * 4 / 3
	file := characterOutfitPath(game, entry.ID)
	image := fairy.Images.Sized(file, width, height, fairy.FitContain, func() ([]byte, error) {
		return characterOutfits.ReadFile(file)
	})
	if image == nil {
		return nil
	}
	picture := fairy.ImageEl(image).Size(width, height).Fit(fairy.FitContain).
		Label(entry.Name(catalog.Language()))
	theme := kit.T()
	return theme.Surface(fairy.Box(picture).Pad(4), theme.Popover).
		Radius(theme.RadiusLg()).Ring(1, theme.Foreground.Alpha(0.1)).PassThroughTree()
}

func characterOutfitPath(game, id string) string {
	return path.Join("assets/character_outfits", strings.ToLower(game), id+".webp")
}
