package modelviewer

import (
	"os"
	"strings"

	"nahida.live/desktop/internal/modini"
)

type modINISection = modini.Section

// modelViewerAssignmentTarget is the left side of a command list assignment
// without the pre or post keyword that schedules it.
func modelViewerAssignmentTarget(left string) string {
	_, target := splitModelViewerAssignmentTarget(left)
	return target
}

func splitModelViewerAssignmentTarget(left string) (phase, target string) {
	fields := strings.Fields(left)
	if len(fields) == 2 {
		switch {
		case strings.EqualFold(fields[0], "pre"):
			return "pre", fields[1]
		case strings.EqualFold(fields[0], "post"):
			return "post", fields[1]
		}
	}
	return "", strings.TrimSpace(left)
}

func modelViewerSectionAssignments(section modINISection, visit func(key, value string)) {
	for _, raw := range section.Lines {
		left, right, ok := modini.AssignmentParts(modini.WithoutInlineComment(raw))
		if ok {
			visit(strings.ToLower(modelViewerAssignmentTarget(left)), strings.TrimSpace(right))
		}
	}
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
