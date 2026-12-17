package xxmi

import (
	"bytes"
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
}

func (f OptiScalerField) Key() string { return optiFields[f].key }

func (f OptiScalerField) Choices() []string { return slices.Clone(optiFields[f].choices) }

func (f OptiScalerField) Valid(value string) bool {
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
		return slices.Contains(optiFields[f].choices, value)
	}
}

type OptiScalerSettings [len(optiFields)]string

func readOptiSettings(doc *iniDocument) (settings OptiScalerSettings) {
	for i, field := range optiFields {
		value, ok := doc.Option(field.section, field.key)
		if !ok {
			value = "auto"
		}
		settings[i] = strings.ToLower(value)
	}
	return settings
}

func mergeOptiSettings(doc *iniDocument, before, after OptiScalerSettings) error {
	current := readOptiSettings(doc)
	for i, field := range optiFields {
		if before[i] == after[i] {
			continue
		}
		if current[i] != before[i] && current[i] != after[i] {
			return ErrOptiScalerChanged
		}
		if !OptiScalerField(i).Valid(after[i]) {
			return fmt.Errorf("invalid OptiScaler value for %s", field.key)
		}
		doc.SetOption(field.section, field.key, after[i], false)
	}
	return nil
}

func (x *XXMI) optiRoot(
	ctx context.Context,
	key, gameFolder string,
	open func(string) (*installRoot, error),
) (*installRoot, string, error) {
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return nil, "", err
	}
	if external {
		return nil, "", errors.New("XXMI_EXTERNAL_LAUNCHER_UNSUPPORTED")
	}
	base, err := x.GetXXMIPath(ctx)
	if err != nil {
		return nil, "", err
	}
	if base == nil || !filepath.IsAbs(*base) {
		return nil, "", errors.New("XXMI_NOT_CONFIGURED")
	}
	folder := filepath.Join("OptiScaler", key)
	if gameFolder != "" {
		game, err := platform.PhysicalPath(gameFolder)
		if err != nil {
			return nil, "", err
		}
		dest, err := platform.PhysicalPath(filepath.Join(*base, folder))
		if err != nil {
			return nil, "", err
		}
		if platform.SameOrChildPath(game, dest) {
			return nil, "", errors.New("OPTISCALER_CONFLICT")
		}
	}
	root, err := open(*base)
	return root, folder, err
}

func (x *XXMI) OptiScalerSettings(ctx context.Context, key string) (OptiScalerSettings, error) {
	spec, ok := lookupImporterPackage(key)
	if !ok {
		return OptiScalerSettings{}, errors.New("unknown XXMI importer")
	}
	root, folder, err := x.optiRoot(ctx, spec.key, "", openInstallRoot)
	if errors.Is(err, os.ErrNotExist) {
		return readOptiSettings(parseINI(nil)), nil
	}
	if err != nil {
		return OptiScalerSettings{}, err
	}
	defer func() { _ = root.Close() }()
	data, _, err := root.readFile(filepath.Join(folder, optiINI))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return OptiScalerSettings{}, err
	}
	return readOptiSettings(parseINI(data)), nil
}

func (x *XXMI) SaveOptiScalerSettings(
	ctx context.Context,
	key string,
	before, after OptiScalerSettings,
) (string, error) {
	spec, ok := lookupImporterPackage(key)
	if !ok {
		return "", errors.New("unknown XXMI importer")
	}
	if !x.acquireImporter(spec.key) {
		return "", errors.New("XXMI_BUSY")
	}
	defer x.releaseImporter(spec.key)
	cfg, err := x.GetImporterConfig(ctx, spec.key)
	if err != nil {
		return "", err
	}
	running, err := x.runningImporters(ctx, map[string][]string{spec.key: cfg.gameProcessNames(spec.key)})
	if err != nil {
		return "", err
	}
	if running[spec.key] {
		return "", errors.New("XXMI_GAME_RUNNING")
	}
	root, folder, err := x.optiRoot(ctx, spec.key, cfg.GameFolder, ensureInstallRoot)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Join(folder, optiINI)
	data, snapshot, err := root.readFile(name)
	if errors.Is(err, os.ErrNotExist) {
		dir, err := x.optiscaler.Installed(ctx)
		if err != nil {
			return "", err
		}
		data, err = os.ReadFile(filepath.Join(dir, optiINI))
		if err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	doc := parseINI(data)
	if err := mergeOptiSettings(doc, before, after); err != nil {
		return "", err
	}
	if doc.Changed() || snapshot == nil {
		if err := root.writeFileAtomic(ctx, name, bytes.NewReader(doc.Bytes()), 0600, snapshot); err != nil {
			return "", err
		}
	}
	return filepath.Join(root.path, name), nil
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
	root, folder, err := x.optiRoot(ctx, key, gameFolder, ensureInstallRoot)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	dir, err := x.optiscaler.PrepareLaunch(ctx)
	if err != nil {
		return "", fmt.Errorf("OPTISCALER_NOT_INSTALLED: %w", err)
	}

	name := filepath.Join(folder, optiINI)
	data, snapshot, err := root.readFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if snapshot == nil {
		data, err = os.ReadFile(filepath.Join(dir, optiINI))
		if err != nil {
			return "", err
		}
	}
	doc := parseINI(data)
	if load, _ := doc.Option("Plugins", "LoadReshade"); reshade && strings.EqualFold(load, "true") {
		return "", errors.New("OPTISCALER_CONFLICT: LoadReshade")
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
	if snapshot == nil || doc.Changed() {
		if err := root.writeFileAtomic(ctx, name, bytes.NewReader(doc.Bytes()), 0600, snapshot); err != nil {
			return "", err
		}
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
