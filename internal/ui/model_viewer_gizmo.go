package ui

import (
	"math"
	"sort"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/motion"
)

const (
	viewerGizmoSize   = 88
	viewerGizmoRadius = 30
	viewerGizmoHead   = 20
)

func viewerAxisGizmo(
	key string, camera orbitCamera, mirrorX bool, foreground fairy.Color, hovered *string, viewAlong func([2]float64),
) *fairy.El {
	right, up, back := camera.basis()
	if mirrorX {
		right = right.scale(-1)
	}
	head := func(axis viewerAxis, positive bool, x, y float32) *fairy.El {
		color := fairy.Hex(axis.color)
		id, view := "-"+axis.label, axis.negative
		var dot *fairy.El
		if positive {
			id, view = "+"+axis.label, axis.positive
			dot = fairy.Box(fairy.Text(axis.label).FontSize(11).Bold().Color(fairy.Hex(0x000000))).
				Size(viewerGizmoHead, viewerGizmoHead).Radius(viewerGizmoHead / 2).Fill(color).Center()
		} else {
			dot = fairy.Box().Size(14, 14).Radius(7).Fill(color.Alpha(1.0/3)).Border(2, color).Opacity(0.7)
		}
		if *hovered == id {
			dot.Scale(1.25)
		}
		return fairy.Box(dot).Key(key+":"+id).Absolute().
			Left(x-viewerGizmoHead/2).Top(y-viewerGizmoHead/2).Size(viewerGizmoHead, viewerGizmoHead).Center().
			Role(fairy.RoleButton).Label(T("page.tools.model_viewer.axis_view", "axis", id)).
			Cursor(fairy.CursorPointer).
			OnHover(func(in bool) bool {
				if in {
					*hovered = id
				} else if *hovered == id {
					*hovered = ""
				}
				return true
			}).
			OnClick(func() { viewAlong(view) })
	}
	type part struct {
		depth float64
		el    *fairy.El
	}
	parts := make([]part, 0, 3*len(viewerAxes))
	const center = viewerGizmoSize / 2
	for _, axis := range viewerAxes {
		color := fairy.Hex(axis.color)
		x := float32(axis.direction.dot(right) * viewerGizmoRadius)
		y := float32(-axis.direction.dot(up) * viewerGizmoRadius)
		depth := axis.direction.dot(back)
		length := float32(math.Hypot(float64(x), float64(y)))
		line := fairy.Box().Absolute().Left(center+(x-length)/2).Top(center+y/2-1).Size(length, 2).Fill(color).
			Rotate(float32(math.Atan2(float64(y), float64(x)))).ScaleMotion(motion.Instant).PassThrough()

		parts = append(parts,
			part{depth / 2, line},
			part{depth, head(axis, true, center+x, center+y)},
			part{-depth, head(axis, false, center-x, center-y)},
		)
	}
	// The parts nearer the camera draw over the others.
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].depth < parts[j].depth })

	gizmo := fairy.Box().Absolute().Top(12).Right(12).Size(viewerGizmoSize, viewerGizmoSize).
		Radius(viewerGizmoSize / 2).HoverFill(foreground.Alpha(0.15))
	for _, part := range parts {
		gizmo.Child(part.el)
	}
	return gizmo
}
