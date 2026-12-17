package modelviewer

import (
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
)

const maxGenshinFaceVertices = 8192

type GenshinFaceMorph struct {
	Form     string             `json:"form,omitempty"`
	Base     []float32          `json:"base"`
	Delta    []float32          `json:"delta"`
	Variants modelViewerOffsets `json:"variants"`
}

type ViewerFaceMorph struct {
	morph   *GenshinFaceMorph
	offsetY float32
}

func (t *ModelViewerTransport) ResolveFaceMorphs(resolved map[string]any, form string) []ViewerFaceMorph {
	var active []ViewerFaceMorph
	for i := range t.FaceMorphs {
		morph := &t.FaceMorphs[i]
		if !viewerFormVisible(morph.Form, form) {
			continue
		}
		if y, ok := morph.Variants.resolve(resolved); ok {
			active = append(active, ViewerFaceMorph{morph, y})
		}
	}
	return active
}

type genshinFaceInputs struct {
	base, key string
	count     int
}

type genshinFaceShader struct {
	output string
	inputs genshinFaceInputs
}

type genshinFaceBindings struct {
	shaders map[string]genshinFaceShader
	buffers map[string]*genshinFaceBuffer
	bound   []modelViewerSymbolicAssignment
}

type genshinFaceBuffer struct {
	copied ModelViewerDNF
	writes []modelViewerSymbolicAssignment
}

func (b *genshinFaceBindings) copyThis(resource string, when ModelViewerDNF) {
	if resource == "" {
		return
	}
	if b.buffers == nil {
		b.buffers = make(map[string]*genshinFaceBuffer)
	}
	key := modelViewerNormalizeKey(resource)
	buffer := b.buffers[key]
	if buffer == nil || modelViewerDNFIsTrue(when) {
		b.buffers[key] = &genshinFaceBuffer{copied: when}
		return
	}

	// A fresh copy cancels earlier shader writes only on the branches that take it.
	buffer.copied = modelViewerDNFMergeExact(buffer.copied, when)
	if len(buffer.writes) > 0 {
		buffer.writes = append(buffer.writes, modelViewerSymbolicAssignment{conditions: when})
	}
}

func (b *genshinFaceBindings) dispatch(name string, when ModelViewerDNF) {
	shader, ok := b.shaders[name]
	buffer := b.buffers[shader.output]
	if !ok || buffer == nil {
		return
	}
	if active := modelViewerDNFAnd(buffer.copied, when); len(active) > 0 {
		buffer.writes = append(buffer.writes, modelViewerSymbolicAssignment{resource: name, conditions: active})
	}
}

func (b *genshinFaceBindings) bind(resource string, when ModelViewerDNF) {
	if modelViewerDNFIsTrue(when) {
		b.bound = nil
	} else if len(b.bound) > 0 {
		b.bound = append(b.bound, modelViewerSymbolicAssignment{conditions: when})
	}
	buffer := b.buffers[modelViewerNormalizeKey(resource)]
	if buffer == nil {
		return
	}
	for _, write := range buffer.writes {
		write.conditions = modelViewerDNFAnd(write.conditions, when)
		if len(write.conditions) > 0 {
			b.bound = append(b.bound, write)
		}
	}
}

func (s modelViewerGeometryScan) genshinFaceShaders(folder string) map[string]genshinFaceShader {
	var shaders map[string]genshinFaceShader
	for _, section := range s.sections {
		if !strings.EqualFold(section.Header, "CustomShader") {
			continue
		}
		output := modelViewerResourceToken(modelViewerSectionValue(section, "cs-u1"))
		if output == "" || !strings.EqualFold(modelViewerSectionValue(section, "Resource"+output), "copy cs-u1") {
			continue
		}
		dispatch := strings.Split(modelViewerSectionValue(section, "dispatch"), ",")
		if len(dispatch) != 3 || strings.TrimSpace(dispatch[1]) != "1" || strings.TrimSpace(dispatch[2]) != "1" {
			continue
		}
		count, err := strconv.Atoi(strings.TrimSpace(dispatch[0]))
		if err != nil || count <= 0 || count > maxGenshinFaceVertices {
			continue
		}
		source, ok := readModelViewerComputeShader(
			s.paths.source,
			folder,
			s.iniDir,
			modelViewerSectionValue(section, "cs"),
		)
		if !ok || !modelViewerShaderContainsAll(compactModelViewerShader(source), []string{
			"structvb0{float3position;float3normal;float4tangent;}",
			"rwstructuredbuffer<vb0>rw_buffer:register(u1);",
			"structuredbuffer<vb0>base:register(t0);", "structuredbuffer<vb0>key:register(t1);",
			"[numthreads(1,1,1)]",
			"{rw_buffer[dtid.x].position+=key[dtid.x].position-base[dtid.x].position;}",
		}) {
			continue
		}
		if shaders == nil {
			shaders = make(map[string]genshinFaceShader)
		}
		shaders[modelViewerNormalizeKey(section.Header+section.Name)] = genshinFaceShader{
			output: modelViewerNormalizeKey(output),
			inputs: genshinFaceInputs{
				base:  modelViewerNormalizeKey(modelViewerResourceToken(modelViewerSectionValue(section, "cs-t0"))),
				key:   modelViewerNormalizeKey(modelViewerResourceToken(modelViewerSectionValue(section, "cs-t1"))),
				count: count,
			},
		}
	}
	return shaders
}

func (p *modelViewerPreparedGeometry) genshinFaceMorphs(folder string) []GenshinFaceMorph {
	var morphs []GenshinFaceMorph
	for i, scan := range p.scans {
		shaders := scan.genshinFaceShaders(folder)
		if len(shaders) == 0 {
			continue
		}

		resources := modelViewerResourceMap(scan.resources)
		roots := newModelViewerSymbolicRootScanner(scan.sections, modelViewerConditionVariables{
			defaults: collectModelViewerDefaultVariables(scan.sections),
		})
		roots.faceShaders = shaders
		byInputs := make(map[genshinFaceInputs]int)
		faceVariables := make(map[string]bool)
		form := p.textures[i].form

		// A face-only subdirectory belongs to the form that draws the character.
		for form != "" && form != "." && !slices.ContainsFunc(p.forms, func(f ModelViewerForm) bool {
			return f.ID == form || strings.HasPrefix(f.ID, form+"::")
		}) {
			form = path.Dir(form)
		}
		for _, section := range scan.sections {
			if !strings.EqualFold(section.Header, "TextureOverride") || modelViewerSectionValue(section, "hash") == "" {
				continue
			}
			state, _, err := roots.scan(section, nil)
			if err != nil {
				continue
			}
			for _, binding := range effectiveModelViewerSymbolicAssignments(state.face.bound) {
				if binding.resource == "" {
					continue
				}
				inputs := shaders[binding.resource].inputs
				index, exists := byInputs[inputs]
				if !exists {
					morph, ok := scan.faceMorph(folder, inputs.count, resources[inputs.base], resources[inputs.key])
					if !ok {
						continue
					}
					morph.Form = form
					index = len(morphs)
					byInputs[inputs] = index
					morphs = append(morphs, morph)
				}
				morph := &morphs[index]
				offset, variants := state.offsets.forDraw(binding.conditions)
				morph.Variants = append(
					morph.Variants,
					modelViewerOffset{Conditions: binding.conditions, OffsetY: offset},
				)
				morph.Variants = append(morph.Variants, variants...)
				if form != p.textures[i].form {
					addModelViewerConditionVariables(faceVariables, binding.conditions)
					for _, variant := range variants {
						addModelViewerConditionVariables(faceVariables, variant.Conditions)
					}
				}
			}
		}
		for id := range faceVariables {
			if name, ok := p.variableNames[id]; ok && name.Form == p.textures[i].form {
				name.Form = form
				p.variableNames[id] = name
			}
		}
	}
	return morphs
}

func (s modelViewerGeometryScan) faceMorph(
	folder string,
	count int,
	base, key modelViewerResource,
) (GenshinFaceMorph, bool) {
	var positions [2][]float32
	for i, resource := range [2]modelViewerResource{base, key} {
		file, ok := s.paths.modBufferPath(folder, resource.Filename)
		if !ok || resource.Stride != 40 {
			return GenshinFaceMorph{}, false
		}
		size, err := s.paths.fileSize(file)
		if err != nil || size < int64(count*40) || size%40 != 0 || size > maxGenshinFaceVertices*40 {
			return GenshinFaceMorph{}, false
		}
		positions[i], err = readModelViewerShapePositions(s.paths, file, 40, nil, count)
		if err != nil {
			return GenshinFaceMorph{}, false
		}
	}
	morph := GenshinFaceMorph{Base: positions[0], Delta: positions[1]}
	for i := range morph.Delta {
		morph.Delta[i] -= morph.Base[i]
	}
	for i := 0; i < len(morph.Delta); i += 3 {
		d := morph.Delta[i:]
		if !finiteMotionPosition(d[0], d[1], d[2]) {
			return GenshinFaceMorph{}, false
		}
	}
	return morph, true
}

const faceMatchPrecision = 1e-5

// A rest expression can displace a whole group of vertices. Use only a displacement
// shared by a majority of source indices, and only for matching the exported base.
func faceBaseShift(base [][3]float64, positions []float32) [3]float64 {
	votes := make(map[[3]float64]int)
	for i, point := range base {
		var shift [3]float64
		for axis := range point {
			delta := point[axis] - float64(positions[3*i+axis])
			shift[axis] = math.Round(delta/faceMatchPrecision) * faceMatchPrecision
		}
		votes[shift]++
		if votes[shift] > len(base)/2 && squaredDistance(shift, [3]float64{}) <= originalSameVertex*originalSameVertex {
			return shift
		}
	}
	return [3]float64{}
}

// FacePositions applies the mod's bind-pose deltas before expressions and returns the post-skinning Y offset.
func (o *CharacterOriginal) FacePositions(part CharacterOriginalPart, morphs []ViewerFaceMorph) ([]float32, float32) {
	if o.faceToMod == (motionAffine{}) || !IsHeadRole(part.Role) {
		return part.Positions, 0
	}
	for _, active := range morphs {
		morph := active.morph
		if len(morph.Base) == 0 || len(morph.Base) != len(part.Positions) ||
			len(morph.Delta) != len(part.Positions) || len(morph.Base)%3 != 0 {
			continue
		}
		positions := slices.Clone(part.Positions)
		linear := o.faceToMod
		linear[3], linear[7], linear[11] = 0, 0, 0
		base := make([][3]float64, len(positions)/3)
		grid := make(map[[3]int32][]int32)
		for i := range base {
			p := morph.Base[3*i:]
			base[i] = o.faceToMod.apply([3]float64{float64(p[0]), float64(p[1]), float64(p[2])})
			x, y, z := base[i][0], base[i][1], base[i][2]
			cell := motionCell(float32(x), float32(y), float32(z), originalHeadCell)
			grid[cell] = append(grid[cell], int32(i))
		}

		// Reordered seams can sit closer than the expression tolerance. Prefer coincident vertices
		// within export precision, keeping the source index through small expression changes.
		shift := faceBaseShift(base, positions)
		matched := 0
		for i := range base {
			p := positions[3*i:]
			at := [3]float64{float64(p[0]) + shift[0], float64(p[1]) + shift[1], float64(p[2]) + shift[2]}
			index, distance := i, squaredDistance(at, base[i])
			if distance > faceMatchPrecision*faceMatchPrecision {
				radius := faceMatchPrecision
				if distance > originalHeadCell*originalHeadCell {
					radius = originalHeadCell
				}
				cell := motionCell(float32(at[0]), float32(at[1]), float32(at[2]), originalHeadCell)
				forNeighbours(grid, cell, func(other int32) bool {
					if d := squaredDistance(at, base[other]); d <= radius*radius && d < distance {
						index, distance = int(other), d
					}
					return false
				})
				if distance > originalCoverCell*originalCoverCell {
					continue
				}
			}
			matched++
			d := morph.Delta[3*index:]
			delta := linear.apply([3]float64{float64(d[0]), float64(d[1]), float64(d[2])})
			for axis := range 3 {
				p[axis] += float32(delta[axis])
			}
		}
		if matched*10 >= len(base)*9 {
			return positions, active.offsetY
		}
	}
	return part.Positions, 0
}
