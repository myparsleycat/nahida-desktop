package ui

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/xxmi"
)

const optiPrefix = "page.setting.xxmi.builtin.optiscaler."

type optiScalerEditor struct {
	key      string
	settings query[xxmi.OptiScalerProfile]
	status   query[optiscaler.Status]
	draft    *xxmi.OptiScalerSettings
}

func (e *optiScalerEditor) set(field xxmi.OptiScalerField, value string) {
	if e.draft == nil {
		e.draft = new(e.settings.value.Values)
	}
	e.draft[field] = value
	if field == xxmi.OptiFGInput && value == "nukems" {
		e.draft[xxmi.OptiFGOutput] = "nukems"
	}
	if *e.draft == e.settings.value.Values {
		e.draft = nil
	}
}

func (s *Shell) leaveOptiScaler(proceed func()) bool {
	e := s.xxmi.optiEditor
	if e == nil || e.draft == nil {
		return false
	}
	if s.xxmi.busy["optiscaler-save"] {
		return true
	}
	const prefix = "page.setting.xxmi.builtin."
	s.confirms.enqueue(
		Confirmation{
			Title:        T(prefix + "leaveTitle"),
			Description:  T(prefix + "leaveDescription"),
			ConfirmLabel: T(prefix + "leaveConfirm"),
			Danger:       true,
			OnResult: func(ok bool) {
				if ok {
					e.draft = nil
					proceed()
				}
			},
		},
	)
	return true
}

func (s *Shell) optiBusy() bool {
	return s.xxmi.busy["optiscaler-save"] || s.xxmi.busy["optiscaler-version"]
}

func optiError(err error) string {
	switch {
	case errors.Is(err, xxmi.ErrPluginConflict):
		return T(optiPrefix + "pluginConflict")
	case errors.Is(err, xxmi.ErrOptiScalerChanged):
		return T(optiPrefix + "changed")
	case strings.Contains(err.Error(), "XXMI_GAME_RUNNING"):
		return T(optiPrefix + "running")
	case strings.Contains(err.Error(), "OPTISCALER_CONFLICT"):
		return T(optiPrefix + "conflict")
	}
	return ""
}

func (s *Shell) optiVersionRows(e *optiScalerEditor, shared bool, override optiscaler.Selection) []*fairy.El {
	x := &s.xxmi
	service := s.deps.OptiScaler
	key := e.key
	id := "opti." + key
	q := &e.status
	if shared {
		q = &x.optiStatus
		id = "opti.shared"
	}
	inheriting := !shared && override == (optiscaler.Selection{})
	if inheriting {
		q = &x.optiStatus
	} else {
		fetchFresh(
			s,
			q,
			releaseMaxAge,
			func(ctx context.Context) (optiscaler.Status, error) { return service.Status(ctx, override, false) },
		)
	}
	status := q.value
	info := T(optiPrefix + "missing")
	display := func(version string) string {
		if build := status.Builds[version]; build != "" {
			return version + " · " + build
		}
		return version
	}
	if status.Active != "" {
		info = T(optiPrefix+"installed", "version", display(status.Active))
	}
	if status.Offline {
		info += "\n" + T(optiPrefix+"offline")
	}
	if q.err != nil {
		info = xxmiFailureMessage(q.err)
	} else if !q.loaded {
		info = T("g.loading")
	}
	busy := s.optiBusy() || q.loading
	const action = "optiscaler-version"
	change := func(sel optiscaler.Selection) {
		apply := func() {
			s.xxmiAction(action, func(ctx context.Context) error {
				if shared {
					return service.SetVersion(ctx, sel)
				}
				return s.deps.XXMI.SetOptiScalerVersion(ctx, key, sel)
			}, func() { s.refreshOpti(e) }, optiError)
		}
		if !s.leaveOptiScaler(apply) {
			apply()
		}
	}
	channels := []kit.Item{
		{Value: "stable", Label: T(optiPrefix + "stable")},
		{Value: "nightly", Label: T(optiPrefix + "nightly")},
	}
	current := string(status.Channel)
	hint := ""
	title := T(optiPrefix + "gameChannel")
	if shared {
		title = T(optiPrefix + "channel")
		hint = T(optiPrefix + "versionHint")
	} else {
		channels = append([]kit.Item{{Value: "shared", Label: T(optiPrefix + "inherit")}}, channels...)
		current = string(override.Channel)
		if inheriting {
			current = "shared"
			hint = info
		}
	}
	rows := []*fairy.El{selectRow(id+".channel", title, hint, current, channels, func(value string) {
		if value == "shared" {
			change(optiscaler.Selection{})
			return
		}
		change(optiscaler.Selection{Channel: optiscaler.Channel(value)})
	}, kit.Disabled(busy || shared && !q.loaded))}
	if inheriting {
		return rows
	}
	pin := status.Pinned
	if pin == "" {
		pin = followLatest
	}
	items := []kit.Item{{Value: followLatest, Label: T("page.setting.xxmi.builtin.latest")}}
	for _, v := range status.Versions {
		items = append(items, kit.Item{Value: v, Label: display(v)})
	}
	check := kit.Button(T(optiPrefix+"check"), func() {
		var result optiscaler.Status
		s.xxmiAction(action, func(ctx context.Context) error {
			var err error
			result, err = service.Status(ctx, override, true)
			return err
		}, func() { q.set(result) }, nil)
	}, kit.Small, kit.Ghost, kit.Disabled(busy))
	label := T("g.download")
	target := status.Pinned
	if target == "" {
		target = status.Latest
	}
	if status.Active != "" {
		label = T(optiPrefix + "update")
	}
	if target != "" && status.Active != target {
		label += " " + target
	}
	install := kit.Button(label, func() {
		s.xxmiAction(
			action,
			func(ctx context.Context) error { return service.Install(ctx, status.Selection) },
			q.invalidate,
			nil,
		)
	}, kit.Small, kit.Ghost, kit.Icon(lucide.Download), kit.Disabled(busy || target == "" || target == status.Active), kit.Loading(x.busy[action]))
	return append(rows, selectRow(id+".version", T(optiPrefix+"version"), "", pin, items, func(value string) {
		if value == followLatest {
			value = ""
		}
		change(optiscaler.Selection{Channel: status.Channel, Pinned: value})
	}, kit.Disabled(busy || !q.loaded)), settingRow(T(optiPrefix+"package"), info, fairy.Row(check, install).Gap(4).Align(fairy.Center)))
}

func (s *Shell) refreshOpti(e *optiScalerEditor) {
	s.xxmi.optiStatus.invalidate()
	keyed(s.xxmi.configs, e.key).invalidate()
	e.status.invalidate()
	e.settings.invalidate()
}

func (s *Shell) optiPlugins(e *optiScalerEditor, busy bool, values xxmi.OptiScalerSettings, installed bool) *fairy.El {
	profile := e.settings.value
	sel, plugins := profile.Selection, profile.Plugins
	nightly := sel.Channel == optiscaler.Nightly
	disabled := busy || e.draft != nil
	open := func(streamline bool) {
		s.xxmiAction("optiscaler-save", func(ctx context.Context) error {
			path, err := s.deps.XXMI.OptiScalerFolder(ctx, e.key, profile, streamline)
			if err != nil {
				return err
			}
			return s.deps.Platform.OpenPath(path)
		}, nil, optiError)
	}
	var rows []*fairy.El
	if installed {
		rows = append(rows, e.choice(values, busy, xxmi.OptiLoadASI, T(optiPrefix+"asiHint")))
		info := plugins.Path
		if len(plugins.Files) > 0 {
			names := slices.Clone(plugins.Files)
			slices.SortFunc(names, s.nameCompare())
			info += "\n" + strings.Join(names, ", ")
		}
		rows = append(
			rows,
			settingRow(
				T(optiPrefix+"pluginFolder"),
				info,
				kit.Button(
					T(optiPrefix+"folderOpen"),
					func() { open(false) },
					kit.Ghost,
					kit.Small,
					kit.Disabled(busy || !filepath.IsAbs(plugins.Path)),
				),
			),
		)
	}
	mfg := func(label string, install bool) *fairy.El {
		opts := kit.Ghost
		description := T(optiPrefix+"mfgConfirm", "game", e.key, "version", optiscaler.MFGVersion)
		if !install {
			opts = kit.Destructive
			description = T(optiPrefix+"mfgRemoveConfirm", "game", e.key)
		} else if !nightly {
			description = T(optiPrefix+"mfgSwitch") + "\n" + description
		}
		return kit.Button(label, func() {
			s.Confirm(
				Confirmation{
					Title:        "MFG Unlocker",
					Description:  description,
					ConfirmLabel: label,
					Danger:       !install,
					OnResult: func(ok bool) {
						if !ok {
							return
						}
						s.xxmiAction("optiscaler-save", func(ctx context.Context) error {
							return s.deps.XXMI.SetMFGUnlocker(ctx, e.key, profile, install)
						}, func() { s.refreshOpti(e) }, optiError)
					},
				},
			)
		}, opts, kit.Small, kit.Disabled(disabled))
	}
	description := T(optiPrefix + "mfgHint")
	var controls *fairy.El
	switch {
	case !nightly:
		description = T(optiPrefix + "mfgSwitch")
		controls = mfg(T(optiPrefix+"mfgNightly"), true)
	case plugins.Custom || plugins.ManualMFG:
		description = T(optiPrefix + "pluginConflict")
	case plugins.MFGIncomplete:
		description = T(optiPrefix + "mfgIncomplete")
		controls = fairy.Row(mfg(T(optiPrefix+"install"), true), mfg(T(optiPrefix+"remove"), false)).Gap(4)
	case plugins.MFGVersion != "":
		description = T(optiPrefix+"installed", "version", plugins.MFGVersion)
		buttons := fairy.Row().Gap(4)
		if plugins.Update {
			buttons.Child(mfg(T(optiPrefix+"update"), true))
		}
		buttons.Child(mfg(T(optiPrefix+"remove"), false))
		controls = buttons
	default:
		controls = mfg(T(optiPrefix+"install"), true)
	}
	rows = append(rows, settingRow("MFG Unlocker", description, controls))
	if nightly && values[xxmi.OptiFGOutput] == "dlssg" && values[xxmi.OptiFGInput] != "nvngxfg" {
		hint := T(optiPrefix + "streamlineHint")
		if len(plugins.MissingStreamline) > 0 {
			hint += "\n" + T(optiPrefix+"missingFiles", "files", strings.Join(plugins.MissingStreamline, ", "))
		}
		rows = append(
			rows,
			settingRow(
				"Streamline",
				hint,
				kit.Button(T(optiPrefix+"folderOpen"), func() { open(true) }, kit.Small, kit.Ghost, kit.Disabled(busy)),
			),
		)
	}
	return settingsGroup(T(optiPrefix+"plugins"), rows...)
}

func (s *Shell) optiScalerPage() *fairy.El {
	x := &s.xxmi

	if x.optiEditor == nil {
		key := importerKeys[0]
		if list := x.overview.value.Importers; len(list) > 0 {
			key = list[0].Key
		}
		x.optiEditor = &optiScalerEditor{key: key}
	}
	e := x.optiEditor
	key := e.key
	busy := s.optiBusy()
	cfg := s.importerConfig(key)
	hint := ""
	if (key == "WWMI" || key == "EFMI") && cfg.loaded && !cfg.value.SkipD3D11Switch {
		hint = T(optiPrefix + "renderer")
	}
	selector := selectRow("opti.game", T(optiPrefix+"game"), hint, key, plainItems(importerKeys...), func(key string) {
		selectGame := func() { x.optiEditor = &optiScalerEditor{key: key} }
		if !s.leaveOptiScaler(selectGame) {
			selectGame()
		}
	}, kit.Disabled(busy))
	common := settingsGroup("OptiScaler", s.optiVersionRows(e, true, optiscaler.Selection{})...)
	rows := []*fairy.El{selector}
	entry := findImporter(x.overview.value, key)
	running := entry != nil && entry.Running
	if cfg.current && !running {
		rows = append(rows, s.optiVersionRows(e, false, cfg.value.OptiScaler.Version)...)
	}
	groups := []*fairy.El{common, settingsGroup(T(optiPrefix+"settings"), rows...)}
	if running {
		return xxmiBody(append(groups, settingRow(T(optiPrefix+"running"), "", nil))...)
	}
	q := fetch(s, &e.settings, func(ctx context.Context) (xxmi.OptiScalerProfile, error) {
		return s.deps.XXMI.OptiScalerSettings(ctx, key)
	})
	refresh := func() { s.refreshOpti(e) }
	reload := kit.Button(T(optiPrefix+"reload"), func() {
		if !s.leaveOptiScaler(refresh) {
			refresh()
		}
	}, kit.Ghost, kit.Small, kit.Disabled(busy))
	if q.err != nil {
		return xxmiBody(append(groups, settingRow(xxmiFailureMessage(q.err), "", reload))...)
	}
	if cfg.err != nil {
		return xxmiBody(append(groups, settingRow(xxmiFailureMessage(cfg.err), "", nil))...)
	}
	if !q.current || !cfg.current {
		return xxmiBody(groups...)
	}
	status := &x.optiStatus
	if cfg.value.OptiScaler.Version != (optiscaler.Selection{}) {
		status = &e.status
	}
	if !status.current {
		return xxmiBody(groups...)
	}
	if status.value.Selection != q.value.Selection {
		return xxmiBody(append(groups, settingRow(T(optiPrefix+"changed"), "", reload))...)
	}
	if status.value.Active == "" {
		target := status.value.Pinned
		if target == "" {
			target = status.value.Latest
		}
		cta := reload
		if target != "" {
			sel := status.value.Selection
			cta = kit.Button(T("g.download")+" "+target, func() {
				s.xxmiAction(
					"optiscaler-version",
					func(ctx context.Context) error { return s.deps.OptiScaler.Install(ctx, sel) },
					func() { s.refreshOpti(e) },
					nil,
				)
			}, kit.Default, kit.Small, kit.Icon(lucide.Download), kit.Disabled(busy),
				kit.Loading(x.busy["optiscaler-version"]))
		}
		return xxmiBody(
			append(
				groups,
				settingRow(T(optiPrefix+"installFirst"), "", cta),
				s.optiPlugins(e, busy, q.value.Values, false),
			)...)
	}
	values := q.value.Values
	channel := q.value.Selection.Channel
	if e.draft != nil {
		values = *e.draft
	}
	save := func(open string) {
		before := q.value
		s.xxmiAction("optiscaler-save", func(ctx context.Context) error {
			path, err := s.deps.XXMI.SaveOptiScalerSettings(ctx, key, before, values)
			if err != nil {
				return err
			}
			if open == "" {
				return nil
			}
			if open == "folder" {
				path = filepath.Dir(path)
			}
			return s.deps.Platform.OpenPath(path)
		}, func() {
			e.draft = nil
			q.invalidate()
			if open == "" {
				s.toasts.Show(kit.ToastSuccess, T(optiPrefix+"saved"), "")
			}
		}, optiError)
	}
	reset := kit.Button(T(optiPrefix+"reset"), func() {
		for i := range values {
			field := xxmi.OptiScalerField(i)
			if field == xxmi.OptiLoadASI {
				e.set(field, "false")
				continue
			}
			if channel == optiscaler.Stable && field > xxmi.OptiXeCount {
				continue
			}
			e.set(field, "auto")
		}
	}, kit.Ghost, kit.Small, kit.Disabled(busy))
	valid := true
	for i, value := range values {
		if value != q.value.Values[i] && !xxmi.OptiScalerField(i).Valid(value, channel) {
			valid = false
		}
	}
	tools := fairy.Row(reload, reset).Gap(4).Wrap().Align(fairy.Center)
	for _, action := range []string{"folder", "file"} {
		tools.Child(
			kit.Button(
				T(optiPrefix+action),
				func() { save(action) },
				kit.Ghost,
				kit.Small,
				kit.Disabled(busy || e.draft != nil),
			),
		)
	}
	tools.Child(
		fairy.Spacer(),
		kit.Button(
			T("g.save"),
			func() { save("") },
			kit.Default,
			kit.Small,
			kit.Disabled(busy || e.draft == nil || !valid),
			kit.Loading(busy),
		),
	)
	groups = append(groups, tools, s.optiPlugins(e, busy, values, true))
	groups = append(groups, e.controls(values, busy)...)
	description := ""
	if !valid {
		description = T(optiPrefix + "invalid")
	}
	groups = append(
		groups,
		settingRow(
			T(optiPrefix+"saveHint"),
			description,
			kit.Button(
				T("g.save"),
				func() { save("") },
				kit.Default,
				kit.Disabled(busy || e.draft == nil || !valid),
				kit.Loading(busy),
			),
		),
	)
	body := xxmiBody(groups...)
	if e.draft == nil {
		return body
	}
	t := kit.T()
	host := fairy.Box(body).Grow(1).MinH(0).WFull()
	noticeText := T("page.setting.xxmi.builtin.unsavedChanges")
	if !valid {
		noticeText = T(optiPrefix + "invalid")
	}
	notice := fairy.Row(
		fairy.Text(noticeText).FontSize(12).LineHeight(16).Grow(1),
		kit.Button(T("g.revert"), func() { e.draft = nil }, kit.Ghost, kit.XS, kit.Disabled(busy)),
		kit.Button(T("g.save"), func() { save("") }, kit.Default, kit.XS,
			kit.Disabled(busy || !valid), kit.Loading(busy)),
	).PadXY(12, 6).Gap(8).Align(fairy.Center).Radius(6).Color(t.PopoverForeground).
		Border(1, t.Border).Shadow(0, 4, 6, -1, fairy.RGBA(0, 0, 0, 0.1)).
		Shadow(0, 2, 4, -2, fairy.RGBA(0, 0, 0, 0.1))
	t.Surface(notice, t.Popover)
	host.Child(
		fairy.Col(fairy.Col(notice).WFull().MaxW(672).PadXY(16, 0)).Left(0).Right(xxmiScrollGutter).Bottom(16).
			Align(fairy.Center),
	)
	return host
}

var optiLabels = map[string]string{
	"fsr21":       "FSR 2.1",
	"fsr22":       "FSR 2.2",
	"fsr31":       "FSR 3.1",
	"xess":        "XeSS",
	"dlss":        "DLSS",
	"fsr21_12":    "FSR 2.1 (DX12)",
	"fsr22_12":    "FSR 2.2 (DX12)",
	"fsr31_12":    "FSR 3.1 / 4 (DX12)",
	"xess_12":     "XeSS (DX12)",
	"dlssg":       "DLSSG",
	"nukems":      "Nukem’s",
	"fsrfg":       "FSR FG",
	"upscaler":    "OptiFG",
	"fsrfg30":     "FSR 3.0 FG",
	"xefg":        "XeFG",
	"ffx":         "FFX",
	"ffx_12":      "FFX (DX12)",
	"nvngxfg":     "NvngxFG",
	"flipmeter":   "Flip Meter",
	"mfgunlocker": "MFG Unlocker",
	"arturs":      "Artur’s",
}

func (e *optiScalerEditor) choice(
	values xxmi.OptiScalerSettings,
	busy bool,
	field xxmi.OptiScalerField,
	description string,
) *fairy.El {
	channel := e.settings.value.Selection.Channel
	prefix := "opti." + e.key + "."
	value := values[field]
	plugins := e.settings.value.Plugins
	missing := plugins.MFGVersion == "" && !plugins.ManualMFG
	items := []kit.Item{{Value: "auto", Label: T(optiPrefix + "auto")}}
	for _, code := range field.Choices(channel) {
		label := optiLabels[code]
		switch code {
		case "1", "2", "3", "4", "5":
			count, _ := strconv.Atoi(code)
			label = strconv.Itoa(count+1) + "×"
		case "fsr31":
			if field == xxmi.OptiDX12 {
				label = "FSR 3.1 / 4"
			}
		case "true":
			label = T(optiPrefix + "on")
		case "false", "nofg", "0":
			label = T(optiPrefix + "off")
		case "none":
			label = T(optiPrefix + "noneDLSSG")
		}
		requiresPlugin := field == xxmi.OptiXeCount && (code == "4" || code == "5") || code == "mfgunlocker"
		items = append(items, kit.Item{Value: code, Label: label, Disabled: requiresPlugin && missing})
	}
	if !field.Valid(value, channel) {
		items = append(items, kit.Item{Value: value, Label: value, Disabled: true})
	}
	locked := false
	if channel == optiscaler.Stable && field == xxmi.OptiFGOutput && values[xxmi.OptiFGInput] == "nukems" {
		value = "nukems"
		locked = true
	} else if channel == optiscaler.Nightly && field == xxmi.OptiFGOutput && values[xxmi.OptiFGInput] == "nvngxfg" {
		value = "nofg"
		locked = true
	}
	return selectRow(
		prefix+field.Key(),
		T(optiPrefix+field.Key()),
		description,
		value,
		items,
		func(v string) { e.set(field, v) },
		kit.Disabled(busy || locked),
	)
}

func (e *optiScalerEditor) controls(values xxmi.OptiScalerSettings, busy bool) []*fairy.El {
	channel := e.settings.value.Selection.Channel
	prefix := "opti." + e.key + "."
	choice := func(field xxmi.OptiScalerField, description string) *fairy.El {
		return e.choice(values, busy, field, description)
	}
	sharp := values[xxmi.OptiSharpness]
	strength, err := strconv.ParseFloat(sharp, 64)
	if err != nil || !xxmi.OptiSharpness.Valid(sharp, channel) {
		strength = 0.3
	}
	if sharp == "auto" {
		sharp = T(optiPrefix + "auto")
	}
	slider := kit.Slider(
		strength,
		0,
		1.3,
		0.01,
		func(n float64) { e.set(xxmi.OptiSharpness, strconv.FormatFloat(n, 'f', 2, 64)) },
		kit.Label(T(optiPrefix+"Sharpness")),
		kit.Disabled(busy || values[xxmi.OptiOverrideSharpness] != "true"),
	)
	fps := values[xxmi.OptiFPSLimit]
	if fps == "auto" {
		fps = ""
	}
	limit := kit.TextField(fps, func(value string) {
		if value == "" {
			value = "auto"
		}
		e.set(xxmi.OptiFPSLimit, value)
	}, kit.Placeholder(T(optiPrefix+"auto")), kit.Label(T(optiPrefix+"limit")), kit.Disabled(busy)).W(112).Grow(0).Key(prefix + "fps")
	overlay := []*fairy.El{choice(xxmi.OptiOverlay, T(optiPrefix+"overlayHint")), choice(xxmi.OptiShowFPS, "")}
	for _, shortcut := range []struct {
		field    xxmi.OptiScalerField
		fallback keyboard.Key
	}{
		{xxmi.OptiMenuKey, keyboard.KeyInsert}, {xxmi.OptiFPSKey, keyboard.KeyPageUp}, {xxmi.OptiCycleKey, keyboard.KeyPageDown}, {xxmi.OptiFGKey, keyboard.KeyEnd},
	} {
		field := shortcut.field
		label := T(optiPrefix + field.Key())
		v := values[field]
		key := shortcut.fallback
		hint := T(optiPrefix + "auto")
		if v != "auto" {
			n, err := strconv.ParseUint(v, 0, 8)
			hint = ""
			if err != nil {
				hint = v
			}
			if v == "-1" {
				hint = T(optiPrefix + "off")
			}
			key = keyboard.Key(n)
		}
		recorder := kit.ShortcutRecorder(prefix+field.Key(), keyboard.Chord{Key: key}, func(c keyboard.Chord) error {
			if c.Mods != 0 {
				return errors.New(T(optiPrefix + "singleKey"))
			}
			code := "-1"
			if c.Key != 0 {
				code = strconv.Itoa(int(c.Key))
			}
			e.set(field, code)
			return nil
		}, kit.AllowUnmodified, kit.Label(label), kit.Disabled(busy))
		overlay = append(overlay, settingRow(label, hint, recorder))
	}
	generation := []*fairy.El{
		choice(xxmi.OptiFrameGen, ""),
		choice(xxmi.OptiFGInput, ""),
		choice(xxmi.OptiFGOutput, ""),
	}
	output := values[xxmi.OptiFGOutput]
	if channel == optiscaler.Nightly &&
		(output == "dlssg" || output == "flipmeter" || values[xxmi.OptiFGInput] == "nvngxfg") {
		generation = append(generation, choice(xxmi.OptiProvider, T(optiPrefix+"providerHint")))
	}
	if field, ok := values.Multiplier(channel); ok {
		hint := T(optiPrefix + "ratioHint")
		if channel == optiscaler.Nightly && values[xxmi.OptiFGInput] == "dlssg" && values[xxmi.OptiFrameGen] == "auto" {
			hint = T(optiPrefix + "followGameHint")
		}
		generation = append(generation, choice(field, hint))
	}
	return []*fairy.El{
		settingsGroup(
			T(optiPrefix+"upscaling"),
			choice(xxmi.OptiDX11, ""),
			choice(xxmi.OptiDX12, ""),
			choice(xxmi.OptiVulkan, ""),
		),
		settingsGroup(T(optiPrefix+"generation"), generation...),
		settingsGroup(
			T(optiPrefix+"quality"),
			choice(xxmi.OptiOverrideSharpness, ""),
			settingRow(
				T(optiPrefix+"Sharpness"),
				sharp,
				fairy.Box(slider).W(200),
			),
			settingRow(T(optiPrefix+"limit"), T(optiPrefix+"limitHint"), limit),
		),
		settingsGroup(T(optiPrefix+"overlay"), overlay...),
	}
}
