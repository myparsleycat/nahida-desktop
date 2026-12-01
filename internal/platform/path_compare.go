package platform

import (
	"path/filepath"
	"strings"
	"unicode"
)

// SamePathFold reports whether two paths point at the same file, comparing
// case-insensitively because Windows path comparisons are case-insensitive.
func SamePathFold(left, right string) bool {
	leftKey, rightKey := PathFoldKey(left), PathFoldKey(right)
	return leftKey != "" && leftKey == rightKey
}

// PathFoldKey returns a map key for path: two paths have the same key exactly
// when SamePathFold reports them the same. It returns "" for an empty path or
// one that cannot be made absolute.
func PathFoldKey(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	return strings.Map(foldRune, filepath.Clean(abs))
}

// foldRune maps r to the smallest rune of its simple case folding orbit, the
// equivalence strings.EqualFold uses.
func foldRune(r rune) rune {
	smallest := r
	for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
		smallest = min(smallest, folded)
	}
	return smallest
}

// SameOrChildPath reports whether target is root itself or lives below it.
// The comparison is lexical, so it does not resolve symlinks.
func SameOrChildPath(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	rootAbs, rootErr := filepath.Abs(root)
	targetAbs, targetErr := filepath.Abs(target)
	if rootErr != nil || targetErr != nil {
		return false
	}
	relative, err := filepath.Rel(rootAbs, targetAbs)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
