package videotexture

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/frameswap"
)

const marker = "; nahida-video-texture "

var textureSlot = regexp.MustCompile(`^[vhdgpc]s-t\d+$`)

type plan struct {
	mod           *frameswap.Mod
	videos        []*video
	groups        []groupEdit
	kept          []Kept
	deleted       map[*frameswap.File]map[string]bool
	dropped       map[string]bool
	removedBytes  int64
	counterClocks bool
	files         string
}

type video struct {
	VideoSummary
	file      *frameswap.File
	clock     *frameswap.Clock
	resources []*frameswap.Resource
	paths     []string
	anchor    int
}

type groupEdit struct {
	group  *frameswap.Group
	videos []*video
}

type candidate struct {
	group *frameswap.Group
	slots []candidateSlot
	fps   float64
}

type candidateSlot struct {
	resources []*frameswap.Resource
	paths     []string
}

func loadMod(ctx context.Context, root string) (*frameswap.Mod, error) {
	mod, err := frameswap.Load(ctx, root)
	if errors.Is(err, frameswap.ErrUTF16) {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return nil, infra.ContractError(ErrorUnsupportedINI + ":" + pathErr.Path)
		}
	}
	return mod, err
}

func analyzeMod(ctx context.Context, mod *frameswap.Mod, pathFS *platform.FS, report reportFunc) (*plan, error) {
	p := &plan{mod: mod, videos: []*video{}, kept: []Kept{}}
	report.send("analyze", 0, len(mod.Files), 0, 0)
	var candidates []candidate
	for index, file := range mod.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		candidates = append(candidates, p.findCandidates(file)...)
		report.send("analyze", index+1, len(mod.Files), 0, 0)
	}

	paths := make(map[string]string)
	var unique []string
	for _, c := range candidates {
		for _, slot := range c.slots {
			for _, path := range slot.paths {
				key := platform.PathFoldKey(path)
				if _, ok := paths[key]; !ok {
					paths[key] = path
					unique = append(unique, path)
				}
			}
		}
	}
	infos, err := inspectFrames(ctx, unique, report)
	if err != nil {
		return nil, err
	}
	for _, c := range candidates {
		p.addGroup(c, paths, infos)
	}

	p.findDropped(paths, infos)
	if err := p.nameVideos(pathFS); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *plan) findCandidates(file *frameswap.File) []candidate {
	matches := frameswap.FindClocks(file, p.mod.Files)
	clocks, rejected := matches.Resolve(nil)
	p.addRejections(rejected)
	file.Clocks = make(map[string]*frameswap.Clock, len(clocks))
	for _, clock := range clocks {
		file.Clocks[clock.Variable] = clock
	}
	for _, section := range file.Sections {
		groups, rejected := frameswap.FindGroupsWithResourceNames(file, section, file.Clocks)
		p.addRejections(rejected)
		file.Groups = append(file.Groups, groups...)
	}

	constants := frameswap.ConstantValues(file, p.mod.Files)
	sections := make(map[string]int)
	for _, section := range file.Sections {
		sections[frameswap.ResourceKey(section.Name)]++
	}
	var out []candidate
	for _, group := range file.Groups {
		if group.Reason != "" {
			p.addRejections([]frameswap.Rejection{group.Rejection()})
			continue
		}
		if len(group.Slots) == 0 {
			continue
		}
		c := candidate{group: group}
		if group.Clock.Counter == nil {
			expr, ok := frameswap.ParseExpr(group.Clock.Rate)
			if ok {
				c.fps, ok = expr.EvalAtTime(constants, 1)
			}
			if !ok || c.fps <= 0 || math.IsNaN(c.fps) || math.IsInf(c.fps, 0) {
				p.kept = append(p.kept, Kept{
					Part:   file.Rel + ": $" + group.Clock.Variable,
					Reason: frameswap.ReasonClockRangeMutable, Detail: group.Clock.Rate,
				})
				continue
			}
		}
		for _, slot := range group.Slots {
			resources, reason, detail := slotResources(group, slot, sections)
			if reason != "" {
				p.keepSlot(group, slot.Key, reason, detail)
				break
			}
			c.slots = append(c.slots, resources)
		}
		if len(c.slots) == len(group.Slots) {
			out = append(out, c)
		}
	}
	return out
}

func (p *plan) addRejections(rejections []frameswap.Rejection) {
	for _, rejection := range rejections {
		p.kept = append(p.kept, Kept(rejection))
	}
}

func (p *plan) keepSlot(group *frameswap.Group, slot, reason, detail string) {
	p.kept = append(p.kept, Kept{
		Part: group.File.Rel + ": [" + group.Section.Name + "] " + slot, Reason: reason, Detail: detail,
	})
}

func slotResources(
	group *frameswap.Group,
	slot *frameswap.Slot,
	sections map[string]int,
) (candidateSlot, string, string) {
	if slot.Kind != frameswap.SlotResource || (slot.Key != "this" && !textureSlot.MatchString(slot.Key)) {
		return candidateSlot{}, ReasonSlotNotTexture, ""
	}
	var out candidateSlot
	for index, branch := range group.Branches {
		line := branch.Lines[slot.Position]
		value := slot.Values[index]
		_, rhs, ok := strings.Cut(line.Text, "=")
		if !ok || strings.TrimSpace(rhs) != value || !frameswap.IsResourceToken(value) {
			return candidateSlot{}, ReasonSlotFormUnsupported, line.Text
		}
		resource := group.File.Resources[frameswap.ResourceKey(value)]
		if resource == nil || resource.Path == "" {
			return candidateSlot{}, frameswap.ReasonResourceMissing, value
		}
		if sections[resource.Key] != 1 || !textureResource(group.File, resource) {
			return candidateSlot{}, ReasonResourceKeysUnsupported, value
		}
		if !strings.EqualFold(filepath.Ext(resource.Path), ".dds") {
			return candidateSlot{}, ReasonResourceNotDDS, resource.Filename
		}
		out.resources = append(out.resources, resource)
		out.paths = append(out.paths, resource.Path)
	}
	return out, "", ""
}

func textureResource(file *frameswap.File, r *frameswap.Resource) bool {
	var filename, typ bool
	for index := r.Section.Header + 1; index < r.Section.End; index++ {
		line := frameswap.StatementText(file.Text.Lines[index])
		if line == "" {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "filename":
			if filename || strings.TrimSpace(value) == "" {
				return false
			}
			filename = true
		case "type":
			if typ || !strings.EqualFold(strings.TrimSpace(value), "Texture2D") {
				return false
			}
			typ = true
		default:
			return false
		}
	}
	return filename
}

func (p *plan) addGroup(c candidate, paths map[string]string, infos map[string]frameInfo) {
	edit := groupEdit{group: c.group}
	for i, slot := range c.slots {
		v, reason, detail := makeVideo(c, i, slot, paths, infos)
		if reason != "" {
			p.keepSlot(c.group, c.group.Slots[i].Key, reason, detail)
			return
		}
		edit.videos = append(edit.videos, v)
	}
	for i, v := range edit.videos {
		if existing := p.sharedVideo(v); existing != nil {
			existing.resources = append(existing.resources, v.resources...)
			edit.videos[i] = existing
			continue
		}
		p.videos = append(p.videos, v)
		p.counterClocks = p.counterClocks || v.Clock == clockCounter
	}
	p.groups = append(p.groups, edit)
}

func (p *plan) sharedVideo(v *video) *video {
	for _, existing := range p.videos {
		if existing.clock == v.clock && slices.EqualFunc(existing.paths, v.paths, platform.SamePathFold) {
			return existing
		}
	}
	return nil
}

func makeVideo(
	c candidate, index int, slot candidateSlot, paths map[string]string, infos map[string]frameInfo,
) (*video, string, string) {
	first := infos[paths[platform.PathFoldKey(slot.paths[0])]]
	summary := VideoSummary{
		INI: c.group.File.Rel, Section: c.group.Section.Name, Slot: c.group.Slots[index].Key,
		Frames: len(slot.paths), Width: first.width, Height: first.height, Clock: clockTime, FPS: c.fps,
		Alpha: alphaNone, ColorSpace: colorLinear, Warnings: []string{},
	}
	if first.srgb {
		summary.ColorSpace = colorSRGB
	}
	if counter := c.group.Clock.Counter; counter != nil {
		summary.Clock, summary.Period = clockCounter, counter.Period
	}
	var transparent, mipmaps bool
	for i, path := range slot.paths {
		info := infos[paths[platform.PathFoldKey(path)]]
		switch {
		case info.reason != "":
			return nil, info.reason, strings.TrimSpace(slot.resources[i].Filename + " " + info.detail)
		case info.width != first.width || info.height != first.height:
			return nil, ReasonTextureSizeMismatch, slot.resources[i].Filename
		case info.srgb != first.srgb:
			return nil, ReasonColorSpaceMixed, slot.resources[i].Filename
		}
		transparent = transparent || info.alpha
		mipmaps = mipmaps || info.mipmaps
	}
	if transparent || first.height%2 != 0 {
		summary.Alpha = alphaStacked
		if !transparent {
			summary.Warnings = append(summary.Warnings, WarningStackedForHeight)
		}
	}
	if first.width%2 != 0 {
		summary.Warnings = append(summary.Warnings, WarningWidthPadded)
	}
	if mipmaps {
		summary.Warnings = append(summary.Warnings, WarningMipmapsDropped)
	}
	width, height := encodedSize(summary)
	if !videoFits(width, height) {
		return nil, ReasonVideoTooLarge, fmt.Sprintf("%dx%d", width, height)
	}
	return &video{
		VideoSummary: summary, file: c.group.File, clock: c.group.Clock, resources: slot.resources, paths: slot.paths,
	}, "", ""
}

func encodedSize(summary VideoSummary) (int, int) {
	height := summary.Height
	if summary.Alpha == alphaStacked {
		height *= 2
	}
	return (summary.Width + 1) &^ 1, (height + 1) &^ 1
}

func (p *plan) summaries() []VideoSummary {
	out := make([]VideoSummary, 0, len(p.videos))
	for _, v := range p.videos {
		summary := v.VideoSummary
		summary.Warnings = slices.Clone(summary.Warnings)
		out = append(out, summary)
	}
	return out
}

func (p *plan) digest(files string) string {
	h := sha256.New()
	encoder := json.NewEncoder(h)
	_ = encoder.Encode(files)
	_ = encoder.Encode(p.summaries())
	_ = encoder.Encode(p.kept)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (p *plan) nameVideos(pathFS *platform.FS) error {
	names := make(map[*frameswap.File]map[string]bool)
	files := make(map[string]bool)
	for _, v := range p.videos {
		used := names[v.file]
		if used == nil {
			used = make(map[string]bool)
			for _, section := range v.file.Sections {
				used[frameswap.ResourceKey(section.Name)] = true
			}
			names[v.file] = used
		}
		base := videoName(v.resources[:v.Frames])
		if strings.EqualFold(base, "Resource") {
			for n := 1; ; n++ {
				base = "ResourceVideo" + strconv.Itoa(n)
				if !used[frameswap.ResourceKey(base)] {
					break
				}
			}
		}
		name := base
		if used[frameswap.ResourceKey(name)] {
			name = base + "Video"
			for n := 2; used[frameswap.ResourceKey(name)]; n++ {
				name = base + "Video" + strconv.Itoa(n)
			}
		}
		v.ID = name
		used[frameswap.ResourceKey(name)] = true

		stem := pathFS.SanitizeWindowsFilename(name[len("Resource"):], "_")
		if !pathFS.IsValidWindowsFilename(stem + ".mp4") {
			stem = "_" + stem
		}
		dir := filepath.Dir(v.paths[0])
		for n := 1; ; n++ {
			filename := stem + ".mp4"
			if n > 1 {
				filename = stem + strconv.Itoa(n) + ".mp4"
			}
			if !pathFS.IsValidWindowsFilename(filename) || platform.IsUnaddressableName(filename) {
				return fmt.Errorf("video filename for %s: %w", name, platform.ErrInvalidWindowsFilename)
			}
			path := filepath.Join(dir, filename)
			key := platform.PathFoldKey(path)
			if files[key] {
				continue
			}
			if _, err := os.Lstat(path); err == nil {
				continue
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			rel, err := filepath.Rel(p.mod.Root, path)
			if err != nil {
				return err
			}
			v.File = filepath.ToSlash(rel)
			files[key] = true
			break
		}
	}
	return nil
}

func videoName(resources []*frameswap.Resource) string {
	common := resources[0].Name
	for _, r := range resources[1:] {
		for !strings.HasPrefix(strings.ToLower(r.Name), strings.ToLower(common)) {
			common = common[:len(common)-1]
		}
	}
	trimmed := strings.TrimRight(common, "-_.")
	if trimmed != common {
		return trimmed
	}
	return strings.TrimRight(strings.TrimRight(common, "0123456789"), "-_.")
}
