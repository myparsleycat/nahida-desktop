package modelviewer

import (
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
)

type AhaHeadPart string

const (
	AhaFace        AhaHeadPart = "face"
	AhaEyeSpecular AhaHeadPart = "eye-specular"
	AhaEyeShadow   AhaHeadPart = "eye-shadow"
)

func ahaHeadSections(sections []modINISection) map[string]AhaHeadPart {
	var result map[string]AhaHeadPart
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") || sectionMatchMeta(section).hash != "37268e80" {
			continue
		}
		var part AhaHeadPart
		switch modini.LastValue(section.Lines, "match_first_index") {
		case "", "0":
			part = AhaFace
		case "15114":
			part = AhaEyeSpecular
		case "15714":
			part = AhaEyeShadow
		default:
			continue
		}
		if result == nil {
			result = make(map[string]AhaHeadPart)
		}
		result[section.Name] = part
	}
	return result
}

func blenderAhaHeadPart(game xxmiExportGame, part string) AhaHeadPart {
	if game != xxmiStarRail {
		return ""
	}
	switch strings.ToLower(part) {
	case "aeonahaheada", "aeonahafacea", "ahaheada", "ahafacea":
		return AhaFace
	case "aeonahaheadb", "aeonahafaceb", "ahaheadb", "ahafaceb":
		return AhaEyeSpecular
	case "aeonahaheadc", "aeonahafacec", "ahaheadc", "ahafacec":
		return AhaEyeShadow
	}
	return ""
}

// The stock stream starts with RGBA8 and half2 UVs. A float2 export needs eight bytes per UV.
func setAhaFaceLayout(layout *modelViewerFmtLayout, offset int) {
	stride := layout.Stride - offset
	if stride < 16 {
		return
	}
	format, width := "DXGI_FORMAT_R16G16_FLOAT", 4
	if uv := findModelViewerElement(*layout, "TEXCOORD", 0); stride >= 20 && uv != nil &&
		uv.AlignedByteOffset == offset+4 && uv.Format == "DXGI_FORMAT_R32G32_FLOAT" {
		format, width = uv.Format, 8
	}
	layout.Elements = slices.DeleteFunc(layout.Elements, func(e modelViewerFmtElement) bool {
		return e.SemanticName == "COLOR" || e.SemanticName == "TEXCOORD"
	})
	appendModelViewerMihoyoColor(layout, offset, offset+4)
	for i := range 2 {
		layout.Elements = append(layout.Elements, modelViewerFmtElement{
			SemanticName: "TEXCOORD", SemanticIndex: i, Format: format,
			AlignedByteOffset: offset + 4 + i*width, InputSlotClass: "per-vertex",
		})
	}
}

const ahaExpressionSlot = "_2DExpressionTex"

func (p CharacterOriginalPart) AhaExpressionAtlas() (CharacterOriginalTexture, bool) {
	t, ok := p.Textures[ahaExpressionSlot]
	return t, ok && p.Material == "Nihilux_10_Mat_Face" && p.Role == OriginalRoleFace
}
