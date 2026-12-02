package ui

import (
	"github.com/myparsleycat/fairy/d3d"
	"github.com/myparsleycat/fairy/kit"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

const (
	ahaBase = iota
	ahaOpenEyes
	ahaLips
	ahaEyeExpression
	ahaMouthExpression
	ahaGroups
)

func (m *viewerMesh) hasAhaFaceGroups() bool {
	return m.info.AhaHead == modelviewer.AhaFace && m.hasUV1 && m.hasColors
}

func (m *viewerMesh) ahaFaceGroup(tri []uint32) int {
	group := func(index uint32) int {
		v := int(index)
		red := m.extra[v*viewerVertexExtraStride+28]
		switch red {
		case 2, 129:
			return ahaOpenEyes
		case 135:
			return ahaLips
		case 131, 143:
			if m.uvs[4*v+2] != 0 || m.uvs[4*v+3] != 1 {
				if red == 131 {
					return ahaEyeExpression
				}
				return ahaMouthExpression
			}
		}
		return ahaBase
	}
	g := group(tri[0])
	if group(tri[1]) != g || group(tri[2]) != g {
		return ahaBase
	}
	return g
}

// Only the GPU index buffer groups expression triangles. Picking and surface tracking use the original face order.
func ahaFaceIndices(m *viewerMesh) ([]uint32, [ahaGroups]uint32) {
	var groups [ahaGroups][]uint32
	for i := 0; i+2 < len(m.indices); i += 3 {
		tri := m.indices[i : i+3]
		g := m.ahaFaceGroup(tri)
		groups[g] = append(groups[g], tri...)
	}

	out := make([]uint32, 0, len(m.indices))
	var counts [ahaGroups]uint32
	for g, indices := range groups {
		out = append(out, indices...)
		counts[g] = uint32(len(indices))
	}
	return out, counts
}

type ahaSelection [2]uint32

func (s ahaSelection) showsGroup(group int) bool {
	switch group {
	case ahaOpenEyes, ahaLips:
		return s[group-ahaOpenEyes] == 0
	case ahaEyeExpression, ahaMouthExpression:
		return s[group-ahaEyeExpression] != 0
	}
	return true
}

func (s ahaSelection) hidesEyeLayer(part modelviewer.AhaHeadPart) bool {
	return s[0] != 0 && (part == modelviewer.AhaEyeSpecular || part == modelviewer.AhaEyeShadow)
}

func (m viewerMeshGPU) baseIndexCount() uint32 {
	return m.indexCount - m.expressionCounts[ahaEyeExpression] - m.expressionCounts[ahaMouthExpression]
}

func (s *viewerScene) ahaExpressionRegions() (regions [2]bool) {
	add := func(mesh viewerMeshGPU) {
		for r := range regions {
			regions[r] = regions[r] || mesh.expressionCounts[ahaEyeExpression+r] != 0
		}
	}
	for i, gpu := range s.gpu.meshes {
		if s.meshes[i].drawn() {
			add(gpu)
		}
	}
	for _, p := range s.original.parts {
		if s.original.shows(p) {
			add(p.gpu)
		}
	}
	return regions
}

// A HeadB that inherits the head's diffuse still uses the stock eye reflection. A separately supplied reflection
// keeps its own colour and opacity.
func (s *viewerScene) ahaSpecularKey(key string) string {
	if key != "" {
		shared := false
		for _, mesh := range s.meshes {
			if mesh.info.AhaHead == modelviewer.AhaFace && mesh.state.TexKey == key {
				shared = true
				break
			}
		}
		if !shared {
			return key
		}
	}
	if s.original == nil {
		return ""
	}
	return s.original.eyeSpecular
}

func (s *viewerScene) activeAhaExpression() (selected ahaSelection, atlas d3d.ShaderResourceView) {
	if s.ahaExpression == [2]uint32{} || s.original == nil || s.gpu == nil {
		return
	}
	t, ok := s.texture(s.original.expressionAtlas)
	if !ok {
		return
	}
	for r, available := range s.ahaExpressionRegions() {
		if available {
			selected[r] = s.ahaExpression[r]
		}
	}
	return selected, t.view
}

func (v *ModelViewer) ahaExpressionItems(o *viewerOriginal) []kit.MenuItem {
	s := v.scene
	if s == nil || s.gpu == nil || o.expressionAtlas == "" {
		return nil
	}
	if _, ok := s.texture(o.expressionAtlas); !ok {
		return nil
	}
	regions := s.ahaExpressionRegions()
	var items []kit.MenuItem
	for region, cells := range [][]uint32{{0, 1, 5, 6, 7, 8}, {0, 13, 14, 15, 16}} {
		if !regions[region] {
			continue
		}
		name := []string{"expression_eyes", "expression_mouth"}[region]
		item := kit.MenuItem{Label: T("page.tools.model_viewer.menu." + name)}
		for i, cell := range cells {
			label := T("page.tools.model_viewer.menu.expression_default")
			if cell != 0 {
				label = T("page.tools.model_viewer.menu.expression_number", "number", i)
			}
			item.Submenu = append(item.Submenu, kit.MenuItem{
				Label: label, Radio: true, Checked: s.ahaExpression[region] == cell,
				OnClick: func() {
					s.ahaExpression[region] = cell
					v.revision++
				},
			})
		}
		items = append(items, item)
	}
	return items
}

// The depth pass draws the same face groups without binding a pixel shader or writing its atlas tile.
func (r *viewerRenderer) drawMeshWithExpression(
	ctx d3d.Context,
	buffers viewerMeshGPU,
	constants *viewerMeshConstants,
	selection ahaSelection,
	drawExpressionCards bool,
) error {
	if selection == (ahaSelection{}) || buffers.expressionCounts == [ahaGroups]uint32{} {
		r.drawMesh(ctx, buffers)
		return nil
	}
	r.bindMesh(ctx, buffers)
	var start uint32
	for group, count := range buffers.expressionCounts {
		if count != 0 && selection.showsGroup(group) && (group < ahaEyeExpression || drawExpressionCards) {
			if constants != nil && group >= ahaEyeExpression {
				constants.expressionTile = selection[group-ahaEyeExpression]
				if err := d3d.WriteData(ctx, r.meshCB, []viewerMeshConstants{*constants}); err != nil {
					return err
				}
			}
			ctx.DrawIndexed(count, start, 0)
		}
		start += count
	}
	return nil
}
