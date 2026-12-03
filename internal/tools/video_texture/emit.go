package videotexture

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
	"nahida.live/desktop/internal/tools/frameswap"
)

const shaderFixesMarker = ".nahida-shader-fixes.json"

func resourceReferences(file *frameswap.File, skip map[int]bool, visit func(string)) {
	for _, ref := range frameswap.CollectReferencesWithResourceNames(file) {
		if skip[ref.Line] {
			continue
		}
		token := ref.Token.Text
		visit(frameswap.ResourceKey(token[strings.LastIndexByte(token, '\\')+1:]))
	}
}

func (p *plan) findDropped(paths map[string]string, infos map[string]frameInfo) {
	converted := make(map[*frameswap.File]map[int]bool)
	for _, edit := range p.groups {
		g := edit.group
		skip := converted[g.File]
		if skip == nil {
			skip = make(map[int]bool)
			converted[g.File] = skip
		}
		for _, branch := range g.Branches {
			for _, slot := range g.Slots {
				skip[branch.Lines[slot.Position].Line] = true
			}
		}
	}
	refs := make(map[string]bool)
	for _, file := range p.mod.Files {
		resourceReferences(file, converted[file], func(key string) { refs[key] = true })
	}

	p.deleted = make(map[*frameswap.File]map[string]bool)
	p.dropped = make(map[string]bool)
	removedResources := make(map[string]bool)
	for _, v := range p.videos {
		deleted := p.deleted[v.file]
		if deleted == nil {
			deleted = make(map[string]bool)
			p.deleted[v.file] = deleted
		}
		var shared bool
		v.anchor = v.resources[0].Section.Header
		for _, r := range v.resources {
			v.anchor = min(v.anchor, r.Section.Header)
			if refs[r.Key] {
				shared = true
				continue
			}
			deleted[r.Key] = true
			removedResources[r.Key] = true
			p.dropped[platform.PathFoldKey(r.Path)] = true
		}
		if shared {
			v.Warnings = append(v.Warnings, WarningSharedFramesKept)
		}
	}
	for _, file := range p.mod.Files {
		for key, r := range file.Resources {
			if r.Path != "" && !p.deleted[file][key] {
				delete(p.dropped, platform.PathFoldKey(r.Path))
			}
		}
	}
	for path := range p.dropped {
		p.removedBytes += infos[paths[path]].size
	}

	leftOut := p.mod.LeftOut(
		func(path string) bool { return p.dropped[platform.PathFoldKey(path)] },
		func(key string) bool { return removedResources[key] },
	)
	for _, path := range leftOut {
		p.dropped[platform.PathFoldKey(path)] = true
		if info, err := os.Stat(path); err == nil {
			p.removedBytes += info.Size()
		}
	}
}

func (p *plan) emitINI(file *frameswap.File, input ApplyInput) ([]byte, error) {
	ed := frameswap.NewEditor(file.Text)
	lines := file.Text.Lines
	for _, edit := range p.groups {
		if edit.group.File == file {
			emitGroup(ed, lines, edit)
		}
	}

	blocks := make(map[int][]string)
	for _, v := range p.videos {
		if v.file != file {
			continue
		}
		block, err := videoSection(ed, p.mod.Root, v, input)
		if err != nil {
			return nil, err
		}
		blocks[v.anchor] = append(blocks[v.anchor], block...)
	}
	dropped := func(section *frameswap.Section) bool {
		return p.deleted[file][frameswap.ResourceKey(section.Name)]
	}
	for i, section := range file.Sections {
		if !dropped(section) {
			ed.InsertBefore(section.Header, blocks[section.Header]...)
			continue
		}
		last := section.Header
		for index := section.Header + 1; index < section.End; index++ {
			if frameswap.StatementText(lines[index]) != "" {
				last = index
			}
		}
		// Blank lines before another dropped section go too, so a run of frame sections leaves one separator.
		// A comment among them, or a Video section taking the next one's place, keeps them.
		if i+1 < len(file.Sections) && dropped(file.Sections[i+1]) && len(blocks[file.Sections[i+1].Header]) == 0 &&
			!slices.ContainsFunc(
				lines[last+1:section.End],
				func(line string) bool { return strings.TrimSpace(line) != "" },
			) {
			last = section.End - 1
		}
		ed.InsertBefore(section.Header, blocks[section.Header]...)
		ed.DropLines(section.Header, last)
	}

	index := 0
	for index < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[index]), ";") {
		index++
	}
	ed.InsertBefore(index, ed.Line(marker+ConverterVersion),
		ed.Line("; Animated textures play from type = Video resources (XXMI DLL 1.3.4-nhd.39 or newer)."),
	)
	return ed.Apply()
}

func emitGroup(ed *frameswap.Editor, lines []string, edit groupEdit) {
	g := edit.group
	first := g.Branches[0]
	outer := frameswap.LineIndent(lines[g.First])
	bodyIndent := frameswap.LineIndent(lines[first.Lines[0].Line])
	for _, line := range first.Lines[1:] {
		indent := frameswap.LineIndent(lines[line.Line])
		if len(indent) < len(bodyIndent) {
			bodyIndent = indent
		}
	}
	replacements := make(map[int]string)
	for i, slot := range g.Slots {
		line := first.Lines[slot.Position]
		replacements[line.Line] = frameswap.RewriteLine(
			lines[line.Line], line.Tokens, map[int]string{slot.Token: edit.videos[i].ID},
		)
	}
	body := make([]string, 0, first.BodyEnd-first.BodyStart)
	for index := first.BodyStart; index < first.BodyEnd; index++ {
		raw, ok := replacements[index]
		if !ok {
			raw = lines[index]
		}
		if strings.TrimSpace(raw) != "" {
			if trimmed, ok := strings.CutPrefix(raw, bodyIndent); ok {
				raw = outer + trimmed
			}
		}
		body = append(body, raw)
	}
	ed.SetLine(g.First, body...)
	ed.DropLines(g.First+1, g.Last)
}

func videoSection(ed *frameswap.Editor, root string, v *video, input ApplyInput) ([]string, error) {
	fps := strconv.FormatFloat(v.fps(input), 'g', 6, 64)
	comment := fmt.Sprintf("; %d frames at %s fps", v.Frames, fps)
	original := v.Clock == clockCounter && input.Timing == timingOriginal
	if original {
		comment = fmt.Sprintf("; %d frames, one every %d game frames", v.Frames, v.Period)
	}
	rel, err := filepath.Rel(v.file.Dir, filepath.Join(root, filepath.FromSlash(v.File)))
	if err != nil {
		return nil, err
	}
	if !strings.Contains(v.resources[0].Filename, "\\") {
		rel = filepath.ToSlash(rel)
	}
	block := []string{
		ed.Line(comment),
		ed.Line("[" + v.ID + "]"),
		ed.Line("type = Video"),
		ed.Line("filename = " + rel),
	}
	if original {
		block = append(block, ed.Line("clock = frame_number"))
		if v.Period != 1 {
			block = append(block, ed.Line("speed = "+strconv.FormatFloat(1/float64(v.Period), 'g', -1, 64)))
		}
	}
	if v.Alpha == alphaStacked {
		block = append(block, ed.Line("alpha = stacked"))
	}
	if v.ColorSpace == colorLinear {
		block = append(block, ed.Line("color_space = Linear"))
	}
	return block, nil
}

func (v *video) fps(input ApplyInput) float64 {
	if v.Clock == clockCounter {
		return input.AssumedFPS / float64(v.Period)
	}
	return v.FPS
}

func (p *plan) writeFiles(ctx context.Context, target string, input ApplyInput, report reportFunc) error {
	skip := make(map[string]bool)
	for _, path := range p.mod.Replaced {
		skip[platform.PathFoldKey(path)] = true
	}
	skip[platform.PathFoldKey(filepath.Join(p.mod.Root, shaderFixesMarker))] = true
	report.send("write", 0, len(p.mod.Files), 0, 0)
	if err := derivedmod.CopyTree(ctx, p.mod.Root, target, func(path string) bool {
		key := platform.PathFoldKey(path)
		return !p.dropped[key] && !skip[key]
	}); err != nil {
		return err
	}
	for index, file := range p.mod.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(p.deleted[file]) != 0 || hasVideo(p, file) {
			data, err := p.emitINI(file, input)
			if err != nil {
				return fmt.Errorf("rewrite %s: %w", file.Rel, err)
			}
			path := filepath.Join(target, filepath.FromSlash(file.Rel))
			release, err := diskio.Acquire(ctx, path)
			if err != nil {
				return err
			}
			err = platform.WriteFileAtomic(path, data, 0o644)
			release()
			if err != nil {
				return err
			}
		}
		report.send("write", index+1, len(p.mod.Files), 0, 0)
	}
	return nil
}

func hasVideo(p *plan, file *frameswap.File) bool {
	for _, v := range p.videos {
		if v.file == file {
			return true
		}
	}
	return false
}

func generate(ctx context.Context, p *plan, target string, input ApplyInput, bin encoderBin, report reportFunc) error {
	if err := p.writeFiles(ctx, target, input, report); err != nil {
		return err
	}
	for index, v := range p.videos {
		output := filepath.Join(target, filepath.FromSlash(v.File))
		if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
			return err
		}
		progress := func(done int) { report.send("encode", done, v.Frames, index+1, len(p.videos)) }
		cmd := ffmpegCommand(ctx, bin.ffmpeg, encodeArgs(v, output, input)...)
		if err := encodeVideo(ctx, cmd, v, output, progress); err != nil {
			return err
		}
	}
	return nil
}
