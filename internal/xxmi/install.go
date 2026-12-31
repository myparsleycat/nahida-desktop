package xxmi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
)

type InstallImporterPackageInput struct {
	archive       *packageArchive
	D3DX          map[string]string `json:"d3dx,omitempty"`
	Importer      string            `json:"importer"`
	Version       string            `json:"version"`
	AllowUnsigned bool              `json:"allowUnsigned"`
	Config        *ImporterConfig   `json:"config,omitempty"`
}

func (x *XXMI) InstallImporterPackage(ctx context.Context, input InstallImporterPackageInput) error {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	if _, err := parseD3DXValues(input.D3DX); err != nil {
		return err
	}
	if x.desktopUpdates != nil {
		external, err := x.usesExternalLauncher(ctx)
		if err != nil {
			return err
		}
		if !external {
			key := strings.ToUpper(strings.TrimSpace(input.Importer))
			if handled, err := x.compatibleUpdate(
				ctx,
				updateRequest{Importer: key, Manual: &input},
				nil,
			); handled ||
				err != nil {
				return err
			}
		}
	}
	if err := x.installImporterPackage(ctx, input, nil); err != nil {
		return err
	}
	if input.Config != nil {
		// The package install saves the config without SaveImporterConfig, and its d3dx.ini may be a fresh one.
		x.syncSettingsINI(ctx, strings.ToUpper(strings.TrimSpace(input.Importer)), "XXMI.InstallImporterPackage")
	}
	return nil
}

func (x *XXMI) installImporterPackage(
	ctx context.Context, input InstallImporterPackageInput, lease *elevated.FileLease,
) (returnErr error) {
	stage := "wait-package-lock"
	watch := infra.NewStallWatch(x.log, "XXMI.installImporterPackage", "install-importer-package", map[string]any{
		"importer": installDiagnosticValue(input.Importer), "version": installDiagnosticValue(input.Version),
	})
	defer watch.Stop()
	watch.Stage(stage)
	setStage := func(next string) {
		stage = next
		watch.Stage(next)
	}

	x.packageMu.Lock()
	defer x.packageMu.Unlock()

	setStage("validate-input")
	defer func() {
		if returnErr != nil {
			returnErr = infra.ReportError(x.log, returnErr, "XXMI.installImporterPackage", infra.Diagnostic{
				Operation: "install-importer-package", Stage: stage,
				Fields: map[string]any{
					"importer": installDiagnosticValue(input.Importer),
					"version":  installDiagnosticValue(input.Version), "rollback": "not-started",
				},
			})
		}
	}()
	version := strings.TrimSpace(input.Version)
	if version == "" || strings.ContainsAny(version, "\r\n\x00") {
		return errors.New("invalid importer package version")
	}
	spec, ok := lookupImporterPackage(input.Importer)
	if !ok {
		return errors.New("unknown importer")
	}
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return err
	}
	if external {
		if input.Config != nil {
			return errors.New("importer config is only supported by the built-in launcher")
		}
		setStage("pause-importer-watchers")
		resume, err := x.beginImporterMaintenance(ctx)
		if err != nil {
			return err
		}
		defer func() {
			watch.Stage("resume-importer-watchers")
			resume(nil)
		}()

		setStage("install-external-package")
		return x.installExternalImporterPackage(ctx, spec, input)
	}
	cfg, err := x.GetImporterConfig(ctx, spec.key)
	if err != nil {
		return err
	}
	if input.Config != nil {
		choices := cfg.Dependencies
		cfg = *input.Config
		cfg.Dependencies = choices
		if err := ValidateImporterSettings(spec.key, cfg); err != nil {
			return err
		}
		if cfg.PackageVersion.Pinned != "" && normalizeVersion(cfg.PackageVersion.Pinned) != normalizeVersion(version) {
			return errors.New("selected package differs from installation version")
		}
		if cfg.XXMIVersion.Pinned != "" {
			setStage("ensure-libraries")
			signed, err := x.pinnedSignedLibs(ctx, cfg)
			if err != nil {
				return err
			}
			if signed != "" {
				if err := x.ensureLibsVersionLocked(ctx, signed); err != nil {
					return err
				}
			}
		}
	}
	setStage("pause-importer-watchers")
	resume, err := x.beginImporterMaintenance(ctx)
	if err != nil {
		return err
	}
	defer func() {
		watch.Stage("resume-importer-watchers")
		resume(nil)
	}()

	stage = "install-package"
	resolved, ok := resolveImporterPackage(spec.key, cfg)
	if !ok {
		return fmt.Errorf("unknown package source %q", cfg.PackageSource)
	}
	return x.installBuiltinImporterPackage(ctx, resolved, cfg, input, lease, watch)
}

func installDiagnosticValue(value string) string {
	value = strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return -1
		}
		return character
	}, strings.TrimSpace(value))
	const maximumLength = 256
	if len(value) > maximumLength {
		return value[:maximumLength]
	}
	return value
}

func executeXcmdDeletes(commandRoot, importerFolder, section string) ([]string, error) {
	targetRoot, err := openInstallRoot(importerFolder)
	if err != nil {
		return nil, err
	}
	defer func() { _ = targetRoot.Close() }()
	return executeXcmdDeletesRoot(context.Background(), commandRoot, targetRoot, section)
}

func executeXcmdDeletesRoot(
	ctx context.Context,
	commandRoot string,
	targetRoot *installRoot,
	section string,
) ([]string, error) {
	root, err := openInstallRoot(commandRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return executeXcmdDeletesFromRoot(ctx, root, targetRoot, section)
}

// executeXcmdDeletesFromRoot runs one auto_update.xcmd section and returns the targets it skipped.
func executeXcmdDeletesFromRoot(
	ctx context.Context,
	commandRoot *installRoot,
	targetRoot *installRoot,
	section string,
) ([]string, error) {
	targets, err := xcmdDeleteTargets(commandRoot, section)
	if err != nil {
		return nil, err
	}
	return removeXcmdTargets(ctx, targetRoot, targets)
}

// xcmdDeleteTargets returns the delete targets of one auto_update.xcmd section, relative to the importer folder.
func xcmdDeleteTargets(commandRoot *installRoot, section string) ([]string, error) {
	raw, _, err := commandRoot.readFile(filepath.Join("Core", "auto_update.xcmd"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	deletes, err := parseXcmdDeletes(string(raw), section)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(deletes))
	for _, relative := range deletes {
		target, err := resolveXcmdDeleteRelative(relative)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// removeXcmdTargets removes the targets and returns the ones it skipped. A target reached through a user's
// symbolic link or junction is never deleted, but it is skipped rather than failing the whole section, since the
// reference launcher does not stop on such paths either.
func removeXcmdTargets(ctx context.Context, targetRoot *installRoot, targets []string) ([]string, error) {
	var skipped []string
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return skipped, err
		}
		err := targetRoot.removeAll(target)
		if errors.Is(err, errInstallReparsePoint) {
			skipped = append(skipped, target)
			continue
		}
		if err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

// parseXcmdDeletes returns the delete targets of one auto_update.xcmd section. Like the reference launcher,
// any other command in that section is an error rather than being skipped.
func parseXcmdDeletes(raw, section string) ([]string, error) {
	current := ""
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if !strings.EqualFold(current, section) {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		if !strings.EqualFold(strings.TrimSpace(key), "delete") {
			return nil, fmt.Errorf("unknown auto_update.xcmd command %q in [%s]", strings.TrimSpace(key), section)
		}
		path := strings.TrimSpace(value)
		if path != "" {
			out = append(out, path)
		}
	}
	return out, nil
}

func resolveXcmdDeletePath(importerFolder, raw string) (string, error) {
	relative, err := resolveXcmdDeleteRelative(raw)
	if err != nil {
		return "", err
	}
	target := filepath.Join(importerFolder, relative)
	resolved, err := filepath.Rel(importerFolder, target)
	if err != nil || resolved == ".." || strings.HasPrefix(resolved, ".."+string(os.PathSeparator)) {
		return "", errors.New("delete path escapes importer folder")
	}
	return target, nil
}

func resolveXcmdDeleteRelative(raw string) (string, error) {
	cleaned := strings.ReplaceAll(raw, "\\", "/")
	var filtered []string
	for _, part := range strings.Split(cleaned, "/") {
		if part == "" || part == "." || part == ".." {
			continue
		}
		filtered = append(filtered, part)
	}
	if len(filtered) < 2 {
		return "", errors.New("explicit removal of entire Core or ShaderFixes folder is not allowed")
	}
	root := strings.ToLower(filtered[0])
	if root != "core" && root != "shaderfixes" {
		return "", errors.New("file or folder removal is allowed only from Core or ShaderFixes folder")
	}
	return filepath.Join(filtered...), nil
}

func shouldSkipImporterMods(relative string) bool {
	first, _, _ := strings.Cut(filepath.ToSlash(relative), "/")
	return strings.EqualFold(first, "Mods")
}

func normalizeVersion(version string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(version), "v"), "V")
}

func copyTreeContext(ctx context.Context, source, destination string) error {
	return copyTreeFilterContext(ctx, source, destination, nil)
}

func copyTreeFilter(source, destination string, skip func(string) bool) error {
	return copyTreeFilterContext(context.Background(), source, destination, skip)
}

func copyTreeFilterContext(ctx context.Context, source, destination string, skip func(string) bool) error {
	targetRoot, err := ensureInstallRoot(destination)
	if err != nil {
		return err
	}
	defer func() { _ = targetRoot.Close() }()
	return copyTreeFilterToRoot(ctx, source, targetRoot, skip)
}

func copyTreeFilterToRoot(ctx context.Context, source string, destination *installRoot, skip func(string) bool) error {
	sourceRoot, err := openInstallRoot(source)
	if err != nil {
		return err
	}
	defer func() { _ = sourceRoot.Close() }()
	return copyTreeRoots(ctx, sourceRoot, destination, skip)
}

// installSourceError marks a failure to read the source tree, so callers can tell it apart from a failure to
// write the destination.
type installSourceError struct {
	path string
	err  error
}

func (e *installSourceError) Error() string { return e.err.Error() }

func (e *installSourceError) Unwrap() error { return e.err }

func copyTreeRoots(ctx context.Context, source, destination *installRoot, skip func(string) bool) error {
	return fs.WalkDir(source.root.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		relative := filepath.FromSlash(path)
		sourceErr := func(err error) error {
			return &installSourceError{path: filepath.Join(source.path, relative), err: err}
		}
		if walkErr != nil {
			return sourceErr(walkErr)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if skip != nil && relative != "." && skip(relative) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return destination.mkdirAll(relative, 0o755)
		}
		info, err := entry.Info()
		if err != nil {
			return sourceErr(err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		before, err := source.root.Lstat(relative)
		if err != nil {
			return sourceErr(err)
		}
		if err := validateInstallFile(before, filepath.Join(source.path, relative)); err != nil {
			return err
		}
		input, err := source.root.Open(relative)
		if err != nil {
			return sourceErr(err)
		}
		after, err := input.Stat()
		if err != nil {
			err = sourceErr(err)
		} else if !os.SameFile(before, after) {
			err = fmt.Errorf("source file identity changed while copying %q", filepath.Join(source.path, relative))
		}
		if err == nil {
			err = destination.writeFileAtomic(ctx, relative, input, info.Mode().Perm(), nil)
		}
		closeInputErr := input.Close()
		return errors.Join(err, closeInputErr)
	})
}
