package glossmask

import (
	"image"
	"math"
	"slices"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const maxMaskSide = 1024

// Sheet is the texture area of one draw, to choose layers on.
type Sheet struct {
	Width, Height int
	Mesh          gimifx.Mesh
	// Diffuse and LightMap are fitted to the sheet, or nil.
	Diffuse, LightMap *image.NRGBA
	Layers            []*Layer
	// Saved holds the layers as last applied when the mask was edited by
	// something else since, so Layers shows the edited mask.
	Saved []*Layer

	// Edits are based on the mask and layer bytes last opened or saved by this editor.
	sources map[string][]byte

	// triangles holds the triangle of each texel and islands the connected
	// piece of each triangle.
	triangles []int32
	islands   []int32
	positions [][3]float32
}

func newSheet(mesh gimifx.Mesh, width, height int) *Sheet {
	s := &Sheet{
		Width: width, Height: height, Mesh: mesh,
		triangles: mesh.Raster(width, height), islands: connected(mesh),
		positions: make([][3]float32, width*height),
	}
	for i, triangle := range s.triangles {
		if triangle != gimifx.NoTriangle {
			s.positions[i] = s.position(i, mesh.Triangles[triangle])
		}
	}
	return s
}

func (s *Sheet) covered(i int) bool { return s.triangles[i] != gimifx.NoTriangle }

func (s *Sheet) height(i int) float64 { return float64(s.positions[i][1]) }

// position is where a texel lies on the model.
func (s *Sheet) position(at int, triangle [3]uint32) [3]float32 {
	var x, y [3]float64
	for k, vertex := range triangle {
		x[k], y[k] = s.Mesh.UVs[vertex][0]*float64(s.Width), s.Mesh.UVs[vertex][1]*float64(s.Height)
	}
	px := unwrap(float64(at%s.Width)+0.5, float64(s.Width), min(x[0], x[1], x[2]))
	py := unwrap(float64(at/s.Width)+0.5, float64(s.Height), min(y[0], y[1], y[2]))
	area := (y[1]-y[2])*(x[0]-x[2]) + (x[2]-x[1])*(y[0]-y[2])
	if math.Abs(area) < 1e-12 {
		area = 1e-12
	}
	a := min(max(((y[1]-y[2])*(px-x[2])+(x[2]-x[1])*(py-y[2]))/area, 0), 1)
	b := min(max(((y[2]-y[0])*(px-x[2])+(x[0]-x[2])*(py-y[2]))/area, 0), 1-a)
	var out [3]float32
	for axis := range out {
		out[axis] = float32(a*float64(s.Mesh.Positions[triangle[0]][axis]) +
			b*float64(s.Mesh.Positions[triangle[1]][axis]) + (1-a-b)*float64(s.Mesh.Positions[triangle[2]][axis]))
	}
	return out
}

// unwrap moves a texel by whole textures to the one the triangle starts in.
// A texel just before the triangle belongs to its border.
func unwrap(value, size, low float64) float64 {
	return value + math.Ceil((low-1-value)/size)*size
}

// connected numbers the pieces of the UV layout. Vertices at the same place
// with the same UV are one.
func connected(mesh gimifx.Mesh) []int32 {
	type corner [5]int64
	parent := []int32{}
	ids, of := map[corner]int32{}, map[uint32]int32{}
	find := func(i int32) int32 {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	id := func(vertex uint32) int32 {
		if known, ok := of[vertex]; ok {
			return known
		}
		var key corner
		for axis, value := range mesh.Positions[vertex] {
			key[axis] = int64(math.Round(float64(value) * 1e5))
		}
		for axis, value := range mesh.UVs[vertex] {
			key[3+axis] = int64(math.Round(value * 1e5))
		}
		n, ok := ids[key]
		if !ok {
			n = int32(len(parent)) //nolint:gosec // Mod meshes are far smaller.
			ids[key] = n
			parent = append(parent, n)
		}
		of[vertex] = n
		return n
	}
	for _, triangle := range mesh.Triangles {
		root := find(id(triangle[0]))
		for _, vertex := range triangle[1:] {
			parent[find(id(vertex))] = root
		}
	}
	out := make([]int32, len(mesh.Triangles))
	for t, triangle := range mesh.Triangles {
		out[t] = find(id(triangle[0]))
	}
	return out
}

// Hit returns the first triangle a ray from the viewer meets, or
// gimifx.NoTriangle.
func (s *Sheet) Hit(origin, direction [3]float64) int {
	sub := func(a, b [3]float64) [3]float64 { return [3]float64{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
	dot := func(a, b [3]float64) float64 { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
	cross := func(a, b [3]float64) [3]float64 {
		return [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
	}
	best, nearest := gimifx.NoTriangle, math.Inf(1)
	for t, triangle := range s.Mesh.Triangles {
		var corner [3][3]float64
		for k, vertex := range triangle {
			for axis, value := range s.Mesh.Positions[vertex] {
				corner[k][axis] = float64(value)
			}
		}
		ab, ac := sub(corner[1], corner[0]), sub(corner[2], corner[0])
		p := cross(direction, ac)
		determinant := dot(ab, p)
		if determinant == 0 {
			continue
		}
		from := sub(origin, corner[0])
		u := dot(from, p) / determinant
		q := cross(from, ab)
		v := dot(direction, q) / determinant
		distance := dot(ac, q) / determinant
		if u >= 0 && v >= 0 && u+v <= 1 && distance > 0 && distance < nearest {
			best, nearest = t, distance
		}
	}
	return best
}

// TexelOf returns a texel inside the triangle.
func (s *Sheet) TexelOf(triangle int) int {
	var u, v float64
	for _, vertex := range s.Mesh.Triangles[triangle] {
		u += s.Mesh.UVs[vertex][0] / 3
		v += s.Mesh.UVs[vertex][1] / 3
	}
	x, y := int((u-math.Floor(u))*float64(s.Width)), int((v-math.Floor(v))*float64(s.Height))
	return min(y, s.Height-1)*s.Width + min(x, s.Width-1)
}

// All selects the whole draw.
func (s *Sheet) All() []bool {
	return s.where(func(int) bool { return true })
}

func (s *Sheet) where(match func(texel int) bool) []bool {
	area := make([]bool, len(s.triangles))
	for i := range area {
		area[i] = s.covered(i) && match(i)
	}
	return area
}

// Island selects the piece of the UV layout a triangle belongs to.
func (s *Sheet) Island(triangle int) []bool {
	island := s.islands[triangle]
	return s.where(func(i int) bool { return s.islands[s.triangles[i]] == island })
}

// Triangle returns the triangle at a texel, or gimifx.NoTriangle.
func (s *Sheet) Triangle(texel int) int { return int(s.triangles[texel]) }

// ColorPick selects texels that look like the picked one.
type ColorPick struct {
	// Material compares material numbers instead of diffuse colors.
	Material  bool
	Tolerance float64
	// Connected keeps what touches the picked texel and InIsland what lies in
	// its piece of the UV layout.
	Connected, InIsland bool
}

func (s *Sheet) Similar(texel int, pick ColorPick) []bool {
	img := s.Diffuse
	if pick.Material {
		img = s.LightMap
	}
	if img == nil || !s.covered(texel) {
		return make([]bool, len(s.triangles))
	}
	want := img.Pix[texel*4 : texel*4+4]
	near := func(i int) bool {
		got := img.Pix[i*4 : i*4+4]
		if pick.Material {
			// Material numbers lie far closer together than colors.
			return math.Abs(float64(got[3])-float64(want[3])) <= math.Round(pick.Tolerance/4)
		}
		sum := 0.0
		for c := range 3 {
			d := float64(got[c]) - float64(want[c])
			sum += d * d
		}
		return math.Sqrt(sum) <= pick.Tolerance
	}
	island := s.islands[s.triangles[texel]]
	area := s.where(func(i int) bool {
		return near(i) && (!pick.InIsland || s.islands[s.triangles[i]] == island)
	})
	if pick.Connected {
		return flood(area, s.Width, texel)
	}
	return area
}

func flood(area []bool, width, from int) []bool {
	out := make([]bool, len(area))
	stack := []int{from}
	for len(stack) > 0 {
		i := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !area[i] || out[i] {
			continue
		}
		out[i] = true
		if i%width > 0 {
			stack = append(stack, i-1)
		}
		if i%width < width-1 {
			stack = append(stack, i+1)
		}
		if i >= width {
			stack = append(stack, i-width)
		}
		if i+width < len(area) {
			stack = append(stack, i+width)
		}
	}
	return out
}

// Point is a place on a drawing surface.
type Point struct{ X, Y float64 }

// Lasso selects the texels inside an outline drawn over the UV layout, in
// texels.
func (s *Sheet) Lasso(outline []Point) []bool {
	inside := polygon(outline, s.Width, s.Height)
	return s.where(func(i int) bool { return inside[i] })
}

// Projection maps a place on the model to the screen, with a depth that grows
// away from the viewer. ok is false behind the viewer.
type Projection func(position [3]float32) (x, y, depth float64, ok bool)

// LassoModel selects the visible texels inside an outline drawn over the
// model on a screen of the size.
func (s *Sheet) LassoModel(outline []Point, width, height int, project Projection) []bool {
	inside := polygon(outline, width, height)
	depths := s.depths(width, height, project)
	return s.where(func(i int) bool {
		x, y, depth, ok := project(s.positions[i])
		if !ok || x < 0 || y < 0 || x >= float64(width) || y >= float64(height) {
			return false
		}
		at := int(y)*width + int(x)
		return inside[at] && depth <= depths[at]*1.01
	})
}

// depths is the distance to the surface seen at each pixel. Pixels next to
// each other share the greater one, so that slopes do not hide themselves.
func (s *Sheet) depths(width, height int, project Projection) []float64 {
	depths := slices.Repeat([]float64{math.Inf(1)}, width*height)
	for _, triangle := range s.Mesh.Triangles {
		var x, y, z [3]float64
		visible := true
		for k, vertex := range triangle {
			var ok bool
			x[k], y[k], z[k], ok = project(s.Mesh.Positions[vertex])
			visible = visible && ok
		}
		area := (x[1]-x[0])*(y[2]-y[0]) - (x[2]-x[0])*(y[1]-y[0])
		if !visible || area == 0 {
			continue
		}
		top, bottom := max(int(min(y[0], y[1], y[2])), 0), min(int(max(y[0], y[1], y[2]))+1, height)
		left, right := max(int(min(x[0], x[1], x[2])), 0), min(int(max(x[0], x[1], x[2]))+1, width)
		for row := top; row < bottom; row++ {
			for column := left; column < right; column++ {
				px, py := float64(column)+0.5, float64(row)+0.5
				a := ((x[1]-px)*(y[2]-py) - (x[2]-px)*(y[1]-py)) / area
				b := ((x[2]-px)*(y[0]-py) - (x[0]-px)*(y[2]-py)) / area
				if a < 0 || b < 0 || a+b > 1 {
					continue
				}
				at := row*width + column
				depths[at] = min(depths[at], a*z[0]+b*z[1]+(1-a-b)*z[2])
			}
		}
	}
	out := slices.Clone(depths)
	for at, depth := range depths {
		for _, near := range [4]int{at - 1, at + 1, at - width, at + width} {
			if near < 0 || near >= len(depths) || math.IsInf(depths[near], 1) {
				continue
			}
			// A far neighbor is another surface, not a slope.
			if math.IsInf(depth, 1) {
				out[at] = min(out[at], depths[near])
			} else if depths[near] < depth*1.05 {
				out[at] = max(out[at], depths[near])
			}
		}
	}
	return out
}

func polygon(outline []Point, width, height int) []bool {
	inside := make([]bool, width*height)
	for row := range height {
		y := float64(row) + 0.5
		var crossings []float64
		for i, a := range outline {
			b := outline[(i+1)%len(outline)]
			if (a.Y <= y) != (b.Y <= y) {
				crossings = append(crossings, a.X+(y-a.Y)/(b.Y-a.Y)*(b.X-a.X))
			}
		}
		slices.Sort(crossings)
		for i := 0; i+1 < len(crossings); i += 2 {
			from, to := max(int(math.Ceil(crossings[i]-0.5)), 0), min(int(math.Ceil(crossings[i+1]-0.5)), width)
			for column := from; column < to; column++ {
				inside[row*width+column] = true
			}
		}
	}
	return inside
}
