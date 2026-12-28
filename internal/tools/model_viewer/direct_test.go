package modelviewer

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nahida.live/desktop/internal/infra"
)

func assertModelViewerProtocolOK(t *testing.T, protocol *infra.Protocol, path string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	response := httptest.NewRecorder()
	protocol.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.Len() == 0 {
		t.Fatalf("GET %s = %d, %q", path, response.Code, response.Body.String())
	}
}

func readModelViewerProtocolBytes(t *testing.T, protocol *infra.Protocol, path string) []byte {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	response := httptest.NewRecorder()
	protocol.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, %q", path, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

func TestLoadModelViewerForViewerWritesRawTransport(t *testing.T) {
	ctx := context.Background()
	modDir := t.TempDir()
	ini := `[Constants]
global persist $dress = 0
[KeyDress]
type = cycle
$dress = 0, 1
[TextureOverrideBody]
ib = ResourceBodyIB
if $dress == 0
drawindexed = 3, 0, 0
endif
[ResourceBody]
filename = Body.buf
stride = 12
[ResourceBodyIB]
filename = Body.ib
format = DXGI_FORMAT_R16_UINT`
	if err := os.WriteFile(filepath.Join(modDir, "mod.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	vb := make([]byte, 36)
	for index, value := range []float32{0, 0, 0, 1, 0, 0, 0, 1, 0} {
		binary.LittleEndian.PutUint32(vb[index*4:], math.Float32bits(value))
	}
	if err := os.WriteFile(filepath.Join(modDir, "Body.buf"), vb, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "Body.ib"), []byte{0, 0, 1, 0, 2, 0}, 0o600); err != nil {
		t.Fatal(err)
	}
	protocol := infra.NewProtocol()
	service := NewWithOptions(Options{Protocol: protocol})
	result, err := service.LoadModViewer(ctx, modDir)
	if err != nil {
		t.Fatal(err)
	}
	if result.MemorySessionID == "" || len(result.Meshes) != 1 || len(result.Variables) != 1 {
		t.Fatalf("result = %#v", result)
	}
	assertModelViewerProtocolOK(t, protocol, result.Meshes[0].GeometryURL)
	if removed, err := service.CleanupModelViewer(ctx, result.MemorySessionID); err != nil || !removed {
		t.Fatalf("cleanup = %v, %v", removed, err)
	}
}

func TestLoadModViewerBuildsPresentPositionVariants(t *testing.T) {
	modDir := t.TempDir()
	ini := `[Constants]
global $fps = 30
global $frame = 0
[Present]
$frame = time * $fps
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyPosition]
handling = skip
if $frame == 0
vb0 = ResourcePos
elif $frame == 1
vb0 = ResourcePos1
endif
[ResourcePos]
filename = pos.buf
stride = 40
[ResourcePos1]
filename = pos1.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT`
	if err := os.WriteFile(filepath.Join(modDir, "mod.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	writePositions := func(name string, first float32) {
		data := make([]byte, 3*40)
		for vertex, x := range []float32{first, first + 1, first} {
			binary.LittleEndian.PutUint32(data[vertex*40:], math.Float32bits(x))
			binary.LittleEndian.PutUint32(data[vertex*40+4:], math.Float32bits(float32(vertex/2)))
		}
		if err := os.WriteFile(filepath.Join(modDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePositions("pos.buf", 0)
	writePositions("pos1.buf", 10)
	if err := os.WriteFile(filepath.Join(modDir, "tc.buf"), make([]byte, 3*20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(modDir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	protocol := infra.NewProtocol()
	service := NewWithOptions(Options{Protocol: protocol})
	result, err := service.LoadModViewer(context.Background(), modDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Animations) != 1 || len(result.Meshes) != 1 || len(result.Meshes[0].PositionVariants) != 2 {
		t.Fatalf("result = %#v", result)
	}
	firstVariant, secondVariant := result.Meshes[0].PositionVariants[0], result.Meshes[0].PositionVariants[1]

	if !strings.HasPrefix(firstVariant.GeometryURL, "/protocol/memory/") ||
		!strings.HasPrefix(secondVariant.GeometryURL, "/protocol/memory/") {
		t.Fatalf("position variants must use lazy memory protocol: %#v", result.Meshes[0].PositionVariants)
	}
	if result.Meshes[0].SourceIndicesURL != "" {
		t.Fatalf("identity source indices URL = %q", result.Meshes[0].SourceIndicesURL)
	}
	first := readModelViewerProtocolBytes(t, protocol, firstVariant.GeometryURL)
	second := readModelViewerProtocolBytes(t, protocol, secondVariant.GeometryURL)
	if len(first) != 152 || len(second) != 152 || math.Float32frombits(binary.LittleEndian.Uint32(first[80:])) != 0 ||
		math.Float32frombits(binary.LittleEndian.Uint32(second[80:])) != 10 {
		t.Fatalf("position variants do not contain the expected frames")
	}
}

func TestModelViewerPositionOverridesPruneMutuallyExclusiveMeshes(t *testing.T) {
	dir := t.TempDir()
	var ini strings.Builder
	ini.WriteString("[TextureOverrideBodyPosition]\n")
	for index := range 20 {
		if index == 0 {
			fmt.Fprintf(&ini, "if $swapvar == %d\n", index)
		} else {
			fmt.Fprintf(&ini, "elif $swapvar == %d\n", index)
		}
		fmt.Fprintf(&ini, "vb0 = ResourcePos%d\n", index)
	}
	ini.WriteString("endif\n")
	for index := range 20 {
		fmt.Fprintf(&ini, "[ResourcePos%d]\nfilename = pos%d.buf\nstride = 40\n", index, index)
		if err := os.WriteFile(
			filepath.Join(dir, fmt.Sprintf("pos%d.buf", index)),
			make([]byte, 40),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
	}
	sections := parseModINI(ini.String())
	variables := map[string]any{"swapvar": float64(0)}
	meshes := make([]modelViewerDirectMesh, 20)
	for index := range meshes {
		meshes[index] = modelViewerDirectMesh{
			component:    "Body",
			positionFile: fmt.Sprintf("pos%d.buf", index),
			conditions:   ModelViewerDNF{{{Var: "swapvar", Value: modelViewerString(index)}}},
			geometry:     &modelViewerGeometry{Position: make([]float32, 3), VertexCount: 1},
		}
	}
	if err := attachModelViewerDirectPositionOverrides(
		meshes,
		sections,
		collectModelViewerResources(sections),
		dir,
		modelViewerConditionVariables{defaults: variables},
		newModelViewerBufferCache(context.Background()),
	); err != nil {
		t.Fatal(err)
	}
	for index, mesh := range meshes {
		if len(mesh.positionAssignments) != 0 {
			t.Fatalf("mesh %d retained incompatible position assignments: %#v", index, mesh.positionAssignments)
		}
	}
}

func TestLoadModViewerPositionOverridesKeepDrawBufferFamilies(t *testing.T) {
	for _, otherVertices := range []int{3, 6} {
		t.Run(fmt.Sprint(otherVertices), func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometryN(t, dir, 6)
			for name, count := range map[string]int{"a1.buf": 6, "c.buf": otherVertices} {
				positions := make([]byte, count*40)
				for vertex := range count {
					binary.LittleEndian.PutUint32(positions[vertex*40:], math.Float32bits(float32(10+vertex)))
				}
				writeTextureFile(t, dir, name, positions)
			}
			writeTextureFile(t, dir, "c-tc.buf", make([]byte, otherVertices*20))
			writeTextureFile(t, dir, "mod.ini", []byte(`[Constants]
global $frame = 0
[KeyFrame]
type = cycle
$frame = 0, 1
[TextureOverrideSkirkBodyAPosition]
if $frame == 0
vb0 = ResourcePos
else
vb0 = ResourceA1
endif
[TextureOverrideSkirkBodyCPosition]
vb0 = ResourceC
[TextureOverrideSkirkBodyAHead]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 3
vb0 = ResourceC
vb1 = ResourceCTc
drawindexed = 3, 0, 0
[ResourceA1]
filename = a1.buf
stride = 40
[ResourceC]
filename = c.buf
stride = 40
[ResourceCTc]
filename = c-tc.buf
stride = 20
`+viewerBodyResources))
			fixture := loadViewerDir(t, dir)
			if len(fixture.result.Meshes) != 2 {
				t.Fatalf("meshes = %d", len(fixture.result.Meshes))
			}
			bodyA, bodyC := fixture.result.Meshes[0], fixture.result.Meshes[1]
			if len(bodyA.PositionVariants) != 2 || len(bodyC.PositionVariants) != 0 {
				t.Fatalf("position variants: A=%d C=%d", len(bodyA.PositionVariants), len(bodyC.PositionVariants))
			}
			for index, variant := range bodyA.PositionVariants {
				data := readModelViewerProtocolBytes(t, fixture.protocol, variant.GeometryURL)
				got := math.Float32frombits(binary.LittleEndian.Uint32(data[80:]))
				want := float32(3)
				if index == 1 {
					want = 13
				}
				if got != want {
					t.Fatalf("frame %d first position = %v, want %v", index, got, want)
				}
			}
			if got := readViewerMesh(t, fixture.protocol, bodyC.GeometryURL).Positions[0]; got != 10 {
				t.Fatalf("body C first position = %v, want 10", got)
			}
		})
	}
}

func TestLoadModViewerPositionOverridesSelectOneTarget(t *testing.T) {
	for _, test := range []struct {
		component string
		variable  string
		position  float32
	}{
		{component: "Body", variable: "body", position: 10},
		{component: "Hair", variable: "hair", position: 20},
	} {
		t.Run(test.component, func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			for name, x := range map[string]float32{"body1.buf": 10, "hair1.buf": 20} {
				positions := make([]byte, 3*40)
				for vertex := range 3 {
					binary.LittleEndian.PutUint32(positions[vertex*40:], math.Float32bits(x))
				}
				writeTextureFile(t, dir, name, positions)
			}
			writeTextureFile(t, dir, "mod.ini", []byte(fmt.Sprintf(`[Constants]
global $body = 0
global $hair = 0
[KeyBody]
type = cycle
$body = 0, 1
[KeyHair]
type = cycle
$hair = 0, 1
[TextureOverrideBodyPosition]
if $body == 0
vb0 = ResourcePos
else
vb0 = ResourceBody1
endif
[TextureOverrideHairPosition]
if $hair == 0
vb0 = ResourcePos
else
vb0 = ResourceHair1
endif
[TextureOverride%s]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[ResourceBody1]
filename = body1.buf
stride = 40
[ResourceHair1]
filename = hair1.buf
stride = 40
`, test.component)+viewerBodyResources))
			fixture := loadViewerDir(t, dir)
			if len(fixture.result.Meshes) != 1 {
				t.Fatalf("meshes = %d", len(fixture.result.Meshes))
			}
			mesh := fixture.result.Meshes[0]
			for body := range 2 {
				for hair := range 2 {
					state := map[string]any{"body": body, "hair": hair}
					evaluated := evaluateViewerTransport(fixture.result, state).Meshes[0]
					if evaluated.PositionVariantIndex == nil {
						t.Fatalf("body=%d hair=%d: missing position variant", body, hair)
					}
					variant := mesh.PositionVariants[*evaluated.PositionVariantIndex]
					data := readModelViewerProtocolBytes(t, fixture.protocol, variant.GeometryURL)
					got := math.Float32frombits(binary.LittleEndian.Uint32(data[80:]))
					want := float32(0)
					if state[test.variable] == 1 {
						want = test.position
					}
					if got != want {
						t.Fatalf("body=%d hair=%d: first position = %v, want %v", body, hair, got, want)
					}
				}
			}
		})
	}
}

func TestReadModelViewerShapePositionsMatchesIdentityAndCompactSources(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "positions.buf")
	raw := make([]byte, 4*40)
	for index := range 4 {
		for component := range 3 {
			binary.LittleEndian.PutUint32(raw[index*40+component*4:], math.Float32bits(float32(index*10+component)))
		}
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newModelViewerBufferCache(context.Background())
	identity, err := readModelViewerShapePositions(cache, path, 40, nil, 4)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := readModelViewerShapePositions(cache, path, 40, []uint32{3, 1}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(identity, []float32{0, 1, 2, 10, 11, 12, 20, 21, 22, 30, 31, 32}) {
		t.Fatalf("identity positions = %v", identity)
	}
	if !slices.Equal(compact, []float32{30, 31, 32, 10, 11, 12}) {
		t.Fatalf("compact positions = %v", compact)
	}
}

func TestModelViewerPositionOverridesIgnoreSameFileAliases(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	sections := parseModINI(`[TextureOverrideBodyPosition]
if $frame == 0
vb0 = ResourcePosA
elif $frame == 1
vb0 = ResourcePosB
endif
[ResourcePosA]
filename = pos.buf
stride = 40
[ResourcePosB]
filename = pos.buf
stride = 40`)
	variables := modelViewerConditionVariables{
		defaults: map[string]any{"frame": float64(0)},
		domains:  map[string][]any{"frame": {float64(0), float64(1)}},
	}
	positions := make([]float32, 9)
	meshes := []modelViewerDirectMesh{{
		component:    "Body",
		positionFile: "pos.buf",
		conditions:   modelViewerDNFTrue(),
		geometry: &modelViewerGeometry{
			Position:      positions,
			VertexCount:   3,
			SourceIndices: []uint32{0, 1, 2},
		},
	}}
	if err := attachModelViewerDirectPositionOverrides(
		meshes,
		sections,
		collectModelViewerResources(sections),
		dir,
		variables,
		newModelViewerBufferCache(context.Background()),
	); err != nil {
		t.Fatal(err)
	}
	if len(meshes[0].positionAssignments) != 0 {
		t.Fatalf("position assignments = %#v", meshes[0].positionAssignments)
	}
}

func TestModelViewerPositionOverridesKeepDistinctPaths(t *testing.T) {
	dir := t.TempDir()
	dashedDir := filepath.Join(dir, "a-b")
	plainDir := filepath.Join(dir, "ab")
	if err := os.MkdirAll(dashedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dashedPath := filepath.Join(dashedDir, "pos.buf")
	plainPath := filepath.Join(plainDir, "pos.buf")
	if err := os.WriteFile(dashedPath, make([]byte, 40), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plainPath, make([]byte, 80), 0o600); err != nil {
		t.Fatal(err)
	}
	sections := parseModINI(`[TextureOverrideBodyPosition]
if $frame == 0
vb0 = ResourceDashed
elif $frame == 1
vb0 = ResourcePlain
endif
[ResourceDashed]
filename = a-b/pos.buf
stride = 40
[ResourcePlain]
filename = ab/pos.buf
stride = 40`)
	variables := modelViewerConditionVariables{
		defaults: map[string]any{"frame": float64(0)},
		domains:  map[string][]any{"frame": {float64(0), float64(1)}},
	}
	meshes := []modelViewerDirectMesh{{
		component:    "CharacterBody",
		positionFile: "base.buf",
		conditions:   modelViewerDNFTrue(),
		geometry:     &modelViewerGeometry{Position: make([]float32, 3), VertexCount: 1},
	}}
	if err := attachModelViewerDirectPositionOverrides(
		meshes,
		sections,
		collectModelViewerResources(sections),
		dir,
		variables,
		newModelViewerBufferCache(context.Background()),
	); err != nil {
		t.Fatal(err)
	}
	if len(meshes[0].positionAssignments) != 2 {
		t.Fatalf("position assignments = %#v", meshes[0].positionAssignments)
	}
	sources := make(map[string]int64, len(meshes[0].positionAssignments))
	for _, assignment := range meshes[0].positionAssignments {
		sources[filepath.Clean(assignment.sourcePath)] = assignment.sourceBytes
	}
	if sources[filepath.Clean(dashedPath)] != 40 || sources[filepath.Clean(plainPath)] != 80 {
		t.Fatalf("position sources = %#v", sources)
	}
}

func TestModelViewerSourceIndicesPayloadOmitsIdentityAndPreservesCompactMapping(t *testing.T) {
	protocol := infra.NewProtocol()
	service := NewWithOptions(Options{Protocol: protocol})
	sessionID := protocol.CreateMemorySession()
	transport := ModelViewerTransport{
		Meshes:   []ModelViewerMeshTransport{{ID: "identity"}, {ID: "compact"}},
		Textures: map[string]ModelViewerTextureTransport{},
	}
	payloads := []modelViewerMeshPayload{
		{Positions: make([]float32, 9), Indices: []uint32{0, 1, 2}, SourceIndices: []uint32{0, 1, 2}},
		{Positions: make([]float32, 9), Indices: []uint32{0, 1, 2}, SourceIndices: []uint32{7, 3, 11}},
	}
	if err := writeModelViewerPayload(
		context.Background(),
		service,
		sessionID,
		&transport,
		payloads,
		nil,
		modelViewerPayloadOptions{},
	); err != nil {
		t.Fatal(err)
	}
	if transport.Meshes[0].SourceIndicesURL != "" {
		t.Fatalf("identity mapping URL = %q", transport.Meshes[0].SourceIndicesURL)
	}
	got := readModelViewerProtocolBytes(t, protocol, transport.Meshes[1].SourceIndicesURL)
	if want := modelViewerUint32Bytes([]uint32{7, 3, 11}); string(got) != string(want) {
		t.Fatalf("source indices = %v, want %v", got, want)
	}
}

func TestModelViewerMemoryReleaseWaitsForIdleViewer(t *testing.T) {
	protocol := infra.NewProtocol()
	service := NewWithOptions(Options{Protocol: protocol})
	first, second := protocol.CreateMemorySession(), protocol.CreateMemorySession()
	service.modelViewerSessions[first] = &modelViewerSession{}
	service.modelViewerSessions[second] = &modelViewerSession{}
	released := 0
	var pending []func()
	service.freeOSMemory = func() { released++ }
	service.afterFunc = func(_ time.Duration, release func()) func() bool {
		pending = append(pending, release)
		return func() bool { return true }
	}

	if removed, err := service.CleanupModelViewer(context.Background(), first); err != nil || !removed ||
		len(pending) != 0 {
		t.Fatalf("first cleanup = removed %v, err %v, scheduled %d", removed, err, len(pending))
	}
	if removed, err := service.CleanupModelViewer(context.Background(), second); err != nil || !removed ||
		len(pending) != 1 || released != 0 {
		t.Fatalf("last cleanup = removed %v, err %v, scheduled %d, releases %d", removed, err, len(pending), released)
	}

	pending[0]()
	if released != 1 {
		t.Fatalf("released %d times once idle", released)
	}

	// A load starting before a timer fires keeps the heap it is about to reuse.
	service.modelViewerSessions[first] = &modelViewerSession{}
	if _, err := service.CleanupModelViewer(context.Background(), first); err != nil || len(pending) != 2 {
		t.Fatalf("cleanup err %v, scheduled %d", err, len(pending))
	}
	_, endLoad := service.beginModelViewerLoad(context.Background())
	pending[1]()
	if released != 1 {
		t.Fatalf("released %d times during a load", released)
	}

	// A load that ends without a session leaves the viewer idle again.
	endLoad()
	if len(pending) != 3 {
		t.Fatalf("scheduled %d releases after the load ended", len(pending))
	}
	pending[2]()
	if released != 2 {
		t.Fatalf("released %d times once idle", released)
	}
}

func TestModelViewerDirectConditionDomainExpansion(t *testing.T) {
	variables := modelViewerConditionVariables{
		domains: map[string][]any{"top": {float64(0), float64(1), float64(2)}},
	}
	dnf := modelViewerConditionsToDNF([]modelViewerConditionClause{{Expression: "$top < 2", Expected: true}}, variables)
	if len(dnf) != 2 || dnf[0][0].Value != "0" || dnf[1][0].Value != "1" {
		t.Fatalf("dnf = %#v", dnf)
	}
	inverse := modelViewerConditionsToDNF(
		[]modelViewerConditionClause{{Expression: "$top < 2", Expected: false}},
		variables,
	)
	if len(inverse) != 1 || len(inverse[0]) != 2 || inverse[0][0].Value != "0" || !inverse[0][0].Negate ||
		inverse[0][1].Value != "1" ||
		!inverse[0][1].Negate {
		t.Fatalf("inverse = %#v", inverse)
	}
}

func TestDetectModelViewerUVBestChoosesFloat32AndOffsetFour(t *testing.T) {
	const stride = 20
	for _, uvs := range [][3][2]float32{
		{{0, .25}, {1, .75}, {.5, .5}},
		{{.00003, .25}, {.001, .75}, {.0016, .25}},
	} {
		data := make([]byte, len(uvs)*stride)
		for index, uv := range uvs {
			binary.LittleEndian.PutUint32(data[index*stride+4:], math.Float32bits(uv[0]))
			binary.LittleEndian.PutUint32(data[index*stride+8:], math.Float32bits(uv[1]))
		}
		offset, format := detectModelViewerUVBest(data, stride, 0, stride)
		if offset != 4 || format != "DXGI_FORMAT_R32G32_FLOAT" {
			t.Errorf("UV=%v: offset=%d format=%s", uvs, offset, format)
		}
	}
}

func TestDetectModelViewerUVBestWrappedHalfAfterColor(t *testing.T) {
	const stride = 20
	wrapped := [3][2]float32{{-.25, .5}, {.5, -.5}, {.25, 1}}
	for _, test := range []struct {
		name  string
		color uint32
		next  [3]float32
		uv    [3][2]float32
	}{
		{"color and UV read as float2", 0x000c8080, [3]float32{-.5, .25, .5}, wrapped},
		{"UV and next field read as float2", 0xffffffff, [3]float32{.25, .5, .75}, wrapped},
		{"negative U only", 0xffffffff, [3]float32{.25, .5, .75}, [3][2]float32{{-.25, .5}, {.5, .25}, {.25, 1}}},
		{"negative U island", 0xffffffff, [3]float32{.25, .5, .75}, [3][2]float32{{-.25, .5}, {-.1, .5}, {-.25, .875}}},
		{"negative V island", 0xffffffff, [3]float32{.25, .5, .75}, [3][2]float32{{.25, -.5}, {.75, -.5}, {.25, -.875}}},
		{"both sides of atlas", 0xffffffff, [3]float32{.25, .5, .75}, [3][2]float32{{-.125, .5}, {.625, .5}, {.625, 1.123}}},
		{
			"one FP16 step below one", 0xffffffff, [3]float32{.25, .5, .75},
			[3][2]float32{{-.25, .5}, {.5, -.5}, {.25, 1 - 1.0/2048}},
		},
		{
			"one FP16 step above one", 0xffffffff, [3]float32{.25, .5, .75},
			[3][2]float32{{-.25, .5}, {.5, -.5}, {.25, 1 + 1.0/1024}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := make([]byte, 3*stride)
			for i, uv := range test.uv {
				row := data[i*stride:]
				binary.LittleEndian.PutUint32(row, test.color)
				binary.LittleEndian.PutUint16(row[4:], modelViewerFloatToHalfBits(uv[0]))
				binary.LittleEndian.PutUint16(row[6:], modelViewerFloatToHalfBits(uv[1]))
				binary.LittleEndian.PutUint32(row[8:], math.Float32bits(test.next[i]))
			}
			offset, format := detectModelViewerUVBest(data, stride, 0, stride)
			if offset != 4 || format != "DXGI_FORMAT_R16G16_FLOAT" {
				t.Fatalf("offset=%d format=%s", offset, format)
			}
		})
	}
}

func TestModelViewerGeometryKeepsHalfUVBeforeFloatCopy(t *testing.T) {
	const stride = 40 + 24
	data := make([]byte, 24*stride)
	var want []float32
	for i := range 24 {
		row := data[i*stride:]
		u, v := float32(i%4+1)/4, float32(i/4+1)/8
		if i == 23 {
			v = -0.125
		}
		want = append(want, u, v)
		binary.LittleEndian.PutUint32(row, math.Float32bits(u))
		binary.LittleEndian.PutUint32(row[4:], math.Float32bits(v))
		binary.LittleEndian.PutUint32(row[40:], 0x00008080)
		binary.LittleEndian.PutUint16(row[44:], modelViewerFloatToHalfBits(u))
		binary.LittleEndian.PutUint16(row[46:], modelViewerFloatToHalfBits(v))
		if i < 12 {
			u, v = 0, 1
		}
		binary.LittleEndian.PutUint32(row[48:], math.Float32bits(u))
		binary.LittleEndian.PutUint32(row[52:], math.Float32bits(v))
	}
	mesh := extractTestUVGeometry(t, data, 24, []uint32{0, 1, 23})
	if !slices.Equal(mesh.Texcoord0, want) {
		t.Fatalf("UV = %v, want %v", mesh.Texcoord0, want)
	}

	// With more than 5% of UV0 far outside the atlas, only the packed color passes the strict range check.
	for i := range 2 {
		want[2*i+1] = -14.25
		binary.LittleEndian.PutUint16(data[i*stride+46:], modelViewerFloatToHalfBits(want[2*i+1]))
	}
	mesh = extractTestUVGeometry(t, data, 24, []uint32{0, 1, 23})
	if !slices.Equal(mesh.Texcoord0, want) || len(mesh.Color0) == 0 {
		t.Fatalf("tiled UV = %v, want %v after vertex colors", mesh.Texcoord0, want)
	}
}

func TestDetectModelViewerUVBestIgnoresOutliers(t *testing.T) {
	const stride, vertices = 20, 48
	for _, test := range []struct {
		color, first, second uint32
		firstU               float32
	}{
		{0x000c8080, 0x000c8080, 0x000c8080, 1.25},
		{0x000c8080, 0x40404040, 0x000c8080, -.5},
		{0x000c8080, 0x38383838, 0x000c8080, -.5},
		{0x000c8080, 0x40404040, 0x40408080, -.5},
		{0x38383838, 0x40404040, 0x40408080, -.5},
	} {
		data := make([]byte, vertices*stride)
		for i := range vertices {
			row := data[i*stride:]
			binary.LittleEndian.PutUint32(row, test.color)
			binary.LittleEndian.PutUint16(row[4:], modelViewerFloatToHalfBits(float32(i)/32-0.5))
			binary.LittleEndian.PutUint16(row[6:], modelViewerFloatToHalfBits(float32(i%4+1)/4))
			binary.LittleEndian.PutUint32(row[8:], math.Float32bits(float32(i)/vertices))
		}
		binary.LittleEndian.PutUint32(data, test.first)
		binary.LittleEndian.PutUint32(data[stride:], test.second)
		binary.LittleEndian.PutUint16(data[4:], modelViewerFloatToHalfBits(test.firstU))

		offset, format := detectModelViewerUVBest(data, stride, 0, stride)
		if offset != 4 || format != "DXGI_FORMAT_R16G16_FLOAT" {
			t.Errorf("%+v: offset=%d format=%s", test, offset, format)
		}
	}
}

func TestModelViewerGeometryKeepsPrimaryUVGrid(t *testing.T) {
	const positionStride = 40
	for _, test := range []struct {
		name   string
		stride int
		half   bool
		rows   [3]float32
	}{
		{"float", 8, false, [3]float32{0, .0008, .0016}},
		{"skewed float grid after color", 20, false, [3]float32{.00003, .001, .0016}},
		{"two half channels", 16, true, [3]float32{0, 1.0 / 16384, 1.0 / 8192}},
		{"one dimensional lookup", 8, true, [3]float32{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			stride := positionStride + test.stride
			data := make([]byte, 6*stride)
			var want []float32
			for i := range 6 {
				row := data[i*stride:]
				x, y := float32(i%2), float32(i/2)/2
				binary.LittleEndian.PutUint32(row, math.Float32bits(x))
				binary.LittleEndian.PutUint32(row[4:], math.Float32bits(y))
				row = row[positionStride:]
				u, v := x, test.rows[i/2]
				if test.half {
					u = .125 + .75*x
					binary.LittleEndian.PutUint16(row, modelViewerFloatToHalfBits(u))
					binary.LittleEndian.PutUint16(row[2:], modelViewerFloatToHalfBits(v))
					binary.LittleEndian.PutUint16(row[4:], modelViewerFloatToHalfBits(x-.25))
					binary.LittleEndian.PutUint16(row[6:], modelViewerFloatToHalfBits(y-.5))
				} else {
					if test.stride == 20 {
						binary.LittleEndian.PutUint32(row, 0xffffffff)
						row = row[4:]
						u, v = v, .75*x+.125*y
					}
					binary.LittleEndian.PutUint32(row, math.Float32bits(u))
					binary.LittleEndian.PutUint32(row[4:], math.Float32bits(v))
				}
				want = append(want, u, v)
			}
			indices := []uint32{0, 1, 2, 1, 3, 2, 2, 3, 4, 3, 5, 4}
			mesh := extractTestUVGeometry(t, data, test.stride, indices)
			if !slices.Equal(mesh.Texcoord0, want) || (len(mesh.Color0) > 0) != (test.stride == 20) {
				t.Fatalf("UV=%v COLOR=%v, want UV=%v", mesh.Texcoord0, mesh.Color0, want)
			}
		})
	}
}

func TestModelViewerGeometryKeepsNarrowFloatAtlas(t *testing.T) {
	const positionStride = 40
	for _, test := range []struct {
		stride, start            int
		left, right, top, bottom float32
	}{
		{8, 0, .31, .7, .5, .515625},
		{20, 4, .31, .7, .5, .515625},
		{8, 0, -.001, .7, .001, .0016},
		{20, 4, .001, .0016, .25, .75},
		{20, 4, .00003, .001, .25, .75},
		{20, 4, .001, .0016, .5, .5},
		{20, 4, .001, .0016, .25, 1.125},
		{20, 4, -.001, .0016, .25, .75},
		{8, 0, 0, 1, -.001, .0016},
		{8, 0, 0, 1.25, .001, .0016},
		{20, 4, .00003, .0078125, .25, .75},
		{8, 0, 0, 1, .00003, .0078125},
		{8, 0, 0, 1, .000001, .0016},
	} {
		stride := positionStride + test.stride
		data := make([]byte, 3*stride)
		want := []float32{test.left, test.top, test.right, test.top, test.left, test.bottom}
		for i := range 3 {
			row := data[i*stride:]
			if i > 0 {
				binary.LittleEndian.PutUint32(row[(i-1)*4:], math.Float32bits(1))
			}
			row = row[positionStride:]
			if test.start == 4 {
				binary.LittleEndian.PutUint32(row, 0xffffffff)
			}
			binary.LittleEndian.PutUint32(row[test.start:], math.Float32bits(want[2*i]))
			binary.LittleEndian.PutUint32(row[test.start+4:], math.Float32bits(want[2*i+1]))
		}
		mesh := extractTestUVGeometry(t, data, test.stride, []uint32{0, 1, 2})
		if !slices.Equal(mesh.Texcoord0, want) || (len(mesh.Color0) > 0) != (test.start == 4) {
			t.Errorf("%+v: UV=%v COLOR=%v", test, mesh.Texcoord0, mesh.Color0)
		}
	}
}

func extractTestUVGeometry(t *testing.T, data []byte, texcoordStride int, indices []uint32) *modelViewerGeometry {
	t.Helper()
	const positionStride = 40
	stride := positionStride + texcoordStride
	group := modelViewerBufferGroup{Key: "Body", Stride: stride, VB: data}
	resources := []modelViewerResource{
		{Name: "BodyPosition", Stride: positionStride},
		{Name: "BodyTexcoord", Stride: texcoordStride},
	}
	layout, err := inferModelViewerFmtLayout(group, resources, "mihoyo", "")
	if err != nil {
		t.Fatal(err)
	}
	mesh, err := extractModelViewerGeometry(
		data,
		stride,
		layout,
		indices,
		modelViewerGeometryOptions{includeColors: true},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if mesh == nil {
		t.Fatal("missing geometry")
	}
	return mesh
}

func TestDetectModelViewerUVBestSkipsFloatColorBeforeFaceUV(t *testing.T) {
	const stride = 48
	for _, test := range []struct {
		name   string
		colors [3][4]float32
	}{
		{"face", [3][4]float32{{97.0 / 255, 1, 16.0 / 255, 0}, {120.0 / 255, 0, 32.0 / 255, 1}, {0, 1, 64.0 / 255, 1}}},
		{"brows", [3][4]float32{{0, 1, 0, 1}, {0, 1, 0, 1}, {0, 1, 0, 1}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			uvs := [3][2]float32{{0.61, 0.39}, {0.03, 0.73}, {0.48, 0.08}}
			data := make([]byte, len(uvs)*stride)
			for vertex, uv := range uvs {
				row := append(test.colors[vertex][:], uv[:]...)
				for field, value := range row {
					binary.LittleEndian.PutUint32(data[vertex*stride+field*4:], math.Float32bits(value))
				}
			}
			offset, format := detectModelViewerUVBest(data, stride, 0, stride)
			if offset != 16 || format != "DXGI_FORMAT_R32G32_FLOAT" {
				t.Fatalf("UV0 = (%d, %s), want (16, float2) after the float4 vertex color", offset, format)
			}
		})
	}
}

func TestDetectModelViewerUVBestKeepsTiledFloat32(t *testing.T) {
	const stride, vertices = 8, 256
	data := make([]byte, vertices*stride)
	for index := range vertices {
		_, u := math.Modf(float64(index) * 0.6180339)
		_, v := math.Modf(float64(index) * 0.7548776)
		binary.LittleEndian.PutUint32(data[index*stride:], math.Float32bits(float32(u)))
		binary.LittleEndian.PutUint32(data[index*stride+4:], math.Float32bits(float32(v*1.5-.5)))
	}
	offset, format := detectModelViewerUVBest(data, stride, 0, stride)
	if offset != 0 || format != "DXGI_FORMAT_R32G32_FLOAT" {
		t.Fatalf("offset=%d format=%s", offset, format)
	}
}

func TestModelViewerDirectToggleEffectsStayOffPanel(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $outfit = 0
global persist $piece = 1
[KeyOutfit]
type = cycle
$outfit = 0, 1
$piece = 0`)
	defaults := collectModelViewerDefaultVariables(sections)
	variables := buildModelViewerDirectVariables(sections, collectModelViewerSlotBindings(sections, defaults), defaults)
	if len(variables) != 1 || variables[0].ID != "outfit" || variables[0].Label != "Outfit" ||
		len(variables[0].Effects) != 1 ||
		variables[0].Effects[0].Var != "piece" {
		t.Fatalf("variables = %#v", variables)
	}
}

func TestModelViewerDirectToggleEffectsKeepINILineOrder(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $outfit = 0
global persist $second = 0
global persist $first = 0
[KeyOutfit]
type = cycle
$outfit = 0, 1
$second = 2
$first = 1`)
	defaults := collectModelViewerDefaultVariables(sections)
	variables := buildModelViewerDirectVariables(sections, collectModelViewerSlotBindings(sections, defaults), defaults)
	if len(variables) != 1 || len(variables[0].Effects) != 2 || variables[0].Effects[0].Var != "second" ||
		variables[0].Effects[1].Var != "first" {
		t.Fatalf("variables = %#v", variables)
	}
}

func TestBuildModelViewerDirectVariablesOrdersMenusBeforeKeyToggles(t *testing.T) {
	bindings := []modelViewerSlotBinding{
		{Slot: 1, Variable: "keyfirst", Values: []any{float64(0), float64(1)}},
		{Slot: 9, Variable: "menunine", Values: []any{float64(0), float64(1)}, AlwaysVisible: true},
		{Slot: 2, Variable: "menutwo", Values: []any{float64(0), float64(1)}, AlwaysVisible: true},
		{Slot: 0, Variable: "keyzero", Values: []any{float64(0), float64(1)}},
	}

	variables := buildModelViewerDirectVariables(nil, bindings, nil)
	want := []string{"menunine", "menutwo", "keyfirst", "keyzero"}
	if len(variables) != len(want) {
		t.Fatalf("variables = %#v", variables)
	}
	for index, id := range want {
		if variables[index].ID != id || variables[index].Order != index {
			t.Fatalf("variables = %#v", variables)
		}
	}
}

func TestModelViewerVariableGatingDoesNotUseEffectVariables(t *testing.T) {
	variable := ModelViewerVariable{ID: "outfit", Effects: []ModelViewerMenuEffect{{Var: "underwear", Value: "0"}}}
	if modelViewerVariableIsGating(variable, map[string]bool{"underwear": true}) {
		t.Fatal("effect-only gating made the source variable visible")
	}
	if !modelViewerVariableIsGating(variable, map[string]bool{"outfit": true}) {
		t.Fatal("directly gated variable was hidden")
	}
}

func TestModelViewerPresentInitializesSelectionOnce(t *testing.T) {
	t.Parallel()

	sections := parseModINI(`[Constants]
global persist $shoes = 0
global persist $ready = 0
[KeyShoes]
type = cycle
$shoes = 0,1,2
[Present]
if $ready == 0 || $shoes > 2
$shoes = 2
$ready = 1
endif
if $ready == 0
$shoes = 0
endif
if $shoes == 1
$heels = 1
endif`)
	viewer := ModelViewerTransport{DefaultState: make(map[string]any)}
	configureModelViewerState(&viewer, &modelViewerPreparedGeometry{sections: sections}, true)
	if got := viewer.ResolveState(nil)["shoes"]; modelViewerString(got) != "2" {
		t.Fatalf("initial shoes = %v, want 2", got)
	}
	state := viewer.ResolveState(ApplyViewerVariableSelection(viewer.DefaultState, viewer.Variables[0], 1))
	if modelViewerString(state["shoes"]) != "1" || modelViewerString(state["heels"]) != "1" {
		t.Fatalf("selection after initialization = %v, want shoes and heels set to 1", state)
	}
}

// A variable reaching what the viewer draws only through an effect or a [Present]
// rule still changes the model, so it is listed with a preview.
func TestConfigureModelViewerStatePreviewsEffectAndRuleOnlyVariables(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $outfit = 0
global persist $underwear = 0
global persist $mood = 0
[KeyOutfit]
type = cycle
$outfit = 0,1
$underwear = 0
[KeyMood]
type = cycle
$mood = 0,1
[Present]
if $mood == 1
$underwear = 0
endif`)
	newTransport := func() ModelViewerTransport {
		return ModelViewerTransport{
			Meshes: []ModelViewerMeshTransport{{
				Conditions: ModelViewerDNF{{{Var: "underwear", Value: "1"}}},
			}},
			DefaultState: make(map[string]any),
		}
	}

	prepared := &modelViewerPreparedGeometry{sections: sections}
	regular := newTransport()
	configureModelViewerState(&regular, prepared, false)
	if len(regular.Variables) != 2 || regular.Variables[0].NoPreview || regular.Variables[1].NoPreview {
		t.Fatalf("regular variables = %#v, want outfit and mood with preview", regular.Variables)
	}

	grid := newTransport()
	configureModelViewerState(&grid, prepared, true)
	outfit := slices.IndexFunc(
		grid.Variables,
		func(variable ModelViewerVariable) bool { return variable.ID == "outfit" },
	)
	if outfit < 0 || len(grid.Variables[outfit].Effects) != 1 || grid.Variables[outfit].Effects[0].Var != "underwear" {
		t.Fatalf("grid variables = %#v, want outfit with underwear effect", grid.Variables)
	}
}

// A click list decides each branch once, but effects test their guards again after
// every write, so a line clearing the tested variable must not stop the lines after it.
func TestModelViewerKeyListEffectsMatchCommandList(t *testing.T) {
	sections := parseModINI(`[Constants]
global $tail = 0
global $bow = 1
global $plain = 0
global $other = 0
global $none = 0
[KeyClick]
key = VK_LBUTTON
run = CommandListSelect
[CommandListSelect]
if cursor_x > 0.5
  $tail = ($tail + 1) % 3
  run = CommandListTail
endif
[CommandListTail]
$plain = 0
if $tail == 1 || $tail == 2
  $plain = 1
  if $bow == 1
    $bow = 0
    $other = 1
  endif
else
  $none = 1
endif`)
	defaults := collectModelViewerDefaultVariables(sections)
	variables := buildModelViewerDirectVariables(sections, collectModelViewerSlotBindings(sections, defaults), defaults)
	if len(variables) != 1 || variables[0].ID != "tail" || len(variables[0].Values) != 3 ||
		!variables[0].alwaysVisible {
		t.Fatalf("variables = %#v", variables)
	}

	state := map[string]any{"tail": "0", "bow": "1", "plain": "0", "other": "0", "none": "0"}
	state = applyViewerVariableSelection(state, variables[0], "1")
	for name, want := range map[string]string{"plain": "1", "bow": "0", "other": "1", "none": "0"} {
		if state[name] != want {
			t.Fatalf("tail 1: %s = %v, want %s in %v", name, state[name], want, state)
		}
	}
	state = applyViewerVariableSelection(state, variables[0], "0")
	for name, want := range map[string]string{"plain": "0", "bow": "0", "other": "1", "none": "1"} {
		if state[name] != want {
			t.Fatalf("tail 0: %s = %v, want %s in %v", name, state[name], want, state)
		}
	}
}

func TestModelViewerKeyListKeepsNoEffectsItCannotExpress(t *testing.T) {
	for name, body := range map[string]string{
		"later branch tests a written variable": "if $flag == 0\n  $flag = 1\nelif $flag == 1\n  $flag = 0\nendif",
		"else follows a written variable":       "if $flag == 0\n  $flag = 1\n  $a = 1\nelse\n  $flag = 0\n  $a = 0\nendif",
		"branch writes two tested variables":    "if $flag == 1 && $a == 1\n  $flag = 0\n  $a = 0\n  $b = 1\nendif",
		"list of another INI":                   "$flag = 1\nrun = CommandList\\pack\\Apply",
		"too many alternatives": "if ($a == 1 || $b == 1) && ($c == 1 || $d == 1) && ($e == 1 || $f == 1) && " +
			"($g == 1 || $h == 1) && ($i == 1 || $j == 1) && ($k == 1 || $l == 1) && ($m == 1 || $n == 1) && " +
			"($o == 1 || $p == 1)\n  $flag = 1\nendif",
		"computed value": "$flag = $x + 1",
		"cursor test":    "if cursor_x > 0.5\n  $flag = 1\nendif",
	} {
		t.Run(name, func(t *testing.T) {
			sections := parseModINI("[Constants]\nglobal $x = 0\nglobal $flag = 0\n[KeyClick]\nkey = VK_LBUTTON\n" +
				"run = CommandListSelect\n[CommandListSelect]\n$x = ($x + 1) % 2\n" + body)
			defaults := collectModelViewerDefaultVariables(sections)
			variables := buildModelViewerDirectVariables(
				sections,
				collectModelViewerSlotBindings(sections, defaults),
				defaults,
			)
			if len(variables) != 1 || len(variables[0].Effects) != 0 || variables[0].alwaysVisible {
				t.Fatalf("variables = %#v", variables)
			}
		})
	}
}

func TestModelViewerClickedSlotConditionalEffects(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $top = 1
global persist $pasties = 0
global $clickedSlot
[CommandListClickedSlot]
if $clickedSlot == 1
$top = 1 - $top
if $top == 0
$pasties = 1
endif
endif`)
	defaults := collectModelViewerDefaultVariables(sections)
	bindings := collectModelViewerSlotBindings(sections, defaults)
	variables := buildModelViewerDirectVariables(sections, bindings, defaults)
	if len(variables) != 1 || variables[0].ID != "top" || len(variables[0].Effects) != 1 ||
		variables[0].Effects[0].Var != "pasties" ||
		variables[0].Effects[0].When == nil ||
		variables[0].Effects[0].When.Value != "0" {
		t.Fatalf("variables = %#v", variables)
	}
}

func TestModelViewerNonClickedSlotBranchEffects(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $top = 0
global persist $pasties = 0
global $menuSlot
[CommandListCustomMenu]
if $menuSlot == 1
$top = ($top + 1) % 2
if $top == 0
$pasties = 1
endif
elif $menuSlot == 2
$other = ($other + 1) % 2
endif`)
	defaults := collectModelViewerDefaultVariables(sections)
	variables := buildModelViewerDirectVariables(sections, collectModelViewerSlotBindings(sections, defaults), defaults)
	var top *ModelViewerVariable
	for index := range variables {
		if variables[index].ID == "top" {
			top = &variables[index]
		}
	}
	if top == nil || len(top.Effects) != 1 || top.Effects[0].Var != "pasties" || top.Effects[0].When == nil ||
		top.Effects[0].When.Var != "top" ||
		top.Effects[0].When.Value != "0" {
		t.Fatalf("variables = %#v", variables)
	}
}

func TestExtractModelViewerDirectStateRulesDropsImpossibleConditions(t *testing.T) {
	sections := parseModINI(`[Constants]
global $mode = 0
global $hidden = 0
[KeyMode]
type = cycle
$mode = 0, 1
[Present]
if $mode == 0
if $mode == 1
$hidden = 1
endif
endif`)
	if rules := extractModelViewerDirectStateRules(
		sections,
		collectModelViewerDefaultVariables(sections),
	); len(
		rules,
	) != 0 {
		t.Fatalf("rules = %#v", rules)
	}
}

func TestModelViewerDirectScannerUsesExplicitVBResources(t *testing.T) {
	dir := t.TempDir()
	iniText := `[Constants]
global persist $top = 0
[KeySwap]
type = cycle
$top = 0,1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $top == 0
drawindexed = 3, 0, 0
else
drawindexed = 3, 3, 0
endif
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT`
	iniPath := filepath.Join(dir, "mod.ini")
	if err := os.WriteFile(iniPath, []byte(iniText), 0o600); err != nil {
		t.Fatal(err)
	}
	pos := make([]byte, 8*40)
	for vertex := range 8 {
		binary.LittleEndian.PutUint32(pos[vertex*40:], math.Float32bits(float32(vertex)))
	}
	if err := os.WriteFile(filepath.Join(dir, "pos.buf"), pos, 0o600); err != nil {
		t.Fatal(err)
	}
	tc := make([]byte, 8*20)
	for vertex, uv := range [][2]float32{{0, .25}, {1, .75}, {.5, .5}, {0, .25}, {1, .75}, {.5, .5}, {0, .25}, {1, .75}} {
		binary.LittleEndian.PutUint32(tc[vertex*20+4:], math.Float32bits(uv[0]))
		binary.LittleEndian.PutUint32(tc[vertex*20+8:], math.Float32bits(uv[1]))
	}
	if err := os.WriteFile(filepath.Join(dir, "tc.buf"), tc, 0o600); err != nil {
		t.Fatal(err)
	}
	ib := modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5})
	if err := os.WriteFile(filepath.Join(dir, "body.ib"), ib, 0o600); err != nil {
		t.Fatal(err)
	}
	sections := parseModINI(iniText)
	meshes, _, _, _, err := buildModelViewerDirectMeshes(iniPath, "", sections)
	if err != nil {
		t.Fatal(err)
	}
	if len(meshes) != 2 {
		t.Fatalf("meshes = %#v", meshes)
	}
	if len(meshes[0].geometry.Texcoord0) != 6 || math.Abs(float64(meshes[0].geometry.Texcoord0[1]-.75)) > 1e-6 ||
		len(meshes[0].conditions) != 1 ||
		len(meshes[1].conditions) != 1 {
		t.Fatalf(
			"uv=%v firstConditions=%#v secondConditions=%#v",
			meshes[0].geometry.Texcoord0,
			meshes[0].conditions,
			meshes[1].conditions,
		)
	}
}

func TestModelViewerLegacyBuildSkipsBufferGroupWithMissingFiles(t *testing.T) {
	iniText := `[TextureOverrideFace]
hash = 19df8e84
ib = ResourceFaceIB
drawindexed = 3, 0, 0
[ResourceFacePosition]
type = Buffer
stride = 40
filename = FacePosition.buf
[ResourceFaceBlend]
type = Buffer
stride = 32
filename = FaceBlend.buf
[ResourceFaceTexcoord]
type = Buffer
stride = 36
filename = FaceTexcoord.buf
[ResourceFaceIB]
type = Buffer
format = DXGI_FORMAT_R32_UINT
filename = Face.ib`

	meshes, _, _, _, err := buildModelViewerDirectMeshes(
		filepath.Join(t.TempDir(), "stale.ini"),
		"",
		parseModINI(iniText),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(meshes) != 0 {
		t.Fatalf("meshes = %#v", meshes)
	}
}

func TestModelViewerDirectScannerUsesCommandListGlobalBuffers(t *testing.T) {
	dir := t.TempDir()
	iniText := `[CommandListGlobalBuffers]
ib = ResourceBodyIB
vb0 = ResourceMissingPosition
vb1 = ResourceTc
[TextureOverrideBody]
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
format = DXGI_FORMAT_R32G32B32_FLOAT
stride = 12
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT`
	iniPath := filepath.Join(dir, "mod.ini")
	if err := os.WriteFile(iniPath, []byte(iniText), 0o600); err != nil {
		t.Fatal(err)
	}
	pos := make([]byte, 3*12)
	for index, value := range []float32{0, 0, 0, 1, 0, 0, 0, 1, 0} {
		binary.LittleEndian.PutUint32(pos[index*4:], math.Float32bits(value))
	}
	if err := os.WriteFile(filepath.Join(dir, "pos.buf"), pos, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tc.buf"), make([]byte, 3*20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	sections := parseModINI(iniText)
	meshes, _, _, _, err := buildModelViewerDirectMeshes(iniPath, "", sections)
	if err != nil {
		t.Fatal(err)
	}
	if len(meshes) != 1 || len(meshes[0].geometry.Position) != 9 || len(meshes[0].geometry.Indices) != 3 {
		t.Fatalf("meshes = %#v", meshes)
	}
}
