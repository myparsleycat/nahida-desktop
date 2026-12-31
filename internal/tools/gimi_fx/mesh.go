package gimifx

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/meshfmt"
	"nahida.live/desktop/internal/tools/modmesh"
)

const (
	defaultPositionStride = 40
	defaultTexcoordStride = 20
	// The first UV set follows the vertex color in every GIMI texcoord buffer.
	uvOffset = 4
	maxUV    = 4
)

var errNoBuffers = errors.New("the INI does not name the buffers of the part")

// Mesh is the geometry one part draws.
type Mesh struct {
	Triangles [][3]uint32
	UVs       [][2]float64
	// Positions is nil unless asked for.
	Positions [][3]float32
}

// ReadMesh reads the triangles and UVs of a part, and its positions when asked.
func ReadMesh(ctx context.Context, dir string, doc *Document, part Part, positions bool) (Mesh, error) {
	resources := doc.Resources()
	index := resources[strings.ToLower(part.Index)]
	data, err := readBuffer(ctx, dir, index)
	if err != nil {
		return Mesh{}, err
	}
	format := index.Values["format"]
	if format == "" {
		format = "R32_UINT"
	}
	indices, err := meshfmt.DecodeIndices(data, format)
	if err != nil {
		return Mesh{}, err
	}
	if draw := part.Draw; draw != nil && draw.Count >= 0 {
		if draw.Start < 0 || draw.Count > len(indices)-draw.Start {
			return Mesh{}, errNoBuffers
		}
		indices = indices[draw.Start : draw.Start+draw.Count]
		for i := range indices {
			indices[i] += uint32(draw.Base) //nolint:gosec // Checked against the vertex count below.
		}
	}
	bound := doc.boundBuffers(part.Condition)
	texcoord, ok := partBuffer(resources, part.Index, "texcoord", bound)
	if !ok {
		return Mesh{}, errNoBuffers
	}
	mesh := Mesh{}
	if mesh.UVs, err = readUVs(ctx, dir, texcoord, indices); err != nil {
		return Mesh{}, err
	}
	vertices := len(mesh.UVs)
	if positions {
		position, ok := partBuffer(resources, part.Index, "position", bound)
		if !ok {
			return Mesh{}, errNoBuffers
		}
		if mesh.Positions, err = readPositions(ctx, dir, position); err != nil {
			return Mesh{}, err
		}
		vertices = min(vertices, len(mesh.Positions))
		mesh.Positions = mesh.Positions[:vertices]
		mesh.UVs = mesh.UVs[:vertices]
	}
	for i := 0; i+2 < len(indices); i += 3 {
		if int(max(indices[i], indices[i+1], indices[i+2])) < vertices {
			mesh.Triangles = append(mesh.Triangles, [3]uint32(indices[i:i+3]))
		}
	}
	if len(mesh.Triangles) == 0 {
		return Mesh{}, errNoBuffers
	}
	return mesh, nil
}

func readBuffer(ctx context.Context, dir string, resource Resource) ([]byte, error) {
	path, err := modmesh.ResolveResource(dir, resource.Values["filename"])
	if err != nil {
		return nil, err
	}
	return readFile(ctx, path)
}

func bufferStride(resource Resource, fallback int) int {
	if value, err := strconv.Atoi(resource.Values["stride"]); err == nil && value > 0 {
		return value
	}
	return fallback
}

func readPositions(ctx context.Context, dir string, resource Resource) ([][3]float32, error) {
	data, err := readBuffer(ctx, dir, resource)
	if err != nil {
		return nil, err
	}
	values, err := modmesh.ExtractPositions(data, bufferStride(resource, defaultPositionStride))
	if err != nil {
		return nil, err
	}
	positions := make([][3]float32, len(values)/3)
	for i := range positions {
		positions[i] = [3]float32(values[i*3:])
	}
	return positions, nil
}

// readUVs reads UVs stored as two floats or, in some mods, two half floats.
// The format is not in the INI, so the one that gives sane values wins.
func readUVs(ctx context.Context, dir string, resource Resource, used []uint32) ([][2]float64, error) {
	data, err := readBuffer(ctx, dir, resource)
	if err != nil {
		return nil, err
	}
	stride := bufferStride(resource, defaultTexcoordStride)
	if stride < uvOffset+4 || len(data)%stride != 0 {
		return nil, errNoBuffers
	}
	floats, halves := make([][2]float64, len(data)/stride), make([][2]float64, len(data)/stride)
	for i := range halves {
		at := data[i*stride+uvOffset:]
		u := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(at))
		v := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(at[2:]))
		halves[i] = [2]float64{float64(u), float64(v)}
		if stride >= uvOffset+8 {
			floats[i] = [2]float64{
				float64(math.Float32frombits(binary.LittleEndian.Uint32(at))),
				float64(math.Float32frombits(binary.LittleEndian.Uint32(at[4:]))),
			}
		}
	}
	if stride < uvOffset+8 {
		return halves, nil
	}
	valid, total := 0, 0
	for _, i := range used {
		if int(i) >= len(floats) {
			continue
		}
		total++
		if u, v := math.Abs(floats[i][0]), math.Abs(floats[i][1]); u < maxUV && v < maxUV && (u == 0 || u > 1e-9) {
			valid++
		}
	}
	if valid*20 < total*19 {
		return halves, nil
	}
	return floats, nil
}

// boundBuffers lists the vertex buffers a toggle mod binds under the condition,
// which are the ones of the part drawn under it.
func (d *Document) boundBuffers(condition string) map[string]bool {
	bound := map[string]bool{}
	if condition == "" {
		return bound
	}
	for s := range d.Sections() {
		if !strings.HasPrefix(strings.ToLower(s.Name), "commandlist") {
			continue
		}
		section := d.Commands(s)
		if section.Unbalanced {
			continue
		}
		scopes := section.Scopes()
		for i := s.Header + 1; i < s.End; i++ {
			key, value := KeyValue(d.Lines[i])
			if key != "vb0" && key != "vb1" {
				continue
			}
			scope := scopes.At(i)
			if strings.EqualFold(scope.Cond, condition) || strings.EqualFold(LineCondition(scope), condition) {
				bound[strings.ToLower(value)] = true
			}
		}
	}
	return bound
}

// partBuffer picks the buffer of a kind for a part: one bound under the same
// toggle, else of the same merged variant, else the one whose name shares the
// most with the index buffer.
func partBuffer(resources map[string]Resource, index, kind string, bound map[string]bool) (Resource, bool) {
	index = strings.ToLower(index)
	version := versionRE.FindString(index)
	score := func(id string) int {
		n := 0
		for n < min(len(id), len(index)) && id[n] == index[n] {
			n++
		}
		if version != "" && strings.HasSuffix(id, version) {
			n += 1 << 10
		}
		if bound[id] {
			n += 1 << 20
		}
		return n
	}
	var ids []string
	for id, resource := range resources {
		if strings.Contains(id, kind) && strings.HasSuffix(strings.ToLower(resource.Values["filename"]), ".buf") {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return Resource{}, false
	}
	best := slices.MaxFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(score(a), score(b)), strings.Compare(b, a))
	})
	return resources[best], true
}

// NoTriangle marks a texel no triangle covers.
const NoTriangle = -1

// Raster returns the triangle that covers each texel of a texture of the size,
// the last one where they overlap. UVs outside the texture wrap around.
func (m Mesh) Raster(width, height int) []int32 {
	out := make([]int32, width*height)
	for i := range out {
		out[i] = NoTriangle
	}
	for t, triangle := range m.Triangles {
		var x, y [3]float64
		for k, vertex := range triangle {
			x[k], y[k] = m.UVs[vertex][0], m.UVs[vertex][1]
		}
		shiftX, shiftY := math.Floor(min(x[0], x[1], x[2])), math.Floor(min(y[0], y[1], y[2]))
		if math.IsNaN(shiftX+shiftY) || max(x[0], x[1], x[2])-shiftX > 2 || max(y[0], y[1], y[2])-shiftY > 2 {
			continue
		}
		for k := range 3 {
			x[k], y[k] = (x[k]-shiftX)*float64(width), (y[k]-shiftY)*float64(height)
		}
		fillTriangle(out, width, height, x, y, int32(t)) //nolint:gosec // Mod meshes are far smaller.
	}
	return out
}

// fillTriangle covers every texel whose center is within half a texel of the
// triangle, so that thin strips leave no gaps.
func fillTriangle(out []int32, width, height int, x, y [3]float64, value int32) {
	area := (x[1]-x[0])*(y[2]-y[0]) - (x[2]-x[0])*(y[1]-y[0])
	if area < 0 {
		x[1], x[2], y[1], y[2] = x[2], x[1], y[2], y[1]
	}
	var dx, dy, reach [3]float64
	for k := range 3 {
		next := (k + 1) % 3
		dx[k], dy[k] = x[next]-x[k], y[next]-y[k]
		reach[k] = -0.5 * (math.Abs(dx[k]) + math.Abs(dy[k]))
	}
	top, bottom := int(math.Floor(min(y[0], y[1], y[2]))), int(math.Ceil(max(y[0], y[1], y[2])))
	left, right := int(math.Floor(min(x[0], x[1], x[2]))), int(math.Ceil(max(x[0], x[1], x[2])))
	for row := top; row < bottom; row++ {
		for column := left; column < right; column++ {
			px, py := float64(column)+0.5, float64(row)+0.5
			inside := true
			for k := range 3 {
				inside = inside && dx[k]*(py-y[k])-dy[k]*(px-x[k]) >= reach[k]
			}
			if inside {
				out[wrap(row, height)*width+wrap(column, width)] = value
			}
		}
	}
}

func wrap(value, size int) int { return ((value % size) + size) % size }

// Grow widens a mask by the number of texels.
func Grow(mask []bool, width, height, texels int) []bool {
	for range texels {
		next := slices.Clone(mask)
		for y := range height {
			for x := range width {
				at := y*width + x
				next[at] = mask[at] || x > 0 && mask[at-1] || x+1 < width && mask[at+1] ||
					y > 0 && mask[at-width] || y+1 < height && mask[at+width]
			}
		}
		mask = next
	}
	return mask
}
