package frameinterp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"nahida.live/desktop/internal/diskio"
)

// plan is an analyzed mod: its INIs, the tracks that convert and the parts
// that keep swapping frames.
type plan struct {
	mod      *modINIs
	importer string
	tracks   []*track
	kept     []Kept
	// files is the scan hash of the folder the plan was made from.
	files string
}

// analyzeMod finds and checks every track of the mod at root.
func analyzeMod(ctx context.Context, root, importer string, report reportFunc) (*plan, error) {
	mod, err := loadMod(ctx, root)
	if err != nil {
		return nil, err
	}
	candidates, kept := discover(mod, importer)
	p := &plan{mod: mod, importer: importer, kept: kept}
	for index, t := range candidates {
		progress := report.track(index+1, len(candidates))
		if progress != nil {
			progress(StageAnalyze, 0, 0)
		}
		reason, detail, err := t.analyze(ctx, progress)
		if err != nil {
			return nil, fmt.Errorf("analyze %s in %s: %w", t.comp, t.file.rel, err)
		}
		if reason != "" {
			p.kept = append(
				p.kept,
				Kept{Part: t.file.rel + ": " + t.position.variants[0][0], Reason: reason, Detail: detail},
			)
			continue
		}
		p.tracks = append(p.tracks, t)
	}
	for _, t := range settleCountClaims(p.tracks) {
		p.tracks = slices.DeleteFunc(p.tracks, func(other *track) bool { return other == t })
		p.kept = append(p.kept, Kept{
			Part: t.file.rel + ": " + t.position.variants[0][0], Reason: ReasonVertexCountAmbiguous,
			Detail: "shared vertex count line",
		})
	}
	return p, nil
}

func (p *plan) summaries() []TrackSummary {
	out := make([]TrackSummary, 0, len(p.tracks))
	for _, t := range p.tracks {
		out = append(out, TrackSummary{
			ID:        t.id,
			INI:       t.file.rel,
			Component: t.comp,
			Clock:     "$" + t.clock.variable,
			Frames:    len(t.counts),
			Vertices:  t.unify.count,
			Moving:    len(t.unify.animated),
			Warnings:  slices.Clone(t.warnings),
		})
	}
	return out
}

// digest names the plan's decisions and the files they read, so a changed
// mod is noticed between analysis and conversion.
func (p *plan) digest(files string) string {
	h := sha256.New()
	for _, s := range p.summaries() {
		_, _ = fmt.Fprintf(h, "track %s %s %s %d %d %d\n", s.ID, s.INI, s.Clock, s.Frames, s.Vertices, s.Moving)
	}
	for _, k := range p.kept {
		_, _ = fmt.Fprintf(h, "kept %s %s %s\n", k.Part, k.Reason, k.Detail)
	}
	_, _ = fmt.Fprintln(h, files)
	return hex.EncodeToString(h.Sum(nil))
}

// treeScan is what one pass over a mod folder found.
type treeScan struct {
	bytes int64
	// compressed is set when background compression has replaced a file with
	// its managed zstd copy, which the converter cannot read.
	compressed bool
	// files fingerprints file metadata and the exact contents of regular INIs.
	files string
}

func scanTree(ctx context.Context, root string) (treeScan, error) {
	release, err := diskio.AcquireDir(ctx, root)
	if err != nil {
		return treeScan{}, err
	}
	defer release()

	var scan treeScan
	var entries []string
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		scan.bytes += info.Size()
		if strings.EqualFold(filepath.Ext(entry.Name()), managedZstdExtension) {
			scan.compressed = true
		}
		record := fmt.Sprintf("%q %d %d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano())
		if entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(entry.Name()), ".ini") {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			record += fmt.Sprintf(" %x", sha256.Sum256(data))
		}
		entries = append(entries, record)
		return nil
	})
	if err != nil {
		return treeScan{}, err
	}

	sort.Strings(entries)
	h := sha256.New()
	for _, e := range entries {
		_, _ = fmt.Fprintln(h, e)
	}
	scan.files = hex.EncodeToString(h.Sum(nil))
	return scan, nil
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
