package modelviewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

const (
	maxHintDecodeBytes   = 32 * 1024 * 1024
	maxHintDecodeArea    = 4096 * 4096
	maxHintAnalyzePixels = int64(256 * 256)

	wwmiPaletteColorBlocks = 0.75
	wwmiPaintedColorBlocks = 0.5
)

var (
	wwmiDumpTexRE        = regexp.MustCompile(`(?i)(?:^|[/\\])Components-(\d+(?:-\d+)*)\s+t=`)
	wwmiComponentIndexRE = regexp.MustCompile(`(?i)(?:^|_)Component(\d+)$`)
	renamedDiffuseStemRE = regexp.MustCompile(`(?i)^([a-z0-9]+?)[_-]?diffuse`)
	pngSignature         = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
)

var (
	ddsPackedFourCC = map[string]bool{
		"ATI1": true,
		"ATI2": true,
		"BC4U": true,
		"BC4S": true,
		"BC5U": true,
		"BC5S": true,
	}
	ddsPackedDXGI = map[uint32]bool{80: true, 81: true, 83: true, 84: true}
)

type wwmiTextureHint struct {
	SRGB                 bool
	ColorSpace           string
	Area                 int
	Bytes                int64
	IsLikelyFlat         bool
	IsLikelyNormal       bool
	IsLikelyPacked       bool
	Analyzed             bool
	PrimaryColorFraction float64
	ColorBlockFraction   float64
}

type wwmiDumpCandidate struct {
	File        string
	SRGB        bool
	Area        int
	Bytes       int64
	Order       int
	Analyzed    bool
	ColorBlocks float64
}

type wwmiRGBAAnalysis struct {
	colorBlockFraction   float64
	channelRangeMax      uint32
	luminanceStdDev      float64
	meanR                float64
	meanG                float64
	meanB                float64
	blueDominance        float64
	primaryColorFraction float64
}

func isLikelyWwmiDiffuse(hint wwmiTextureHint) bool {
	if hint.ColorSpace == "linear" {
		return false
	}
	return !hint.IsLikelyFlat && !hint.IsLikelyNormal && !hint.IsLikelyPacked
}

func pickWwmiDumpDiffuse(candidates []wwmiDumpCandidate) string {
	if len(candidates) == 0 {
		return ""
	}
	ranked := append([]wwmiDumpCandidate(nil), candidates...)

	// Games reuse small palettes of solid colors across characters, so one can be
	// dumped for a single component. It only yields to a painted map that could
	// be the same part's atlas, because a flat-shaded diffuse has no better rival.
	palette := func(candidate wwmiDumpCandidate) bool {
		return candidate.ColorBlocks >= wwmiPaletteColorBlocks && slices.ContainsFunc(
			candidates,
			func(other wwmiDumpCandidate) bool {
				return other.Analyzed && other.SRGB && other.Area >= candidate.Area &&
					other.ColorBlocks < wwmiPaintedColorBlocks
			},
		)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		left, right := ranked[i], ranked[j]
		if leftPalette, rightPalette := palette(left), palette(right); leftPalette != rightPalette {
			return rightPalette
		}
		leftShare, rightShare := wwmiDumpShareCount(left.File), wwmiDumpShareCount(right.File)
		if (leftShare == 1) != (rightShare == 1) {
			return leftShare == 1
		}

		// Shared effect maps can cover fewer components than the diffuse atlas.
		// Prefer color space and resolution before comparing their component counts.
		if left.SRGB != right.SRGB {
			return left.SRGB
		}
		if left.Area != right.Area {
			return left.Area > right.Area
		}
		if leftShare != rightShare {
			return leftShare < rightShare
		}
		if left.Bytes != right.Bytes {
			return left.Bytes > right.Bytes
		}
		return left.Order < right.Order
	})
	return ranked[0].File
}

func wwmiDumpShareCount(file string) int {
	file = strings.ReplaceAll(file, `\`, "/")
	match := wwmiDumpTexRE.FindStringSubmatch(file)
	if len(match) < 2 {
		return 1
	}
	return len(strings.Split(match[1], "-"))
}

func wwmiComponentIndex(name string) string {
	match := wwmiComponentIndexRE.FindStringSubmatch(name)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}

func meshHasBoundAuthoredDiffuse(mesh *modelViewerDirectMesh) bool {
	return mesh != nil && mesh.textureAuthored && mesh.textureDefaultFile != ""
}

// attachRenamedDumpDiffuse binds hash replacements renamed from their dump name
// to a role name such as BodyDiffuseTexture.dds. They outrank the Components-
// files, whose only sRGB entry can be an overlay or emission mask. The name lists
// no components, so the part toggle sharing its stem ($Body) finds the first one;
// components sharing that one's largest dump map use the same atlas and join it,
// unless they have a dedicated sRGB dump texture of their own.
func attachRenamedDumpDiffuse(
	meshes []modelViewerDirectMesh,
	sections []modINISection,
	resources []modelViewerResource,
	modDir string,
	variables modelViewerConditionVariables,
) {
	attachRenamedDumpDiffuseContext(context.Background(), meshes, sections, resources, modDir, variables)
}

func attachRenamedDumpDiffuseContext(
	ctx context.Context,
	meshes []modelViewerDirectMesh,
	sections []modINISection,
	resources []modelViewerResource,
	modDir string,
	variables modelViewerConditionVariables,
) {
	unbound := make(map[string][]*modelViewerDirectMesh)
	partComponents := make(map[string][]string)
	for index := range meshes {
		mesh := &meshes[index]
		component := wwmiComponentIndex(mesh.component)
		if component == "" {
			continue
		}
		for _, name := range dnfVarNames(mesh.conditions) {
			key := unscopedModelViewerVariable(modelViewerNormalizeKey(name))
			if !slices.Contains(partComponents[key], component) {
				partComponents[key] = append(partComponents[key], component)
			}
		}
		if !meshHasDiffuseTexture(mesh) && len(mesh.slotTextureCandidates) == 0 {
			unbound[component] = append(unbound[component], mesh)
		}
	}
	if len(unbound) == 0 || !slices.ContainsFunc(resources, isDumpTextureResource) {
		return
	}

	resourceMap := make(map[string]modelViewerResource)
	for _, resource := range resources {
		resourceMap[modelViewerNormalizeKey(resource.Name)] = resource
	}
	pending := func(component string) []*modelViewerDirectMesh {
		return lo.Filter(unbound[component], func(mesh *modelViewerDirectMesh, _ int) bool {
			return !meshHasDiffuseTexture(mesh)
		})
	}
	apply := func(component string, slot *hashImageSlot) {
		meshes := pending(component)
		applyHashImageSlot(meshes, slot, nil)
		for _, mesh := range meshes {
			mesh.textureAuthored = true
		}
	}

	// Every named part claims its own component before any atlas group spreads.
	slots := collectHashImageSlots(sections, resourceMap, variables, modDir)
	seedsBySlot := make(map[*hashImageSlot][]string)
	for index := range slots {
		slot := &slots[index]
		stem := renamedDiffuseStem(slot)
		if stem == "" {
			continue
		}
		seedsBySlot[slot] = partComponents[modelViewerNormalizeKey(stem)]
		for _, component := range seedsBySlot[slot] {
			apply(component, slot)
		}
	}
	for index := range slots {
		slot := &slots[index]
		for _, seed := range seedsBySlot[slot] {
			for _, component := range largestDumpGroup(resources, seed, modDir) {
				if len(pending(component)) > 0 && !hasDedicatedDumpDiffuseContext(ctx, resources, component, modDir) {
					apply(component, slot)
				}
			}
		}
	}
}

func renamedDiffuseStem(slot *hashImageSlot) string {
	if slot.role != "diffuse" || len(slot.files) == 0 || wwmiDumpTexRE.MatchString(slashPath(slot.files[0].file)) {
		return ""
	}
	match := renamedDiffuseStemRE.FindStringSubmatch(filepath.Base(slashPath(slot.files[0].file)))
	if match == nil {
		return ""
	}
	return match[1]
}

func largestDumpGroup(resources []modelViewerResource, component, modDir string) []string {
	var group []string
	largest := -1
	for _, resource := range resources {
		match := wwmiDumpTexRE.FindStringSubmatch(slashPath(resource.Filename))
		if match == nil {
			continue
		}
		components := strings.Split(match[1], "-")
		if !slices.Contains(components, component) {
			continue
		}
		if area := peekImageArea(resource.Filename, modDir); area > largest {
			largest, group = area, components
		}
	}
	return group
}

func hasDedicatedDumpDiffuse(resources []modelViewerResource, component, modDir string) bool {
	return hasDedicatedDumpDiffuseContext(context.Background(), resources, component, modDir)
}

func hasDedicatedDumpDiffuseContext(
	ctx context.Context,
	resources []modelViewerResource,
	component, modDir string,
) bool {
	return slices.ContainsFunc(resources, func(resource modelViewerResource) bool {
		match := wwmiDumpTexRE.FindStringSubmatch(slashPath(resource.Filename))
		if match == nil || match[1] != component {
			return false
		}
		resolved := viewerResourcePath(modDir, resource.Filename)
		if resolved == "" {
			return false
		}
		hint := inspectWwmiTextureHintContext(ctx, resolved)
		return hint != nil && hint.SRGB && isLikelyWwmiDiffuse(*hint)
	})
}

func attachWwmiDumpTextures(meshes []modelViewerDirectMesh, resources []modelViewerResource, modDir string) {
	attachWwmiDumpTexturesContext(context.Background(), meshes, resources, modDir)
}

func attachWwmiDumpTexturesContext(ctx context.Context, meshes []modelViewerDirectMesh, resources []modelViewerResource, modDir string) {
	targets := make([]*modelViewerDirectMesh, 0)
	for index := range meshes {
		mesh := &meshes[index]
		if wwmiComponentIndex(mesh.component) == "" {
			continue
		}
		if meshHasBoundAuthoredDiffuse(mesh) {
			continue
		}
		targets = append(targets, mesh)
	}
	if len(targets) == 0 {
		return
	}

	hintCache := make(map[string]*wwmiTextureHint)
	inspect := func(relative string) *wwmiTextureHint {
		resolved := viewerResourcePath(modDir, relative)
		if resolved == "" {
			return nil
		}
		if cached, ok := hintCache[resolved]; ok {
			return cached
		}
		hint := inspectWwmiTextureHintContext(ctx, resolved)
		hintCache[resolved] = hint
		return hint
	}

	needsDump := make(map[string]bool)
	for _, mesh := range targets {
		index := wwmiComponentIndex(mesh.component)
		if index == "" {
			continue
		}
		if meshHasBoundAuthoredDiffuse(mesh) {
			continue
		}
		hint := inspect(mesh.textureDefaultFile)
		if hint == nil || !isLikelyWwmiDiffuse(*hint) {
			needsDump[index] = true
		}
	}

	excludedByIndex := make(map[string]map[string]bool)
	helperByIndex := make(map[string]map[string]bool)
	for _, mesh := range targets {
		index := wwmiComponentIndex(mesh.component)
		if index == "" || !needsDump[index] {
			continue
		}
		if excludedByIndex[index] == nil {
			excludedByIndex[index] = make(map[string]bool)
			helperByIndex[index] = make(map[string]bool)
		}
		for _, file := range mesh.nonDiffuseTextureFiles {
			excludedByIndex[index][slashPath(file)] = true
		}
		for _, assignment := range mesh.textureAssignments {
			if assignment.role != "diffuse" {
				helperByIndex[index][slashPath(assignment.file)] = true
			}
		}
	}

	// A dump file bound at a non-zero ps-t slot is usually a helper map, so
	// unbound dump files are tried first. EFMI binds every dump texture at a
	// game-specific slot (the diffuse at ps-t13, for example), so a mesh that
	// would otherwise stay untextured lets the bound files compete on their
	// format hints. A mesh that already has a texture keeps it, and a bound file
	// whose helper role is known from an assignment or its resource name never
	// competes.
	filesByIndex := make(map[string][]string)
	boundFilesByIndex := make(map[string][]string)
	for _, resource := range resources {
		file := resource.Filename
		match := wwmiDumpTexRE.FindStringSubmatch(slashPath(file))
		if file == "" || match == nil {
			continue
		}
		for _, index := range strings.Split(match[1], "-") {
			if !needsDump[index] {
				continue
			}
			if excludedByIndex[index][slashPath(file)] {
				if !helperByIndex[index][slashPath(file)] &&
					classifyModelViewerTextureRole(resource.Name) == "diffuse" {
					boundFilesByIndex[index] = append(boundFilesByIndex[index], file)
				}
				continue
			}
			filesByIndex[index] = append(filesByIndex[index], file)
		}
	}

	pick := func(files []string) string {
		var scored []wwmiDumpCandidate
		for order, file := range files {
			hint := inspect(file)
			if hint == nil || !isLikelyWwmiDiffuse(*hint) {
				continue
			}
			scored = append(
				scored,
				wwmiDumpCandidate{
					File: file, SRGB: hint.SRGB, Area: hint.Area, Bytes: hint.Bytes, Order: order,
					Analyzed: hint.Analyzed, ColorBlocks: hint.ColorBlockFraction,
				},
			)
		}
		return pickWwmiDumpDiffuse(scored)
	}
	pickedByIndex := make(map[string]string)
	boundPickedByIndex := make(map[string]string)
	for index := range needsDump {
		if picked := pick(filesByIndex[index]); picked != "" {
			pickedByIndex[index] = picked
			continue
		}
		if picked := pick(boundFilesByIndex[index]); picked != "" {
			boundPickedByIndex[index] = picked
		}
	}

	resourceByFile := make(map[string]string)
	for _, resource := range resources {
		if resource.Filename != "" {
			resourceByFile[slashPath(resource.Filename)] = resource.Name
		}
	}

	for _, mesh := range targets {
		index := wwmiComponentIndex(mesh.component)
		dumpPick := pickedByIndex[index]
		if dumpPick == "" && mesh.textureDefaultFile == "" {
			dumpPick = boundPickedByIndex[index]
		}
		if meshTextureBelongsToOtherState(mesh, resourceByFile[slashPath(dumpPick)]) {
			dumpPick = pick(lo.Reject(filesByIndex[index], func(file string, _ int) bool {
				return meshTextureBelongsToOtherState(mesh, resourceByFile[slashPath(file)])
			}))
		}
		if meshHasBoundAuthoredDiffuse(mesh) {
			continue
		}
		currentHint := inspect(mesh.textureDefaultFile)
		if currentHint != nil && isLikelyWwmiDiffuse(*currentHint) {
			mesh.textureAssignments = keepLikelyDiffuseAssignments(mesh.textureAssignments, inspect)
			continue
		}
		if dumpPick == "" {
			continue
		}
		resourceName := resourceByFile[slashPath(dumpPick)]
		kept := mesh.textureAssignments[:0]
		for _, assignment := range mesh.textureAssignments {
			if assignment.role != "diffuse" {
				kept = append(kept, assignment)
			}
		}
		kept = append(kept, modelViewerDirectTextureAssignment{
			role:       "diffuse",
			resource:   resourceName,
			file:       dumpPick,
			conditions: modelViewerDNFTrue(),
		})
		mesh.textureAssignments = kept
		mesh.textureDefaultFile = dumpPick
		mesh.textureDumpInferred = true
	}
}

// meshTextureBelongsToOtherState reports whether the mesh's section binds the
// resource only in toggle states where this draw does not run. Such a draw stays
// on the game's textures, and its UVs do not fit the other state's atlas.
func meshTextureBelongsToOtherState(mesh *modelViewerDirectMesh, resource string) bool {
	key := modelViewerNormalizeKey(resource)
	boundHere := func(assignment modelViewerDirectTextureAssignment) bool {
		return modelViewerNormalizeKey(assignment.resource) == key
	}
	return slices.ContainsFunc(mesh.otherStateTextures, func(other string) bool {
		return modelViewerNormalizeKey(other) == key
	}) && !slices.ContainsFunc(mesh.textureAssignments, boundHere) &&
		!slices.ContainsFunc(mesh.slotTextureCandidates, boundHere)
}

func keepLikelyDiffuseAssignments(
	assignments []modelViewerDirectTextureAssignment,
	inspect func(string) *wwmiTextureHint,
) []modelViewerDirectTextureAssignment {
	var kept []modelViewerDirectTextureAssignment
	for _, assignment := range assignments {
		if assignment.role != "diffuse" {
			kept = append(kept, assignment)
			continue
		}
		hint := inspect(assignment.file)
		if hint != nil && isLikelyWwmiDiffuse(*hint) {
			kept = append(kept, assignment)
		}
	}
	return kept
}

func inspectWwmiTextureHint(filePath string, knownDecodedSizes ...int64) *wwmiTextureHint {
	return inspectWwmiTextureHintContext(context.Background(), filePath, knownDecodedSizes...)
}

func inspectWwmiTextureHintContext(ctx context.Context, filePath string, knownDecodedSizes ...int64) *wwmiTextureHint {
	if ctx == nil {
		ctx = context.Background()
	}
	release, err := diskio.Acquire(ctx, filePath)
	if err != nil {
		return nil
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return nil
	}
	info, err := os.Stat(filePath)
	if err != nil {
		return nil
	}
	size := info.Size()
	if modelViewerIsZstdPath(filePath) {
		if len(knownDecodedSizes) > 0 {
			size = knownDecodedSizes[0]
		} else {
			size, err = modelViewerResourceDecodedSize(
				ctx, filePath, maxModelViewerBufferFileBytes,
			)
			if err != nil {
				return nil
			}
		}
	}
	ext := modelViewerResourceExtension(filePath)
	readPrefix := func(length int) []byte {
		prefix, readErr := modelViewerReadResourcePrefix(ctx, filePath, length, maxModelViewerBufferFileBytes)
		if readErr != nil {
			return nil
		}
		return prefix
	}
	if ext == ".png" {
		area := pngIhdrArea(readPrefix(24))
		if size > maxHintDecodeBytes || area > maxHintDecodeArea {
			return &wwmiTextureHint{SRGB: true, ColorSpace: "srgb", Area: area, Bytes: size}
		}
		var raw []byte
		var readErr error
		if modelViewerIsZstdPath(filePath) {
			raw, readErr = modelViewerReadResourceFileWithLimits(
				ctx, filePath, maxModelViewerBufferFileBytes, maxHintDecodeBytes,
			)
		} else {
			raw, readErr = os.ReadFile(filePath)
		}
		if readErr != nil {
			return nil
		}
		decoded, decodeErr := png.Decode(bytes.NewReader(raw))
		if decodeErr != nil {
			return nil
		}
		if area == 0 {
			area = decoded.Bounds().Dx() * decoded.Bounds().Dy()
		}
		return hintFromAnalysis(analyzeRGBAImage(decoded), "srgb", area, size)
	}
	if ext == ".jpg" || ext == ".jpeg" {
		return &wwmiTextureHint{SRGB: true, ColorSpace: "srgb", Area: 0, Bytes: size}
	}
	if ext != ".dds" || size < 128 {
		return &wwmiTextureHint{ColorSpace: "unknown", Bytes: size}
	}

	header := readPrefix(int(min(int64(148), size)))
	if len(header) < 128 {
		return &wwmiTextureHint{ColorSpace: "unknown", Bytes: size}
	}
	width := binary.LittleEndian.Uint32(header[16:20])
	height := binary.LittleEndian.Uint32(header[12:16])
	area := textureArea(width, height)
	fourcc := string(header[84:88])
	dxgi := uint32(0xFFFFFFFF)
	if fourcc == "DX10" && len(header) >= 132 {
		dxgi = binary.LittleEndian.Uint32(header[128:132])
	}
	srgbState := parseDdsSrgbState(header)
	colorSpace := "unknown"
	if srgbState != nil {
		if *srgbState {
			colorSpace = "srgb"
		} else {
			colorSpace = "linear"
		}
	}
	packedFormat := ddsPackedFourCC[fourcc] || ddsPackedDXGI[dxgi]
	unanalyzed := &wwmiTextureHint{
		SRGB:           colorSpace == "srgb",
		ColorSpace:     colorSpace,
		Area:           area,
		Bytes:          size,
		IsLikelyNormal: packedFormat,
		IsLikelyPacked: packedFormat,
	}
	if colorSpace == "linear" || packedFormat {
		return unanalyzed
	}

	// Do not decode a header-only or truncated DDS. Many mods contain placeholder
	// headers, and their declared color space is still useful for slot selection.
	// A complete large atlas can still be sampled from its base mip or selected mip.
	if !modelViewerDDSHintMipAvailable(header, size, width, height) {
		return unanalyzed
	}

	// A regular DDS can be sampled through ReaderAt without retaining its full
	// payload: the decoder reads the selected mip and downsamples it to the
	// bounded analysis size. Keep the tighter full-buffer cap for .zst, whose
	// current seekable resource reader expands the compressed asset in memory.
	isZstd := modelViewerIsZstdPath(filePath)
	if isZstd {
		if texturePixelCount(width, height) > uint64(maxHintDecodeArea) || size > maxHintDecodeBytes {
			return unanalyzed
		}
	} else if texturePixelCount(width, height) > uint64(maxModelViewerTextureInputPixels) ||
		size > maxModelViewerBufferFileBytes {
		return unanalyzed
	}

	var decoded *image.NRGBA
	var decodeErr error
	if isZstd {
		var raw []byte
		raw, decodeErr = modelViewerReadResourceFileWithLimits(
			ctx, filePath, maxModelViewerBufferFileBytes, maxHintDecodeBytes,
		)
		if decodeErr == nil && int64(len(raw)) != size {
			decodeErr = fmt.Errorf("expanded DDS size changed: expected %d, received %d", size, len(raw))
		}
		if decodeErr == nil {
			decoded, decodeErr = decodeModelViewerDDSHintBytes(raw)
		}
	} else {
		decoded, decodeErr = decodeModelViewerDDSHintContext(ctx, filePath, size)
	}
	if decodeErr != nil {
		return nil
	}
	return hintFromAnalysis(analyzeNRGBA(decoded), colorSpace, area, size)
}


// modelViewerDDSHintMipAvailable reports whether the selected mip's stored
// bytes are present. It keeps metadata-only DDS placeholders useful without
// trying to decode a missing payload, while allowing oversized base mips to
// be sampled when the file actually contains the data.
func modelViewerDDSHintMipAvailable(header []byte, size int64, width, height uint32) bool {
	if len(header) < 128 || size < 128 || width == 0 || height == 0 {
		return false
	}

	const maxUint64 = ^uint64(0)
	var blockBytes, bytesPerPixel uint64
	dataOffset := uint64(128)
	fourcc := string(header[84:88])
	if fourcc == "DX10" {
		if len(header) < 148 {
			return false
		}
		dataOffset = 148
		switch binary.LittleEndian.Uint32(header[128:132]) {
		case 70, 71, 72:
			blockBytes = 8
		case 73, 74, 75, 76, 77, 78:
			blockBytes = 16
		case 79, 80, 81:
			blockBytes = 8
		case 82, 83, 84, 94, 95, 96, 97, 98, 99:
			blockBytes = 16
		case 2:
			bytesPerPixel = 16
		case 10:
			bytesPerPixel = 8
		case 28, 29, 87, 88, 91, 93:
			bytesPerPixel = 4
		case 49:
			bytesPerPixel = 2
		case 61:
			bytesPerPixel = 1
		default:
			return false
		}
	} else {
		switch fourcc {
		case "DXT1", "ATI1", "BC4U", "BC4S":
			blockBytes = 8
		case "DXT2", "DXT3", "DXT4", "DXT5", "ATI2", "BC5U", "BC5S":
			blockBytes = 16
		default:
			pixelFlags := binary.LittleEndian.Uint32(header[80:84])
			bitsPerPixel := binary.LittleEndian.Uint32(header[88:92])
			if pixelFlags&0x40 == 0 || bitsPerPixel == 0 || bitsPerPixel > 128 {
				return false
			}
			bytesPerPixel = uint64((bitsPerPixel + 7) / 8)
		}
	}

	mipmap, _, _ := wwmiHintMipmap(width, height, binary.LittleEndian.Uint32(header[28:32]))
	for level := uint32(0); level <= mipmap; level++ {
		var levelBytes uint64
		if blockBytes != 0 {
			blocksX := (uint64(width) + 3) / 4
			blocksY := (uint64(height) + 3) / 4
			if blocksX != 0 && blocksY > maxUint64/blocksX {
				return false
			}
			blocks := blocksX * blocksY
			if blocks > maxUint64/blockBytes {
				return false
			}
			levelBytes = blocks * blockBytes
		} else {
			pixels := uint64(width) * uint64(height)
			if pixels > maxUint64/bytesPerPixel {
				return false
			}
			levelBytes = pixels * bytesPerPixel
		}
		if dataOffset > uint64(size) || levelBytes > uint64(size)-dataOffset {
			return false
		}
		dataOffset += levelBytes
		width, height = max(uint32(1), width/2), max(uint32(1), height/2)
	}
	return true
}


func inspectWwmiDDSHintBytes(raw []byte) (*wwmiTextureHint, *image.NRGBA) {
	size := int64(len(raw))
	if len(raw) < 128 {
		return nil, nil
	}
	header := raw[:min(148, len(raw))]
	width := binary.LittleEndian.Uint32(header[16:20])
	height := binary.LittleEndian.Uint32(header[12:16])
	area := textureArea(width, height)
	fourcc := string(header[84:88])
	dxgi := uint32(0xFFFFFFFF)
	if fourcc == "DX10" && len(header) >= 132 {
		dxgi = binary.LittleEndian.Uint32(header[128:132])
	}
	colorSpace := "unknown"
	if srgbState := parseDdsSrgbState(header); srgbState != nil {
		if *srgbState {
			colorSpace = "srgb"
		} else {
			colorSpace = "linear"
		}
	}
	packedFormat := ddsPackedFourCC[fourcc] || ddsPackedDXGI[dxgi]
	unanalyzed := &wwmiTextureHint{
		SRGB: colorSpace == "srgb", ColorSpace: colorSpace, Area: area, Bytes: size,
		IsLikelyNormal: packedFormat, IsLikelyPacked: packedFormat,
	}
	if colorSpace == "linear" || packedFormat || size > maxHintDecodeBytes ||
		texturePixelCount(width, height) > uint64(maxHintDecodeArea) {
		return unanalyzed, nil
	}
	pixels, err := decodeModelViewerDDSHintBytes(raw)
	if err != nil {
		return nil, nil
	}
	return hintFromAnalysis(analyzeNRGBA(pixels), colorSpace, area, size), pixels
}

func parseDdsSrgbState(header []byte) *bool {
	if len(header) < 148 || string(header[:4]) != "DDS " {
		return nil
	}
	if string(header[84:88]) != "DX10" {
		return nil
	}
	dxgi := binary.LittleEndian.Uint32(header[128:132])
	switch dxgi {
	case 29, 72, 75, 78, 91, 93, 99:
		value := true
		return &value
	case 28, 71, 74, 77, 80, 83, 87, 88, 95, 98:
		value := false
		return &value
	default:
		return nil
	}
}

func pngIhdrArea(header []byte) int {
	if len(header) < 24 || !bytes.Equal(header[:8], pngSignature) || string(header[12:16]) != "IHDR" {
		return 0
	}
	width := binary.BigEndian.Uint32(header[16:20])
	height := binary.BigEndian.Uint32(header[20:24])
	if width == 0 || height == 0 {
		return 0
	}
	return textureArea(width, height)
}

func hintFromAnalysis(analysis wwmiRGBAAnalysis, colorSpace string, area int, size int64) *wwmiTextureHint {
	means := []float64{analysis.meanR, analysis.meanG, analysis.meanB}
	packed := false
	hasLow := false
	hasMid := false
	for _, value := range means {
		if value <= 0.04 {
			hasLow = true
		}
		if absFloat(value-0.5) <= 0.15 {
			hasMid = true
		}
	}
	packed = hasLow && hasMid
	return &wwmiTextureHint{
		SRGB:       colorSpace == "srgb",
		ColorSpace: colorSpace,
		Area:       area,
		Bytes:      size,
		IsLikelyFlat: analysis.channelRangeMax <= 12 ||
			(analysis.luminanceStdDev <= 0.035 && analysis.channelRangeMax <= 24) ||
			analysis.luminanceStdDev <= 0.012,
		IsLikelyNormal: analysis.meanB >= 0.7 &&
			absFloat(analysis.meanR-0.5) <= 0.18 &&
			absFloat(analysis.meanG-0.5) <= 0.18 &&
			analysis.blueDominance >= 0.12 &&
			analysis.channelRangeMax <= 72 &&
			analysis.luminanceStdDev <= 0.12,
		IsLikelyPacked:       packed,
		Analyzed:             true,
		PrimaryColorFraction: analysis.primaryColorFraction,
		ColorBlockFraction:   analysis.colorBlockFraction,
	}
}

func analyzeNRGBA(img *image.NRGBA) wwmiRGBAAnalysis {
	if img == nil {
		return wwmiRGBAAnalysis{}
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	if img.Rect.Min == image.Pt(0, 0) && img.Stride == width*4 {
		return analyzeRGBA(img.Pix, width, height)
	}
	return analyzeRGBAImage(img)
}

func analyzeRGBAImage(img image.Image) wwmiRGBAAnalysis {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(rgba, rgba.Bounds(), img, bounds.Min, draw.Src)
	return analyzeRGBA(rgba.Pix, width, height)
}

func analyzeRGBA(data []byte, width, height int) wwmiRGBAAnalysis {
	pixelCount := width * height
	expectedLen := pixelCount * 4
	if len(data) < expectedLen {
		return wwmiRGBAAnalysis{}
	}
	var minR, minG, minB byte = 255, 255, 255
	var maxR, maxG, maxB byte
	sampleCount := 0
	var primaryCounts [3]int
	colorCounts := make(map[uint32]int)
	sumR, sumG, sumB := 0.0, 0.0, 0.0
	luminanceSum, luminanceSquareSum := 0.0, 0.0
	stride := int(math.Floor(math.Sqrt(float64(width*height) / 4096.0)))
	if stride < 1 {
		stride = 1
	}
	for y := 0; y < height; y += stride {
		for x := 0; x < width; x += stride {
			offset := (y*width + x) * 4
			r, g, b := data[offset], data[offset+1], data[offset+2]
			colorCounts[uint32(r)<<16|uint32(g)<<8|uint32(b)]++
			switch {
			case r >= 243 && g <= 12 && b <= 12:
				primaryCounts[0]++
			case g >= 243 && r <= 12 && b <= 12:
				primaryCounts[1]++
			case b >= 243 && r <= 12 && g <= 12:
				primaryCounts[2]++
			}
			if r < minR {
				minR = r
			}
			if g < minG {
				minG = g
			}
			if b < minB {
				minB = b
			}
			if r > maxR {
				maxR = r
			}
			if g > maxG {
				maxG = g
			}
			if b > maxB {
				maxB = b
			}
			sumR += float64(r)
			sumG += float64(g)
			sumB += float64(b)
			luminance := (0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)) / 255.0
			luminanceSum += luminance
			luminanceSquareSum += luminance * luminance
			sampleCount++
		}
	}
	mean := 0.0
	variance := 0.0
	meanR, meanG, meanB := 0.0, 0.0, 0.0
	if sampleCount > 0 {
		mean = luminanceSum / float64(sampleCount)
		variance = luminanceSquareSum/float64(sampleCount) - mean*mean
		if variance < 0 {
			variance = 0
		}
		meanR = sumR / float64(sampleCount) / 255.0
		meanG = sumG / float64(sampleCount) / 255.0
		meanB = sumB / float64(sampleCount) / 255.0
	}
	rangeMax := uint32(maxR) - uint32(minR)
	if gRange := uint32(maxG) - uint32(minG); gRange > rangeMax {
		rangeMax = gRange
	}
	if bRange := uint32(maxB) - uint32(minB); bRange > rangeMax {
		rangeMax = bRange
	}
	counts := slices.Collect(maps.Values(colorCounts))
	slices.SortFunc(counts, func(left, right int) int { return right - left })
	dominant := 0
	for _, count := range counts[:min(3, len(counts))] {
		dominant += count
	}
	return wwmiRGBAAnalysis{
		colorBlockFraction: float64(dominant) / float64(max(1, sampleCount)),
		channelRangeMax:    rangeMax,
		luminanceStdDev:    math.Sqrt(variance),
		meanR:              meanR,
		meanG:              meanG,
		meanB:              meanB,
		blueDominance:      meanB - maxFloat(meanR, meanG),
		primaryColorFraction: float64(
			max(primaryCounts[0], primaryCounts[1], primaryCounts[2]),
		) / float64(
			max(1, sampleCount),
		),
	}
}

func readFilePrefix(path string, length int) []byte {
	prefix, err := modelViewerReadResourcePrefix(
		context.Background(), path, length, maxModelViewerBufferFileBytes,
	)
	if err != nil {
		return nil
	}
	return prefix
}

func viewerResourcePath(modDir, relative string) string {
	relative = strings.TrimSpace(relative)
	if relative == "" {
		return ""
	}
	cleaned := filepath.Clean(filepath.Join(modDir, filepath.FromSlash(relative)))
	if !platform.SameOrChildPath(modDir, cleaned) {
		return ""
	}
	return cleaned
}

func slashPath(value string) string {
	return strings.ReplaceAll(value, `\`, "/")
}

func absFloat(value float64) float64 {
	if value < 0 {
		return -value
	}
	return value
}

func maxFloat(left, right float64) float64 {
	if left > right {
		return left
	}
	return right
}
