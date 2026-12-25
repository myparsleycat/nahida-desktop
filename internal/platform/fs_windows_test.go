//go:build windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestHideFileAddsHiddenAttributeWithoutDiscardingExistingAttributes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nhd.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := windows.GetFileAttributes(name)
	if err != nil {
		t.Fatal(err)
	}

	if err := HideFile(path); err != nil {
		t.Fatal(err)
	}
	after, err := windows.GetFileAttributes(name)
	if err != nil {
		t.Fatal(err)
	}
	if after&windows.FILE_ATTRIBUTE_HIDDEN == 0 {
		t.Fatalf("attributes = %#x, hidden bit is not set", after)
	}
	if after&^windows.FILE_ATTRIBUTE_HIDDEN != before&^windows.FILE_ATTRIBUTE_HIDDEN {
		t.Fatalf("attributes changed beyond hidden bit: before=%#x after=%#x", before, after)
	}

	// A second call must be idempotent.
	if err := HideFile(path); err != nil {
		t.Fatal(err)
	}
}

// Only a permission denial is reported: a restore cannot fix a read-only attribute or a missing file,
// and startup must not ask for administrator approval for them.
func TestAccessDeniedReportsOnlyPermissionDenial(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(name string) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	plain := write("plain.db")
	readOnly := write("read-only.db")
	if err := os.Chmod(readOnly, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o600) })
	denied := write("denied.db")
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(
		"icacls", denied, "/deny", "*"+user.User.Sid.String()+":(W)",
	).CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot deny writing a file: %v (%s)", err, output)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", denied, "/reset").Run() })

	// A junction is judged by the folder it points at, where writes through it land.
	deniedFolder := filepath.Join(root, "denied-folder")
	if err := os.Mkdir(deniedFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(
		"icacls", deniedFolder, "/deny", "*"+user.User.Sid.String()+":(WD,AD)",
	).CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot deny creating entries: %v (%s)", err, output)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", deniedFolder, "/reset").Run() })
	junction := filepath.Join(root, "junction")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", junction, deniedFolder).CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot create a junction: %v (%s)", err, output)
	}

	// A folder that refuses only changes to its own attributes still lets the app create entries in it.
	attributesLocked := filepath.Join(root, "attributes-locked")
	if err := os.Mkdir(attributesLocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(
		"icacls", attributesLocked, "/deny", "*"+user.User.Sid.String()+":(WA)",
	).CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot deny writing attributes: %v (%s)", err, output)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", attributesLocked, "/reset").Run() })

	// Refusing traversal stops nothing for a token that bypasses the traverse check, which every account
	// has by default, so the folder is denied only when creating a file in it really fails.
	traverseLocked := filepath.Join(root, "traverse-locked")
	if err := os.Mkdir(traverseLocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(
		"icacls", traverseLocked, "/deny", "*"+user.User.Sid.String()+":(X)",
	).CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot deny traversal: %v (%s)", err, output)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", traverseLocked, "/reset").Run() })
	probeErr := os.WriteFile(filepath.Join(traverseLocked, "probe.db"), []byte("data"), 0o600)
	if probeErr != nil && !errors.Is(probeErr, os.ErrPermission) {
		t.Fatal(probeErr)
	}

	for path, want := range map[string]bool{
		plain:                             false,
		readOnly:                          false,
		filepath.Join(root, "missing.db"): false,
		root:                              false,
		attributesLocked:                  false,
		traverseLocked:                    probeErr != nil,
		denied:                            true,
		junction:                          true,
	} {
		if got := AccessDenied(path); got != want {
			t.Errorf("AccessDenied(%q) = %v, want %v", path, got, want)
		}
	}
}

// GetFinalPathNameByHandle answers with the \\?\ extended-length prefix; FinalPath has to hand back
// an ordinary path whose volume is the drive letter.
func TestFinalPathStripsExtendedLengthPrefix(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if volume := filepath.VolumeName(root); len(volume) != 2 || volume[1] != ':' {
		t.Skipf("temp dir %q is not on a drive-letter volume", root)
	}

	got, err := FinalPath(root)
	if err != nil {
		t.Fatal(err)
	}
	if volume := filepath.VolumeName(got); len(volume) != 2 || volume[1] != ':' {
		t.Fatalf("FinalPath(%q) = %q, volume %q; want a plain drive letter", root, got, volume)
	}
}

func TestTrimExtendedPathPrefix(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, path, want string }{
		{"drive", `\\?\C:\Mods\Viewer`, `C:\Mods\Viewer`},
		{"UNC", `\\?\unc\server\share\Viewer`, `\\server\share\Viewer`},
		{"volume", `\\?\Volume{00000000-0000-0000-0000-000000000000}\Viewer`, `\\?\Volume{00000000-0000-0000-0000-000000000000}\Viewer`},
		{"drive-relative", `\\?\C:Viewer`, `\\?\C:Viewer`},
		{"plain", `C:\Mods\Viewer`, `C:\Mods\Viewer`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := TrimExtendedPathPrefix(tt.path); got != tt.want {
				t.Errorf("TrimExtendedPathPrefix(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// A junction is invisible to filepath.EvalSymlinks; FinalPath has to name the folder it points at.
func TestFinalPathFollowsJunction(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "Target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Link")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot create a junction: %v (%s)", err, output)
	}

	want, err := FinalPath(target)
	if err != nil {
		t.Fatal(err)
	}
	got, err := FinalPath(link)
	if err != nil || !SamePathFold(got, want) {
		t.Fatalf("FinalPath(link) = %q, %v; want %q", got, err, want)
	}
	if _, err := FinalPath(filepath.Join(link, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("FinalPath(missing) err = %v", err)
	}
}

func TestResolveLinksAroundJunction(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	child := filepath.Join(root, "Target", "Mod", "Inner")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Link")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, filepath.Join(root, "Target")).
		CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot create a junction: %v (%s)", err, output)
	}
	want, err := FinalPath(filepath.Join(child, ".."))
	if err != nil {
		t.Fatal(err)
	}

	got, err := ResolveLinks(filepath.Join(link, "Mod"))
	if err != nil || !SamePathFold(got, want) {
		t.Fatalf("below junction = %q, %v; want %q", got, err, want)
	}
	leaf, err := ResolveLinks(link)
	if eval, evalErr := filepath.EvalSymlinks(link); err != nil || evalErr != nil || leaf != eval {
		t.Fatalf("junction itself = %q, %v; EvalSymlinks = %q, %v", leaf, err, eval, evalErr)
	}
	if _, err := ResolveLinks(filepath.Join(link, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing err = %v", err)
	}
	entry, err := FinalEntryPath(link)
	if wantEntry, finalErr := FinalPath(
		root,
	); err != nil || finalErr != nil ||
		!SamePathFold(entry, filepath.Join(wantEntry, "Link")) {
		t.Fatalf("entry = %q, %v", entry, err)
	}
}

func TestDirectoryRefHoldPreventsReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "mod")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	path, id, err := RegularDirectoryIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := (DirectoryRef{Path: path, ID: id}).Hold()
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(root, "old")
	renameErr := os.Rename(path, moved)
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if renameErr == nil {
		t.Fatal("directory was moved while held")
	}
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveVerifiedDirectoryThroughJunctionParent(t *testing.T) {
	root, err := FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "junction")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", alias, root).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, output)
	}
	path := filepath.Join(alias, "target")
	physical, id, err := RegularDirectoryIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if !SamePathFold(physical, target) {
		t.Fatalf("physical directory: got %q, want %q", physical, target)
	}
	marker := filepath.Join(target, "data.txt")
	if err := os.WriteFile(marker, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	_, sourceID, err := RegularDirectoryIdentity(source)
	if err != nil {
		t.Fatal(err)
	}
	protected := DirectoryRef{Path: source, ID: sourceID}
	if err := RemoveVerifiedDirectory(
		root,
		DirectoryRef{Path: path, ID: id + "-wrong"},
		protected,
	); !errors.Is(
		err,
		ErrDirectoryIdentity,
	) {
		t.Fatalf("removal with wrong identity: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	if err := RemoveVerifiedDirectory(root, DirectoryRef{Path: path, ID: id}, protected); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory still present: %v", err)
	}
	if _, err := os.Stat(alias); err != nil {
		t.Fatal(err)
	}
}

func TestVerifiedDirectoryPairProtectsTheOriginalTree(t *testing.T) {
	root, err := FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "group")
	sourcePath := filepath.Join(parent, "original")
	targetPath := filepath.Join(root, "conversion")
	for _, path := range []string{sourcePath, targetPath} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	identify := func(path string) DirectoryRef {
		t.Helper()
		_, id, err := RegularDirectoryIdentity(path)
		if err != nil {
			t.Fatal(err)
		}
		return DirectoryRef{Path: path, ID: id}
	}
	source, target := identify(sourcePath), identify(targetPath)
	movedParent := filepath.Join(targetPath, filepath.Base(parent))
	movedSource := filepath.Join(targetPath, filepath.Base(sourcePath))
	if err := withVerifiedDirectoryPair(root, target, source, func(_ windows.Handle, _ string) error {
		for old, newPath := range map[string]string{sourcePath: movedSource, parent: movedParent} {
			if err := os.Rename(old, newPath); err == nil {
				t.Fatalf("moved protected directory %q during deletion", old)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(sourcePath, movedSource); err != nil {
		t.Fatalf("move after protection ended: %v", err)
	}
	source.Path = movedSource
	if err := RemoveVerifiedDirectory(root, target, source); !errors.Is(err, ErrDirectoryOverlap) {
		t.Fatalf("remove with nested original: %v", err)
	}
	if _, err := os.Stat(movedSource); err != nil {
		t.Fatalf("original removed: %v", err)
	}
}
