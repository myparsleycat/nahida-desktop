package ui

import (
	"context"
	"errors"
	"path/filepath"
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
	settings query[xxmi.OptiScalerSettings]
	draft    *xxmi.OptiScalerSettings
}

func (e *optiScalerEditor) set(field xxmi.OptiScalerField, value string) {
	if e.draft == nil {
		e.draft = new(e.settings.value)
	}
	e.draft[field] = value
	if field == xxmi.OptiFGInput && value == "nukems" {
		e.draft[xxmi.OptiFGOutput] = "nukems"
	}
	if *e.draft == e.settings.value {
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
	s.Confirm(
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

func (s *Shell) optiScalerBinary() *fairy.El {
	x := &s.xxmi
	service := s.deps.OptiScaler
	q := fetchFresh(
		s,
		&x.optiStatus,
		releaseMaxAge,
		func(ctx context.Context) (optiscaler.Status, error) { return service.Status(ctx, false) },
	)
	status := q.value
	info := T(optiPrefix + "missing")
	if status.Active != "" {
		info = T(optiPrefix+"installed", "version", status.Active)
	}
	if status.Offline {
		info += "\n" + T(optiPrefix+"offline")
	}
	if q.err != nil {
		info = xxmiFailureMessage(q.err)
	} else if !q.loaded {
		info = T("g.loading")
	}
	pin := status.Pinned
	if pin == "" {
		pin = followLatest
	}
	items := []kit.Item{{Value: followLatest, Label: T("page.setting.xxmi.builtin.latest")}}
	for _, v := range status.Versions {
		items = append(items, kit.Item{Value: v, Label: v})
	}
	const action = "optiscaler-version"
	busy := x.busy[action] || q.loading
	check := kit.Button(T(optiPrefix+"check"), func() {
		var result optiscaler.Status
		s.xxmiAction(action, func(ctx context.Context) error {
			var err error
			result, err = service.Status(ctx, true)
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
	install := kit.Button(
		label,
		func() { s.xxmiAction(action, service.Install, q.invalidate, nil) },
		kit.Small,
		kit.Ghost,
		kit.Icon(lucide.Download),
		kit.Disabled(busy || target == "" || target == status.Active),
		kit.Loading(x.busy[action]),
	)
	return settingsGroup("OptiScaler",
		settingRow(T(optiPrefix+"package"), info, fairy.Row(check, install).Gap(4).Align(fairy.Center)),
		selectRow("opti.version", T(optiPrefix+"version"), T(optiPrefix+"versionHint"), pin, items, func(value string) {
			if value == followLatest {
				value = ""
			}
			s.xxmiAction(
				action,
				func(ctx context.Context) error { return service.SetVersion(ctx, value) },
				q.invalidate,
				nil,
			)
		}, kit.Disabled(busy || !q.loaded)))
}

func (s *Shell) optiScalerPage() *fairy.El {
	x := &s.xxmi
	binary := s.optiScalerBinary()
	if x.optiEditor == nil {
		key := importerKeys[0]
		if list := x.overview.value.Importers; len(list) > 0 {
			key = list[0].Key
		}
		x.optiEditor = &optiScalerEditor{key: key}
	}
	e := x.optiEditor
	key := e.key
	busy := x.busy["optiscaler-save"]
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
	groups := []*fairy.El{binary, settingsGroup(T(optiPrefix+"settings"), selector)}
	if entry := findImporter(x.overview.value, key); entry != nil && entry.Running {
		return xxmiBody(append(groups, settingRow(T(optiPrefix+"running"), "", nil))...)
	}
	q := fetch(s, &e.settings, func(ctx context.Context) (xxmi.OptiScalerSettings, error) {
		return s.deps.XXMI.OptiScalerSettings(ctx, key)
	})
	reload := kit.Button(T(optiPrefix+"reload"), func() {
		if !s.leaveOptiScaler(q.invalidate) {
			q.invalidate()
		}
	}, kit.Ghost, kit.Small, kit.Disabled(busy))
	if q.err != nil {
		return xxmiBody(append(groups, settingRow(xxmiFailureMessage(q.err), "", reload))...)
	}
	if !q.current || !x.optiStatus.loaded {
		return xxmiBody(groups...)
	}
	if x.optiStatus.value.Active == "" {
		return xxmiBody(append(groups, settingRow(T(optiPrefix+"installFirst"), "", nil))...)
	}
	values := q.value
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
		}, func() { e.draft = nil; q.invalidate() }, func(err error) string {
			switch {
			case errors.Is(err, xxmi.ErrOptiScalerChanged):
				return T(optiPrefix + "changed")
			case strings.Contains(err.Error(), "XXMI_GAME_RUNNING"):
				return T(optiPrefix + "running")
			case strings.Contains(err.Error(), "OPTISCALER_CONFLICT"):
				return T(optiPrefix + "conflict")
			}
			return ""
		})
	}
	reset := kit.Button(T(optiPrefix+"reset"), func() {
		for i := range values {
			e.set(xxmi.OptiScalerField(i), "auto")
		}
	}, kit.Ghost, kit.Small, kit.Disabled(busy))
	tools := fairy.Row(reload, reset).Gap(4).Wrap()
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
	groups = append(groups, tools)
	groups = append(groups, e.controls(values, busy)...)
	valid := true
	for i, value := range values {
		if value != q.value[i] && !xxmi.OptiScalerField(i).Valid(value) {
			valid = false
		}
	}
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
				kit.Disabled(e.draft == nil || !valid),
				kit.Loading(busy),
			),
		),
	)
	return xxmiBody(groups...)
}

var optiLabels = map[string]string{
	"fsr21":    "FSR 2.1",
	"fsr22":    "FSR 2.2",
	"fsr31":    "FSR 3.1",
	"xess":     "XeSS",
	"dlss":     "DLSS",
	"fsr21_12": "FSR 2.1 (DX12)",
	"fsr22_12": "FSR 2.2 (DX12)",
	"fsr31_12": "FSR 3.1 / 4 (DX12)",
	"xess_12":  "XeSS (DX12)",
	"dlssg":    "DLSSG",
	"nukems":   "Nukem’s",
	"fsrfg":    "FSR FG",
	"upscaler": "OptiFG",
	"fsrfg30":  "FSR 3.0 FG",
	"xefg":     "XeFG",
}

func (e *optiScalerEditor) controls(values xxmi.OptiScalerSettings, busy bool) []*fairy.El {
	prefix := "opti." + e.key + "."
	choice := func(field xxmi.OptiScalerField, description string) *fairy.El {
		value := values[field]
		items := []kit.Item{{Value: "auto", Label: T(optiPrefix + "auto")}}
		for _, code := range field.Choices() {
			label := optiLabels[code]
			switch code {
			case "fsr31":
				if field == xxmi.OptiDX12 {
					label = "FSR 3.1 / 4"
				}
			case "true":
				label = T(optiPrefix + "on")
			case "false", "nofg":
				label = T(optiPrefix + "off")
			}
			items = append(items, kit.Item{Value: code, Label: label})
		}
		if !field.Valid(value) {
			items = append(items, kit.Item{Value: value, Label: value, Disabled: true})
		}
		locked := field == xxmi.OptiFGOutput && values[xxmi.OptiFGInput] == "nukems"
		if locked {
			value = "nukems"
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
	sharp := values[xxmi.OptiSharpness]
	strength, err := strconv.ParseFloat(sharp, 64)
	if err != nil || !xxmi.OptiSharpness.Valid(sharp) {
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
	return []*fairy.El{
		settingsGroup(
			T(optiPrefix+"upscaling"),
			choice(xxmi.OptiDX11, ""),
			choice(xxmi.OptiDX12, ""),
			choice(xxmi.OptiVulkan, ""),
		),
		settingsGroup(
			T(optiPrefix+"generation"),
			choice(xxmi.OptiFrameGen, ""),
			choice(xxmi.OptiFGInput, ""),
			choice(xxmi.OptiFGOutput, ""),
		),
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
