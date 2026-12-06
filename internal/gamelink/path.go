package gamelink

import (
	"path/filepath"

	"nahida.live/desktop/internal/platform"
)

// ImporterRelativePath returns the path using the folder names loaded by the DLL.
func ImporterRelativePath(folder, path string) (string, bool) {
	if folder == "" || path == "" {
		return "", false
	}
	if long, err := platform.LongPath(folder); err == nil {
		folder = long
	}
	if relative, ok := childRelative(folder, path); ok {
		return relative, true
	}

	for _, prefix := range []string{"", "Mods"} {
		root, err := platform.FinalPath(filepath.Join(folder, prefix))
		if err != nil {
			continue
		}
		var relative string
		var found bool

		// Match the highest ancestor so junctions below it retain their loaded names in the namespace.
		for current := path; ; current = filepath.Dir(current) {
			if physical, err := platform.FinalPath(current); err == nil {
				if parent, ok := childRelative(root, physical); ok {
					if suffix, err := filepath.Rel(current, path); err == nil {
						relative, found = filepath.Join(prefix, parent, suffix), true
					}
				}
			}
			if platform.SamePathFold(current, filepath.Dir(current)) {
				break
			}
		}
		if found {
			return relative, true
		}
	}
	return "", false
}

func childRelative(root, path string) (string, bool) {
	if root == "" || !platform.SameOrChildPath(root, path) {
		return "", false
	}
	relative, err := filepath.Rel(root, path)
	return relative, err == nil
}
