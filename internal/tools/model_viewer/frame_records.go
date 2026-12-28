package modelviewer

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/frameswap"
)

const modelViewerFrameRecordsKind ModelViewerComputeDeformerKind = "vertex_frame_records_v1"

type ModelViewerRecordTrack struct {
	MeshIDs    []string                       `json:"meshIds"`
	Base       ModelViewerComputeBinarySource `json:"base"`
	Frames     ModelViewerComputeBinarySource `json:"frames"`
	Map        ModelViewerComputeBinarySource `json:"map"`
	FrameCount int                            `json:"frameCount"`
	FrameStart int                            `json:"frameStart"`
	Normalize  bool                           `json:"normalize"`
	mapData    []byte
}

var recordDefineRE = regexp.MustCompile(`(?im)^\s*#define\s+(WORDS|COUNT|FRAMES)\s+(\d+)\s*$`)

var recordCounterPhaseRE = regexp.MustCompile(`^\(\$(\w+)-\((-?\d+)\)\)\+\(\(\$\w+%(\d+)\)/(\d+)\)$`)

type recordClock struct {
	variable     string
	start, count int
	fps          float64
	rate         *ModelViewerAnimationRate
}

type recordExpression struct {
	value      string
	clauses    []modelViewerConditionClause
	reassigned bool
}

func recordShaderClocks(sections []modINISection) (map[string]string, map[string]recordExpression) {
	shaders := make(map[string]string)
	expressions := make(map[string]recordExpression)
	commands := make(map[string]modINISection)
	for _, s := range sections {
		if strings.EqualFold(s.Header, "CommandList") {
			commands[strings.ToLower(s.Header+s.Name)] = s
		}
	}
	visit := func(section modINISection, phase string, run func(string, string)) {
		modelViewerSectionAssignments(section, func(key, value string) {
			switch key {
			case "x187":
				phase = strings.ToLower(value)
			case "run":
				run(strings.ToLower(value), phase)
			}
		})
	}
	for _, s := range sections {
		if !strings.EqualFold(s.Header, "Present") {
			continue
		}
		walkModelViewerBranchLines(s.Lines, func(line string, clauses []modelViewerConditionClause) {
			line, _, _ = strings.Cut(line, ";")
			left, right, ok := strings.Cut(line, "=")
			key := strings.ToLower(modelViewerAssignmentTarget(left))
			if !ok || !strings.HasPrefix(key, "$") {
				return
			}
			if prev, exists := expressions[key]; exists {
				if prev.reassigned {
					return
				}
				if clock, parsed := frameswap.ParseExpr(prev.value); parsed && clock.HasTime() {
					prev.reassigned = true
					expressions[key] = prev
					return
				}
			}
			expressions[key] = recordExpression{value: strings.TrimSpace(right), clauses: clauses}
		})
		visit(s, "", func(name, phase string) {
			if cmd, ok := commands[name]; ok {
				visit(cmd, phase, func(shader, p string) { shaders[shader] = p })
			} else {
				shaders[name] = phase
			}
		})
	}
	return shaders, expressions
}

func recordFrameRemaps(sections []modINISection) map[string]*frameswap.Clock {
	var text frameswap.Text
	for _, s := range sections {
		if strings.EqualFold(s.Header, "Constants") || strings.EqualFold(s.Header, "Present") {
			text.Lines = append(text.Lines, "["+s.Header+"]")
			text.Lines = append(text.Lines, s.Lines...)
		}
	}
	return frameswap.ParseFrameRemaps(&text)
}

func resolveRecordClock(
	phase string,
	expressions map[string]recordExpression,
	defaults map[string]float64,
	count int,
) (recordClock, bool) {
	if count < 2 || count > maxModelViewerComputePoseFrames {
		return recordClock{}, false
	}
	expression := expressions[phase].value
	compact := strings.Join(strings.Fields(strings.ToLower(expression)), "")
	if m := recordCounterPhaseRE.FindStringSubmatch(compact); m != nil {
		start, err := strconv.Atoi(m[2])
		period, e := strconv.Atoi(m[3])
		if err != nil || e != nil || period <= 0 || m[3] != m[4] || start < -1<<20 || start > 1<<20 {
			return recordClock{}, false
		}
		return recordClock{
			variable: modelViewerNormalizeKey(m[1]),
			start:    start,
			count:    count,
			fps:      computeGameFramesPerSecond / float64(period),
		}, true
	}
	rate, frames, ok := strings.Cut(expression, "%")
	n, err := strconv.Atoi(strings.TrimSpace(frames))
	parsed, valid := frameswap.ParseExpr(rate)
	if !ok || err != nil || n != count || !valid || !parsed.IsRate() {
		return recordClock{}, false
	}
	multiply, divide := parsed.RateVariables()
	unit := map[string]float64{}
	for _, factors := range [][]string{multiply, divide} {
		for _, id := range factors {
			if _, declared := defaults[id]; !declared {
				return recordClock{}, false
			}
			unit[id] = 1
		}
	}
	scale, valid := parsed.EvalAtTime(unit, 1)
	if !valid || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return recordClock{}, false
	}
	fps, rateDefined := parsed.EvalAtTime(defaults, 1)
	if !rateDefined {
		// All factors are declared and the unit rate is valid, so a variable divisor is zero.
		fps = 0
	}
	if fps < 0 || math.IsNaN(fps) || math.IsInf(fps, 0) {
		return recordClock{}, false
	}
	// The converter names the phase after the discrete clock whose value still gates unconverted draw branches.
	phaseKey := modelViewerNormalizeKey(phase)
	for _, prefix := range []string{"nhdfiphase", "nhdcaphase"} {
		scope, variable, found := strings.Cut(phaseKey, prefix)
		if !found {
			continue
		}
		variable = scope + variable
		original, ok := frameswap.ParseExpr(expressions["$"+variable].value)
		if !ok {
			return recordClock{}, false
		}
		start, valid := original.EvalAtTime(defaults, 0)
		if !valid {
			if rateDefined {
				return recordClock{}, false
			}
			discrete, reason := frameswap.ParseClock(original, defaults)
			if reason != "" {
				return recordClock{}, false
			}
			start = float64(discrete.Start)
		}
		if math.Abs(start) > 1<<20 || start != math.Trunc(start) {
			return recordClock{}, false
		}
		clock := recordClock{variable: variable, start: int(start), count: count, fps: fps}
		if fps == 0 || len(unit) > 0 {
			clock.rate = &ModelViewerAnimationRate{Scale: scale, Multipliers: multiply, Divisors: divide}
		}
		return clock, true
	}
	return recordClock{}, false
}

type recordPass struct {
	frames, index, base string
	outputs             []string
}

func recordBindings(s modINISection) recordPass {
	var p recordPass
	var uav string
	copied := map[string]string{}
	dispatched := false
	modelViewerSectionAssignments(s, func(key, value string) {
		resource := modelViewerNormalizeKey(modelViewerResourceToken(value))
		target := modelViewerNormalizeKey(modelViewerResourceToken(key))
		switch key {
		case "cs-t50":
			if !dispatched {
				p.frames = resource
			}
		case "cs-t51":
			if !dispatched {
				p.index = resource
			}
		case "cs-u5":
			if !dispatched {
				uav = resource
			}
		case "dispatch":
			dispatched = true
			p.base = uav
			if base, ok := copied[uav]; ok {
				p.base = base
			}
		default:
			if target == "" {
				return
			}
			if !dispatched {
				copied[target] = resource
				return
			}
			if modelViewerUAVReference(value) == "cs-u5" || resource == uav || slices.Contains(p.outputs, resource) {
				p.outputs = append(p.outputs, target)
			}
		}
	})
	return p
}

func readRecordTrack(inputFiles *modFiles,
	ctx context.Context,
	root string,
	p recordPass,
	resources map[string]modelViewerResource,
	stride, count, moving int,
) (ModelViewerRecordTrack, error) {
	var track ModelViewerRecordTrack
	get := func(id string, recordSize int) (ModelViewerComputeBinarySource, error) {
		r := resources[id]
		if r.Stride > 0 && r.Stride != recordSize {
			return ModelViewerComputeBinarySource{}, fmt.Errorf(
				"%s: stride %d, expected %d",
				r.Filename,
				r.Stride,
				recordSize,
			)
		}
		r.Stride = recordSize
		source, ok := modelViewerComputeSource(inputFiles, root, r)
		if !ok || source.ByteLength > maxModelViewerBufferFileBytes {
			return source, fmt.Errorf("%s: invalid %d-byte records", r.Filename, recordSize)
		}
		return source, nil
	}
	var err error
	if track.Base, err = get(p.base, stride); err != nil {
		return track, err
	}
	if track.Frames, err = get(p.frames, stride); err != nil {
		return track, err
	}
	if index := resources[p.index]; !strings.EqualFold(index.Format, "DXGI_FORMAT_R32_UINT") &&
		!strings.EqualFold(index.Format, "R32_UINT") {
		return track, fmt.Errorf("%s: expected a uint32 vertex map, found %q", index.Filename, index.Format)
	}
	if track.Map, err = get(p.index, 4); err != nil {
		return track, err
	}
	vertices := int(track.Base.ByteLength) / stride
	if moving <= 0 || moving > vertices || track.Map.ByteLength != int64(moving)*4 ||
		track.Frames.ByteLength != int64(count)*int64(moving)*int64(stride) {
		return track, fmt.Errorf(
			"frame dimensions disagree: base=%s frames=%s map=%s",
			track.Base.sourcePath,
			track.Frames.sourcePath,
			track.Map.sourcePath,
		)
	}
	track.mapData, err = readModelViewerComputeRecords(ctx, track.Map, nil, moving, false)
	if err != nil {
		return track, err
	}
	seen := make([]bool, vertices)
	for i := range moving {
		if i%4096 == 0 && ctx.Err() != nil {
			return track, ctx.Err()
		}
		v := binary.LittleEndian.Uint32(track.mapData[i*4:])
		if uint64(v) >= uint64(vertices) || seen[v] {
			return track, fmt.Errorf("%s: invalid or repeated vertex %d", track.Map.sourcePath, v)
		}
		seen[v] = true
	}
	track.FrameCount = count
	return track, nil
}

type recordShaderLayout struct {
	stride, moving, frames int
	normalize              bool
}

func parseRecordShader(shader string) (recordShaderLayout, bool) {
	compact := compactModelViewerShader(shader)
	for _, part := range []string{
		"structuredbuffer<record>frames:register(t50)", "buffer<uint>map:register(t51)",
		"iniparams.load(int2(187,0)).x", "frames[a*count+k]", "frames[b*count+k]",
		"store3(result,0,lerp(load3(a,0),load3(b,0),t))",
	} {
		if !strings.Contains(compact, part) {
			return recordShaderLayout{}, false
		}
	}
	legacy := strings.Contains(compact, "rwstructuredbuffer<record>output:register(u5)") &&
		strings.Contains(compact, "output[map[k]]=result")
	modern := strings.Contains(compact, "rwbuffer<uint>output:register(u5)") &&
		strings.Contains(compact, "storerecord(map[k],result)")
	if !legacy && !modern {
		return recordShaderLayout{}, false
	}
	var layout recordShaderLayout
	for _, match := range recordDefineRE.FindAllStringSubmatch(shader, -1) {
		value, err := strconv.Atoi(match[2])
		if err != nil {
			return recordShaderLayout{}, false
		}
		switch strings.ToUpper(match[1]) {
		case "WORDS":
			if value != 6 && value != 10 && value != 14 {
				return recordShaderLayout{}, false
			}
			layout.stride = value * 4
		case "FRAMES":
			layout.frames = value
		case "COUNT":
			layout.moving = value
		}
	}
	layout.normalize = strings.Contains(compact, "rsqrt(length2)")
	return layout, layout.stride > 0 && layout.moving > 0 && layout.frames >= 2
}

func detectRecordAnimations(inputFiles *modFiles,
	ctx context.Context,
	root, dir string,
	sections []modINISection,
	meshes []modelViewerDirectMesh,
	warn func(string),
) ([]ModelViewerComputeDeformerTransport, []modelViewerPreparedAnimationClip) {
	shaders, expressions := recordShaderClocks(sections)
	resources := modelViewerResourceMap(collectModelViewerResources(sections))
	constants := map[string]float64{}
	defaults := collectModelViewerDefaultVariables(sections)
	for key, value := range defaults {
		if f, ok := anyToFloat(value); ok {
			constants[key] = f
		}
	}
	var deformers []ModelViewerComputeDeformerTransport
	var clips []modelViewerPreparedAnimationClip
	var remaps map[string]*frameswap.Clock
	groups := map[string]int{}
	for _, s := range sections {
		if !strings.EqualFold(s.Header, "CustomShader") {
			continue
		}
		phase := shaders[strings.ToLower(s.Header+s.Name)]
		if expressions[phase].value == "" {
			continue
		}
		shader, ok := readModelViewerComputeShader(inputFiles, root, dir, modelViewerSectionValue(s, "cs"))
		if !ok {
			continue
		}
		layout, known := parseRecordShader(shader)
		if !known {
			continue
		}
		clock, ok := resolveRecordClock(phase, expressions, constants, layout.frames)
		if !ok {
			warn(fmt.Sprintf("Skipped frame record shader %s: invalid clock %s", s.Name, phase))
			continue
		}
		guard := expressions[phase].clauses
		if len(guard) > 0 && clock.rate == nil {
			clock.rate = &ModelViewerAnimationRate{Scale: clock.fps}
		}
		pass := recordBindings(s)
		track, err := readRecordTrack(inputFiles, ctx, root, pass, resources, layout.stride, clock.count, layout.moving)
		if err != nil {
			if ctx.Err() == nil {
				warn(fmt.Sprintf("Skipped frame record shader %s: %v", s.Name, err))
			}
			continue
		}
		var ids []string
		for _, mesh := range meshes {
			for _, out := range pass.outputs {
				if mesh.positionResource != "" && mesh.positionResource != out {
					continue
				}
				if file := resources[out].Filename; file != "" &&
					platform.SamePathFold(file, resources[pass.base].Filename) &&
					platform.SamePathFold(file, mesh.positionFile) {
					ids = append(ids, mesh.id)
					break
				}
			}
		}
		if len(ids) == 0 {
			continue
		}
		track.MeshIDs = ids
		track.FrameStart = clock.start
		track.Normalize = layout.normalize
		index, exists := groups[clock.variable]
		if !exists {
			index = len(deformers)
			id := "frame-records:" + clock.variable
			deformers = append(
				deformers,
				ModelViewerComputeDeformerTransport{
					Kind:              modelViewerFrameRecordsKind,
					ID:                id,
					meshSourceOffsets: map[string]uint32{},
				},
			)
			clip := buildModelViewerFrameRange(
				clock.variable,
				clock.fps,
				clock.start,
				clock.start+clock.count-1,
			)
			if remaps == nil && expressions["$"+clock.variable].reassigned {
				remaps = recordFrameRemaps(sections)
			}
			if remap := remaps[clock.variable]; remap != nil && remap.Start == clock.start &&
				remap.Frames == clock.count {
				for slot, frame := range clip.Frames {
					frame.Values[clock.variable] = float64(clock.start + remap.SourceFrame(slot))
				}
			}
			clip.DeformerID = id
			clip.Rate = clock.rate
			clip.recordGuard = guard
			clips = append(clips, *clip)
			groups[clock.variable] = index
		}
		d := &deformers[index]
		if !slices.Equal(clips[index].recordGuard, guard) || !reflect.DeepEqual(clips[index].Rate, clock.rate) ||
			clips[index].FrameStart != clock.start ||
			clips[index].FPS != clock.fps ||
			clips[index].FrameEnd-clips[index].FrameStart+1 != clock.count ||
			slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(d.MeshIDs, id) }) {
			warn(fmt.Sprintf("Skipped conflicting frame record shader %s", s.Name))
			continue
		}
		for _, id := range ids {
			d.meshSourceOffsets[id] = uint32(d.VertexCount)
		}
		d.MeshIDs = append(d.MeshIDs, ids...)
		d.VertexCount += int(track.Base.ByteLength) / layout.stride
		d.RecordTracks = append(d.RecordTracks, track)
	}
	return deformers, clips
}
