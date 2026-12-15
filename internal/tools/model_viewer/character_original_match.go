package modelviewer

import (
	"context"
	"embed"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"
)

// Texture roles an original part can supply, matching the viewer's mesh texture keys and toon face maps.
const (
	OriginalTextureDiffuse    = "diffuse"
	OriginalTextureNormal     = "normal"
	OriginalTextureLight      = "light"
	OriginalTextureMaterial   = "material"
	OriginalTextureFaceLight  = "face-light"
	OriginalTextureFaceShadow = "face-shadow"
	OriginalTextureFaceSDF    = "face-sdf"
	OriginalTextureHighlight  = "highlight"
	OriginalTextureRamp       = "ramp"
)

// originalTextureSlots names, per game and role, the source shader slots that hold the texture mods bind for that
// role. Warfarin obfuscates its slot names. Qzd7 holds the _N normal map.
var originalTextureSlots = map[string]map[string]string{
	"GIMI": {OriginalTextureDiffuse: "_MainTex", OriginalTextureLight: "_LightMapTex"},
	"SRMI": {OriginalTextureDiffuse: "_MainTex", OriginalTextureLight: "_LightMap"},
	"ZZMI": {
		OriginalTextureDiffuse: "_MainTex", OriginalTextureNormal: "_LightTex",
		OriginalTextureLight: "_OtherDataTex", OriginalTextureMaterial: "_OtherDataTex2",
	},
	"EFMI": {
		OriginalTextureNormal:    "Qzd7",
		OriginalTextureMaterial:  "Q3kk",
		OriginalTextureFaceSDF:   "Qmtx",
		OriginalTextureHighlight: "Q0g0",
		OriginalTextureRamp:      "Qlc8",
	},
	"WWMI": {OriginalTextureDiffuse: "MainTex", OriginalTextureNormal: "Normal_Roughness_Metallic"},
}

// Hosted Endfield models keep the shader slots but omit glTF baseColorTexture. Brows share the face map.
//
//go:embed efmi_faces/*.webp efmi_surfaces/*.webp
var efmiTextures embed.FS

//go:embed efmi_surfaces/materials.json
var efmiSurfaceData []byte

type EFMISurface struct {
	BaseColor                           string
	ShadowBrightness, ShadowSaturation  float32
	Specular, Smoothness, Metallic      float32
	ShadowLUT, MetallicWorkflow, NoRamp bool
	Iris                                *struct {
		Outer, Highlight [3]float32
		NormalScale      float32
		MatCap           *[4]float32
	}
}

var efmiSurfaces = sync.OnceValue(func() map[string]map[string]EFMISurface {
	var surfaces map[string]map[string]EFMISurface
	if err := json.Unmarshal(efmiSurfaceData, &surfaces); err != nil {
		return nil
	}
	return surfaces
})

func (o *CharacterOriginal) EFMISurface(part int) (EFMISurface, bool) {
	if o.Game != "EFMI" || part < 0 || part >= len(o.Parts) {
		return EFMISurface{}, false
	}
	surface, ok := efmiSurfaces()[o.Character][o.Parts[part].Material]
	return surface, ok
}

//go:embed efmi_faces/materials.json
var efmiFaceMaterials []byte

var efmiFaceColors = sync.OnceValue(func() map[string]string {
	var names map[string]string
	if err := json.Unmarshal(efmiFaceMaterials, &names); err != nil {
		return nil
	}
	return names
})

// Only the skin shader can use the LUT's output for white as a fallback colour.
const (
	efmiSkinShader = "Qebg"
	efmiLUTSlot    = "Qtvf"
)

// originalFaceSlots are the face maps of the face material, which Genshin and Star Rail sample from their own slots.
var originalFaceSlots = map[string]map[string]string{
	"GIMI": {OriginalTextureFaceLight: "_FaceMapTex", OriginalTextureFaceShadow: "_LightMapTex"},
	"SRMI": {OriginalTextureFaceLight: "_FaceMap"},
}

// Texture returns the texture of part for role, if the source has one.
func (o *CharacterOriginal) Texture(part int, role string) (CharacterOriginalTexture, bool) {
	if part < 0 || part >= len(o.Parts) {
		return CharacterOriginalTexture{}, false
	}
	p := o.Parts[part]
	if o.Game == "EFMI" && (role == OriginalTextureDiffuse || role == OriginalTextureLight) {
		// Qy3l can still carry a legacy diffuse. The _P and _M maps contain linear material channels.
		surface, found := p.Textures["Qy3l"]
		packed := strings.HasSuffix(surface.Name, "_P") || strings.HasSuffix(surface.Name, "_M")
		if role == OriginalTextureLight {
			return surface, packed
		}
		if texture, ok := p.Textures["baseColorTexture"]; ok {
			return texture, true
		}
		material, _ := o.EFMISurface(part)
		name := material.BaseColor
		if name == "" && (IsHeadRole(p.Role) || p.Role == OriginalRoleHair) {
			name = efmiFaceColors()[p.Material]
		}
		if name != "" {
			for _, dir := range []string{"efmi_faces/", "efmi_surfaces/"} {
				file := dir + name + ".webp"
				data, err := efmiTextures.ReadFile(file)
				if err != nil {
					continue
				}
				return CharacterOriginalTexture{
					Name: name, Color: characterFileEntry{File: file}, embedded: &embeddedTexture{color: data},
				}, true
			}
		}
		if found && !packed {
			return surface, true
		}
		if p.Shader == efmiSkinShader {
			if lut, ok := p.Textures[efmiLUTSlot]; ok {
				lut.LUT = true
				return lut, true
			}
		}
		return CharacterOriginalTexture{}, false
	}
	slots := originalTextureSlots[o.Game]
	if o.FaceShaded(part) {
		if slot, ok := originalFaceSlots[o.Game][role]; ok {
			texture, found := p.Textures[slot]
			return texture, found
		}
		// Genshin's face samples its shadow map, not a light map, from the light map slot.
		if o.Game == "GIMI" && role == OriginalTextureLight {
			return CharacterOriginalTexture{}, false
		}
	}
	slot, ok := slots[role]
	if !ok {
		return CharacterOriginalTexture{}, false
	}
	texture, found := p.Textures[slot]
	return texture, found
}

// FaceShaded reports whether the game shades part as the face: it is a face part, draws with a face part's material,
// or samples a face part's face map from a material of its own, as Nicole's eye area and brows do.
func (o *CharacterOriginal) FaceShaded(part int) bool {
	if part < 0 || part >= len(o.Parts) {
		return false
	}
	p := o.Parts[part]
	if p.Role == OriginalRoleFace {
		return true
	}
	slot := originalFaceSlots[o.Game][OriginalTextureFaceLight]
	faceMap, hasMap := p.Textures[slot]
	hasMap = hasMap && slot != "" && faceMap.Color.SHA256 != ""
	for _, face := range o.Parts {
		if face.Role != OriginalRoleFace {
			continue
		}
		if p.Material != "" && face.Material == p.Material {
			return true
		}
		if other, ok := face.Textures[slot]; hasMap && ok && other.Color.SHA256 == faceMap.Color.SHA256 {
			return true
		}
	}
	return false
}

const (
	// originalCoverCell is the distance, in metres, within which a mod vertex covers an original vertex.
	originalCoverCell = 0.015
	// originalHeadCell is the tighter cover distance for head parts: the irises and hair that mods draw without
	// the face lie within originalCoverCell of most of the eye area.
	originalHeadCell = 0.005
	// originalHeadCovered is the share of a head part's vertices mod vertices must cover for the mod to replace it.
	originalHeadCovered = 0.5
	// originalPartAbsent is the share below which another part counts as absent from the mod.
	originalPartAbsent = 0.1
	// originalSameVertex and originalSameUV bound how far a mod vertex may sit from an original vertex, in
	// position (metres) and UV, to be the same vertex.
	originalSameVertex = 0.002
	originalSameUV     = 0.002
	// originalUVShare is the share of a mod mesh's vertices that must match one part in position and UV.
	originalUVShare = 0.25
	// originalPlaceShare is the share of position-only votes one part must win when UVs match nowhere.
	originalPlaceShare = 0.6
	// originalKeptCovered is the minimum share of original hair that nearby mod geometry must cover to replace it
	// without a position and UV match.
	originalKeptCovered = 0.3
)

// originalSeparateDraws are the games that draw each mesh of a character with its own draw call, which mods override
// one by one. A mod that overrides only some of them leaves the others, such as the hair, to the game.
var originalSeparateDraws = map[string]bool{"SRMI": true, "ZZMI": true, "WWMI": true}

// OriginalMatchMesh is a mod mesh in mod space, with its UVs when it has them.
type OriginalMatchMesh struct {
	Positions  []float32
	UVs        []float32
	Form       string
	Conditions ModelViewerDNF
}

// GenshinMaterialMatch identifies a stock material for shading. Only a UV match can override a named mod part.
type GenshinMaterialMatch struct {
	Part *CharacterOriginalPart
	ByUV bool
}

// OriginalMatch tells how a mod relates to its character's original model.
type OriginalMatch struct {
	// OverlayParts are the EFMI shadow cards, only reused with the stock face.
	OverlayParts []int
	// HeadParts are the face group parts the mod does not replace, which the game draws itself.
	HeadParts []int
	// HeadReplacements lists the conditional mod draws that replace each original head part.
	HeadReplacements map[int][]int
	// KeptParts are the parts of hair meshes that no mod mesh draws in place of, which the game keeps drawing.
	KeptParts []int
	// AbsentParts are the other parts with almost no mod geometry, which the mod may have removed on purpose.
	AbsentParts []int
	// Sources gives, for each mod mesh, the part whose material the game binds to it, or -1.
	Sources          []int
	GenshinMaterials []GenshinMaterialMatch
}

// MatchCharacterOriginal finds the original parts a mod does not cover and the original material behind each mod
// mesh. A mesh whose vertices coincide with a part in position and UV takes its material; otherwise a clear
// majority of nearby original vertices decides. Hair drawn separately can keep its geometry even if a nearby
// mod mesh takes its material.
func MatchCharacterOriginal(
	ctx context.Context,
	original *CharacterOriginal,
	meshes []OriginalMatchMesh,
) (OriginalMatch, error) {
	match := OriginalMatch{Sources: make([]int, len(meshes))}
	if original.Game == "GIMI" {
		match.GenshinMaterials = make([]GenshinMaterialMatch, len(meshes))
	}
	unit := modUnitsPerMetre(original.Game)
	coverCell, headCell, sameVertex := originalCoverCell*unit, originalHeadCell*unit, float32(originalSameVertex*unit)
	coverRadius := float32(coverCell)

	// Endfield mod buffers can lay out UVs differently from Warfarin's model, so a Warfarin texture fits only the
	// meshes whose UVs agree with it.
	placeVotes := original.Game != "EFMI"
	type vertex struct {
		part int32
		uv   [2]float32
	}
	var vertices []vertex
	var positions []float32
	grid := map[[3]int32][]int32{}
	separateDraws := originalSeparateDraws[original.Game]
	hairParts := map[string][]int{}
	browVertices := make([][]int32, len(meshes))
	headForms := make([]string, len(meshes))
	for p, part := range original.Parts {
		if part.Role == OriginalRoleOverlay {
			continue
		}
		// Genshin's Bang mesh has its own draw, while hair materials within Body share the body's buffers.
		if part.Role == OriginalRoleHair && (separateDraws || original.Game == "GIMI" && part.Mesh == "Bang") {
			hairParts[part.Mesh] = append(hairParts[part.Mesh], p)
		}
		for v := range len(part.Positions) / 3 {
			at := part.Positions[v*3 : v*3+3]
			cell := motionCell(at[0], at[1], at[2], coverCell)
			grid[cell] = append(grid[cell], int32(len(vertices)))
			item := vertex{part: int32(p)}
			if len(part.UVs) >= v*2+2 {
				item.uv = [2]float32{part.UVs[v*2], part.UVs[v*2+1]}
			}
			vertices = append(vertices, item)
			positions = append(positions, at...)
		}
	}
	drawn := map[string]bool{}
	positionMatches := map[int]string{}
	for m, mesh := range meshes {
		if err := ctx.Err(); err != nil {
			return OriginalMatch{}, err
		}
		match.Sources[m] = -1
		count := len(mesh.Positions) / 3
		if count == 0 {
			continue
		}
		same := make([]int, len(original.Parts))
		near := make([]int, len(original.Parts))
		voted := 0
		checkForm := original.Game == "EFMI" && mesh.Form != ""
		for v := range count {
			at := mesh.Positions[v*3 : v*3+3]
			var uv [2]float32
			hasUV := len(mesh.UVs) >= v*2+2
			if hasUV {
				uv = [2]float32{mesh.UVs[v*2], mesh.UVs[v*2+1]}
			}
			cell := motionCell(at[0], at[1], at[2], coverCell)
			nearest, nearestDistance := int32(-1), float32(math.Inf(1))
			matched := int32(-1)
			forNeighbours(grid, cell, func(index int32) {
				o := positions[index*3 : index*3+3]
				dx, dy, dz := o[0]-at[0], o[1]-at[1], o[2]-at[2]
				distance := dx*dx + dy*dy + dz*dz
				if checkForm && float64(distance) <= headCell*headCell &&
					IsHeadRole(original.Parts[vertices[index].part].Role) {
					headForms[m] = mesh.Form
					checkForm = false
				}
				if distance < nearestDistance {
					nearest, nearestDistance = index, distance
				}
				if hasUV && matched < 0 && distance <= sameVertex*sameVertex &&
					abs32(vertices[index].uv[0]-uv[0]) <= originalSameUV &&
					abs32(vertices[index].uv[1]-uv[1]) <= originalSameUV {
					matched = index
				}
			})
			if matched >= 0 {
				same[vertices[matched].part]++
			}
			if nearest >= 0 && float64(nearestDistance) <= coverCell*coverCell {
				near[vertices[nearest].part]++
				voted++
			}

			// The face can share a draw with the brows and sits within their cover radius.
			// Count distinct brow vertices selected by UV or nearest position.
			if original.Game == "EFMI" && nearest >= 0 && float64(nearestDistance) <= headCell*headCell {
				if matched < 0 {
					matched = nearest
				}
				if original.Parts[vertices[matched].part].Role == OriginalRoleBrow {
					browVertices[m] = append(browVertices[m], matched)
				}
			}
		}
		var matchedUV bool
		if best := argmax(same); same[best] > 0 && float64(same[best]) >= originalUVShare*float64(count) {
			match.Sources[m] = best
			matchedUV = len(original.Parts[best].UVs) != 0
			drawn[original.Parts[best].Mesh] = true
		} else if best := argmax(near); placeVotes && voted > 0 &&
			float64(near[best]) >= originalPlaceShare*float64(voted) {
			match.Sources[m] = best
			part := original.Parts[best]
			// The viewer tracks Genshin's active Bang draw through the INI and the matched source.
			if separateDraws && part.Role == OriginalRoleHair {
				positionMatches[m] = part.Mesh
			} else {
				drawn[part.Mesh] = true
			}
		}

		// Texture recovery accepts a majority of nearby vertices. Without UVs, shading needs a majority of the mesh.
		if source := match.Sources[m]; match.GenshinMaterials != nil && source >= 0 &&
			(matchedUV || float64(near[source]) >= originalPlaceShare*float64(count)) {
			match.GenshinMaterials[m] = GenshinMaterialMatch{Part: &original.Parts[source], ByUV: matchedUV}
		}
	}

	modGrid, headGrid := map[[3]int32][]int32{}, map[[3]int32][]int32{}
	type headDraw struct {
		grid   map[[3]int32][]int32
		meshes []int
	}
	type headKey struct{ form, conditions string }
	conditionalHead := map[headKey]int{}
	var sharedBrows []int
	var headDraws []headDraw
	unmatchedGrid := map[[3]int32][]int32{}
	positionGrids := map[string]map[[3]int32][]int32{}
	var modPositions []float32
	for m, mesh := range meshes {
		head := headGrid
		source := match.Sources[m]
		conditional := original.Game == "ZZMI" &&
			len(mesh.Conditions) > 0 && !modelViewerDNFIsTrue(mesh.Conditions) && source >= 0 &&
			IsHeadRole(original.Parts[source].Role)
		if conditional || headForms[m] != "" {
			key := headKey{headForms[m], modelViewerDNFIdentity(mesh.Conditions)}
			index, exists := conditionalHead[key]
			if !exists {
				index = len(headDraws)
				headDraws = append(headDraws, headDraw{grid: make(map[[3]int32][]int32)})
				conditionalHead[key] = index
			}
			group := &headDraws[index]
			group.meshes = append(group.meshes, m)
			head = group.grid
		} else if len(browVertices[m]) > 0 {
			sharedBrows = append(sharedBrows, m)
		}
		var coverageGrid map[[3]int32][]int32
		if name, ok := positionMatches[m]; ok && !drawn[name] {
			coverageGrid = positionGrids[name]
			if coverageGrid == nil {
				coverageGrid = map[[3]int32][]int32{}
				positionGrids[name] = coverageGrid
			}
		} else if len(hairParts) > 0 && match.Sources[m] < 0 {
			coverageGrid = unmatchedGrid
		}
		for v := 0; v+2 < len(mesh.Positions); v += 3 {
			at, index := mesh.Positions[v:v+3], int32(len(modPositions)/3)
			cell := motionCell(at[0], at[1], at[2], coverCell)
			modGrid[cell] = append(modGrid[cell], index)
			if coverageGrid != nil {
				coverageGrid[cell] = append(coverageGrid[cell], index)
			}
			cell = motionCell(at[0], at[1], at[2], headCell)
			head[cell] = append(head[cell], index)
			modPositions = append(modPositions, at...)
		}
	}

	if separateDraws {
		for name, parts := range hairParts {
			positionGrid := positionGrids[name]
			if drawn[name] || len(positionGrid) == 0 && len(unmatchedGrid) == 0 {
				continue
			}
			if err := ctx.Err(); err != nil {
				return OriginalMatch{}, err
			}
			covered, count := 0, 0
			for _, p := range parts {
				positions := original.Parts[p].Positions
				for v := range len(positions) / 3 {
					at := positions[v*3 : v*3+3]
					if within(positionGrid, modPositions, at, coverRadius) ||
						within(unmatchedGrid, modPositions, at, coverRadius) {
						covered++
					}
					count++
				}
			}
			drawn[name] = count > 0 && float64(covered) >= originalKeptCovered*float64(count)
		}
	}

	// The pieces split from one part are covered or not together, as the part they came from.
	splitPositions := map[int][]float32{}
	for _, part := range original.Parts {
		if part.splitFrom != 0 {
			splitPositions[part.splitFrom] = append(splitPositions[part.splitFrom], part.Positions...)
		}
	}
	headCovered := func(positions []float32) bool {
		return coveredShare(headGrid, modPositions, positions, float32(headCell)) >= originalHeadCovered
	}
	browCovered := func(part int, group []int) bool {
		hits := make(map[int32]bool)
		for _, indices := range [][]int{sharedBrows, group} {
			for _, m := range indices {
				if match.Sources[m] == part {
					return true
				}
				for _, v := range browVertices[m] {
					if int(vertices[v].part) == part {
						hits[v] = true
					}
				}
			}
		}
		return float64(len(hits)) >= originalHeadCovered*float64(len(original.Parts[part].Positions)/3)
	}
	splitCovered := make(map[int]bool, len(splitPositions))
	for from, positions := range splitPositions {
		splitCovered[from] = headCovered(positions)
	}
	if len(conditionalHead) > 0 {
		match.HeadReplacements = make(map[int][]int)
	}
	for p, part := range original.Parts {
		if err := ctx.Err(); err != nil {
			return OriginalMatch{}, err
		}
		if part.Role == OriginalRoleOverlay {
			if original.Game == "EFMI" {
				match.OverlayParts = append(match.OverlayParts, p)
			}
			continue
		}
		if IsHeadRole(part.Role) {
			covered := splitCovered[part.splitFrom]
			brow := original.Game == "EFMI" && part.Role == OriginalRoleBrow
			if brow {
				covered = browCovered(p, nil)
			} else if part.splitFrom == 0 {
				covered = headCovered(part.Positions)
			}
			if !covered {
				match.HeadParts = append(match.HeadParts, p)
				positions := part.Positions
				if part.splitFrom != 0 {
					positions = splitPositions[part.splitFrom]
				}
				for _, draw := range headDraws {
					if brow {
						covered = browCovered(p, draw.meshes)
					} else {
						covered = coveredShare(
							draw.grid,
							modPositions,
							positions,
							float32(headCell),
							headGrid,
						) >= originalHeadCovered
					}
					if covered {
						match.HeadReplacements[p] = append(match.HeadReplacements[p], draw.meshes...)
					}
				}
			}
			continue
		}
		if len(hairParts[part.Mesh]) != 0 && !drawn[part.Mesh] &&
			(separateDraws || coveredShare(unmatchedGrid, modPositions, part.Positions, coverRadius) < originalKeptCovered) {
			match.KeptParts = append(match.KeptParts, p)
			continue
		}
		if coveredShare(modGrid, modPositions, part.Positions, coverRadius) < originalPartAbsent {
			match.AbsentParts = append(match.AbsentParts, p)
		}
	}
	return match, nil
}

// OriginalCoverage is the share of the mod's vertices that lie near the original model's geometry. Body forms of one
// character differ in height and build, so the form whose original covers the most of a mod is the one it replaces.
func OriginalCoverage(original *CharacterOriginal, meshes []OriginalMatchMesh) float64 {
	radius := originalCoverCell * modUnitsPerMetre(original.Game)
	grid := map[[3]int32][]int32{}
	var positions []float32
	for _, part := range original.Parts {
		if part.Role == OriginalRoleOverlay {
			continue
		}
		for v := 0; v+2 < len(part.Positions); v += 3 {
			at := part.Positions[v : v+3]
			cell := motionCell(at[0], at[1], at[2], radius)
			grid[cell] = append(grid[cell], int32(len(positions)/3))
			positions = append(positions, at...)
		}
	}
	covered, count := 0, 0
	for _, mesh := range meshes {
		for v := 0; v+2 < len(mesh.Positions); v += 3 {
			if within(grid, positions, mesh.Positions[v:v+3], float32(radius)) {
				covered++
			}
			count++
		}
	}
	return float64(covered) / float64(max(count, 1))
}

// coveredShare is the share of the vertices at that lie within radius of a vertex of positions, which grid indexes
// in cells of radius.
func coveredShare(
	grid map[[3]int32][]int32, positions, at []float32, radius float32, extra ...map[[3]int32][]int32,
) float64 {
	count := len(at) / 3
	covered := 0
	for v := range count {
		vertex := at[v*3 : v*3+3]
		if within(grid, positions, vertex, radius) ||
			slices.ContainsFunc(extra, func(other map[[3]int32][]int32) bool {
				return within(other, positions, vertex, radius)
			}) {
			covered++
		}
	}
	return float64(covered) / float64(max(count, 1))
}

func within(grid map[[3]int32][]int32, positions, at []float32, radius float32) bool {
	found := false
	forNeighbours(grid, motionCell(at[0], at[1], at[2], float64(radius)), func(index int32) {
		if found {
			return
		}
		o := positions[index*3 : index*3+3]
		dx, dy, dz := o[0]-at[0], o[1]-at[1], o[2]-at[2]
		found = dx*dx+dy*dy+dz*dz <= radius*radius
	})
	return found
}

func forNeighbours(grid map[[3]int32][]int32, cell [3]int32, visit func(int32)) {
	for dx := int32(-1); dx <= 1; dx++ {
		for dy := int32(-1); dy <= 1; dy++ {
			for dz := int32(-1); dz <= 1; dz++ {
				for _, index := range grid[[3]int32{cell[0] + dx, cell[1] + dy, cell[2] + dz}] {
					visit(index)
				}
			}
		}
	}
}

func argmax(values []int) int {
	best := 0
	for i, value := range values {
		if value > values[best] {
			best = i
		}
	}
	return best
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}
