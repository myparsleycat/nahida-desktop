package computeanim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/frameswap"
)

// selfCheck reads the converted mod at target back and checks that at every
// whole phase each corner of each track draws the same position record and
// attributes as the original frame, and that the rewritten INIs name only
// resources they declare. Blending between frames is the shader's, which the
// shader tests cover.
func selfCheck(ctx context.Context, p *plan, target string, progress progressFunc) error {
	out, err := loadMod(ctx, target)
	if err != nil {
		return err
	}
	if err := checkDangling(p, out); err != nil {
		return err
	}
	files := make(map[string]*iniFile, len(out.files))
	for _, file := range out.files {
		files[file.Rel] = file
	}
	for index, t := range p.tracks {
		if progress != nil {
			progress(StageSelfCheck, index, len(p.tracks))
		}
		file := files[t.file.Rel]
		if file == nil {
			return fmt.Errorf("missing converted INI %s", t.file.Rel)
		}
		if err := t.check(ctx, target, file); err != nil {
			return fmt.Errorf("track %s: %w", t.id, err)
		}
	}
	if progress != nil {
		progress(StageSelfCheck, len(p.tracks), len(p.tracks))
	}
	return nil
}

// checkDangling fails when a rewritten INI still names a resource the
// converter removed, or a file the source mod had.
func checkDangling(p *plan, out *modINIs) error {
	removed := make(map[string]map[string]bool)
	for _, t := range p.tracks {
		set := removed[t.file.Rel]
		if set == nil {
			set = make(map[string]bool)
			removed[t.file.Rel] = set
		}
		for _, name := range t.deletedNames() {
			set[frameswap.ResourceKey(name)] = true
		}
	}
	for _, file := range out.files {
		set := removed[file.Rel]
		for line, raw := range file.Text.Lines {
			for _, tok := range frameswap.Tokenize(raw) {
				key := frameswap.ResourceKey(tok.Text)
				if set[key] && file.Resources[key] == nil {
					return fmt.Errorf("%s line %d names removed resource %s", file.Rel, line+1, tok.Text)
				}
			}
		}
		for key, r := range file.Resources {
			if r.Filename == "" || r.Path != "" || missingInSource(p.mod, file.Rel, key) {
				continue
			}
			return fmt.Errorf("%s: resource %s names missing file %s", file.Rel, r.Name, r.Filename)
		}
	}
	return nil
}

// missingInSource reports a resource whose file the source mod already
// lacks, which the converted mod keeps as it is.
func missingInSource(mod *modINIs, rel, key string) bool {
	for _, file := range mod.files {
		if file.Rel != rel {
			continue
		}
		r := file.Resources[key]
		return r != nil && r.Filename != "" && r.Path == ""
	}
	return false
}

func (t *track) check(ctx context.Context, target string, file *iniFile) error {
	u := t.unify
	stride := t.layout.stride
	readSource := func(path string) ([]byte, error) { return readFile(ctx, path) }
	read := func(name string) ([]byte, error) {
		_, rel := t.outputPath(name)
		return readFile(ctx, filepath.Join(target, filepath.FromSlash(rel)))
	}
	if len(t.motion) > 0 {
		for rel, expected := range t.motionSources {
			data, err := readFile(ctx, filepath.Join(target, rel))
			if err != nil {
				return err
			}
			if sha256.Sum256(data) != expected {
				return infra.ContractError(ErrorSourceChanged + ":" + filepath.Join(t.mod.Root, rel))
			}
		}
		for _, step := range t.motion {
			name := t.motionName(step.frame)
			r := file.Resources[frameswap.ResourceKey(t.motionResource(step.frame))]
			_, rel := t.outputPath(name)
			if r == nil || !r.Structured() || r.Stride != motionStride ||
				!platform.SamePathFold(r.Path, filepath.Join(target, filepath.FromSlash(rel))) {
				return fmt.Errorf("invalid motion binding for frame %d", step.frame)
			}
			data, err := read(name)
			if err != nil {
				return err
			}
			if !bytes.Equal(data, step.data) {
				return fmt.Errorf("motion differs for frame %d", step.frame)
			}
		}
		return nil
	}
	base, err := read(t.id + "_base.buf")
	if err != nil {
		return err
	}
	if len(base) != u.count*stride {
		return fmt.Errorf("base holds %d bytes, want %d", len(base), u.count*stride)
	}
	var frames []byte
	slot := make(map[uint32]int, len(u.animated))
	if t.threads() > 0 {
		if frames, err = read(t.id + "_frames.buf"); err != nil {
			return err
		}
		if len(frames) != len(t.counts)*len(u.animated)*stride {
			return fmt.Errorf("frames hold %d bytes", len(frames))
		}
		var mapping []byte
		if t.layout.kind == layoutEFMI {
			mapping, err = read(t.id + "_index.buf")
		} else {
			mapping, err = read(t.id + "_map.buf")
		}
		if err != nil {
			return err
		}
		if t.layout.kind == layoutEFMI {
			if len(mapping) != 4*u.count {
				return fmt.Errorf("vertex index holds %d bytes, want %d", len(mapping), 4*u.count)
			}
			for v := range u.count {
				s := binary.LittleEndian.Uint32(mapping[4*v:])
				if s == 0xffffffff {
					continue
				}
				if int(s) >= len(u.animated) {
					return fmt.Errorf("vertex %d names slot %d of %d", v, s, len(u.animated))
				}
				slot[uint32(v)] = int(s)
			}
		} else {
			if len(mapping) != 4*len(u.animated) {
				return fmt.Errorf("vertex map holds %d bytes, want %d", len(mapping), 4*len(u.animated))
			}
			for s := range len(mapping) / 4 {
				v := binary.LittleEndian.Uint32(mapping[4*s:])
				if int(v) >= u.count {
					return fmt.Errorf("vertex map slot %d names vertex %d of %d", s, v, u.count)
				}
				slot[v] = s
			}
		}
		if len(slot) != len(u.animated) {
			return fmt.Errorf("vertex map names %d moving vertices, want %d", len(slot), len(u.animated))
		}
	}
	record := func(frame int, v uint32) []byte {
		if s, ok := slot[v]; ok {
			offset := (frame*len(u.animated) + s) * stride
			return frames[offset : offset+stride]
		}
		return base[int(v)*stride : int(v)*stride+stride]
	}

	var ids []uint32
	attrs := make([][]byte, len(t.attrs))
	bindings := make(map[*part][][]string)
	for _, p := range t.attrs {
		if p.attributeFrames == nil {
			continue
		}
		if p.family != nil {
			bindings[p] = p.family.variants
			continue
		}
		file.Clocks = t.file.Clocks
		flow := newFlow(file)
		flow.tracked[t.clock] = true
		section := file.callGraph().byName[strings.ToLower(p.texcoordBinding.Section.Name)]
		if section == nil {
			return fmt.Errorf("missing texcoord override for %s", p.name)
		}
		names := make([]string, len(t.counts))
		for state := range flow.gameDrawBindings(section) {
			frame := state.frame(t.clock)
			if frame < 0 || frame == t.clock.Frames {
				continue
			}
			if names[frame] != "" {
				return fmt.Errorf("ambiguous texcoord binding for %s frame %d", p.name, frame)
			}
			names[frame] = state.buffers[uvSlot]
		}
		bindings[p] = [][]string{names}
	}
	if !t.identity {
		for _, p := range t.indices {
			name := p.outputName(t)
			if p.family != nil {
				resource := p.resources()[0].Name
				_, rel := t.outputPath(name)
				want := filepath.Join(target, filepath.FromSlash(rel))
				r := file.Resources[frameswap.ResourceKey(resource)]
				if r == nil || !platform.SamePathFold(r.Path, want) {
					return fmt.Errorf("%s: %s must bind %s", file.Rel, resource, rel)
				}
			}
			data, err := read(name)
			if err != nil {
				return err
			}
			ids = append(ids, decodeIndices(data, p.stride)...)
		}
		if !slices.Equal(ids, u.ids) {
			return fmt.Errorf("index buffers differ from the unified corners")
		}
	}

	for playback := range t.counts {
		frame := t.clock.SourceFrame(playback)
		if err := ctx.Err(); err != nil {
			return err
		}
		original, err := readSourceRecords(readSource, t.position.paths[frame], t.counts[frame], stride)
		if err != nil {
			return err
		}
		if playback == t.clock.InitialFrame {
			initial := t.clock.InitialFrame
			data := original
			if frame != initial {
				data, err = readSourceRecords(readSource, t.position.paths[initial], t.counts[initial], stride)
				if err != nil {
					return err
				}
			}
			for v := range u.count {
				offset := int(u.vertex(initial, uint32(v))) * stride
				if !bytes.Equal(base[v*stride:(v+1)*stride], data[offset:offset+stride]) {
					return fmt.Errorf("initial frame %d vertex %d differs", t.clock.Start+initial, v)
				}
			}
		}
		for a, p := range t.attrs {
			if t.identity && p.attributeFrames == nil {
				continue
			}
			if playback == 0 || p.attributeFrames != nil {
				name := p.attributeName(t, frame)
				if p.attributeFrames != nil {
					_, rel := t.outputPath(name)
					want := filepath.Join(target, filepath.FromSlash(rel))
					for _, variant := range bindings[p] {
						r := file.Resources[frameswap.ResourceKey(variant[frame])]
						if r == nil || !platform.SamePathFold(r.Path, want) {
							return fmt.Errorf("%s: %s must bind %s", file.Rel, variant[frame], rel)
						}
					}
				}
				if attrs[a], err = read(name); err != nil {
					return err
				}
				if len(attrs[a]) != u.count*p.stride {
					return fmt.Errorf("%s holds %d bytes, want %d", p.name, len(attrs[a]), u.count*p.stride)
				}
			}
			if t.identity {
				src, err := readSourceRecords(readSource, p.path(frame), t.counts[frame], p.stride)
				if err != nil {
					return err
				}
				if !bytes.Equal(src, attrs[a]) {
					return fmt.Errorf("frame %d of %s differs", t.clock.Start+frame, p.name)
				}
			}
		}
		if t.identity {
			for v := range u.count {
				if !bytes.Equal(record(playback, uint32(v)), original[v*stride:(v+1)*stride]) {
					return fmt.Errorf("frame %d vertex %d differs", t.clock.Start+frame, v)
				}
			}
			continue
		}
		corners, err := t.frameIndices(ctx, frame)
		if err != nil {
			return err
		}
		if len(corners) != len(ids) {
			return infra.ContractError(fmt.Sprintf("%s:frame %d index count", ErrorSourceChanged, t.clock.Start+frame))
		}
		if _, detail := checkBounds(corners, t.counts[frame], t.clock.Start+frame); detail != "" {
			return infra.ContractError(ErrorSourceChanged + ":" + detail)
		}
		for c, index := range corners {
			if !bytes.Equal(record(playback, ids[c]), original[int(index)*stride:int(index+1)*stride]) {
				return fmt.Errorf("frame %d corner %d position differs", t.clock.Start+frame, c)
			}
		}
		for a, p := range t.attrs {
			data, err := readSourceRecords(readSource, p.path(frame), p.sourceCount(t.counts[frame]), p.stride)
			if err != nil {
				return err
			}
			for c, index := range corners {
				want := data[int(index)*p.stride : int(index+1)*p.stride]
				got := attrs[a][int(ids[c])*p.stride : int(ids[c]+1)*p.stride]
				if !bytes.Equal(got, want) {
					return fmt.Errorf("frame %d corner %d of %s differs", t.clock.Start+frame, c, p.name)
				}
			}
		}
	}
	return nil
}

// hasMarker reports an INI line the converter wrote.
func hasMarker(text *modini.Document) bool {
	return slices.ContainsFunc(text.Lines, func(line string) bool {
		return strings.TrimSpace(strings.TrimSuffix(line, "\r")) == markerBegin
	})
}
