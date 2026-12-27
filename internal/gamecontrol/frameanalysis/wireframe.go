package frameanalysis

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"
)

func (m *meshSample) finish(ctx context.Context, o BufferOptions, out *BufferReport) ([]byte, error) {
	for i := range m.points {
		v := &m.points[i]
		if v.normalOK && v.tangentOK &&
			math.Abs(v.normal[0]*v.tangent[0]+v.normal[1]*v.tangent[1]+v.normal[2]*v.tangent[2]) > 0.02 {
			out.NonOrthogonal++
			v.bad = true
		}
	}
	var canvas *image.RGBA
	var points []image.Point
	if o.Preview != "" {
		if o.Preview == "uv" && !m.hasUV || o.Preview != "uv" && !m.hasPosition ||
			o.Preview == "normals" && !m.hasNormal ||
			o.Preview == "bone_weights" && !m.hasWeights {
			return nil, errors.New("MISSING_ATTRIBUTE: preview needs a matching semantic and vertex data")
		}
		var err error
		points, err = m.project(o)
		if err != nil {
			return nil, err
		}
		canvas = image.NewRGBA(image.Rect(0, 0, o.MaxEdge, o.MaxEdge))
		draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.RGBA{15, 22, 35, 255}), image.Point{}, draw.Src)
	}
	topology := strings.ToLower(out.Topology)
	strip := topology == "trianglestrip"
	if !strip && topology != "trianglelist" {
		out.Issues = append(out.Issues, "UNKNOWN_OR_UNSUPPORTED_TOPOLOGY")
		if canvas != nil {
			return nil, errors.New("MISSING_TOPOLOGY: preview requires trianglelist or trianglestrip")
		}
		return nil, nil
	}
	if strip && o.Restart == nil {
		out.Issues = append(out.Issues, "RESTART_NOT_SPECIFIED")
	}
	if !strip && o.First%3 != 0 {
		out.Issues = append(out.Issues, "UNALIGNED_TRIANGLE_RANGE")
		if canvas != nil {
			return nil, errors.New(
				"INVALID_ARGUMENT: preview requires first to be a multiple of three for a triangle list",
			)
		}
		return nil, nil
	}
	var a, b, run int
	budget := 32 << 20
	for i, c := range m.order {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if c == -1 {
			run = 0
			continue
		}
		run++
		if run >= 3 && (strip || run%3 == 0) && a >= 0 && b >= 0 && c >= 0 {
			if a == b || b == c || a == c {
				out.Degenerate++
			} else {
				out.Triangles++
				if canvas != nil && points[a].X >= 0 && points[b].X >= 0 && points[c].X >= 0 {
					for _, pair := range [3][2]int{{a, b}, {b, c}, {c, a}} {
						from, to := points[pair[0]], points[pair[1]]
						v := &m.points[pair[0]]
						ink := color.RGBA{102, 215, 239, 255}
						switch o.Preview {
						case "normals":
							for j, x := range v.normal {
								value := uint8(min(255, max(0, 127.5*(1+x))))
								switch j {
								case 0:
									ink.R = value
								case 1:
									ink.G = value
								case 2:
									ink.B = value
								}
							}
						case "bone_weights":
							x := uint8(255 * min(v.weight, 1))
							ink = color.RGBA{x, 115, 255 - x, 255}
						case "anomalies":
							if v.bad || m.points[pair[1]].bad {
								ink = color.RGBA{255, 78, 75, 255}
							}
						}
						dx, dy := to.X-from.X, to.Y-from.Y
						steps := max(1, dx, -dx, dy, -dy)
						budget -= steps
						if budget < 0 {
							return nil, errors.New("PREVIEW_LIMIT: reduce max_edge or count")
						}
						for j := 0; j <= steps; j++ {
							canvas.SetRGBA(from.X+j*dx/steps, from.Y+j*dy/steps, ink)
						}
					}
				}
			}
		}
		a, b = b, c
	}
	if !strip && run%3 != 0 {
		out.Issues = append(out.Issues, "PARTIAL_TRIANGLE")
	}
	if canvas == nil {
		return nil, nil
	}
	if budget == 32<<20 {
		return nil, errors.New("NO_DRAWABLE_TRIANGLES")
	}
	var data bytes.Buffer
	if err := png.Encode(&data, canvas); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

func (m *meshSample) project(o BufferOptions) ([]image.Point, error) {
	loX, loY, hiX, hiY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	xy := func(v *meshVertex) (float64, float64, bool) {
		switch o.Preview {
		case "uv":
			return v.uv[0], v.uv[1], v.uvOK
		case "side":
			return v.position[2], -v.position[1], v.positionOK
		case "top":
			return v.position[0], v.position[2], v.positionOK
		default:
			return v.position[0], -v.position[1], v.positionOK
		}
	}
	for i := range m.points {
		x, y, ok := xy(&m.points[i])
		if ok {
			loX = min(loX, x)
			hiX = max(hiX, x)
			loY = min(loY, y)
			hiY = max(hiY, y)
		}
	}
	span := max(hiX-loX, hiY-loY)
	if span <= 0 {
		return nil, errors.New("EMPTY_PROJECTION")
	}
	scale := float64(o.MaxEdge-1) * 0.94 / span
	center := float64(o.MaxEdge-1) / 2
	points := make([]image.Point, len(m.points))
	for i := range m.points {
		x, y, ok := xy(&m.points[i])
		if !ok {
			points[i].X = -1
			continue
		}
		points[i] = image.Pt(int(center+(x-(loX+hiX)/2)*scale), int(center+(y-(loY+hiY)/2)*scale))
	}
	return points, nil
}
