// Package modmesh reads the mesh sources of a mod: the INI bundle that declares
// its buffer resources, and the position, index, and blend buffers behind them.
package modmesh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

type Section = modini.Section

type BufferResource struct {
	Name     string
	Filename string
	Stride   int
	Format   string
}

var (
	modLOResourceRE  = regexp.MustCompile(`(?i)(?:_LOD$|_VB\d+_LOD)`)
	positionCSNameRE = regexp.MustCompile(`(?i)position(?:\.\d+)?cs$`)
	componentVB0RE   = regexp.MustCompile(`(?i)component\d+_vb0$`)
	componentVB2RE   = regexp.MustCompile(`(?i)component\d+_vb2$`)
	resourceRefRE    = regexp.MustCompile(`(?i)^(?:ref\s+)?Resource(.+)$`)
	nonAlphaNumRE    = regexp.MustCompile(`[^a-zA-Z0-9]`)
)

func LoadINIBundle(input string) (string, []Section, error) {
	iniPath, sections, _, err := LoadINIBundleWithSources(input)
	return iniPath, sections, err
}

func LoadINIBundleWithSources(input string) (string, []Section, []string, error) {
	iniPath, text, err := readPrimaryINI(input)
	if err != nil {
		return "", nil, nil, err
	}
	sections := modini.RuntimeSections(text, iniPath)
	sourcePaths := []string{iniPath}
	base := filepath.Dir(iniPath)
	refs := modini.MergedPaths(text)
	for _, ref := range refs {
		refPath, resolveErr := resolveMergedINIRef(base, ref)
		if resolveErr != nil || platform.SamePathFold(refPath, iniPath) {
			continue
		}
		refText, readErr := modini.Read(context.Background(), refPath)
		if readErr != nil {
			return "", nil, nil, readErr
		}
		sections = append(sections, modini.RuntimeSections(string(refText), refPath)...)
		sourcePaths = append(sourcePaths, refPath)
	}
	return iniPath, sections, sourcePaths, nil
}

func readPrimaryINI(input string) (string, string, error) {
	resolved, err := filepath.Abs(input)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", "", err
	}
	if info.Mode().IsRegular() {
		raw, err := modini.Read(context.Background(), resolved)
		return resolved, string(raw), err
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("path is not a file or directory: %s", resolved)
	}
	var bestPath, bestText string
	var bestScore int
	err = filepath.WalkDir(resolved, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".ini") ||
			strings.HasPrefix(strings.ToLower(entry.Name()), "disabled") {
			return nil
		}
		raw, readErr := modini.Read(context.Background(), path)
		if errors.Is(readErr, modini.ErrUTF16) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
		text := string(raw)
		score := modini.PrimaryScore(path, text)
		if bestPath == "" || score > bestScore || score == bestScore && path < bestPath {
			bestPath, bestScore, bestText = path, score, text
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if bestPath == "" {
		return "", "", infra.ContractError(fmt.Sprintf("No .ini found in %s", input))
	}
	return bestPath, bestText, nil
}

func resolveMergedINIRef(baseDir, entry string) (string, error) {
	base, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	candidate := filepath.FromSlash(strings.TrimSpace(entry))
	var resolved string
	if filepath.IsAbs(candidate) {
		resolved, err = filepath.Abs(candidate)
	} else {
		resolved, err = filepath.Abs(filepath.Join(base, candidate))
	}
	if err != nil || !platform.SameOrChildPath(base, resolved) || platform.SamePathFold(base, resolved) {
		return "", infra.WithCause(errors.New("merged INI path is outside mod root"), err)
	}
	// Keep the logical path when resolution fails; a successful one still rejects
	// link escapes like Electron loadIniBundle.
	if realBase, evalErr := platform.FinalPath(base); evalErr == nil {
		if realPath, evalErr := platform.FinalPath(resolved); evalErr == nil {
			if !platform.SameOrChildPath(realBase, realPath) || platform.SamePathFold(realBase, realPath) {
				return "", errors.New("merged INI path is outside mod root")
			}
			if relative, relErr := filepath.Rel(realBase, realPath); relErr == nil {
				resolved = filepath.Join(base, relative)
			}
		}
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", infra.WithCause(errors.New("merged INI is not a regular file"), err)
	}
	return filepath.Clean(resolved), nil
}
