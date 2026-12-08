package modelviewer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

type modelViewerResource struct {
	Name       string
	Filename   string
	Stride     int
	Format     string
	Values     map[string]string
	sourceName string
}

type modelViewerBufferGroup struct {
	Key            string
	VBFilename     string
	VB             []byte
	Stride         int
	SourceFiles    []string
	texcoordStride int
	// BlendFile is the group's blend file, when its layout is one modelViewerBlendStride reads, with its stride;
	// BlendWWMI marks WWMI's blend layouts.
	BlendFile   string
	BlendStride int
	BlendWWMI   bool
}

type modelViewerTypedResource struct {
	Key  string
	Kind string
}

var (
	modelViewerMihoyoTypedRE    = regexp.MustCompile(`(?i)^(.*?)(Position|Blend|Texcoord)(\.\d+)?$`)
	modelViewerMihoyoBaseRE     = regexp.MustCompile(`(?i)^(.*?)PositionBase(\.\d+)?$`)
	modelViewerWwmiTypedRE      = regexp.MustCompile(`(?i)^(.*?)(Position|Vector|Blend|Color|TexCoord)Buffer(\.\d+)?$`)
	modelViewerPositionSuffixRE = regexp.MustCompile(`^[\w.-]+$`)
)

func collectModelViewerResources(sections []modINISection) []modelViewerResource {
	resources := make([]modelViewerResource, 0)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Resource") {
			continue
		}
		stride, _ := strconv.Atoi(modelViewerSectionValue(section, "stride"))
		resources = append(
			resources,
			modelViewerResource{
				Name:     section.Name,
				Filename: modelViewerSectionValue(section, "filename"),
				Stride:   stride,
				Format:   modelViewerSectionValue(section, "format"),
				Values:   section.Values,
			},
		)
	}
	return resources
}

func detectModelViewerLayout(sections []modINISection, resources []modelViewerResource) string {
	for _, section := range sections {
		if strings.EqualFold(section.Header, "Constants") {
			for _, line := range section.Lines {
				match := modelViewerVariableDeclRE.FindStringSubmatch(strings.TrimSpace(line))
				if len(match) == 2 &&
					unscopedModelViewerVariable(modelViewerNormalizeKey(match[1])) == "requiredwwmiversion" {
					return "wwmi"
				}
			}
		}
	}
	names := make(map[string]bool)
	for _, resource := range resources {
		names[modelViewerNormalizeKey(resource.Name)] = true
	}
	if names[modelViewerNormalizeKey("IndexBuffer")] && names[modelViewerNormalizeKey("PositionBuffer")] &&
		names[modelViewerNormalizeKey("VectorBuffer")] &&
		names[modelViewerNormalizeKey("TexCoordBuffer")] {
		return "wwmi"
	}
	return "mihoyo"
}

func parseModelViewerMihoyoResourceName(name string) *modelViewerTypedResource {
	if match := modelViewerMihoyoTypedRE.FindStringSubmatch(name); match != nil {
		return &modelViewerTypedResource{Key: match[1] + match[3], Kind: strings.ToLower(match[2])}
	}
	if match := modelViewerMihoyoBaseRE.FindStringSubmatch(name); match != nil {
		return &modelViewerTypedResource{Key: match[1] + match[2], Kind: "position"}
	}
	return nil
}

func parseModelViewerWwmiResourceName(name string) *modelViewerTypedResource {
	match := modelViewerWwmiTypedRE.FindStringSubmatch(name)
	if match == nil {
		return nil
	}
	return &modelViewerTypedResource{Key: match[1] + "IndexBuffer" + match[3], Kind: strings.ToLower(match[2])}
}

func collectModelViewerBufferGroups(
	modDir, layout string,
	resources []modelViewerResource,
	cache *modelViewerBufferCache,
	warn func(string),
) ([]modelViewerBufferGroup, error) {
	if layout == "wwmi" {
		return collectModelViewerWwmiGroups(modDir, resources, cache, warn)
	}
	return collectModelViewerMihoyoGroups(modDir, resources, cache, warn)
}

func collectModelViewerMihoyoGroups(
	modDir string,
	resources []modelViewerResource,
	cache *modelViewerBufferCache,
	warn func(string),
) ([]modelViewerBufferGroup, error) {
	type group struct{ position, blend, texcoord, single *modelViewerResource }
	byKey := make(map[string]*group)
	order := make([]string, 0)
	get := func(key string) *group {
		if byKey[key] == nil {
			byKey[key] = &group{}
			order = append(order, key)
		}
		return byKey[key]
	}
	for i := range resources {
		resource := &resources[i]
		if resource.Filename == "" || resource.Stride == 0 {
			continue
		}
		if typed := parseModelViewerMihoyoResourceName(resource.Name); typed != nil {
			switch typed.Kind {
			case "position":
				get(typed.Key).position = resource
			case "blend":
				get(typed.Key).blend = resource
			case "texcoord":
				get(typed.Key).texcoord = resource
			}
		} else if !isModelViewerShapePositionVariant(resource.Name) && isModelViewerBufferFile(resource.Filename) {
			get(resource.Name).single = resource
		}
	}
	groups := make([]modelViewerBufferGroup, 0)
	for _, key := range order {
		entry := byKey[key]
		if entry.single != nil {
			singlePath := filepath.Join(modDir, filepath.FromSlash(entry.single.Filename))
			bytes, err := cache.read(singlePath)
			if os.IsNotExist(err) {
				if warn != nil {
					warn("Missing vertex buffer file: " + filepath.Join(modDir, entry.single.Filename))
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			groups = append(
				groups,
				modelViewerBufferGroup{
					Key:         key,
					VBFilename:  entry.single.Filename,
					VB:          bytes,
					Stride:      entry.single.Stride,
					SourceFiles: []string{entry.single.Filename},
				},
			)
			continue
		}
		if entry.position == nil || entry.blend == nil || entry.texcoord == nil {
			continue
		}
		sourceFiles := []string{entry.position.Filename, entry.blend.Filename, entry.texcoord.Filename}
		strides := []int{entry.position.Stride, entry.blend.Stride, entry.texcoord.Stride}
		interleaveKey := fmt.Sprintf("%s|%d|%d|%d", strings.Join(sourceFiles, "|"), strides[0], strides[1], strides[2])
		vb, stride, err := cache.interleavedBuffers(interleaveKey, func() ([]byte, int, error) {
			parts, err := readModelViewerResourceSet(
				modDir,
				[]*modelViewerResource{entry.position, entry.blend, entry.texcoord},
				cache,
			)
			if err != nil {
				return nil, 0, err
			}
			vb, stride, vertexCount, err := interleaveModelViewerBuffers(parts, strides)
			if err != nil {
				return nil, 0, err
			}
			if len(vb) != vertexCount*stride {
				return nil, 0, fmt.Errorf("unexpected interleaved buffer length for %s", key)
			}
			return vb, stride, nil
		})
		if err != nil {
			if isModelViewerInterleaveValidationError(err) {
				continue
			}
			if errors.Is(err, fs.ErrNotExist) {
				if warn != nil {
					warn("Skipping buffer group with a missing file: " + key)
				}
				continue
			}
			return nil, err
		}
		groups = append(
			groups,
			modelViewerBufferGroup{
				Key: key, VBFilename: key + ".vb", VB: vb, Stride: stride, SourceFiles: sourceFiles,
				BlendFile: entry.blend.Filename, BlendStride: entry.blend.Stride,
				texcoordStride: entry.texcoord.Stride,
			},
		)
	}
	return groups, nil
}

// isModelViewerBufferFile reports whether a resource filename is a raw vertex
// buffer dump, which is what the legacy single-resource grouping picks up.
func isModelViewerBufferFile(filename string) bool {
	extension := modelViewerResourceExtension(filename)
	return extension == ".buf" || extension == ".vb"
}

func isModelViewerShapePositionVariant(name string) bool {
	lower := strings.ToLower(name)
	position := strings.LastIndex(lower, "position")
	if position < 0 {
		return false
	}
	suffix := lower[position+len("position"):]
	return suffix != "" && suffix != "base" && !strings.HasPrefix(suffix, "base.") &&
		modelViewerPositionSuffixRE.MatchString(suffix)
}

func collectModelViewerWwmiGroups(
	modDir string,
	resources []modelViewerResource,
	cache *modelViewerBufferCache,
	warn func(string),
) ([]modelViewerBufferGroup, error) {
	type group struct{ position, vector, blend, color, texcoord *modelViewerResource }
	byKey := make(map[string]*group)
	order := make([]string, 0)
	get := func(key string) *group {
		if byKey[key] == nil {
			byKey[key] = &group{}
			order = append(order, key)
		}
		return byKey[key]
	}
	for i := range resources {
		resource := &resources[i]
		if resource.Filename == "" || resource.Stride == 0 {
			continue
		}
		typed := parseModelViewerWwmiResourceName(resource.Name)
		if typed == nil {
			continue
		}
		entry := get(typed.Key)
		switch typed.Kind {
		case "position":
			entry.position = resource
		case "vector":
			entry.vector = resource
		case "blend":
			entry.blend = resource
		case "color":
			entry.color = resource
		case "texcoord":
			entry.texcoord = resource
		}
	}
	groups := make([]modelViewerBufferGroup, 0)
	for _, key := range order {
		entry := byKey[key]
		set := []*modelViewerResource{entry.position, entry.vector, entry.blend, entry.color, entry.texcoord}
		if entry.position == nil || entry.vector == nil || entry.blend == nil || entry.color == nil ||
			entry.texcoord == nil {
			if warn != nil {
				warn("Skipping incomplete WWMI buffer group: " + key)
			}
			continue
		}
		sourceFiles := make([]string, len(set))
		strides := make([]int, len(set))
		for i, resource := range set {
			sourceFiles[i] = resource.Filename
			strides[i] = resource.Stride
		}
		interleaveKey := strings.Join(sourceFiles, "|") + "#" + fmt.Sprint(strides)
		vb, stride, err := cache.interleavedBuffers(interleaveKey, func() ([]byte, int, error) {
			parts, err := readModelViewerResourceSet(modDir, set, cache)
			if err != nil {
				return nil, 0, err
			}
			vb, stride, _, err := interleaveModelViewerBuffers(parts, strides)
			if err != nil {
				return nil, 0, err
			}
			return vb, stride, nil
		})
		if errors.Is(err, fs.ErrNotExist) {
			if warn != nil {
				warn("Skipping WWMI buffer group with a missing file: " + key)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		groups = append(
			groups,
			modelViewerBufferGroup{
				Key: key, VBFilename: key + ".vb", VB: vb, Stride: stride, SourceFiles: sourceFiles,
				BlendFile: entry.blend.Filename, BlendStride: entry.blend.Stride, BlendWWMI: true,
			},
		)
	}
	return groups, nil
}

func readModelViewerResourceSet(
	modDir string,
	resources []*modelViewerResource,
	cache *modelViewerBufferCache,
) ([][]byte, error) {
	parts := make([][]byte, len(resources))
	for i, resource := range resources {
		bytes, err := cache.read(filepath.Join(modDir, filepath.FromSlash(resource.Filename)))
		if err != nil {
			return nil, fmt.Errorf("read resource %s: %w", resource.Filename, err)
		}
		parts[i] = bytes
	}
	return parts, nil
}

type modelViewerInterleaveValidationError struct {
	msg string
}

func (e *modelViewerInterleaveValidationError) Error() string {
	return e.msg
}

func isModelViewerInterleaveValidationError(err error) bool {
	var target *modelViewerInterleaveValidationError
	return errors.As(err, &target)
}

func interleaveModelViewerBuffers(parts [][]byte, strides []int) ([]byte, int, int, error) {
	if len(parts) == 0 || len(parts) != len(strides) {
		return nil, 0, 0, fmt.Errorf("invalid vertex buffer set")
	}
	stride, vertexCount := 0, -1
	for i, partStride := range strides {
		if partStride <= 0 {
			return nil, 0, 0, fmt.Errorf("vertex buffer stride must be greater than zero")
		}
		if len(parts[i])%partStride != 0 {
			return nil, 0, 0, &modelViewerInterleaveValidationError{
				msg: fmt.Sprintf("vertex buffer length %d is not divisible by stride %d", len(parts[i]), partStride),
			}
		}
		stride += partStride
		count := len(parts[i]) / partStride
		if vertexCount >= 0 && count != vertexCount {
			return nil, 0, 0, &modelViewerInterleaveValidationError{
				msg: fmt.Sprintf("vertex buffer count mismatch: %d != %d", count, vertexCount),
			}
		}
		vertexCount = count
	}
	out := make([]byte, vertexCount*stride)
	for vertex := range vertexCount {
		target := vertex * stride
		for i, part := range parts {
			source := vertex * strides[i]
			copy(out[target:target+strides[i]], part[source:source+strides[i]])
			target += strides[i]
		}
	}
	return out, stride, vertexCount, nil
}

// modelViewerBufferCache mirrors Electron mesh-builder.ts rawBufCache/bufCache:
// every buffer file is read at most once per viewer load, and the interleaved
// position+texcoord view with its detected UV layout is reused across draws
// that share the same buffer pair. Methods are safe for concurrent use; heavy
// builds run outside the lock and may race benignly (last store wins).
type modelViewerFmtCacheEntry struct {
	layout modelViewerFmtLayout
	err    error
}

type modelViewerInterleavedBuffers struct {
	vb     []byte
	stride int
}

type modelViewerBufferCache struct {
	// ctx is the load the cache belongs to; reads stop when it is cancelled.
	ctx context.Context
	// hashSources records the SHA-256 of decoded index buffers, and of vertex files when surface snapshots of a
	// spooled load first ask for them, so the snapshots can be checked against the files later.
	hashSources bool
	logicalRoot string
	// diagnostics collects the buffers the load skipped because they could not be read or decoded.
	diagnostics     infra.DiagnosticBatch
	mu              sync.Mutex
	resourcePaths   map[modelViewerResourcePathKey]modelViewerResourcePathResult
	finalPaths      map[string]modelViewerResourcePathResult
	geometryPending map[string]*modelViewerGeometryPending
	filesPending    map[string]*modelViewerFilePending
	files           map[string][]byte
	resourceSizes   map[string]modelViewerResourceSizeResult
	sizesPending    map[string]*modelViewerResourceSizePending
	sourceHashes    map[string][32]byte
	indices         map[string][]uint32
	geometries      map[string]*modelViewerGeometry
	pairs           map[string]modelViewerPairedBuffers
	fmts            map[string]modelViewerFmtCacheEntry
	interleaved     map[string]modelViewerInterleavedBuffers
	// overlay replaces the contents of the files at its paths (lower case), for buffers that exist only in
	// memory such as a live Blender export.
	overlay    map[string][]byte
	typedNames map[modelViewerTypedNameKey]*modelViewerTypedResource
}

type modelViewerTypedNameKey struct {
	name string
	wwmi bool
}

// typedResourceName returns parseModelViewerWwmiResourceName of name for WWMI and parseModelViewerMihoyoResourceName
// otherwise. Draws looking up their blend or sibling texcoord buffer by name parse the names of all resources, so
// the results are kept.
func (c *modelViewerBufferCache) typedResourceName(name string, wwmi bool) *modelViewerTypedResource {
	parse := parseModelViewerMihoyoResourceName
	if wwmi {
		parse = parseModelViewerWwmiResourceName
	}
	if c == nil {
		return parse(name)
	}
	key := modelViewerTypedNameKey{name: name, wwmi: wwmi}
	c.mu.Lock()
	typed, ok := c.typedNames[key]
	c.mu.Unlock()
	if ok {
		return typed
	}

	typed = parse(name)
	c.mu.Lock()
	if c.typedNames == nil {
		c.typedNames = make(map[modelViewerTypedNameKey]*modelViewerTypedResource)
	}
	c.typedNames[key] = typed
	c.mu.Unlock()
	return typed
}

type modelViewerResourcePathKey struct {
	root, baseDir, relative string
}

type modelViewerResourcePathResult struct {
	path string
	err  error
}

type modelViewerFilePending struct {
	done chan struct{}
	data []byte
	err  error
}

type modelViewerResourceSizeResult struct {
	size int64
	err  error
}

type modelViewerResourceSizePending struct {
	done chan struct{}
	size int64
	err  error
}

type modelViewerGeometryPending struct {
	done     chan struct{}
	geometry *modelViewerGeometry
	err      error
}

type modelViewerPairedBuffers struct {
	// posKey and tcKey are the cache keys of the source files, so release can drop the pair with them.
	posKey, tcKey string
	combined      []byte
	stride        int
	uvOffset      int
	uvFormat      string
	hasFrame      bool
}

func newModelViewerBufferCache(ctx context.Context) *modelViewerBufferCache {
	return &modelViewerBufferCache{
		ctx:           ctx,
		hashSources:   true,
		resourcePaths: make(map[modelViewerResourcePathKey]modelViewerResourcePathResult),
		finalPaths:    make(map[string]modelViewerResourcePathResult),
		files:         make(map[string][]byte),
		sourceHashes:  make(map[string][32]byte),
		indices:       make(map[string][]uint32),
		geometries:    make(map[string]*modelViewerGeometry),
		pairs:         make(map[string]modelViewerPairedBuffers),
		fmts:          make(map[string]modelViewerFmtCacheEntry),
		interleaved:   make(map[string]modelViewerInterleavedBuffers),
	}
}

func (c *modelViewerBufferCache) releaseGeometryScratch() {
	c.mu.Lock()
	clear(c.indices)
	clear(c.geometries)
	clear(c.pairs)
	clear(c.fmts)
	clear(c.interleaved)
	c.mu.Unlock()
}

// release drops the cached bytes, decoded indices, and paired buffers of files no remaining draw reads, so a
// mod with many per-frame buffers does not hold every frame's source data until the load ends. A later read
// of a released file reads it again.
func (c *modelViewerBufferCache) release(paths ...string) {
	if len(paths) == 0 {
		return
	}
	keys := make(map[string]bool, len(paths))
	for _, path := range paths {
		keys[strings.ToLower(path)] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range keys {
		delete(c.files, key)
		delete(c.sourceHashes, key)
		delete(c.resourceSizes, key)
	}
	for key := range c.indices {
		if path, _, ok := strings.Cut(key, "|"); ok && keys[path] {
			delete(c.indices, key)
			delete(c.sourceHashes, key)
		}
	}
	for key, entry := range c.pairs {
		if keys[entry.posKey] || keys[entry.tcKey] {
			delete(c.pairs, key)
		}
	}
}

func (c *modelViewerBufferCache) releaseAll() {
	c.releaseGeometryScratch()
	c.mu.Lock()
	clear(c.files)
	clear(c.sourceHashes)
	clear(c.resourceSizes)
	c.mu.Unlock()
}

// fmtLayout caches a resolved vertex layout per lookup key so IBs referenced
// by several ini files parse their .fmt once per viewer load.
func (c *modelViewerBufferCache) fmtLayout(
	key string,
	build func() (modelViewerFmtLayout, error),
) (modelViewerFmtLayout, error) {
	c.mu.Lock()
	if entry, ok := c.fmts[key]; ok {
		c.mu.Unlock()
		return entry.layout, entry.err
	}
	c.mu.Unlock()
	layout, err := build()
	c.mu.Lock()
	c.fmts[key] = modelViewerFmtCacheEntry{layout: layout, err: err}
	c.mu.Unlock()
	return layout, err
}

// interleavedBuffers caches an interleaved vertex buffer per source file set
// so buffer groups shared across ini files interleave once per viewer load.
func (c *modelViewerBufferCache) interleavedBuffers(
	key string,
	build func() ([]byte, int, error),
) ([]byte, int, error) {
	c.mu.Lock()
	if entry, ok := c.interleaved[key]; ok {
		c.mu.Unlock()
		return entry.vb, entry.stride, nil
	}
	c.mu.Unlock()
	vb, stride, err := build()
	if err != nil {
		return nil, 0, err
	}
	c.mu.Lock()
	c.interleaved[key] = modelViewerInterleavedBuffers{vb: vb, stride: stride}
	c.mu.Unlock()
	return vb, stride, nil
}

// geometry caches extracted vertex data per extraction spec so draws that
// resolve to the same buffers, layout, and index range are extracted once per
// viewer load. The cached geometry must stay read-only after the build
// function returns (including any UV post-processing done inside it).
func (c *modelViewerBufferCache) geometry(
	key string,
	build func() (*modelViewerGeometry, error),
) (*modelViewerGeometry, error) {
	c.mu.Lock()
	if cached, ok := c.geometries[key]; ok {
		c.mu.Unlock()
		return cached, nil
	}
	if pending := c.geometryPending[key]; pending != nil {
		c.mu.Unlock()
		<-pending.done
		return pending.geometry, pending.err
	}
	if c.geometryPending == nil {
		c.geometryPending = make(map[string]*modelViewerGeometryPending)
	}
	pending := &modelViewerGeometryPending{done: make(chan struct{})}
	c.geometryPending[key] = pending
	c.mu.Unlock()
	geometry, err := build()
	c.mu.Lock()
	if err == nil && geometry != nil {
		c.geometries[key] = geometry
	}
	pending.geometry, pending.err = geometry, err
	delete(c.geometryPending, key)
	close(pending.done)
	c.mu.Unlock()
	return geometry, err
}

// read reads each file once per load; concurrent misses on one path wait
// for the first read instead of reading it again under another disk slot.
func (c *modelViewerBufferCache) read(path string) ([]byte, error) {
	key := strings.ToLower(path)
	c.mu.Lock()
	if data, ok := c.files[key]; ok {
		c.mu.Unlock()
		return data, nil
	}
	if pending := c.filesPending[key]; pending != nil {
		c.mu.Unlock()
		<-pending.done
		return pending.data, pending.err
	}
	if c.filesPending == nil {
		c.filesPending = make(map[string]*modelViewerFilePending)
	}
	pending := &modelViewerFilePending{done: make(chan struct{})}
	c.filesPending[key] = pending
	c.mu.Unlock()
	data, err := c.readFile(path)
	c.mu.Lock()
	if err == nil {
		c.files[key] = data
	}
	pending.data, pending.err = data, err
	delete(c.filesPending, key)
	close(pending.done)
	c.mu.Unlock()
	return data, err
}

func (c *modelViewerBufferCache) readFile(path string) ([]byte, error) {
	if data, ok := c.overlayFile(path); ok {
		return data, nil
	}
	release, err := diskio.Acquire(c.ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	return modelViewerReadResourceFile(c.ctx, path, maxModelViewerBufferFileBytes)
}

func (c *modelViewerBufferCache) overlayFile(path string) ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.overlay[strings.ToLower(path)]
	return data, ok
}

// setOverlay makes reads of path return data and drops what the cache derived from the previous contents.
func (c *modelViewerBufferCache) setOverlay(path string, data []byte) {
	c.mu.Lock()
	if c.overlay == nil {
		c.overlay = make(map[string][]byte)
	}
	c.overlay[strings.ToLower(path)] = data
	c.mu.Unlock()
	c.release(path)
}

// fileSize is the size of a regular file, or of its overlay contents.
func (c *modelViewerBufferCache) fileSize(path string) (int64, error) {
	if data, ok := c.overlayFile(path); ok {
		return int64(len(data)), nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("%s is not a regular file", path)
	}
	return info.Size(), nil
}

// resourceSize returns the expanded size of a resource without retaining its
// contents. Overlay files are already decoded in memory; .zst files are
// measured by streaming the decoder rather than filling the buffer cache.
func (c *modelViewerBufferCache) resourceSize(path string) (int64, error) {
	if data, ok := c.overlayFile(path); ok {
		return int64(len(data)), nil
	}
	ctx := context.Background()
	if c != nil && c.ctx != nil {
		ctx = c.ctx
	}
	if c == nil {
		release, err := diskio.Acquire(ctx, path)
		if err != nil {
			return 0, err
		}
		defer release()
		return modelViewerResourceDecodedSize(ctx, path, maxModelViewerBufferFileBytes)
	}

	key := strings.ToLower(path)
	c.mu.Lock()
	if cached, ok := c.resourceSizes[key]; ok {
		c.mu.Unlock()
		return cached.size, cached.err
	}
	if pending := c.sizesPending[key]; pending != nil {
		c.mu.Unlock()
		select {
		case <-pending.done:
			return pending.size, pending.err
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if c.sizesPending == nil {
		c.sizesPending = make(map[string]*modelViewerResourceSizePending)
	}
	pending := &modelViewerResourceSizePending{done: make(chan struct{})}
	c.sizesPending[key] = pending
	c.mu.Unlock()

	release, err := diskio.Acquire(ctx, path)
	var size int64
	if err == nil {
		size, err = modelViewerResourceDecodedSize(ctx, path, maxModelViewerBufferFileBytes)
		release()
	}

	c.mu.Lock()
	if !infra.IsCancellationError(err) {
		if c.resourceSizes == nil {
			c.resourceSizes = make(map[string]modelViewerResourceSizeResult)
		}
		c.resourceSizes[key] = modelViewerResourceSizeResult{size: size, err: err}
	}
	pending.size, pending.err = size, err
	delete(c.sizesPending, key)
	close(pending.done)
	c.mu.Unlock()
	return size, err
}

// resourcePath is resolveModelViewerResourcePath memoized for the load: draws resolve the same filenames many
// times, and each resolution opens the target and its folder to follow links. A nil cache resolves uncached.
func (c *modelViewerBufferCache) resourcePath(root, baseDir, relative string) (string, error) {
	if c == nil {
		return resolveModelViewerResourcePath(root, baseDir, relative)
	}
	key := modelViewerResourcePathKey{root: root, baseDir: baseDir, relative: relative}
	c.mu.Lock()
	if result, ok := c.resourcePaths[key]; ok {
		c.mu.Unlock()
		return result.path, result.err
	}
	c.mu.Unlock()

	path, err := resolveModelViewerResourcePathWith(root, baseDir, relative, c.logicalRoot, c.finalPath)
	c.mu.Lock()
	c.resourcePaths[key] = modelViewerResourcePathResult{path: path, err: err}
	c.mu.Unlock()
	return path, err
}

func (c *modelViewerBufferCache) finalPath(path string) (string, error) {
	key := strings.ToLower(path)
	c.mu.Lock()
	if result, ok := c.finalPaths[key]; ok {
		c.mu.Unlock()
		return result.path, result.err
	}
	c.mu.Unlock()

	final, err := platform.FinalPath(path)
	c.mu.Lock()
	c.finalPaths[key] = modelViewerResourcePathResult{path: final, err: err}
	c.mu.Unlock()
	return final, err
}

// modBufferPath is resolveModelViewerModBufferPath through the load's path cache.
func (c *modelViewerBufferCache) modBufferPath(modDir, filename string) (string, bool) {
	path, err := c.resourcePath(modDir, modDir, filename)
	if err != nil || !platform.SameOrChildPath(modDir, path) {
		return "", false
	}
	return path, true
}

func modelViewerIndicesKey(path, format string) string {
	return strings.ToLower(path) + "|" + strings.ToUpper(format)
}

// indexBuffer returns the decoded indices of an IB file, cached per file+format
// so draws that share an IB do not re-decode it. The raw bytes stay out of the
// file cache: R32 indices decode to a copy of the same size, so caching both
// would hold every IB twice. readErr reports a file that could not be read and
// decodeErr one whose contents do not match the format. The returned slice
// must stay read-only.
func (c *modelViewerBufferCache) indexBuffer(path, format string) (indices []uint32, readErr, decodeErr error) {
	key := modelViewerIndicesKey(path, format)
	c.mu.Lock()
	if decoded, ok := c.indices[key]; ok {
		c.mu.Unlock()
		return decoded, nil, nil
	}
	raw, cached := c.files[strings.ToLower(path)]
	digest, hashed := c.sourceHashes[strings.ToLower(path)]
	c.mu.Unlock()
	if !cached {
		if raw, readErr = c.readFile(path); readErr != nil {
			return nil, readErr, nil
		}
	}
	decoded, err := modelViewerDecodeIndices(raw, format)
	if err != nil {
		return nil, nil, err
	}
	if c.hashSources && !hashed {
		digest = sha256.Sum256(raw)
	}
	c.mu.Lock()
	c.indices[key] = decoded
	if c.hashSources {
		c.sourceHashes[key] = digest
	}
	c.mu.Unlock()
	return decoded, nil, nil
}

// paired interleaves a draw's position and texcoord buffers. Replayed
// stream-output positions have no file of their own, so their callers pass the
// stream identity as posSource and the positions in memory; that identity is
// namespaced below so it can never answer for a file-backed pair.
func (c *modelViewerBufferCache) paired(
	posSource string,
	posStride int,
	tcPath string,
	tcStride int,
	positionData []byte,
	carrierStart int,
) (modelViewerPairedBuffers, error) {
	key := strings.ToLower(
		posSource,
	) + "|" + strconv.Itoa(
		posStride,
	) + "|" + strings.ToLower(
		tcPath,
	) + "|" + strconv.Itoa(
		tcStride,
	) + "|" + strconv.Itoa(
		carrierStart,
	)
	if positionData != nil {
		key = "stream-output|" + key
	}
	c.mu.Lock()
	if entry, ok := c.pairs[key]; ok {
		c.mu.Unlock()
		return entry, nil
	}
	c.mu.Unlock()
	posRaw := positionData
	if posRaw == nil {
		var err error
		posRaw, err = c.read(posSource)
		if err != nil {
			return modelViewerPairedBuffers{}, err
		}
	}
	tcRaw, err := c.read(tcPath)
	if err != nil {
		return modelViewerPairedBuffers{}, err
	}
	if positionData != nil && posStride > 0 && tcStride > 0 && len(tcRaw)%tcStride == 0 &&
		len(tcRaw)/tcStride <= len(posRaw)/posStride {
		// A draw may bind a UV buffer covering only the first stream-output segment.
		posRaw = posRaw[:len(tcRaw)/tcStride*posStride]
	}
	if carrierStart > 0 && posStride > 0 && tcStride > 0 {
		// Texcoords redirected to a merged buffer cover every carrier in it.
		rows := len(posRaw) / posStride
		if tcRows := len(tcRaw) / tcStride; tcRows != rows && tcRows >= carrierStart+rows {
			tcRaw = tcRaw[carrierStart*tcStride : (carrierStart+rows)*tcStride]
		}
	}
	combined, stride, _, err := interleaveModelViewerBuffers([][]byte{posRaw, tcRaw}, []int{posStride, tcStride})
	if err != nil {
		return modelViewerPairedBuffers{}, err
	}
	uvOffset, uvFormat := detectModelViewerUVBest(combined, stride, posStride, tcStride)
	entry := modelViewerPairedBuffers{
		posKey:   strings.ToLower(posSource),
		tcKey:    strings.ToLower(tcPath),
		combined: combined,
		stride:   stride,
		uvOffset: uvOffset,
		uvFormat: uvFormat,
		hasFrame: detectModelViewerPositionFrame(combined, stride),
	}
	c.mu.Lock()
	c.pairs[key] = entry
	c.mu.Unlock()
	return entry, nil
}

func modelViewerNormalizeKey(value string) string {
	// Most internal identifiers are already normalized.
	clean := true
	for i := range len(value) {
		if c := value[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			clean = false
			break
		}
	}
	if clean {
		return value
	}
	ascii := make([]byte, 0, len(value))
	for i := range len(value) {
		c := value[i]
		if c >= utf8.RuneSelf {
			ascii = nil
			break
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			ascii = append(ascii, c)
		}
	}
	if ascii != nil {
		return string(ascii)
	}
	var builder strings.Builder
	for _, char := range strings.ToLower(value) {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' ||
			char >= utf8.RuneSelf && (unicode.IsLetter(char) || unicode.IsNumber(char)) {
			builder.WriteRune(char)
		}
	}
	return builder.String()
}

func sortedModelViewerGroupKeys(groups []modelViewerBufferGroup) []string {
	keys := make([]string, len(groups))
	for i := range groups {
		keys[i] = groups[i].Key
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	return keys
}
