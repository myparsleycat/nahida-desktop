package xxmi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/platform"
)

const (
	optiINI         = "OptiScaler.ini"
	optiModule      = "OptiScaler.dll"
	fakeNVAPIModule = "fakenvapi.dll"
	fakeNVAPIINI    = "fakenvapi.ini"
)

var ErrOptiScalerChanged = errors.New("OPTISCALER_SETTINGS_CHANGED")

type OptiScalerField int

const (
	OptiDX11 OptiScalerField = iota
	OptiDX12
	OptiVulkan
	OptiFrameGen
	OptiFGInput
	OptiFGOutput
	OptiOverrideSharpness
	OptiSharpness
	OptiFPSLimit
	OptiOverlay
	OptiShowFPS
	OptiMenuKey
	OptiFPSKey
	OptiCycleKey
	OptiFGKey
	OptiLoadASI
	OptiXeCount
	OptiDLSSCount
	OptiFlipCount
	OptiProvider
	OptiXeOverride
	OptiDLSSOverride
)

var optiFields = [...]struct {
	section, key string
	choices      []string
}{
	OptiDX11: {
		"Upscalers",
		"Dx11Upscaler",
		[]string{"fsr22", "fsr31", "xess", "xess_12", "fsr21_12", "fsr22_12", "fsr31_12", "dlss"},
	},
	OptiDX12: {"Upscalers", "Dx12Upscaler", []string{"xess", "fsr21", "fsr22", "fsr31", "dlss"}},
	OptiVulkan: {
		"Upscalers",
		"VulkanUpscaler",
		[]string{"fsr21", "fsr22", "fsr31", "xess", "fsr21_12", "fsr31_12", "dlss"},
	},
	OptiFrameGen:          {"FrameGen", "Enabled", []string{"true", "false"}},
	OptiFGInput:           {"FrameGen", "FGInput", []string{"nofg", "dlssg", "nukems", "fsrfg", "upscaler", "fsrfg30"}},
	OptiFGOutput:          {"FrameGen", "FGOutput", []string{"nofg", "fsrfg", "xefg", "nukems"}},
	OptiOverrideSharpness: {"Sharpness", "OverrideSharpness", []string{"true", "false"}},
	OptiSharpness:         {"Sharpness", "Sharpness", nil},
	OptiFPSLimit:          {"Framerate", "FramerateLimit", nil},
	OptiOverlay:           {"Menu", "OverlayMenu", []string{"true", "false"}},
	OptiShowFPS:           {"Menu", "ShowFps", []string{"true", "false"}},
	OptiMenuKey:           {"Menu", "ShortcutKey", nil},
	OptiFPSKey:            {"Menu", "FpsShortcutKey", nil},
	OptiCycleKey:          {"Menu", "FpsCycleShortcutKey", nil},
	OptiFGKey:             {"Menu", "FGShortcutKey", nil},
	OptiLoadASI:           {"Plugins", "LoadAsiPlugins", []string{"true", "false"}},
	OptiXeCount:           {"XeFG", "InterpolationCount", []string{"1", "2", "3"}},
	OptiDLSSCount:         {"DLSSG", "InterpolationCount", nil},
	OptiFlipCount:         {"FlipMeter", "InterpolationCount", nil},
	OptiProvider:          {"FrameGen", "FGNvngxReplacement", nil},
	OptiXeOverride:        {"XeFG", "OverrideInterpolationCount", nil},
	OptiDLSSOverride:      {"DLSSG", "OverrideInterpolationCount", nil},
}

func (f OptiScalerField) Key() string { return optiFields[f].key }

var nightlyChoices = map[OptiScalerField][]string{
	OptiDX11:         {"fsr22", "fsr31", "xess", "xess_12", "fsr21_12", "fsr22_12", "ffx_12", "dlss"},
	OptiDX12:         {"xess", "fsr21", "fsr22", "ffx", "dlss"},
	OptiVulkan:       {"fsr21", "fsr22", "ffx", "xess", "fsr21_12", "ffx_12", "dlss"},
	OptiFGInput:      {"nofg", "dlssg", "nvngxfg", "fsrfg", "upscaler", "fsrfg30", "xefg"},
	OptiFGOutput:     {"nofg", "fsrfg", "xefg", "dlssg", "flipmeter"},
	OptiProvider:     {"none", "nukems", "arturs", "ffx", "mfgunlocker"},
	OptiXeCount:      {"1", "2", "3", "4", "5"},
	OptiDLSSCount:    {"1", "2", "3", "4", "5"},
	OptiFlipCount:    {"1", "2", "3", "4", "5"},
	OptiXeOverride:   {"0", "1", "2", "3", "4", "5"},
	OptiDLSSOverride: {"0", "1", "2", "3", "4", "5"},
}

func (f OptiScalerField) Choices(channel optiscaler.Channel) []string {
	if choices, ok := nightlyChoices[f]; channel == optiscaler.Nightly && ok {
		return slices.Clone(choices)
	}
	return slices.Clone(optiFields[f].choices)
}

func (f OptiScalerField) Valid(value string, channel optiscaler.Channel) bool {
	if value == "auto" {
		return true
	}
	switch f {
	case OptiSharpness, OptiFPSLimit:
		n, err := strconv.ParseFloat(value, 32)
		return err == nil && n >= 0 && !math.IsInf(n, 0) && (f != OptiSharpness || n <= 1.3)
	case OptiMenuKey, OptiFPSKey, OptiCycleKey, OptiFGKey:
		n, err := strconv.ParseInt(value, 0, 32)
		return err == nil && (n == -1 || n > 0 && n < 255)
	default:
		return slices.Contains(f.Choices(channel), value)
	}
}

type OptiScalerSettings [len(optiFields)]string

func (s OptiScalerSettings) Multiplier(channel optiscaler.Channel) (OptiScalerField, bool) {
	input, output := s[OptiFGInput], s[OptiFGOutput]
	if channel == optiscaler.Stable {
		return OptiXeCount, output == "xefg" && input != "nukems"
	}
	// Nvngx and XeFG passthrough use the game's generator, not OptiScaler's output pipeline.
	switch {
	case input == "nvngxfg":
		return OptiDLSSOverride, true
	case input == "xefg" && output == "xefg":
		return OptiXeOverride, true
	case output == "xefg":
		return OptiXeCount, true
	case output == "dlssg":
		return OptiDLSSCount, true
	case output == "flipmeter":
		return OptiFlipCount, true
	}
	return 0, false
}

func readOptiSettings(doc *modini.Document) (settings OptiScalerSettings) {
	for i, field := range optiFields {
		value, ok := doc.Option(field.section, field.key)
		if !ok {
			value = "auto"
		}
		settings[i] = strings.ToLower(value)
	}
	return settings
}

func mergeOptiSettings(doc *modini.Document, before, after OptiScalerSettings, channel optiscaler.Channel) error {
	current := readOptiSettings(doc)
	for i, field := range optiFields {
		if before[i] == after[i] {
			continue
		}
		if current[i] != before[i] && current[i] != after[i] {
			return ErrOptiScalerChanged
		}
		if !OptiScalerField(i).Valid(after[i], channel) {
			return fmt.Errorf("invalid OptiScaler value for %s", field.key)
		}
		value := after[i]
		if i == int(OptiProvider) && value == "mfgunlocker" {
			value = "MFGUnlocker"
		}
		doc.SetOption(field.section, field.key, value, false)
	}
	return nil
}

func (x *XXMI) optiLocation(
	ctx context.Context,
	key, gameFolder string,
) (string, string, error) {
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return "", "", err
	}
	if external {
		return "", "", errors.New("XXMI_EXTERNAL_LAUNCHER_UNSUPPORTED")
	}
	base, err := x.GetXXMIPath(ctx)
	if err != nil {
		return "", "", err
	}
	if base == nil || !filepath.IsAbs(*base) {
		return "", "", errors.New("XXMI_NOT_CONFIGURED")
	}
	folder := filepath.Join("OptiScaler", key)
	if gameFolder != "" {
		game, err := platform.PhysicalPath(gameFolder)
		if err != nil {
			return "", "", err
		}
		dest, err := platform.PhysicalPath(filepath.Join(*base, folder))
		if err != nil {
			return "", "", err
		}
		if platform.SameOrChildPath(game, dest) {
			return "", "", errors.New("OPTISCALER_CONFLICT")
		}
	}
	return *base, folder, nil
}

func isOptiScalerModule(path string) bool {
	name := filepath.Base(path)
	return strings.EqualFold(name, optiModule) || strings.EqualFold(name, "OptiScaler.asi")
}

func (x *XXMI) prepareOptiScaler(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	exe string,
	reshade bool,
) (string, error) {
	gameFolder := cfg.GameFolder
	if exe != "" {
		gameFolder = filepath.Dir(exe)
	}
	if gameFolder != "" {
		folders := []string{gameFolder}
		if key == "WWMI" {
			folders = append(folders, wwmiBinaryFolder(gameFolder))
		}
		for _, dir := range folders {
			for _, name := range []string{optiINI, optiModule, "OptiScaler.asi"} {
				path := filepath.Join(dir, name)
				if fileExists(path) {
					return "", fmt.Errorf("OPTISCALER_CONFLICT: %s", path)
				}
			}
		}
	}
	base, folder, err := x.optiLocation(ctx, key, gameFolder)
	if err != nil {
		return "", err
	}
	root, err := ensureInstallRoot(base)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	sel, err := x.optiscaler.Selection(ctx, cfg.OptiScaler.Version)
	if err != nil {
		return "", err
	}
	dir, err := x.optiscaler.PrepareLaunch(ctx, sel)
	if err != nil {
		return "", fmt.Errorf("OPTISCALER_NOT_INSTALLED: %w", err)
	}
	profile, err := root.readOptiProfile(folder, sel.Channel, dir)
	if err != nil {
		return "", err
	}
	doc := profile.doc
	if load, _ := doc.Option("Plugins", "LoadReshade"); reshade && strings.EqualFold(load, "true") {
		return "", errors.New("OPTISCALER_CONFLICT: LoadReshade")
	}
	if err := profile.preparePlugins(); err != nil {
		return "", err
	}
	if sel.Channel == optiscaler.Nightly {
		if err := profile.deployNightly(ctx, dir); err != nil {
			return "", err
		}
		return filepath.Join(root.path, profile.folder, optiModule), nil
	}
	doc.SetOption("Libraries", "OptiDllPath", dir, false)
	nvapi := filepath.Join(root.path, folder, fakeNVAPIModule)
	path, _ := doc.Option("Libraries", "NvapiPath")
	managed, _ := doc.Option("NahidaDesktop", "ManagedNvapiPath")
	if path == "" || strings.EqualFold(path, "auto") || platform.SamePathFold(path, nvapi) ||
		platform.SamePathFold(path, managed) {
		// OptiScaler saves the overlay's FakeNVAPI settings beside the selected DLL.
		for _, file := range []string{fakeNVAPIModule, fakeNVAPIINI} {
			if err := root.deployOptiFile(ctx, dir, folder, file); err != nil {
				return "", err
			}
		}
		doc.SetOption("Libraries", "NvapiPath", nvapi, false)
		doc.SetOption("NahidaDesktop", "ManagedNvapiPath", nvapi, false)
	} else {
		doc.RemoveOption("NahidaDesktop", "ManagedNvapiPath")
	}
	if err := profile.save(ctx); err != nil {
		return "", err
	}
	if err := root.deployOptiFile(ctx, dir, folder, optiModule); err != nil {
		return "", err
	}
	return filepath.Join(root.path, folder, optiModule), nil
}

func (r *installRoot) deployOptiFile(ctx context.Context, dir, folder, name string) error {
	relative := filepath.Join(folder, name)
	src, dest := filepath.Join(dir, name), filepath.Join(r.path, relative)
	info, err := r.root.Lstat(relative)
	if err == nil {
		if err := validateInstallFile(info, dest); err != nil {
			return err
		}
		if name == fakeNVAPIINI {
			return nil
		}
		current, err := optiscaler.ModuleCurrent(ctx, dir, dest)
		if err != nil || current {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	release, err := diskio.Acquire(ctx, src, dest)
	if err != nil {
		return err
	}
	defer release()
	input, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	return r.writeFileAtomic(ctx, relative, input, 0600, nil)
}
