package modelviewer

import (
	"fmt"
	"slices"
	"strings"

	"nahida.live/desktop/internal/meshfmt"
)

type modelViewerFmtElement = meshfmt.Element
type modelViewerFmtLayout = meshfmt.Layout

// modelViewerLayoutKey is a stable identity for a resolved layout, used to key
// cached geometry extractions.
func modelViewerLayoutKey(layout modelViewerFmtLayout) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "%d|%s|%s", layout.Stride, layout.Topology, layout.IndexFormat)
	for _, element := range layout.Elements {
		fmt.Fprintf(
			&builder,
			"|%s,%d,%s,%d,%d,%s,%d",
			element.SemanticName,
			element.SemanticIndex,
			element.Format,
			element.InputSlot,
			element.AlignedByteOffset,
			element.InputSlotClass,
			element.InstanceDataStepRate,
		)
	}
	return builder.String()
}

func parseModelViewerFmt(
	text string,
	fallbackStride int,
	fallbackIndexFormat string,
	mode meshfmt.AppendMode,
) (modelViewerFmtLayout, error) {
	if fallbackIndexFormat == "" {
		fallbackIndexFormat = "DXGI_FORMAT_R32_UINT"
	}
	layout, err := meshfmt.Parse(
		text,
		meshfmt.Layout{Stride: fallbackStride, Topology: "trianglelist", IndexFormat: fallbackIndexFormat},
		mode,
	)
	if err != nil {
		return layout, err
	}
	if layout.Stride <= 0 {
		return layout, fmt.Errorf("invalid FMT stride %d", layout.Stride)
	}
	layout.Elements = slices.DeleteFunc(
		layout.Elements,
		func(e meshfmt.Element) bool { return strings.EqualFold(e.InputSlotClass, "per-instance") },
	)
	return layout, nil
}

func extractModelViewerFmtFromVB0(text string, stride int, indexFormat string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := []string{fmt.Sprintf("stride: %d", stride), "topology: trianglelist", "format: " + indexFormat}
	for i := range lines {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "element[") {
			continue
		}
		out = append(out, line)
		for j := 1; j <= 7 && i+j < len(lines); j++ {
			out = append(out, "  "+strings.TrimSpace(lines[i+j]))
		}
	}
	return strings.Join(out, "\n")
}
