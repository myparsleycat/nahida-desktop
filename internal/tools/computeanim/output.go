package computeanim

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
)

func (p *plan) prepareOutput() error {
	p.rewrittenINIs = make(map[*iniFile][]byte)
	byFile := make(map[*iniFile][]*track)
	for _, t := range p.tracks {
		t.assignPartNames()
		byFile[t.file] = append(byFile[t.file], t)
		if t.threads() > 0 {
			shader, err := renderKernel(t.layout.kind, t.kernelParams())
			if err != nil {
				return err
			}
			t.shader = shader
		}
	}
	emissions := make(map[*iniFile]*emission)
	dropped := make(map[string]string)
	changedResources := make(map[string]bool)
	for file, tracks := range byFile {
		e, err := emitFile(file, tracks)
		if err != nil {
			return fmt.Errorf("rewrite %s: %w", file.Rel, err)
		}
		data, err := e.ed.Apply()
		if err != nil {
			return fmt.Errorf("rewrite %s: %w", file.Rel, err)
		}
		p.rewrittenINIs[file] = data
		emissions[file] = e
		for key := range e.deleted {
			changedResources[key] = true
			if r := file.Resources[key]; r != nil && r.Path != "" {
				dropped[platform.PathFoldKey(r.Path)] = r.Path
			}
		}
		for key := range e.rewritten {
			changedResources[key] = true
			if r := file.Resources[key]; r != nil && r.Path != "" {
				dropped[platform.PathFoldKey(r.Path)] = r.Path
			}
		}
	}
	for path := range keptResourceFiles(p.mod, emissions) {
		delete(dropped, path)
	}
	for _, path := range p.mod.Replaced {
		dropped[platform.PathFoldKey(path)] = path
	}
	marker := filepath.Join(p.mod.Root, shaderFixesMarker)
	dropped[platform.PathFoldKey(marker)] = marker
	leftOut := p.mod.LeftOut(
		func(path string) bool { return dropped[platform.PathFoldKey(path)] != "" },
		func(key string) bool { return changedResources[key] },
	)
	for _, path := range leftOut {
		dropped[platform.PathFoldKey(path)] = path
	}
	p.dropped = dropped
	return nil
}

// generate writes the converted mod of p into the empty folder target.
func generate(ctx context.Context, p *plan, target string, progress progressFunc) error {
	if err := derivedmod.CopyTree(ctx, p.mod.Root, target, func(path string) bool {
		_, dropped := p.dropped[platform.PathFoldKey(path)]
		return !dropped
	}); err != nil {
		return err
	}
	for file, data := range p.rewrittenINIs {
		path := filepath.Join(target, filepath.FromSlash(file.Rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := modini.Save(ctx, path, data, 0o644); err != nil {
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

// keptResourceFiles returns the files enabled INIs still name after rewriting.
func keptResourceFiles(mod *modINIs, emissions map[*iniFile]*emission) map[string]bool {
	kept := make(map[string]bool)
	for _, file := range mod.files {
		e := emissions[file]
		for key, r := range file.Resources {
			if r.Path == "" || (e != nil && (e.deleted[key] || e.rewritten[key] != "")) {
				continue
			}
			kept[platform.PathFoldKey(r.Path)] = true
		}
	}
	return kept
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

	if len(t.shader) > 0 {
		if err := derivedmod.WriteNew(kind, out(t.id+".hlsl"), func(w io.Writer) error {
			_, err := w.Write(t.shader)
			return err
		}); err != nil {
			return err
		}
	}
	if len(t.motion) > 0 {
		for _, step := range t.motion {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := derivedmod.WriteNew(kind, out(t.motionName(step.frame)), func(w io.Writer) error {
				_, err := w.Write(step.data)
				return err
			}); err != nil {
				return err
			}
		}
		return nil
	}

	initialFrame := t.clock.InitialFrame
	initial, err := readSourceRecords(os.ReadFile, t.position.paths[initialFrame], t.counts[initialFrame], stride)
	if err != nil {
		return err
	}
	if err := derivedmod.WriteNew(kind, out(t.id+"_base.buf"), func(w io.Writer) error {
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
			if err := derivedmod.WriteNew(kind, out(p.outputName(t)), func(w io.Writer) error {
				return writeIndices(w, ids, p.stride)
			}); err != nil {
				return err
			}
		}
	}
	for _, p := range t.attrs {
		if t.identity && p.attributeFrames == nil {
			continue
		}
		for frame, count := range t.counts {
			if p.attributeFrames == nil && frame != 0 {
				break
			}
			if p.attributeFrames != nil && p.attributeFrames[frame] != frame {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			data, err := readSourceRecords(os.ReadFile, p.path(frame), p.sourceCount(count), p.stride)
			if err != nil {
				return err
			}
			records := u.remapRecords(data, p.stride, frame)
			if err := derivedmod.WriteNew(kind, out(p.attributeName(t, frame)), func(w io.Writer) error {
				_, err := w.Write(records)
				return err
			}); err != nil {
				return err
			}
		}
	}

	if t.threads() == 0 {
		return nil
	}
	if err := derivedmod.WriteNew(kind, out(t.id+"_frames.buf"), func(w io.Writer) error {
		for slot := range t.counts {
			frame := t.clock.SourceFrame(slot)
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
		if err := derivedmod.WriteNew(kind,
			out(t.id+"_index.buf"),
			func(w io.Writer) error { return writeIndices(w, slots, 4) },
		); err != nil {
			return err
		}
	} else if err := derivedmod.WriteNew(kind, out(t.id+"_map.buf"), func(w io.Writer) error {
		return writeIndices(w, u.animated, 4)
	}); err != nil {
		return err
	}
	return nil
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
	for _, path := range p.dropped {
		total -= fileSize(path)
	}
	for file, data := range p.rewrittenINIs {
		total += int64(len(data)) - fileSize(file.Path)
	}
	for _, t := range p.tracks {
		total += int64(len(t.shader))
		if len(t.motion) > 0 {
			for _, step := range t.motion {
				total += int64(len(step.data))
			}
			continue
		}
		stride := int64(t.layout.stride)
		total += int64(t.unify.count)*stride + int64(len(t.unify.animated))*stride*int64(len(t.counts))
		total += int64(t.threads()) * 4
		if !t.identity {
			for _, part := range t.indices {
				total += int64(part.elements) * int64(part.stride)
			}
		}
		for _, part := range t.attrs {
			copies := 0
			if part.attributeFrames != nil {
				for frame, rep := range part.attributeFrames {
					if frame == rep {
						copies++
					}
				}
			} else if !t.identity {
				copies = 1
			}
			total += int64(copies) * int64(t.unify.count) * int64(part.stride)
		}
	}
	return max(total, 0)
}
