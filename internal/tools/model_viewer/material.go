package modelviewer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/myparsleycat/ddsutil"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
)

const (
	maxModelViewerTextureInputPixels  = int64(64 * 1024 * 1024)
	maxModelViewerTextureOutputPixels = int64(2048 * 2048)
)

var modelViewerSlotResourceRE = regexp.MustCompile(
	`(?i)^(?:(?:copy|ref|res)[ \t]+)?resource(?:\\([\w.\\-]+)\\)?([\pL\pN_.-]+)$`,
)

type modelViewerTextureBinding struct {
	SectionName          string
	IBResourceName       string
	DiffuseResourceName  string
	TextureResourceNames []string
	TextureRoles         map[string]string
	OverrideHash         string
}

type modelViewerTextureSlotCandidate struct {
	slot     int
	resource string
}

type modelViewerPreparedTexture struct {
	bytes       []byte
	mimeType    string
	name        string
	alphaMode   string
	alphaCutoff float64
	score       int
}

type modelViewerDecodedTexture struct {
	rgba         *image.NRGBA
	low          int
	lowRGB       float64
	lowRatio     float64
	highRatio    float64
	partialRatio float64
}

func collectModelViewerTextureBindings(
	sections []modINISection,
	variables map[string]any,
	wwmiSlots func() bool,
) []modelViewerTextureBinding {
	lookup := modelViewerAssignmentSectionLookup(sections)
	var bindings []modelViewerTextureBinding
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		wanted := []string{"ib", "this"}
		for _, namespace := range []string{"GIMI", "SRMI", "ZZMI", "RabbitFX", "WWMI"} {
			for _, role := range []string{"Diffuse", "NormalMap", "LightMap", "MaterialMap"} {
				wanted = append(wanted, fmt.Sprintf("Resource\\%s\\%s", namespace, role))
			}
		}
		for index := range 32 {
			wanted = append(wanted, fmt.Sprintf("ps-t%d", index))
		}
		assignments := resolveModelViewerAssignments(section, wanted, lookup, variables, make(map[string]bool))
		ibNames := collectModelViewerSectionIBNames(section)
		if len(ibNames) == 0 {
			ibNames = collectModelViewerScopeIBNames(section, lookup, make(map[string]bool))
		}
		if len(ibNames) == 0 && assignments["ib"] != "" {
			ibNames = append(ibNames, modelViewerTrimResourcePrefix(assignments["ib"]))
		}
		if len(ibNames) == 0 {
			continue
		}
		var textureNames []string
		textureRoles := make(map[string]string)
		semanticDiffuse := ""
		var slotTextures []modelViewerTextureSlotCandidate
		for key, value := range assignments {
			lowerValue := strings.ToLower(value)
			_, semantic := modelViewerSemanticTextureRole(key)
			if (strings.HasPrefix(key, "pst") || semantic) &&
				(strings.HasPrefix(lowerValue, "resource") || strings.HasPrefix(lowerValue, "ref resource")) {
				name := modelViewerTrimResourcePrefix(strings.TrimPrefix(value, "ref "))
				if resolved := resolveModelViewerTextureReference(
					name,
					section,
					lookup,
					variables,
					make(map[string]bool),
				); resolved != "" {
					textureNames = appendUniqueModelViewer(textureNames, resolved)
					if role, ok := modelViewerSemanticTextureRole(key); ok {
						textureRoles[modelViewerNormalizeKey(resolved)] = role
						if role == "diffuse" {
							semanticDiffuse = resolved
						}
					} else if slot, ok := modelViewerPsSlotNumber(key); ok {
						slotTextures = append(
							slotTextures,
							modelViewerTextureSlotCandidate{slot: slot, resource: resolved},
						)
					}
				}
			}
		}

		// Named roles are stronger evidence than slot order; only wholly
		// unlabeled dumps can use the canonical slot sequence below.
		for _, candidate := range slotTextures {
			key := modelViewerNormalizeKey(candidate.resource)
			if _, exists := textureRoles[key]; exists {
				continue
			}
			role := classifyModelViewerTextureRole(candidate.resource)
			if role != "diffuse" || strings.Contains(key, "diffuse") ||
				strings.Contains(key, "basecolor") || strings.Contains(key, "albedo") {
				textureRoles[key] = role
			}
		}

		// Dump-style overrides bind unlabeled textures at ps-tN slots. The game
		// orders those slots diffuse, normal, light, material, so the ascending
		// slot order recovers roles the resource names do not carry. Without it a
		// helper map can be promoted to diffuse on one load and another on the
		// next, because the assignment map has no stable iteration order.
		if len(textureRoles) == 0 && len(slotTextures) > 0 {
			sort.SliceStable(slotTextures, func(i, j int) bool {
				return slotTextures[i].slot < slotTextures[j].slot
			})

			// WWMI shaders do not use that order. A WuWa character shader reads its
			// diffuse from ps-t3 of a full ps-t0 to ps-t3 set, and attachWwmiSlotMaps,
			// which checks the files, gives it the other maps. Other WWMI shaders
			// bind fewer slots in no known order and keep the lowest as their diffuse.
			if wwmiSlots() {
				diffuse := slotTextures[0]
				if modelViewerBindsWwmiSlotMaps(slotTextures) {
					diffuse = slotTextures[slices.IndexFunc(
						slotTextures,
						func(candidate modelViewerTextureSlotCandidate) bool {
							return candidate.slot == len(wwmiSlotMapRoles)-1
						},
					)]
				}
				textureRoles[modelViewerNormalizeKey(diffuse.resource)] = "diffuse"
				semanticDiffuse = diffuse.resource
				slotTextures = nil
			}
			canonicalRoles := []string{"diffuse", "normal_map", "light_map", "material_map"}
			roleIndex := 0
			for _, candidate := range slotTextures {
				if roleIndex >= len(canonicalRoles) {
					break
				}
				resourceKey := modelViewerNormalizeKey(candidate.resource)
				if _, exists := textureRoles[resourceKey]; exists {
					continue
				}
				role := canonicalRoles[roleIndex]
				textureRoles[resourceKey] = role
				if role == "diffuse" {
					semanticDiffuse = candidate.resource
				}
				roleIndex++
			}
		}
		direct := ""
		if value := assignments["this"]; strings.Contains(strings.ToLower(value), "resource") {
			direct = modelViewerTrimResourcePrefix(strings.TrimPrefix(value, "ref "))
		}
		for _, ibName := range ibNames {
			diffuse := semanticDiffuse
			for _, name := range textureNames {
				if strings.Contains(strings.ToLower(name), "diffuse") ||
					strings.Contains(strings.ToLower(name), "basecolor") ||
					strings.Contains(strings.ToLower(name), "albedo") {
					diffuse = name
					break
				}
			}
			if diffuse == "" {
				for _, name := range textureNames {
					lower := strings.ToLower(name)
					if !strings.Contains(lower, "normal") && !strings.Contains(lower, "light") {
						diffuse = name
						break
					}
				}
			}
			if diffuse == "" {
				diffuse = direct
			}
			bindings = append(
				bindings,
				modelViewerTextureBinding{
					SectionName:          section.Name,
					IBResourceName:       modelViewerTrimResourcePrefix(ibName),
					DiffuseResourceName:  diffuse,
					TextureResourceNames: textureNames,
					TextureRoles:         textureRoles,
					OverrideHash:         strings.TrimSpace(modelViewerSectionValue(section, "hash")),
				},
			)
		}
	}
	return bindings
}

func modelViewerBindsWwmiSlotMaps(slotTextures []modelViewerTextureSlotCandidate) bool {
	for slot := range wwmiSlotMapRoles {
		if !slices.ContainsFunc(slotTextures, func(candidate modelViewerTextureSlotCandidate) bool {
			return candidate.slot == slot
		}) {
			return false
		}
	}
	return true
}

func modelViewerPsSlotNumber(key string) (int, bool) {
	normalized := modelViewerNormalizeKey(key)
	if !strings.HasPrefix(normalized, "pst") {
		return 0, false
	}
	slot, err := strconv.Atoi(strings.TrimPrefix(normalized, "pst"))
	if err != nil {
		return 0, false
	}
	return slot, true
}

func modelViewerSlotResourceReference(key, value string) (namespace, name string) {
	if _, ok := modelViewerPsSlotNumber(key); !ok {
		return "", ""
	}
	match := modelViewerSlotResourceRE.FindStringSubmatch(value)
	if match == nil {
		return "", ""
	}
	return match[1], match[2]
}

func modelViewerUndefinedLocalSlotResource(key, value string, lookup map[string]modINISection) bool {
	namespace, name := modelViewerSlotResourceReference(key, value)
	if namespace != "" || name == "" {
		return false
	}
	_, declared := lookup[modelViewerForeignSectionKey("Resource", name)]
	return !declared
}

func resolveModelViewerAssignments(
	section modINISection,
	targets []string,
	lookup map[string]modINISection,
	variables map[string]any,
	visited map[string]bool,
) map[string]string {
	name := modelViewerNormalizeKey(section.Header + section.Name)
	if visited[name] {
		return nil
	}
	visited = cloneModelViewerVisited(visited)
	visited[name] = true
	wanted := make(map[string]bool)
	for _, target := range targets {
		wanted[modelViewerNormalizeKey(target)] = true
	}
	assignments := make(map[string]string)
	var active, matched []bool
	isActive := func() bool {
		for _, value := range active {
			if !value {
				return false
			}
		}
		return true
	}
	for _, raw := range section.Lines {
		line := strings.TrimSpace(raw)
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "if "):
			parent := isActive()
			result := parent && evaluateModelViewerCondition(strings.TrimSpace(line[3:]), variables)
			active, matched = append(active, result), append(matched, result)
			continue
		case strings.HasPrefix(lower, "elif "), strings.HasPrefix(lower, "else if "):
			if len(active) == 0 {
				continue
			}
			depth := len(active) - 1
			parent := true
			for _, value := range active[:depth] {
				parent = parent && value
			}
			expression := strings.TrimSpace(line[5:])
			if strings.HasPrefix(lower, "else if ") {
				expression = strings.TrimSpace(line[8:])
			}
			result := parent && !matched[depth] && evaluateModelViewerCondition(expression, variables)
			active[depth], matched[depth] = result, matched[depth] || result
			continue
		case lower == "else":
			if len(active) > 0 {
				depth := len(active) - 1
				parent := true
				for _, value := range active[:depth] {
					parent = parent && value
				}
				active[depth], matched[depth] = parent && !matched[depth], true
			}
			continue
		case lower == "endif":
			if len(active) > 0 {
				active, matched = active[:len(active)-1], matched[:len(matched)-1]
			}
			continue
		}
		if !isActive() {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if strings.EqualFold(key, "run") {
			if nested, exists := lookup[modelViewerNormalizeKey(value)]; exists {
				resolved := resolveModelViewerAssignments(nested, targets, lookup, variables, visited)
				for nestedKey, nestedValue := range resolved {
					assignments[nestedKey] = nestedValue
				}
			}
		}
		normalized := modelViewerNormalizeKey(key)
		if wanted[normalized] && !modelViewerUndefinedLocalSlotResource(normalized, value, lookup) {
			assignments[normalized] = value
		}
	}
	return assignments
}

func resolveModelViewerTextureReference(
	resourceName string,
	section modINISection,
	lookup map[string]modINISection,
	variables map[string]any,
	visited map[string]bool,
) string {
	key := modelViewerNormalizeKey(resourceName)
	if key == "" || visited[key] {
		return resourceName
	}
	visited[key] = true
	targets := []string{resourceName}
	if !strings.HasPrefix(strings.ToLower(resourceName), "resource") {
		targets = append(targets, "Resource"+resourceName)
	}
	assignments := resolveModelViewerAssignments(section, targets, lookup, variables, make(map[string]bool))
	for _, target := range targets {
		if next := assignments[modelViewerNormalizeKey(target)]; next != "" {
			next = modelViewerTrimResourcePrefix(strings.TrimPrefix(next, "ref "))
			if modelViewerNormalizeKey(next) != key {
				return resolveModelViewerTextureReference(next, section, lookup, variables, visited)
			}
		}
	}
	return resourceName
}

func collectModelViewerSectionIBNames(section modINISection) []string {
	var names []string
	for _, line := range section.Lines {
		key, value, ok := strings.Cut(line, "=")
		if ok && modelViewerNormalizeKey(key) == "ib" {
			names = appendUniqueModelViewer(names, modelViewerTrimResourcePrefix(value))
		}
	}
	return names
}

// collectModelViewerScopeIBNames walks the section's run targets and returns
// every IB they reference, including branches the default state does not
// select. Present animations swap the IB per frame inside one command list, so
// resolving a single default-state IB would drop the section's textures on the
// remaining frames.
func collectModelViewerScopeIBNames(
	section modINISection,
	lookup map[string]modINISection,
	visited map[string]bool,
) []string {
	name := modelViewerNormalizeKey(section.Header + section.Name)
	if visited[name] {
		return nil
	}
	visited = cloneModelViewerVisited(visited)
	visited[name] = true
	var names []string
	for _, raw := range section.Lines {
		key, value, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if strings.EqualFold(key, "run") {
			if nested, exists := lookup[modelViewerNormalizeKey(value)]; exists {
				for _, nestedName := range collectModelViewerScopeIBNames(nested, lookup, visited) {
					names = appendUniqueModelViewer(names, nestedName)
				}
			}
			continue
		}
		if modelViewerNormalizeKey(key) == "ib" {
			resource := modelViewerTrimResourcePrefix(value)
			if resource == "" || strings.EqualFold(resource, "null") {
				continue
			}
			names = appendUniqueModelViewer(names, resource)
		}
	}
	return names
}

func appendUniqueModelViewer(values []string, value string) []string {
	for _, existing := range values {
		if modelViewerNormalizeKey(existing) == modelViewerNormalizeKey(value) {
			return values
		}
	}
	if strings.TrimSpace(value) != "" {
		return append(values, strings.TrimSpace(value))
	}
	return values
}

func prepareModelViewerTexture(
	ctx context.Context,
	path, resourceName, format string,
	quality int,
) (*modelViewerPreparedTexture, error) {
	decoded, err := decodeModelViewerTextureSource(ctx, path)
	if err != nil {
		return nil, err
	}
	return encodeModelViewerPreparedTexture(
		ctx,
		decoded,
		path,
		resourceName,
		format,
		quality,
	)
}

func modelViewerTextureFormatFor(materialProfile ModelViewerMaterialProfile, role, requested string) string {
	if materialProfile.traits().losslessMaterialMaps &&
		(role == "normal_map" || role == "light_map" || role == "material_map" || role == modelViewerCutoutMapRole) {
		return "png"
	}
	return normalizeModelViewerFormat(requested)
}

func modelViewerTextureFileHash(ctx context.Context, path string) (string, int64, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return "", 0, err
	}
	defer release()

	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxModelViewerBufferFileBytes {
		return "", 0, fmt.Errorf("viewer texture file is too large or invalid: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if _, err = io.Copy(
		hash,
		io.LimitReader(modelViewerContextReader{ctx: ctx, reader: file}, info.Size()),
	); err != nil {
		return "", 0, err
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), info.Size(), nil
}

var modelViewerTextureIOHook func()

func modelViewerTextureContextErr(ctx context.Context) error {
	if hook := modelViewerTextureIOHook; hook != nil {
		hook()
	}
	return ctx.Err()
}

type modelViewerContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r modelViewerContextReader) Read(buffer []byte) (int, error) {
	if err := modelViewerTextureContextErr(r.ctx); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

type modelViewerContextWriter struct {
	ctx context.Context
	w   io.Writer
}

func (w modelViewerContextWriter) Write(buffer []byte) (int, error) {
	if err := modelViewerTextureContextErr(w.ctx); err != nil {
		return 0, err
	}
	return w.w.Write(buffer)
}

func decodeModelViewerTextureSource(ctx context.Context, path string) (*modelViewerDecodedTexture, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxModelViewerBufferFileBytes {
		return nil, fmt.Errorf("viewer texture file is too large or invalid: %s", path)
	}
	// Only the file reads hold the disk slot; decoding the bytes is CPU work.
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	extension := modelViewerResourceExtension(path)
	var rgba *image.NRGBA
	if strings.EqualFold(extension, ".dds") {
		// The DDS reader pulls the selected mip from the file while it decodes.
		rgba, err = decodeModelViewerDDSFileContext(ctx, path, info.Size())
		release()
	} else {
		var raw []byte
		raw, err = readModelViewerTextureFileContext(ctx, path)
		release()
		if err == nil {
			_, _, err = modelViewerTextureDimensions(raw, extension)
		}
		if err == nil {
			rgba, err = decodeModelViewerImage(raw, extension)
		}
	}
	if err != nil {
		return nil, err
	}
	rgba = downscaleModelViewerTexture(rgba, maxModelViewerTextureOutputPixels)
	return analyzeModelViewerTexture(rgba), nil
}

// readModelViewerTextureFile checks and reads through one handle, so a file replaced or grown after
// the caller's stat cannot push the read past the size limit.
func readModelViewerTextureFile(path string) ([]byte, error) {
	return readModelViewerTextureFileContext(context.Background(), path)
}

func readModelViewerTextureFileContext(ctx context.Context, path string) ([]byte, error) {
	return modelViewerReadResourceFile(ctx, path, maxModelViewerBufferFileBytes)
}

func analyzeModelViewerTexture(rgba *image.NRGBA) *modelViewerDecodedTexture {
	low, high, partial := 0, 0, 0
	lowRGB := float64(0)
	for offset := 0; offset+3 < len(rgba.Pix); offset += 4 {
		alpha := rgba.Pix[offset+3]
		switch {
		case alpha <= 16:
			low++
			lowRGB += float64(int(rgba.Pix[offset])+int(rgba.Pix[offset+1])+int(rgba.Pix[offset+2])) / 3
		case alpha >= 239:
			high++
		default:
			partial++
		}
	}
	pixels := max(1, low+high+partial)
	return &modelViewerDecodedTexture{
		rgba:         rgba,
		low:          low,
		lowRGB:       lowRGB,
		lowRatio:     float64(low) / float64(pixels),
		highRatio:    float64(high) / float64(pixels),
		partialRatio: float64(partial) / float64(pixels),
	}
}

func modelViewerTextureNameRequestsAlphaInvert(resourceName string) bool {
	key := modelViewerNormalizeKey(resourceName)
	return strings.Contains(key, "invertalpha") || strings.Contains(key, "alphainvert")
}

func modelViewerTextureShouldInvertAlpha(resourceName string, decoded *modelViewerDecodedTexture) bool {
	return modelViewerTextureNameRequestsAlphaInvert(resourceName) ||
		decoded.lowRatio >= .95 && decoded.highRatio <= .03 && decoded.low > 0 &&
			decoded.lowRGB/float64(decoded.low) >= 8
}

// modelViewerTextureIsCoverageMask recognizes the grayscale maps of ink and smoke
// effects: opaque, colorless, and mostly black with some bright strokes. Their
// shaders read brightness as coverage, so drawn as color they show black cards.
func modelViewerTextureIsCoverageMask(rgba *image.NRGBA) bool {
	black, bright := 0, 0
	for offset := 0; offset+3 < len(rgba.Pix); offset += 4 {
		r, g, b := int(rgba.Pix[offset]), int(rgba.Pix[offset+1]), int(rgba.Pix[offset+2])
		peak := max(r, g, b)
		if rgba.Pix[offset+3] < 239 || peak-min(r, g, b) > 16 {
			return false
		}
		if peak < 16 {
			black++
		}
		if peak >= 128 {
			bright++
		}
	}
	pixels := len(rgba.Pix) / 4
	return black*2 >= pixels && bright*100 >= pixels && pixels > 0
}

func cloneModelViewerNRGBA(source *image.NRGBA) *image.NRGBA {
	cloned := image.NewNRGBA(source.Rect)
	copy(cloned.Pix, source.Pix)
	return cloned
}

func encodeModelViewerPreparedTexture(
	ctx context.Context,
	decoded *modelViewerDecodedTexture,
	path, resourceName string,
	format string,
	quality int,
) (*modelViewerPreparedTexture, error) {
	return encodeModelViewerPreparedTextureWithAlpha(
		ctx,
		decoded,
		path,
		resourceName,
		format,
		quality,
		modelViewerTextureShouldInvertAlpha(resourceName, decoded),
	)
}

func encodeModelViewerPreparedTextureWithAlpha(
	ctx context.Context,
	decoded *modelViewerDecodedTexture,
	path, resourceName string,
	format string,
	quality int,
	invertAlpha bool,
) (*modelViewerPreparedTexture, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rgba := decoded.rgba
	lowRatio, highRatio, partialRatio := decoded.lowRatio, decoded.highRatio, decoded.partialRatio
	if invertAlpha {
		rgba = cloneModelViewerNRGBA(rgba)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for offset := 3; offset < len(rgba.Pix); offset += 4 {
			if offset&0xffff == 3 {
				if err := modelViewerTextureContextErr(ctx); err != nil {
					return nil, err
				}
			}
			rgba.Pix[offset] = 255 - rgba.Pix[offset]
		}
		lowRatio, highRatio = highRatio, lowRatio
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cutout := lowRatio >= .005 && highRatio >= .5 && partialRatio <= .02
	usesAlpha := cutout || partialRatio > 0 || lowRatio >= .005
	uncompressed := format == modelViewerUncompressedPNGFormat
	if uncompressed {
		format = "png"
	}
	format = normalizeModelViewerFormat(format)
	mimeType := "image/png"
	if format == "jpeg-force" || format == "jpeg-safe" && !usesAlpha {
		mimeType = "image/jpeg"
	}
	var output bytes.Buffer
	writer := modelViewerContextWriter{ctx: ctx, w: &output}
	if mimeType == "image/jpeg" {
		background := image.NewRGBA(rgba.Bounds())
		draw.Draw(background, background.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
		draw.Draw(background, background.Bounds(), rgba, rgba.Bounds().Min, draw.Over)
		if err := jpeg.Encode(writer, background, &jpeg.Options{Quality: normalizeJPEGQuality(quality)}); err != nil {
			return nil, err
		}
	} else {
		encoder := png.Encoder{}
		if uncompressed {
			encoder.CompressionLevel = png.NoCompression
		}
		if err := encoder.Encode(writer, rgba); err != nil {
			return nil, err
		}
	}
	prepared := &modelViewerPreparedTexture{
		bytes:    output.Bytes(),
		mimeType: mimeType,
		name:     filepath.Base(path),
		score:    modelViewerTextureNamePriority(resourceName) + 20,
	}
	if cutout {
		prepared.alphaMode, prepared.alphaCutoff = "MASK", .5
	}
	return prepared, nil
}

// modelViewerImageContentType returns the content type of a PNG, JPEG, or WebP image, or nothing. The image package
// also decodes formats that other packages register for the whole process, such as AVIF, whose decoder reads the
// whole file into memory and is not hardened against arbitrary mod files.
func modelViewerImageContentType(header []byte) string {
	switch contentType := http.DetectContentType(header); contentType {
	case "image/png", "image/jpeg", "image/webp":
		return contentType
	}
	return ""
}

func decodeModelViewerImage(raw []byte, extension string) (*image.NRGBA, error) {
	if strings.EqualFold(extension, ".dds") {
		return decodeModelViewerDDS(raw)
	}
	decoded, _, err := infra.DecodeImage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return imageToNRGBA(decoded), nil
}

func decodeModelViewerDDS(raw []byte) (*image.NRGBA, error) {
	if _, _, err := modelViewerTextureDimensions(raw, ".dds"); err != nil {
		return nil, err
	}
	reader, err := newModelViewerDDSReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	return decodeModelViewerDDSMip(reader, 0, 0, 0)
}

func decodeModelViewerDDSFile(path string, size int64) (*image.NRGBA, error) {
	return decodeModelViewerDDSFileContext(context.Background(), path, size)
}

func decodeModelViewerDDSFileContext(ctx context.Context, path string, size int64) (*image.NRGBA, error) {
	return decodeModelViewerDDSWithMipContext(ctx, path, size, modelViewerPreviewMipmap)
}

func decodeModelViewerDDSHint(path string, size int64) (*image.NRGBA, error) {
	return decodeModelViewerDDSHintContext(context.Background(), path, size)
}

func decodeModelViewerDDSHintContext(ctx context.Context, path string, size int64) (*image.NRGBA, error) {
	return decodeModelViewerDDSWithMipContext(ctx, path, size, wwmiHintMipmap)
}

func decodeModelViewerDDSHintBytes(raw []byte) (*image.NRGBA, error) {
	if len(raw) >= 20 {
		if _, _, err := modelViewerTextureDimensions(raw[:20], ".dds"); err != nil {
			return nil, err
		}
	}
	reader, err := newModelViewerDDSReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	metadata := reader.Metadata()
	if metadata.Depth != 1 {
		return nil, fmt.Errorf("viewer texture must be two-dimensional: depth=%d", metadata.Depth)
	}
	mipmap, targetWidth, targetHeight := wwmiHintMipmap(metadata.Width, metadata.Height, metadata.Mipmaps)
	return decodeModelViewerDDSMip(reader, mipmap, targetWidth, targetHeight)
}

func decodeModelViewerDDSWithMip(
	path string,
	size int64,
	selectMip func(width, height, mipmaps uint32) (uint32, uint32, uint32),
) (*image.NRGBA, error) {
	return decodeModelViewerDDSWithMipContext(context.Background(), path, size, selectMip)
}

func decodeModelViewerDDSWithMipContext(
	ctx context.Context,
	path string,
	_ int64,
	selectMip func(width, height, mipmaps uint32) (uint32, uint32, uint32),
) (*image.NRGBA, error) {
	resource, err := openModelViewerResource(ctx, path, maxModelViewerBufferFileBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resource.Close() }()

	// NewDdsReader can fail first with an unrelated format error for huge headers.
	header := make([]byte, 20)
	if n, headerErr := resource.ReadAt(header, 0); headerErr == nil && n == 20 {
		if _, _, err := modelViewerTextureDimensions(header, ".dds"); err != nil {
			return nil, err
		}
	}
	reader, err := newModelViewerDDSReader(resource, resource.size)
	if err != nil {
		return nil, err
	}
	metadata := reader.Metadata()
	if metadata.Depth != 1 {
		return nil, fmt.Errorf("viewer texture must be two-dimensional: depth=%d", metadata.Depth)
	}
	mipmap, targetWidth, targetHeight := selectMip(metadata.Width, metadata.Height, metadata.Mipmaps)
	return decodeModelViewerDDSMip(reader, mipmap, targetWidth, targetHeight)
}

func decodeModelViewerDDSMip(
	reader *ddsutil.DdsReader,
	mipmap, targetWidth, targetHeight uint32,
) (*image.NRGBA, error) {
	metadata := reader.Metadata()
	width := ddsutil.MipDimension(metadata.Width, mipmap)
	height := ddsutil.MipDimension(metadata.Height, mipmap)
	var surface *ddsutil.SurfaceRgba8
	var err error
	if targetWidth > 0 && targetHeight > 0 && (width != targetWidth || height != targetHeight) {
		surface, err = reader.DecodeMipRgba8To(0, mipmap, targetWidth, targetHeight)
	} else {
		surface, err = reader.DecodeMipRgba8(0, mipmap)
	}
	if err != nil {
		return nil, err
	}
	if surface == nil || surface.Width == 0 || surface.Height == 0 ||
		len(surface.Data) != int(surface.Width)*int(surface.Height)*4 {
		return nil, fmt.Errorf("dds decode produced an invalid image")
	}
	return &image.NRGBA{
		Pix:    surface.Data,
		Stride: int(surface.Width) * 4,
		Rect:   image.Rect(0, 0, int(surface.Width), int(surface.Height)),
	}, nil
}

func imageToNRGBA(src image.Image) *image.NRGBA {
	if nrgba, ok := src.(*image.NRGBA); ok {
		return nrgba
	}
	bounds := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(dst, dst.Bounds(), src, bounds.Min, draw.Src)
	return dst
}

func texturePixelCount(width, height uint32) uint64 {
	return uint64(width) * uint64(height)
}

func textureArea(width, height uint32) int {
	count := texturePixelCount(width, height)
	if count > uint64(math.MaxInt) {
		return math.MaxInt
	}
	return int(count)
}

func fitTextureSize(width, height uint32, maxPixels uint64) (uint32, uint32) {
	for texturePixelCount(width, height) > maxPixels && (width > 1 || height > 1) {
		width = max(uint32(1), width/2)
		height = max(uint32(1), height/2)
	}
	return width, height
}

func selectMipForPixelBudget(width, height, mipmaps uint32, maxPixels uint64) (mipmap, mipWidth, mipHeight uint32) {
	mipWidth, mipHeight = width, height
	for mipmap+1 < max(uint32(1), mipmaps) {
		if texturePixelCount(mipWidth, mipHeight) <= maxPixels {
			break
		}
		mipmap++
		mipWidth = ddsutil.MipDimension(width, mipmap)
		mipHeight = ddsutil.MipDimension(height, mipmap)
	}
	return mipmap, mipWidth, mipHeight
}

func modelViewerPreviewMipmap(width, height, mipmaps uint32) (uint32, uint32, uint32) {
	mipmap, _, _ := selectMipForPixelBudget(width, height, mipmaps, uint64(maxModelViewerTextureOutputPixels))
	targetWidth, targetHeight := fitTextureSize(width, height, uint64(maxModelViewerTextureOutputPixels))
	return mipmap, targetWidth, targetHeight
}

func wwmiHintMipmap(width, height, mipmaps uint32) (uint32, uint32, uint32) {
	mipmap, mipWidth, mipHeight := selectMipForPixelBudget(width, height, mipmaps, uint64(maxHintAnalyzePixels))
	targetWidth, targetHeight := fitTextureSize(mipWidth, mipHeight, uint64(maxHintAnalyzePixels))
	return mipmap, targetWidth, targetHeight
}

func modelViewerTextureDimensions(raw []byte, extension string) (int, int, error) {
	switch strings.ToLower(extension) {
	case ".dds":
		if len(raw) < 20 || string(raw[:4]) != "DDS " {
			return 0, 0, fmt.Errorf("invalid DDS texture header")
		}
		width := binary.LittleEndian.Uint32(raw[16:20])
		height := binary.LittleEndian.Uint32(raw[12:16])
		if width == 0 || height == 0 {
			return 0, 0, fmt.Errorf("invalid DDS texture dimensions")
		}
		if texturePixelCount(width, height) > uint64(maxModelViewerTextureInputPixels) {
			return 0, 0, fmt.Errorf("viewer texture dimensions exceed the input safety limit: %dx%d", width, height)
		}
		return int(width), int(height), nil
	case ".png":
		if len(raw) < 24 || !bytes.Equal(raw[:8], []byte{137, 80, 78, 71, 13, 10, 26, 10}) {
			return 0, 0, fmt.Errorf("invalid PNG texture header")
		}
		width := binary.BigEndian.Uint32(raw[16:20])
		height := binary.BigEndian.Uint32(raw[20:24])
		if width == 0 || height == 0 {
			return 0, 0, fmt.Errorf("invalid PNG texture dimensions")
		}
		if texturePixelCount(width, height) > uint64(maxModelViewerTextureInputPixels) {
			return 0, 0, fmt.Errorf("viewer texture dimensions exceed the input safety limit: %dx%d", width, height)
		}
		return int(width), int(height), nil
	default:
		if modelViewerImageContentType(raw) == "" {
			return 0, 0, fmt.Errorf("viewer texture is not a PNG, JPEG, or WebP image")
		}
		configuration, _, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return 0, 0, err
		}
		if configuration.Width <= 0 || configuration.Height <= 0 {
			return 0, 0, fmt.Errorf("invalid texture dimensions")
		}
		if uint64(configuration.Width)*uint64(configuration.Height) > uint64(maxModelViewerTextureInputPixels) {
			return 0, 0, fmt.Errorf(
				"viewer texture dimensions exceed the input safety limit: %dx%d",
				configuration.Width,
				configuration.Height,
			)
		}
		return configuration.Width, configuration.Height, nil
	}
}

func downscaleModelViewerTexture(source *image.NRGBA, maxPixels int64) *image.NRGBA {
	if source == nil || maxPixels <= 0 {
		return source
	}
	for {
		width, height := source.Bounds().Dx(), source.Bounds().Dy()
		if width <= 0 || height <= 0 || uint64(width)*uint64(height) <= uint64(maxPixels) {
			return source
		}
		source = downsampleModelViewerTextureHalf(source, max(1, width/2), max(1, height/2))
	}
}

func downsampleModelViewerTextureHalf(source *image.NRGBA, width, height int) *image.NRGBA {
	target := image.NewNRGBA(image.Rect(0, 0, width, height))
	srcStride, dstStride := source.Stride, target.Stride
	srcW := source.Bounds().Dx()
	srcH := source.Bounds().Dy()
	for y := range height {
		srcY := min(srcH-1, y*2)
		srcRow := source.Pix[srcY*srcStride:]
		dstRow := target.Pix[y*dstStride:]
		for x := range width {
			srcX := min(srcW-1, x*2) * 4
			copy(dstRow[x*4:x*4+4], srcRow[srcX:srcX+4])
		}
	}
	return target
}

// modelViewerUncompressedPNGFormat suits images encoded on demand for the local
// renderer and never retained: compressing them costs more than serving the bytes.
const modelViewerUncompressedPNGFormat = "png-uncompressed"

func normalizeModelViewerFormat(value string) string {
	switch value {
	case "png", "jpeg-safe", "jpeg-force":
		return value
	default:
		return "jpeg-safe"
	}
}

func normalizeJPEGQuality(value int) int {
	if value == 0 {
		return 85
	}
	return max(1, min(100, value))
}

func modelViewerTextureNamePriority(name string) int {
	key, score := modelViewerNormalizeKey(name), 0
	if strings.Contains(key, "basecolor") || strings.Contains(key, "albedo") {
		score += 80
	}
	if strings.Contains(key, "diffuse") {
		score += 60
	}
	if strings.Contains(key, "color") {
		score += 25
	}
	if strings.Contains(key, "shadow") {
		score -= 20
	}
	if strings.Contains(key, "lightmap") {
		score -= 12
	}
	if strings.Contains(key, "light") {
		score -= 10
	}
	if strings.Contains(key, "metal") || strings.Contains(key, "rough") || strings.Contains(key, "ao") {
		score -= 24
	}
	if strings.Contains(key, "mask") {
		score -= 28
	}
	if strings.Contains(key, "normal") || strings.Contains(key, "bump") {
		score -= 60
	}
	return score
}

// modelViewerTextureIsOutlineMask recognizes the flat maps EFMI binds in the light map
// slot of some materials: opaque, with every channel either off or on. A packed
// metallic-gloss map has gradients and an authored alpha. Read as one, the off regions
// would be forced into shadow; the game shaders read R as outline width.
func modelViewerTextureIsOutlineMask(rgba *image.NRGBA) bool {
	flat := func(value uint8) bool { return value < 16 || value >= 240 }
	saturated, off := 0, 0
	for offset := 0; offset+3 < len(rgba.Pix); offset += 4 {
		if rgba.Pix[offset+3] < 239 {
			return false
		}
		if flat(rgba.Pix[offset]) && flat(rgba.Pix[offset+1]) && flat(rgba.Pix[offset+2]) {
			saturated++
		}
		if rgba.Pix[offset] < 16 {
			off++
		}
	}
	pixels := len(rgba.Pix) / 4
	return pixels > 0 && saturated*100 >= pixels*98 && off*2 < pixels
}
