package modelviewer

import (
	"context"
	"embed"
	"fmt"
	"math"
	"math/bits"
	"strings"
	"sync"

	"github.com/fxamacker/cbor/v2"

	"nahida.live/desktop/internal/mod/character"
)

const (
	characterSampleSize     = 1024
	characterVoteWords      = characterSampleSize / 64
	characterMinimumMatches = 10
	characterLeadRatio      = 5
)

// Regenerate with go run -tags nodynamic,character_index ./cmd/character-index <original-dir>.
//
//go:embed character_index/*.cbor
var characterSamples embed.FS

type characterSample struct {
	ID        string
	SHA256    string
	Positions [][3]int16
	Vertices  [][5]int16
}

type characterFeatureIndex struct {
	ids       []string
	groups    map[string]string
	positions map[[3]int16]int
	vertices  map[[5]int16]int
}

var characterIndexes = map[ModelViewerMaterialProfile]func() (*characterFeatureIndex, error){
	modelViewerGIMIProfile: characterIndexLoader(modelViewerGIMIProfile),
	modelViewerSRMIProfile: characterIndexLoader(modelViewerSRMIProfile),
	modelViewerZZMIProfile: characterIndexLoader(modelViewerZZMIProfile),
	modelViewerWWMIProfile: characterIndexLoader(modelViewerWWMIProfile),
	modelViewerEFMIProfile: characterIndexLoader(modelViewerEFMIProfile),
}

func characterIndexLoader(profile ModelViewerMaterialProfile) func() (*characterFeatureIndex, error) {
	return sync.OnceValues(func() (*characterFeatureIndex, error) {
		game := string(profile)
		data, err := characterSamples.ReadFile("character_index/" + game + ".cbor")
		if err != nil {
			return nil, err
		}
		var samples []characterSample
		if err := cbor.Unmarshal(data, &samples); err != nil {
			return nil, err
		}

		originals, err := characterOriginalIndex()
		if err != nil {
			return nil, err
		}

		// Uniqueness is relative to every original in this game, including alternate outfits.
		if len(originals[game]) != len(samples) {
			return nil, fmt.Errorf("outdated character index for %s", game)
		}
		size := len(samples) * characterSampleSize
		index := &characterFeatureIndex{
			ids:       make([]string, len(samples)),
			groups:    make(map[string]string),
			positions: make(map[[3]int16]int, size),
			vertices:  make(map[[5]int16]int, size),
		}
		for _, entry := range character.List(strings.ToUpper(game)) {
			for _, form := range entry.Forms {
				index.groups[form] = entry.ID
			}
		}
		for i, sample := range samples {
			if originals[game][sample.ID].SHA256 != sample.SHA256 || len(sample.Positions) > characterSampleSize ||
				len(sample.Vertices) > characterSampleSize {
				return nil, fmt.Errorf("invalid character sample for %s/%s", game, sample.ID)
			}
			index.ids[i] = sample.ID
			for j, point := range sample.Positions {
				index.positions[point] = i*characterSampleSize + j
			}
			for j, vertex := range sample.Vertices {
				index.vertices[vertex] = i*characterSampleSize + j
			}
		}
		return index, nil
	})
}

// Positions are in millimetres, UVs in 1/1024 of a texture. Out-of-range values must not wrap onto another vertex.
func characterCoordinates[T [2]int16 | [3]int16](values []float32, scale float64) (T, bool) {
	var point T
	for i := range len(point) {
		n := math.Round(float64(values[i]) * scale)
		if !(n >= math.MinInt16 && n <= math.MaxInt16) {
			return point, false
		}
		point[i] = int16(n)
	}
	return point, true
}

type characterVertices struct {
	positions, uvs []float32
	sources        []uint32
}

type characterVertex struct {
	source   uint32
	position [3]float32
	uv       [2]float32
	hasUV    bool
	valid    bool
}

const characterCacheSize = 1 << 16

type characterVertexCache [characterCacheSize]characterVertex

// An index can name different vertices in different buffers, including UV seams.
func (v characterVertices) repeated(i int, slot *characterVertex) bool {
	vertex := characterVertex{
		source:   v.sources[i],
		position: [3]float32(v.positions[i*3:]),
		hasUV:    i*2+1 < len(v.uvs),
		valid:    true,
	}
	if vertex.hasUV {
		vertex.uv = [2]float32(v.uvs[i*2:])
	}
	if *slot == vertex {
		return true
	}
	*slot = vertex
	return false
}

type characterDraw struct {
	form string
	mesh *modelViewerMeshPayload
}

func (draw characterDraw) vertices() characterVertices {
	return characterVertices{draw.mesh.Positions, draw.mesh.UVs, draw.mesh.SourceIndices}
}

func characterDraws(scene *ModelViewerTransport, payloads []modelViewerMeshPayload) []characterDraw {
	type buffer struct {
		form         string
		position, uv *float32
		count        int
	}
	seen := make(map[buffer]bool)
	draws := make([]characterDraw, 0, len(payloads))
	for i := range payloads {
		mesh := &payloads[i]
		if len(mesh.Indices) == 0 || len(mesh.Positions) == 0 {
			continue
		}
		key := buffer{form: scene.Meshes[i].Form, position: &mesh.Positions[0], count: len(mesh.Positions)}
		if len(mesh.UVs) > 0 {
			key.uv = &mesh.UVs[0]
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		draws = append(draws, characterDraw{key.form, mesh})
	}
	return draws
}

func shouldCacheCharacterVertices(ctx context.Context, draws []characterDraw) bool {
	const (
		minVertices     = 100_000
		stride          = 64
		sampleOffset    = 17
		sampleSize      = characterCacheSize / stride
		minSamples      = 256
		minReusePercent = 30
	)
	total := 0
	for i := range draws {
		total += len(draws[i].mesh.SourceIndices)
	}
	if total < minVertices {
		return false
	}

	// Sample a fixed subset of cache slots so every occurrence of an index is included or excluded together.
	var sample [sampleSize]characterVertex
	var form string
	hits, count := 0, 0
	for _, draw := range draws {
		if draw.form != form {
			clear(sample[:])
			form = draw.form
		}
		vertices := draw.vertices()
		for j, source := range vertices.sources {
			if j%4096 == 0 && ctx.Err() != nil {
				return false
			}
			if source%stride != sampleOffset {
				continue
			}
			count++
			if vertices.repeated(j, &sample[source/stride%sampleSize]) {
				hits++
			}
		}
	}
	return count >= minSamples && hits*100 >= count*minReusePercent
}

func (v characterVertices) visit(
	ctx context.Context,
	scale float64,
	cache *characterVertexCache,
	visit func([3]int16, [5]int16, bool),
) error {
	for i := range len(v.positions) / 3 {
		if i%4096 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if cache != nil && i < len(v.sources) && v.repeated(i, &cache[v.sources[i]%characterCacheSize]) {
			continue
		}
		point, ok := characterCoordinates[[3]int16](v.positions[3*i:], scale)
		if !ok {
			continue
		}
		var uv [2]int16
		hasUV := 2*i+1 < len(v.uvs)
		if hasUV {
			uv, hasUV = characterCoordinates[[2]int16](v.uvs[2*i:], 1024)
		}
		visit(point, [5]int16{point[0], point[1], point[2], uv[0], uv[1]}, hasUV)
	}
	return nil
}

type characterVotes []uint64

func (v characterVotes) add(feature int) {
	v[feature/64] |= uint64(1) << (feature % 64)
}

func (v characterVotes) count(i int) int {
	n := 0
	for _, word := range v[i*characterVoteWords : (i+1)*characterVoteWords] {
		n += bits.OnesCount64(word)
	}
	return n
}

func (v characterVotes) winner() int {
	best, first, second := -1, 0, 0
	for i := range len(v) / characterVoteWords {
		n := v.count(i)
		if n > first {
			best, first, second = i, n, first
		} else if n > second {
			second = n
		}
	}
	if first < characterMinimumMatches || first < characterLeadRatio*second {
		return -1
	}
	return best
}

// Compare the strongest confirmed form with outsiders without inflating the lead by adding forms together.
func (v characterVotes) groupLeads(confirmed map[int]bool) bool {
	var first, other int
	for i := range len(v) / characterVoteWords {
		if confirmed[i] {
			first = max(first, v.count(i))
		} else {
			other = max(other, v.count(i))
		}
	}
	return first >= characterLeadRatio*other
}

type characterMatches struct {
	positions, vertices characterVotes
}

func newCharacterMatches(characters int) characterMatches {
	words := characters * characterVoteWords
	return characterMatches{positions: make(characterVotes, words), vertices: make(characterVotes, words)}
}

// Shared draws can repeat a form's vertices, so merge sample bits before counting.
func (m characterMatches) merge(other characterMatches) {
	for i := range other.positions {
		m.positions[i] |= other.positions[i]
		m.vertices[i] |= other.vertices[i]
	}
}

func (m characterMatches) winner() int {
	if best := m.positions.winner(); best >= 0 && best == m.vertices.winner() {
		return best
	}
	return -1
}

type characterDetector struct {
	index   *characterFeatureIndex
	scale   float64
	matches map[string]characterMatches
}

func newCharacterDetector(profile ModelViewerMaterialProfile) (*characterDetector, error) {
	if profile.isWWMI() {
		profile = modelViewerWWMIProfile
	}
	load := characterIndexes[profile]
	if load == nil {
		return nil, nil
	}
	index, err := load()
	if err != nil {
		return nil, err
	}
	return &characterDetector{
		index:   index,
		scale:   1000 / modUnitsPerMetre(string(profile)),
		matches: make(map[string]characterMatches),
	}, nil
}

func (d *characterDetector) add(
	ctx context.Context,
	form string,
	vertices characterVertices,
	cache *characterVertexCache,
) error {
	m, ok := d.matches[form]
	if !ok {
		m = newCharacterMatches(len(d.index.ids))
		d.matches[form] = m
	}
	return vertices.visit(ctx, d.scale, cache, func(point [3]int16, vertex [5]int16, hasUV bool) {
		if id, ok := d.index.positions[point]; ok {
			m.positions.add(id)
		}
		if hasUV {
			if id, ok := d.index.vertices[vertex]; ok {
				m.vertices.add(id)
			}
		}
	})
}

func parentCharacterForm(name string) string {
	return name[:max(0, strings.LastIndex(name, "::"))]
}

func (d *characterDetector) result(forms []ModelViewerForm) string {
	combined := d.matches[""]
	if len(forms) > 0 {
		combined = newCharacterMatches(len(d.index.ids))
		for _, m := range d.matches {
			combined.merge(m)
		}
	}
	best := combined.winner()
	var group string
	current := combined
	if best >= 0 {
		group = d.index.groups[d.index.ids[best]]
	} else {
		if len(forms) < 2 || len(d.index.groups) == 0 {
			return ""
		}
		current = newCharacterMatches(len(d.index.ids))
	}

	// A folder's draws are shared by all command forms beneath it. They can expose
	// a conflict, but cannot independently identify one of those forms.
	descendants := make(map[string]int)
	if best < 0 || group != "" {
		for _, form := range forms {
			for name := parentCharacterForm(form.ID); name != ""; name = parentCharacterForm(name) {
				descendants[name]++
			}
		}
	}

	confirmed := make(map[int]bool)
	for _, form := range forms {
		clear(current.positions)
		clear(current.vertices)
		formWinner := -1

		// Check the form before its ancestors and shared meshes can mask a conflicting character.
		for name := form.ID; ; name = parentCharacterForm(name) {
			if matches, ok := d.matches[name]; ok {
				current.merge(matches)
				other := current.winner()
				if other >= 0 && other != best {
					candidate := d.index.groups[d.index.ids[other]]
					if best < 0 && group == "" {
						group = candidate
					}
					if group == "" || candidate != group {
						return ""
					}
				}
				if formWinner < 0 && name != "" && descendants[name] < 2 {
					formWinner = other
				}
			}
			if name == "" {
				break
			}
		}
		if formWinner >= 0 {
			confirmed[formWinner] = true
		}
	}

	if best >= 0 {
		if len(confirmed) > 0 && !confirmed[best] {
			return ""
		}
		if len(confirmed) < 2 {
			return d.index.ids[best]
		}
	} else if len(confirmed) < 2 || !combined.positions.groupLeads(confirmed) || !combined.vertices.groupLeads(confirmed) {
		return ""
	}
	return group
}

func (t *ModelViewerTransport) detectPayloadCharacter(
	ctx context.Context,
	payloads []modelViewerMeshPayload,
) (string, error) {
	d, err := newCharacterDetector(t.MaterialProfile)
	if err != nil || d == nil {
		return "", err
	}
	return d.match(ctx, t, payloads)
}

func (d *characterDetector) match(
	ctx context.Context,
	scene *ModelViewerTransport,
	payloads []modelViewerMeshPayload,
) (string, error) {
	draws := characterDraws(scene, payloads)
	var cache *characterVertexCache
	var cachedForm string
	if shouldCacheCharacterVertices(ctx, draws) {
		cache = new(characterVertexCache)
	}
	for _, draw := range draws {
		if cache != nil && draw.form != cachedForm {
			clear(cache[:])
			cachedForm = draw.form
		}
		if err := d.add(ctx, draw.form, draw.vertices(), cache); err != nil {
			return "", err
		}
	}
	return d.result(scene.Forms), nil
}

// DetectCharacter reads the open scene when an assignment is cleared after loading.
func (t *ModelViewerTransport) DetectCharacter(
	ctx context.Context,
	read func(context.Context, string) ([]float32, []float32, error),
) (string, error) {
	d, err := newCharacterDetector(t.MaterialProfile)
	if err != nil || d == nil {
		return "", err
	}
	for i := range t.Meshes {
		mesh := &t.Meshes[i]
		if mesh.IndexCount == 0 {
			continue
		}
		positions, uvs, err := read(ctx, mesh.GeometryURL)
		if err != nil {
			return "", err
		}
		if err := d.add(ctx, mesh.Form, characterVertices{positions: positions, uvs: uvs}, nil); err != nil {
			return "", err
		}
	}
	return d.result(t.Forms), nil
}
