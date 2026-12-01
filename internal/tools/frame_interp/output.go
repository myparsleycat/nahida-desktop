package frameinterp

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// generate writes the converted mod of p into the empty folder target.
func generate(ctx context.Context, p *plan, target string, progress progressFunc) error {
	byFile := make(map[*iniFile][]*track)
	for _, t := range p.tracks {
		byFile[t.file] = append(byFile[t.file], t)
	}
	emissions := make(map[*iniFile]*emission)
	dropped := make(map[string]bool)
	for file, tracks := range byFile {
		e, err := emitFile(file, tracks)
		if err != nil {
			return fmt.Errorf("rewrite %s: %w", file.rel, err)
		}
		emissions[file] = e
		for key := range e.deleted {
			if r := file.resources[key]; r != nil && r.path != "" {
				dropped[platform.PathFoldKey(r.path)] = true
			}
		}
		for key := range e.rewritten {
			if r := file.resources[key]; r != nil && r.path != "" {
				dropped[platform.PathFoldKey(r.path)] = true
			}
		}
	}
	kept, err := keptResourceFiles(p.mod, emissions)
	if err != nil {
		return err
	}
	for path := range kept {
		delete(dropped, path)
	}
	if p.mod.keepAll {
		clear(dropped)
	}
	for _, path := range p.mod.replaced {
		dropped[platform.PathFoldKey(path)] = true
	}
	dropped[platform.PathFoldKey(filepath.Join(p.mod.root, shaderFixesMarker))] = true

	if err := copyTree(ctx, p.mod.root, target, func(path string) bool {
		return !dropped[platform.PathFoldKey(path)]
	}); err != nil {
		return err
	}
	for file, e := range emissions {
		data, err := e.ed.apply()
		if err != nil {
			return fmt.Errorf("rewrite %s: %w", file.rel, err)
		}
		path := filepath.Join(target, filepath.FromSlash(file.rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := platform.WriteFileAtomic(path, data, 0o644); err != nil {
			return err
		}
	}
	for index, t := range p.tracks {
		if progress != nil {
			progress(StageWrite, index, len(p.tracks))
		}
		if err := t.write(ctx, target); err != nil {
			return fmt.Errorf("write %s: %w", t.id, err)
		}
	}
	if progress != nil {
		progress(StageWrite, len(p.tracks), len(p.tracks))
	}
	return nil
}

// keptResourceFiles returns the files the rewritten INIs, every untouched
// INI and every disabled INI still name.
func keptResourceFiles(mod *modINIs, emissions map[*iniFile]*emission) (map[string]bool, error) {
	kept := make(map[string]bool)
	for _, file := range mod.files {
		e := emissions[file]
		for key, r := range file.resources {
			if r.path == "" || (e != nil && (e.deleted[key] || e.rewritten[key] != "")) {
				continue
			}
			kept[platform.PathFoldKey(r.path)] = true
		}
	}
	for _, file := range mod.disabled {
		for _, r := range file.resources {
			if r.path != "" {
				kept[platform.PathFoldKey(r.path)] = true
			}
		}
	}
	return kept, nil
}

// copyTree copies the regular files of source that keep accepts into
// target, creating folders as needed.
func copyTree(ctx context.Context, source, target string, keep func(string) bool) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil || rel == "." {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symbolic links are not supported in converted mods: %s", path)
		}
		if entry.IsDir() || !keep(path) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported mod entry: %s", path)
		}
		return copyFile(ctx, path, filepath.Join(target, rel))
	})
}

func copyFile(ctx context.Context, source, target string) error {
	release, err := diskio.Acquire(ctx, source, target)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	return errors.Join(copyErr, output.Close())
}

func writeNewOutput(path string, write func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			if info, statErr := os.Lstat(pathErr.Path); statErr == nil && !info.IsDir() {
				return infra.WithCause(infra.ContractError(ErrorOutputConflict+":"+pathErr.Path), err)
			}
		}
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if _, statErr := os.Lstat(path); errors.Is(err, os.ErrExist) || statErr == nil {
			return infra.WithCause(infra.ContractError(ErrorOutputConflict+":"+path), err)
		}
		return err
	}
	buffered := bufio.NewWriterSize(file, 1<<20)
	writeErr := write(buffered)
	if writeErr == nil {
		writeErr = buffered.Flush()
	}
	return errors.Join(writeErr, file.Close())
}

// write writes the track's buffers and shader under target.
func (t *track) write(ctx context.Context, target string) error {
	u := t.unify
	stride := t.layout.stride
	out := func(name string) string {
		_, rel := t.outputPath(name)
		return filepath.Join(target, filepath.FromSlash(rel))
	}
	release, err := diskio.AcquireDir(ctx, target)
	if err != nil {
		return err
	}
	defer release()

	initialFrame := t.clock.initialFrame
	initial, err := readSourceRecords(os.ReadFile, t.position.paths[initialFrame], t.counts[initialFrame], stride)
	if err != nil {
		return err
	}
	if err := writeNewOutput(out(t.id+"_base.buf"), func(w io.Writer) error {
		for v := range u.count {
			offset := int(u.vertex(initialFrame, uint32(v))) * stride
			if _, err := w.Write(initial[offset : offset+stride]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if !t.identity {
		for index, p := range t.indices {
			start := 0
			for _, count := range u.corners[:index] {
				start += count
			}
			ids := u.ids[start : start+u.corners[index]]
			if err := writeNewOutput(out(p.outputName(t)), func(w io.Writer) error {
				return writeIndices(w, ids, p.stride)
			}); err != nil {
				return err
			}
		}
		for _, p := range t.attrs {
			data, err := readSourceRecords(os.ReadFile, p.path(0), t.counts[0], p.stride)
			if err != nil {
				return err
			}
			if err := writeNewOutput(out(p.outputName(t)), func(w io.Writer) error {
				for v := range u.count {
					offset := int(u.vertex(0, uint32(v))) * p.stride
					if _, err := w.Write(data[offset : offset+p.stride]); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}

	if t.threads() == 0 {
		return nil
	}
	if err := writeNewOutput(out(t.id+"_frames.buf"), func(w io.Writer) error {
		for frame := range t.counts {
			if err := ctx.Err(); err != nil {
				return err
			}
			data := initial
			if frame != initialFrame {
				if data, err = readSourceRecords(
					os.ReadFile,
					t.position.paths[frame],
					t.counts[frame],
					stride,
				); err != nil {
					return err
				}
			}
			for _, v := range u.animated {
				offset := int(u.vertex(frame, v)) * stride
				if _, err := w.Write(data[offset : offset+stride]); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if t.layout.kind == layoutEFMI {
		slots := make([]uint32, u.count)
		for v := range slots {
			slots[v] = 0xffffffff
		}
		for slot, v := range u.animated {
			slots[v] = uint32(slot)
		}
		if err := writeNewOutput(
			out(t.id+"_index.buf"),
			func(w io.Writer) error { return writeIndices(w, slots, 4) },
		); err != nil {
			return err
		}
	} else if err := writeNewOutput(out(t.id+"_map.buf"), func(w io.Writer) error {
		return writeIndices(w, u.animated, 4)
	}); err != nil {
		return err
	}
	kernel, err := renderKernel(t.layout.kind, t.kernelParams())
	if err != nil {
		return err
	}
	return writeNewOutput(out(t.id+".hlsl"), func(w io.Writer) error {
		_, err := w.Write(kernel)
		return err
	})
}

func writeIndices(w io.Writer, values []uint32, size int) error {
	buf := make([]byte, size)
	for _, v := range values {
		if size == 2 {
			if v > 0xffff {
				return fmt.Errorf("index %d does not fit 16 bits", v)
			}
			binary.LittleEndian.PutUint16(buf, uint16(v))
		} else {
			binary.LittleEndian.PutUint32(buf, v)
		}
		if _, err := w.Write(buf); err != nil {
			return err
		}
	}
	return nil
}

// outputBytes estimates the size of the converted mod.
func (p *plan) outputBytes(sourceBytes int64) int64 {
	total := sourceBytes
	seen := make(map[string]bool)
	drop := func(path string) {
		if path != "" && !seen[platform.PathFoldKey(path)] {
			seen[platform.PathFoldKey(path)] = true
			total -= fileSize(path)
		}
	}
	for _, t := range p.tracks {
		for _, path := range t.position.paths {
			drop(path)
		}
		stride := int64(t.layout.stride)
		total += int64(t.unify.count)*stride + int64(len(t.unify.animated))*(stride*int64(len(t.counts))+4)
		if t.identity {
			continue
		}
		for _, part := range append(slices.Clone(t.indices), t.attrs...) {
			for frame := range t.counts {
				drop(part.path(frame))
			}
			if part.family == nil && part.static != nil {
				total += fileSize(part.static.path)
			} else {
				total += fileSize(part.path(0))
			}
		}
	}
	return max(total, 0)
}
