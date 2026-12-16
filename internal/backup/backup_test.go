package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/drive"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
)

const (
	testGameID        = "76a4de35-9261-4cc5-9f07-b0a753f38932"
	testGameTargetKey = "game:" + testGameID
)

func TestIncludedTargets(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mods := filepath.Join(root, "Mods")
	nested := filepath.Join(mods, "Nahida")
	other := filepath.Join(root, "Other")
	for _, dir := range []string{nested, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	game := "GI"
	targets := []Target{
		{
			ID:     testGameTargetKey,
			Kind:   TargetKindGame,
			GameID: lo.ToPtr(testGameID),
			Game:   &game,
			Label:  "GI",
			Path:   mods,
		},
		{ID: "nested", Kind: TargetKindCustom, Label: "Nahida", Path: nested},
		{ID: "same", Kind: TargetKindCustom, Label: "Mods again", Path: strings.ToUpper(mods)},
		{ID: "excluded", Kind: TargetKindCustom, Label: "Other", Path: other, Excluded: true},
		{ID: "missing", Kind: TargetKindCustom, Label: "Gone", Path: filepath.Join(root, "gone"), Missing: true},
	}
	included := includedTargets(targets)
	if len(included) != 1 || included[0].ID != testGameTargetKey {
		t.Fatalf("included = %+v", included)
	}
}

func TestListTargetsReturnsStatErrors(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	targets, err := listTargets([]db.GamePathRow{{ID: testGameID, Game: "GI", ModFolderPath: missing}}, nil, nil)
	if err != nil || len(targets) != 1 || !targets[0].Missing {
		t.Fatalf("missing target = %+v, error = %v", targets, err)
	}

	path := string([]byte{'b', 'a', 'd', 0, 'p', 'a', 't', 'h'})
	game := db.GamePathRow{ID: testGameID, Game: "GI", ModFolderPath: path}
	_, err = listTargets([]db.GamePathRow{game}, nil, nil)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat error = %v, want a non-missing error", err)
	}

	targets, err = listTargets([]db.GamePathRow{game}, nil, []string{testGameID})
	if err != nil || len(targets) != 1 || !targets[0].Excluded {
		t.Fatalf("excluded target = %+v, error = %v", targets, err)
	}
}

func TestScanTargetsFiltersAndCountsSkipped(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "merged.ini"), "ini")
	writeFile(t, filepath.Join(root, "tool.exe"), "exe")
	writeFile(t, filepath.Join(root, "Thumbs.db"), "db")
	writeFile(t, filepath.Join(root, "Nahida", "skin.dds"), "dds")

	filter := func(name string, _ int64) string {
		switch {
		case strings.EqualFold(name, "thumbs.db"):
			return "system_file"
		case strings.HasSuffix(name, ".exe"):
			return "denied_file_type"
		}
		return ""
	}
	result, err := scanTargets(t.Context(), []Target{{Path: root}}, filter)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, file := range result.files {
		paths[file.relPath] = true
	}
	if len(paths) != 2 || !paths["merged.ini"] || !paths["Nahida/skin.dds"] {
		t.Fatalf("scanned = %v", paths)
	}
	if result.skipped["denied_file_type"] != 1 || result.skipped["system_file"] != 1 {
		t.Fatalf("skipped = %v", result.skipped)
	}
}

func TestScanTargetsSkipsUnaddressableNames(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "merged.ini"), "ini")
	extended := `\\?\` + root
	if err := os.Mkdir(extended+`\Loading...`, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{`Loading...\mod.ini`, `trailing.`} {
		if err := os.WriteFile(extended+`\`+name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(extended) })

	result, err := scanTargets(t.Context(), []Target{{Path: root}}, func(string, int64) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if len(result.files) != 1 || result.files[0].relPath != "merged.ini" {
		t.Fatalf("scanned = %+v", result.files)
	}
	if result.skipped["unaddressable"] != 2 {
		t.Fatalf("skipped = %v", result.skipped)
	}
}

func TestHashFilesReusesTheCache(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	path := filepath.Join(root, "a.ini")
	writeFile(t, path, "content")

	scan := func() []scannedFile {
		result, err := scanTargets(t.Context(), []Target{{Path: root}}, func(string, int64) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hashFiles(t.Context(), client.BackupFileCache, result.files, 2, nil); err != nil {
			t.Fatal(err)
		}
		return result.files
	}

	first := scan()
	if first[0].sha256 == "" {
		t.Fatal("the file was not hashed")
	}
	fake := strings.Repeat("f", 64)
	if err := client.BackupFileCache.UpsertMany(t.Context(), []db.BackupFileCacheRow{{
		Path: first[0].fullPath, Size: first[0].size, Mtime: first[0].modified.UnixNano(), SHA256: fake,
	}}); err != nil {
		t.Fatal(err)
	}
	if again := scan(); again[0].sha256 != fake {
		t.Fatalf("an unchanged file was hashed again: %s", again[0].sha256)
	}

	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if touched := scan(); touched[0].sha256 != first[0].sha256 {
		t.Fatalf("a touched file kept the cached hash: %s", touched[0].sha256)
	}
}

func TestManifestDigestIgnoresOrder(t *testing.T) {
	t.Parallel()

	targets := []Target{
		{
			ID:     testGameTargetKey,
			Kind:   TargetKindGame,
			GameID: lo.ToPtr(testGameID),
			Game:   lo.ToPtr("GI"),
			Path:   `D:\GI`,
		},
		{Kind: TargetKindCustom, Path: `D:\Extra`},
	}
	files := []scannedFile{
		{target: 0, relPath: "a.ini", sha256: "1"},
		{target: 1, relPath: "b.ini", sha256: "2"},
	}
	reversed := []scannedFile{files[1], files[0]}
	if manifestDigest(targets, files) != manifestDigest(targets, reversed) {
		t.Fatal("the digest depends on the walk order")
	}
	changed := []scannedFile{files[0], {target: 1, relPath: "b.ini", sha256: "3"}}
	if manifestDigest(targets, files) == manifestDigest(targets, changed) {
		t.Fatal("the digest ignores a content change")
	}
	metadata := slices.Clone(files)
	metadata[0].modified = time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	if manifestDigest(targets, files) == manifestDigest(targets, metadata) {
		t.Fatal("the digest ignores a modification time change")
	}
	renamed := slices.Clone(targets)
	renamed[0].Label = "Renamed"
	if manifestDigest(targets, files) == manifestDigest(renamed, files) {
		t.Fatal("the digest ignores a target label change")
	}
}

func TestScanTargetsFailsWhenFolderDisappears(t *testing.T) {
	t.Parallel()
	_, err := scanTargets(
		t.Context(),
		[]Target{{Path: filepath.Join(t.TempDir(), "gone")}},
		func(string, int64) string { return "" },
	)
	if !errors.Is(err, ErrUnreadable) {
		t.Fatalf("scan error = %v, want unreadable", err)
	}
}

func TestRestoreFolders(t *testing.T) {
	t.Parallel()

	folders := restoreFolders([]ManifestTarget{
		{ID: "a", Label: "GI"},
		{ID: "b", Label: "gi"},
		{ID: "c", Label: `D:\Mods`},
		{ID: "d", Label: "skipped"},
	}, []string{"a", "b", "c"})
	if folders["a"] != "GI" || folders["b"] != "gi (2)" || folders["c"] != "D__Mods" || len(folders) != 3 {
		t.Fatalf("folders = %v", folders)
	}
}

func TestRunDropsAFewMissingFiles(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	writeFile(t, filepath.Join(root, "b.ini"), "b")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{missingOnce: 1}
	backup := testBackup(t, client, remote)
	result := backup.run(t.Context(), client, "manual")
	if result.Outcome != OutcomeCompleted || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
	if len(remote.uploaded) != 2 {
		t.Fatalf("uploaded %d files", len(remote.uploaded))
	}
	if len(remote.commits) != 2 || len(remote.commits[1].Failed) != 1 ||
		remote.commits[1].Failed[0].Reason != "upload_failed" {
		t.Fatalf("commits = %+v", remote.commits)
	}
	if remote.aborted {
		t.Fatal("a committed snapshot was aborted")
	}

	// The dropped file is not remembered, so the next run sends it again.
	requireCommitted(t, client, backup, remote)
	remote.reset()
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("next run = %+v", result)
	}
	if len(remote.uploaded) != 1 {
		t.Fatalf("next run uploaded %d files, want the dropped one", len(remote.uploaded))
	}
}

func TestRunDoesNotOfferRefusedContentAgain(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	writeFile(t, filepath.Join(root, "odd.ini"), "odd")
	writeFile(t, filepath.Join(root, "tool.exe"), "exe")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{
		rulesVersion: "rules-1",
		deny:         map[string]string{"tool.exe": "denied_file_type"},
		refuse:       map[string]string{"odd.ini": "unsupported_file_type"},
	}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("first run = %+v", result)
	}
	if len(remote.uploaded) != 3 {
		t.Fatalf("first run uploaded %d files", len(remote.uploaded))
	}

	uploadedPaths := func() []string {
		paths := lo.Map(remote.uploaded, func(file drive.BackupUploadFile, _ int) string { return file.RelPath })
		slices.Sort(paths)
		return paths
	}

	// The refused content is left out, and counted as skipped for its reason.
	remote.reset()
	writeFile(t, filepath.Join(root, "a.ini"), "a changed")
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("second run = %+v", result)
	}
	if paths := uploadedPaths(); !slices.Equal(paths, []string{"a.ini"}) {
		t.Fatalf("second run uploaded %v, want only the changed file", paths)
	}
	if scanSkipped(remote, "unsupported_file_type") != 1 || scanSkipped(remote, "denied_file_type") != 1 {
		t.Fatalf("skipped = %+v", remote.commits[len(remote.commits)-1].Skipped)
	}

	// New content is offered again.
	remote.reset()
	writeFile(t, filepath.Join(root, "odd.ini"), "odd changed")
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("third run = %+v", result)
	}
	if paths := uploadedPaths(); !slices.Equal(paths, []string{"odd.ini"}) {
		t.Fatalf("third run uploaded %v, want the changed refused file", paths)
	}

	// New upload rules offer every refused content again.
	remote.reset()
	remote.mu.Lock()
	remote.rulesVersion = "rules-2"
	remote.deny, remote.refuse = nil, nil
	remote.mu.Unlock()
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("fourth run = %+v", result)
	}
	if paths := uploadedPaths(); !slices.Equal(paths, []string{"odd.ini", "tool.exe"}) {
		t.Fatalf("fourth run uploaded %v, want the refused files under the new rules", paths)
	}
}

func TestRunRemembersRefusalsOfAFailedRunAndOnlyLastingOnes(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	writeFile(t, filepath.Join(root, "odd.ini"), "odd")
	writeFile(t, filepath.Join(root, "held.ini"), "held")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	// The plan stops after the upload refused odd.ini and denied held.ini
	// for a reason the server may lift.
	remote := &fakeRemote{
		rulesVersion: "rules-1",
		refuse:       map[string]string{"odd.ini": "unsupported_file_type"},
		deny:         map[string]string{"held.ini": "quota_exceeded"},
		transient:    true,
		planningErr:  errors.New("later plan page failed"),
	}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeFailed {
		t.Fatalf("failed run = %+v", result)
	}

	remote.reset()
	remote.mu.Lock()
	remote.planningErr = nil
	remote.deny, remote.refuse = nil, nil
	remote.mu.Unlock()
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("next run = %+v", result)
	}
	paths := lo.Map(remote.uploaded, func(file drive.BackupUploadFile, _ int) string { return file.RelPath })
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"a.ini", "held.ini"}) {
		t.Fatalf("next run uploaded %v, want all but the refused content", paths)
	}
}

func TestRunAbortsWhenPlanningStopsAfterSomeFiles(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	writeFile(t, filepath.Join(root, "b.ini"), "b")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{planningErr: errors.New("second plan page failed")}
	backup := testBackup(t, client, remote)
	result := backup.run(t.Context(), client, "manual")
	if result.Outcome != OutcomeFailed || !remote.aborted || len(remote.commits) != 0 {
		t.Fatalf(
			"a partly planned snapshot was committed: result=%+v aborted=%v commits=%+v",
			result,
			remote.aborted,
			remote.commits,
		)
	}
}

func TestRunAbortsWhenSourceReadFailsDuringUpload(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{uploadErr: fmt.Errorf("%w: source disappeared", drive.ErrBackupSourceRead)}
	result := testBackup(t, client, remote).run(t.Context(), client, "manual")
	if result.Outcome != OutcomeFailed || !remote.aborted || len(remote.commits) != 0 {
		t.Fatalf("source failure: result=%+v aborted=%v commits=%+v", result, remote.aborted, remote.commits)
	}
}

func TestRunAbortsWhenMostContentIsMissing(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	for index := range missingToleranceFiles + 5 {
		writeFile(t, filepath.Join(root, fmt.Sprintf("%02d.ini", index)), fmt.Sprint(index))
	}
	if err := client.BackupCustomPaths.Insert(
		t.Context(),
		db.BackupCustomPathRow{ID: "c", Path: root, Label: "Extra"},
	); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{missingOnce: missingToleranceFiles + 5}
	result := testBackup(t, client, remote).run(t.Context(), client, "schedule")
	if result.Outcome != OutcomeFailed || !remote.aborted {
		t.Fatalf("result = %+v, aborted = %v", result, remote.aborted)
	}
}

func TestRunSharesMissingToleranceBetweenHashAndUpload(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	for index := range missingToleranceFiles + 1 {
		writeFile(t, filepath.Join(root, fmt.Sprintf("%02d.ini", index)), fmt.Sprint(index))
	}
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{missingOnce: missingToleranceFiles}
	remote.filter = func(name string, _ int64) string {
		if name == "00.ini" {
			if err := os.Remove(filepath.Join(root, name)); err != nil {
				t.Error(err)
			}
		}
		return ""
	}
	result := testBackup(t, client, remote).run(t.Context(), client, "manual")
	if result.Outcome != OutcomeFailed || !remote.aborted ||
		!strings.Contains(result.Error, errTooManyMissing.Error()) {
		t.Fatalf("result=%+v aborted=%v", result, remote.aborted)
	}
}

func TestRunStopsWhenTheManifestIsUnchanged(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{unchanged: true}
	result := testBackup(t, client, remote).run(t.Context(), client, "watch")
	if result.Outcome != OutcomeUnchanged || len(remote.uploaded) != 0 || len(remote.commits) != 0 {
		t.Fatalf("result = %+v, remote = %+v", result, remote)
	}
}

func TestRunSyncsTogglesBeforeScanning(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	path := filepath.Join(root, "mod.ini")
	writeFile(t, path, "global persist $Toggle = 0")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemote{}
	backup := testBackup(t, client, remote)
	const updated = "global persist $Toggle = 12"
	backup.opts.SyncPersistToggles = func(_ context.Context, folders []string) error {
		if len(folders) != 1 || !platform.SamePathFold(folders[0], root) {
			t.Fatalf("backup folders = %v", folders)
		}
		return platform.WriteFileAtomic(path, []byte(updated), 0o600)
	}
	result := backup.run(t.Context(), client, "manual")
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(updated)))
	if result.Outcome != OutcomeCompleted || len(remote.uploaded) != 1 ||
		remote.uploaded[0].SHA256 != want || remote.uploaded[0].Size != int64(len(updated)) {
		t.Fatalf("backup did not capture the synchronized INI: %+v, %+v", result, remote.uploaded)
	}

	backup.opts.SyncPersistToggles = func(context.Context, []string) error { return os.ErrPermission }
	if result := backup.run(t.Context(), client, "schedule"); result.Outcome != OutcomeFailed || remote.snapshots != 1 {
		t.Fatalf("sync failure allowed another snapshot: %+v, snapshots=%d", result, remote.snapshots)
	}
}

func TestRunSendsOnlyWhatChanged(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	writeFile(t, filepath.Join(root, "b.ini"), "b")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("first run = %+v", result)
	}
	if len(remote.uploaded) != 2 || len(remote.deleted) != 0 {
		t.Fatalf("first run sent %d files and %d removals", len(remote.uploaded), len(remote.deleted))
	}

	remote.reset()
	writeFile(t, filepath.Join(root, "a.ini"), "a, changed")
	writeFile(t, filepath.Join(root, "c.ini"), "c")
	if err := os.Remove(filepath.Join(root, "b.ini")); err != nil {
		t.Fatal(err)
	}
	result := backup.run(t.Context(), client, "watch")
	if result.Outcome != OutcomeCompleted || result.FileCount != 2 {
		t.Fatalf("second run = %+v", result)
	}
	sent := lo.Map(remote.uploaded, func(file drive.BackupUploadFile, _ int) string { return file.RelPath })
	slices.Sort(sent)
	if !slices.Equal(sent, []string{"a.ini", "c.ini"}) || len(remote.deleted) != 1 ||
		remote.deleted[0].RelPath != "b.ini" {
		t.Fatalf("second run sent %v and removed %+v", sent, remote.deleted)
	}
	if remote.manifests != 0 {
		t.Fatalf("a run on a known base read the server's list %d times", remote.manifests)
	}

	requireCommitted(t, client, backup, remote)
}

func TestRunFailsWhenAnIncludedFolderDisappears(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	first, second := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(first, "a.ini"), "a")
	writeFile(t, filepath.Join(second, "b.ini"), "b")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: first}); err != nil {
		t.Fatal(err)
	}
	if err := client.BackupCustomPaths.Insert(
		t.Context(),
		db.BackupCustomPathRow{ID: "c", Path: second, Label: "Extra"},
	); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemote{}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("first run = %+v", result)
	}
	if err := os.RemoveAll(second); err != nil {
		t.Fatal(err)
	}
	remote.reset()
	result := backup.run(t.Context(), client, "manual")
	if result.Outcome != OutcomeFailed || !strings.Contains(result.Error, ErrMissingTarget.Error()) ||
		remote.creates != 0 || len(remote.deleted) != 0 || len(remote.commits) != 0 {
		t.Fatalf(
			"result=%+v creates=%d deleted=%+v commits=%+v",
			result,
			remote.creates,
			remote.deleted,
			remote.commits,
		)
	}
}

// TestRunKeepsTheBaseOfAFileThatVanishesBeforeHash pins that a file which
// cannot be read after the scan neither fails the run nor is removed from the
// backup: it keeps the base content and is counted as unreadable.
func TestRunKeepsTheBaseOfAFileThatVanishesBeforeHash(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	path := filepath.Join(root, "a.ini")
	writeFile(t, path, "a")
	if err := client.GamePaths.Insert(
		t.Context(),
		db.GamePathRow{ID: testGameID, Game: "GI", ModFolderPath: root},
	); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemote{}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("first run = %+v", result)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	remote.reset()
	remote.filter = func(name string, _ int64) string {
		if name == "a.ini" {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		}
		return ""
	}
	result := backup.run(t.Context(), client, "manual")
	if result.Outcome != OutcomeCompleted || len(remote.uploaded) != 0 || len(remote.deleted) != 0 ||
		scanSkipped(remote, "unreadable") != 1 {
		t.Fatalf("result=%+v uploaded=%+v deleted=%+v", result, remote.uploaded, remote.deleted)
	}
	if remote.files[testGameTargetKey]["a.ini"] == "" {
		t.Fatalf("the unreadable file left the backup: %v", remote.files)
	}
	rows, err := client.BackupCommitted.All(t.Context())
	if err != nil || len(rows) != 1 || rows[0].RelPath != "a.ini" {
		t.Fatalf("committed=%+v err=%v", rows, err)
	}
}

func TestRunFailsWhenManyFilesAreUnreadable(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	for index := range missingToleranceFiles + 5 {
		writeFile(t, filepath.Join(root, fmt.Sprintf("%02d.ini", index)), fmt.Sprint(index))
	}
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemote{filter: func(name string, _ int64) string {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Error(err)
		}
		return ""
	}}
	result := testBackup(t, client, remote).run(t.Context(), client, "manual")
	if result.Outcome != OutcomeFailed || !strings.Contains(result.Error, ErrUnreadable.Error()) ||
		remote.creates != 0 {
		t.Fatalf("result=%+v creates=%d", result, remote.creates)
	}
}

// TestRunDropsMissingFilesOverSeveralCommits pins a refused commit that names
// only a page of the missing hashes: the run keeps adding failed files until
// the commit goes through.
func TestRunDropsMissingFilesOverSeveralCommits(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	for index := range 5 {
		writeFile(t, filepath.Join(root, fmt.Sprintf("%02d.ini", index)), fmt.Sprint(index))
	}
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemote{missingOnce: 3, missingCap: 1}
	result := testBackup(t, client, remote).run(t.Context(), client, "manual")
	if result.Outcome != OutcomeCompleted || remote.aborted {
		t.Fatalf("result = %+v, aborted = %v", result, remote.aborted)
	}
	if len(remote.commits) != 4 || len(remote.commits[3].Failed) != 3 {
		t.Fatalf("commits = %+v", remote.commits)
	}
	rows, err := client.BackupCommitted.All(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatalf("committed=%+v err=%v", rows, err)
	}
}

// TestRestoreRemovesItsOutputWhenItFails pins that a failed restore leaves the
// destination as it found it, so the same folder can be chosen again.
func TestRestoreRemovesItsOutputWhenItFails(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	remote := &fakeRemote{files: map[string]map[string]string{
		testGameTargetKey: {"a.ini": strings.Repeat("0", 64)},
	}}
	backup := testBackup(t, client, remote)
	destination := filepath.Join(t.TempDir(), "restore")
	if err := backup.Restore(
		t.Context(),
		"snapshot-1",
		[]string{fakeTargetID(testGameTargetKey)},
		destination,
	); err != nil {
		t.Fatal(err)
	}
	backup.runs.Wait()
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination after a failed restore: %v", err)
	}
}

func TestRestoreWaitsForAFileThatIsStillStoring(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	// The fake download writes "x", so the manifest promises its hash.
	sum := sha256.Sum256([]byte("x"))
	remote := &fakeRemote{
		storing: 2,
		files:   map[string]map[string]string{testGameTargetKey: {"a.ini": hex.EncodeToString(sum[:])}},
	}
	backup := testBackup(t, client, remote)
	destination := filepath.Join(t.TempDir(), "restore")
	if err := backup.Restore(
		t.Context(),
		"snapshot-1",
		[]string{fakeTargetID(testGameTargetKey)},
		destination,
	); err != nil {
		t.Fatal(err)
	}
	backup.runs.Wait()

	remote.mu.Lock()
	requests := remote.downloadRequests
	remote.mu.Unlock()
	if requests != 3 {
		t.Fatalf("the batch was requested %d times, want two refusals and the answer", requests)
	}
	restored, err := filepath.Glob(filepath.Join(destination, "*", "a.ini"))
	if err != nil || len(restored) != 1 {
		t.Fatalf("restored files = %v, %v, want the file once the server stored it", restored, err)
	}
}

func TestRunPlansModificationTimeOnlyChange(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	path := filepath.Join(root, "a.ini")
	writeFile(t, path, "a")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemote{}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("first run = %+v", result)
	}
	later := time.Now().Add(time.Hour).UTC()
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	remote.reset()
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("second run = %+v", result)
	}
	if len(remote.uploaded) != 1 || remote.uploaded[0].RelPath != "a.ini" || len(remote.deleted) != 0 {
		t.Fatalf("metadata plan uploaded=%+v deleted=%+v", remote.uploaded, remote.deleted)
	}
	rows, err := client.BackupCommitted.All(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Mtime == nil ||
		*rows[0].Mtime != remote.uploaded[0].ModifiedAt.UnixNano() {
		t.Fatalf("committed=%+v err=%v", rows, err)
	}
}

func TestRunPlansCommittedRowsWithoutMetadata(t *testing.T) {
	t.Parallel()
	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemote{}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("first run = %+v", result)
	}
	if _, err := client.SQL().
		ExecContext(t.Context(), `UPDATE "backup_committed" SET "size" = NULL, "mtime" = NULL`); err != nil {
		t.Fatal(err)
	}
	remote.reset()
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("second run = %+v", result)
	}
	if len(remote.uploaded) != 1 || remote.uploaded[0].RelPath != "a.ini" {
		t.Fatalf("rows without metadata were not planned: %+v", remote.uploaded)
	}
	rows, err := client.BackupCommitted.All(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Size == nil || rows[0].Mtime == nil {
		t.Fatalf("committed=%+v err=%v", rows, err)
	}
}

func TestRunTakesTheLegacyBaseForARenamedGame(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	writeFile(t, filepath.Join(root, "b.ini"), "b")
	game := db.GamePathRow{ID: testGameID, Game: "GI", LegacyName: lo.ToPtr("GI"), ModFolderPath: root}
	if err := client.GamePaths.Insert(t.Context(), game); err != nil {
		t.Fatal(err)
	}
	if err := client.GamePaths.Rename(t.Context(), game.ID, "Renamed"); err != nil {
		t.Fatal(err)
	}

	// Another install of this PC already backed up a.ini; this one remembers
	// nothing.
	scan, err := scanTargets(t.Context(), []Target{{Path: root}}, func(string, int64) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hashFiles(t.Context(), client.BackupFileCache, scan.files, 2, nil); err != nil {
		t.Fatal(err)
	}
	a, _ := lo.Find(scan.files, func(file scannedFile) bool { return file.relPath == "a.ini" })
	remote := &fakeRemote{latest: "snapshot-7", snapshots: 7, files: map[string]map[string]string{
		"game:GI": {"a.ini": a.sha256, "gone.ini": strings.Repeat("0", 64)},
	}, metadata: map[string]map[string]fakeFileMetadata{
		// The server keeps modification times to the microsecond.
		"game:GI": {"a.ini": {size: a.size, modifiedAt: a.modified.Truncate(time.Microsecond)}},
	}}

	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "startup"); result.Outcome != OutcomeCompleted {
		t.Fatalf("result = %+v", result)
	}
	if remote.creates != 2 || remote.manifests != 1 {
		t.Fatalf("creates = %d, manifests = %d", remote.creates, remote.manifests)
	}
	if len(remote.uploaded) != 1 || remote.uploaded[0].RelPath != "b.ini" ||
		len(remote.deleted) != 1 || remote.deleted[0].RelPath != "gone.ini" {
		t.Fatalf("sent %+v and removed %+v", remote.uploaded, remote.deleted)
	}
	if !slices.Equal(remote.pending.targets, []fakeBackupTarget{{Key: "game:GI", Game: "Renamed", Label: "Renamed"}}) {
		t.Fatalf("snapshot targets = %+v", remote.pending.targets)
	}
	requireCommitted(t, client, backup, remote)
}

func TestRenameKeepsGameBackupExclusionAndTarget(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	client := testClient(t)
	backup := testBackup(t, client, &fakeRemote{})
	if err := client.GamePaths.Insert(ctx, db.GamePathRow{
		ID: testGameID, Game: "GI", ModFolderPath: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := backup.SetGameExcluded(ctx, testGameID, true); err != nil {
		t.Fatal(err)
	}
	if err := client.GamePaths.Rename(ctx, testGameID, "Renamed"); err != nil {
		t.Fatal(err)
	}
	if err := client.GamePaths.Insert(ctx, db.GamePathRow{Game: "GI", ModFolderPath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}

	targets, err := testBackup(t, client, &fakeRemote{}).targets(ctx, client)
	if err != nil || len(targets) != 2 {
		t.Fatalf("targets = %+v, %v", targets, err)
	}
	renamed, reused := targets[0], targets[1]
	if renamed.ID != testGameTargetKey || lo.FromPtr(renamed.GameID) != testGameID ||
		lo.FromPtr(renamed.Game) != "Renamed" || renamed.Label != "Renamed" || !renamed.Excluded {
		t.Fatalf("renamed target = %+v", renamed)
	}
	if reused.ID == renamed.ID || reused.Label != "GI" || reused.Excluded {
		t.Fatalf("target reusing the old display name = %+v", reused)
	}
}

func TestRunForgetsATargetLeftOut(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	mods, extra := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(mods, "a.ini"), "a")
	writeFile(t, filepath.Join(extra, "b.ini"), "b")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: mods}); err != nil {
		t.Fatal(err)
	}
	if err := client.BackupCustomPaths.Insert(
		t.Context(),
		db.BackupCustomPathRow{ID: "c", Path: extra, Label: "Extra"},
	); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{}
	backup := testBackup(t, client, remote)
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("first run = %+v", result)
	}
	if err := client.BackupCustomPaths.Delete(t.Context(), "c"); err != nil {
		t.Fatal(err)
	}
	remote.reset()
	if result := backup.run(t.Context(), client, "manual"); result.Outcome != OutcomeCompleted {
		t.Fatalf("second run = %+v", result)
	}
	if len(remote.uploaded) != 0 || len(remote.deleted) != 0 {
		t.Fatalf("leaving a folder out sent %+v and removed %+v", remote.uploaded, remote.deleted)
	}
	requireCommitted(t, client, backup, remote)
}

// requireCommitted checks that this PC remembers exactly the server's newest
// snapshot.
func requireCommitted(t *testing.T, client *db.Client, backup *Backup, remote *fakeRemote) {
	t.Helper()
	base, err := backup.getState(t.Context(), client, stateBaseSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if base != remote.latest {
		t.Fatalf("base = %q, server's newest = %q", base, remote.latest)
	}
	rows, err := client.BackupCommitted.All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]string{}
	for _, row := range rows {
		if got[row.TargetKey] == nil {
			got[row.TargetKey] = map[string]string{}
		}
		got[row.TargetKey][row.RelPath] = row.SHA256
	}
	want := map[string]map[string]string{}
	for key, paths := range remote.files {
		if len(paths) > 0 {
			want[key] = paths
		}
	}
	if !maps.EqualFunc(got, want, maps.Equal) {
		t.Fatalf("remembered %v, server has %v", got, want)
	}
}

func TestDueTrigger(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	backup := testBackup(t, client, &fakeRemote{})
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	backup.now = func() time.Time { return now }
	backup.startedAt = now.Add(-time.Minute)
	ctx := t.Context()

	due := func(startup bool) string {
		trigger, err := backup.dueTrigger(ctx, client, startup)
		if err != nil {
			t.Fatal(err)
		}
		return trigger
	}
	setSuccess := func(at time.Time) {
		if err := backup.putState(ctx, client, stateLastSuccessAt, at.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}

	setSuccess(now.Add(-25 * time.Hour))
	if got := due(true); got != "startup" {
		t.Fatalf("startup catch-up = %q", got)
	}
	if err := backup.opts.Settings.Set(ctx, setting.KeyBackupOnStartup, false); err != nil {
		t.Fatal(err)
	}
	if got := due(true); got != "" {
		t.Fatalf("catch-up without the setting = %q", got)
	}
	if got := due(false); got != "" {
		t.Fatalf("time the app was closed counted = %q", got)
	}
	backup.startedAt = now.Add(-25 * time.Hour)
	if got := due(false); got != "schedule" {
		t.Fatalf("an interval that passed while running = %q", got)
	}

	setSuccess(now.Add(-2 * time.Hour))
	backup.changed = now.Add(-11 * time.Minute)
	if got := due(false); got != "watch" {
		t.Fatalf("a settled change = %q", got)
	}
	backup.changed = now.Add(-time.Minute)
	if got := due(false); got != "" {
		t.Fatalf("a change still settling = %q", got)
	}

	backup.changed = time.Time{}
	setSuccess(now.Add(-25 * time.Hour))
	for _, outcome := range []string{OutcomeFailed, OutcomeCancelled} {
		raw, _ := json.Marshal(RunResult{At: now.Add(-10 * time.Minute), Outcome: outcome})
		if err := backup.putState(ctx, client, stateLastRun, string(raw)); err != nil {
			t.Fatal(err)
		}
		if got := due(false); got != "" {
			t.Fatalf("a run right after a %s one = %q", outcome, got)
		}
	}
}

type intervalSettings struct {
	value any
	err   error
}

func (s intervalSettings) Get(context.Context, string) (any, error) {
	return s.value, s.err
}

func (s intervalSettings) Set(context.Context, string, any) error {
	return nil
}

func TestIntervalRejectsInvalidSettings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		settings intervalSettings
	}{
		{"read failure", intervalSettings{err: errors.New("settings unavailable")}},
		{"invalid type", intervalSettings{value: 24}},
		{"unknown value", intervalSettings{value: "2d"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backup := New(Options{Settings: tc.settings})
			if _, err := backup.interval(t.Context()); err == nil {
				t.Fatal("invalid backup interval was accepted")
			}
		})
	}
}

func TestScanTargetsWalksALinkedRoot(t *testing.T) {
	t.Parallel()

	real := t.TempDir()
	writeFile(t, filepath.Join(real, "Nahida", "merged.ini"), "ini")
	link := filepath.Join(t.TempDir(), "Mods")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, real).CombinedOutput(); err != nil {
		t.Skipf("cannot create a junction: %v %s", err, output)
	}

	result, err := scanTargets(t.Context(), []Target{{Path: link}}, func(string, int64) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if len(result.files) != 1 || result.files[0].relPath != "Nahida/merged.ini" {
		t.Fatalf("scanned = %+v, skipped = %v", result.files, result.skipped)
	}
}

func TestHashFilesLeavesOutAVanishedFile(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	writeFile(t, filepath.Join(root, "b.ini"), "b")
	result, err := scanTargets(t.Context(), []Target{{Path: root}}, func(string, int64) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	gone := slices.IndexFunc(result.files, func(file scannedFile) bool { return file.relPath == "b.ini" })
	if err := os.Remove(result.files[gone].fullPath); err != nil {
		t.Fatal(err)
	}

	unreadable, err := hashFiles(t.Context(), client.BackupFileCache, result.files, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(unreadable, []int{gone}) || result.files[1-gone].sha256 == "" {
		t.Fatalf("unreadable = %v, files = %+v", unreadable, result.files)
	}
}

func TestShutdownWaitsForTheRunToRecordItsResult(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.ini"), "a")
	if err := client.GamePaths.Insert(t.Context(), db.GamePathRow{Game: "GI", ModFolderPath: root}); err != nil {
		t.Fatal(err)
	}

	remote := &fakeRemote{uploading: make(chan struct{})}
	backup := New(Options{Remote: remote, Settings: setting.New(client), Session: loggedIn{}})
	backup.UseClient(client)
	if err := backup.RunNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-remote.uploading
	destination := filepath.Join(t.TempDir(), "restore")
	if err := backup.Restore(t.Context(), "snapshot-1", nil, destination); !errors.Is(err, ErrRunning) {
		t.Errorf("restore during backup = %v, want ErrRunning", err)
	}
	if err := backup.ServiceShutdown(); err != nil {
		t.Fatal(err)
	}

	last, err := backup.lastRun(t.Context(), client)
	if err != nil {
		t.Fatal(err)
	}
	if last == nil || last.Outcome != OutcomeCancelled {
		t.Fatalf("last run = %+v", last)
	}
	if !remote.aborted {
		t.Fatal("the cancelled snapshot was not abandoned")
	}
}

func TestRestoreReleasesBackupSlotWithIdleStatus(t *testing.T) {
	t.Parallel()

	client := testClient(t)
	remote := &fakeRemote{files: map[string]map[string]string{
		testGameTargetKey: {"a.ini": strings.Repeat("0", 64)},
	}}
	resultStarted := make(chan struct{})
	releaseResult := make(chan struct{})
	idleStarted := make(chan struct{})
	releaseIdle := make(chan struct{})
	var idleEmitted, scanningAfterIdle atomic.Bool
	blockFirstIdle := sync.OnceFunc(func() {
		close(idleStarted)
		<-releaseIdle
		idleEmitted.Store(true)
	})
	scanning := make(chan struct{})
	markScanning := sync.OnceFunc(func() {
		scanningAfterIdle.Store(idleEmitted.Load())
		close(scanning)
	})
	backup := New(Options{
		Remote: remote, Settings: setting.New(client), Session: loggedIn{},
		EventEmit: func(name string, args ...any) {
			switch name {
			case "backup:restore":
				close(resultStarted)
				<-releaseResult
			case EventStatus:
				status, _ := args[0].(Status)
				switch status.State {
				case StateIdle:
					blockFirstIdle()
				case StateScanning:
					markScanning()
				}
			}
		},
	})
	backup.UseClient(client)
	defer backup.runs.Wait()
	unblockResult := sync.OnceFunc(func() { close(releaseResult) })
	unblockIdle := sync.OnceFunc(func() { close(releaseIdle) })
	defer unblockResult()
	defer unblockIdle()

	destination := filepath.Join(t.TempDir(), "restore")
	if err := backup.Restore(
		t.Context(),
		"snapshot-1",
		[]string{fakeTargetID(testGameTargetKey)},
		destination,
	); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resultStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("restore did not publish its result")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination at result publication = %v, want missing", err)
	}
	if err := backup.RunNow(t.Context()); !errors.Is(err, ErrRunning) {
		t.Fatalf("backup during restore = %v, want ErrRunning", err)
	}

	unblockResult()
	select {
	case <-idleStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("restore did not publish idle status")
	}
	if err := backup.RunNow(t.Context()); err != nil {
		t.Fatalf("backup while restore publishes idle status = %v, want started", err)
	}
	select {
	case <-scanning:
		t.Fatal("the next backup published its status before the restore's idle status")
	case <-time.After(50 * time.Millisecond):
	}

	unblockIdle()
	select {
	case <-scanning:
	case <-time.After(5 * time.Second):
		t.Fatal("the next backup did not publish its status")
	}
	if !scanningAfterIdle.Load() {
		t.Fatal("the next backup published its status before the restore's idle status")
	}
}

type loggedIn struct{}

func (loggedIn) IsLoggedIn(context.Context) (bool, error) { return true, nil }

// fakeRemote answers the backup routes the way the server does: it keeps the
// files of the newest snapshot, refuses a snapshot taken against another base,
// and applies what a commit changes.
type fakeRemote struct {
	mu sync.Mutex
	// storing is how many download requests are refused because a file is
	// still on its way to object storage; downloadRequests counts them all.
	storing          int
	downloadRequests int
	unchanged        bool
	missingOnce      int
	// missingCap, when set, bounds how many missing hashes a refused commit
	// names, the way the server pages them.
	missingCap  int
	planningErr error
	uploadErr   error
	// rulesVersion names the upload rules; deny and refuse map a path to
	// the reason the plan or the upload refuses it with, and transient makes
	// the plan's denials ones the server may lift under the same rules.
	rulesVersion string
	deny         map[string]string
	refuse       map[string]string
	transient    bool
	uploaded     []drive.BackupUploadFile
	deleted      []drive.BackupDeletedFile
	commits      []commitBody
	creates      int
	manifests    int
	aborted      bool
	// uploading, when set, is closed when an upload starts, and the upload
	// then waits for its context to end.
	uploading chan struct{}

	// latest is the newest committed snapshot, and files its content by
	// target key and path.
	latest    string
	snapshots int
	files     map[string]map[string]string
	metadata  map[string]map[string]fakeFileMetadata
	filter    func(string, int64) string
	pending   fakePending
}

type fakeFileMetadata struct {
	size       int64
	modifiedAt time.Time
}

// fakePending is the snapshot a run is writing.
type fakePending struct {
	targets []fakeBackupTarget
	upserts []drive.BackupUploadFile
	deletes []drive.BackupDeletedFile
	refused map[string]struct{}
}

type fakeBackupTarget struct {
	Key   string `json:"key"`
	Game  string `json:"game"`
	Label string `json:"label"`
}

type failedFile struct {
	TargetID string `json:"targetId"`
	Path     string `json:"path"`
	Reason   string `json:"reason"`
}

type commitBody struct {
	Failed  []failedFile     `json:"failed"`
	Skipped map[string]int32 `json:"skipped"`
}

// scanSkipped answers what the last commit counted as left out for reason.
func scanSkipped(remote *fakeRemote, reason string) int32 {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if len(remote.commits) == 0 {
		return 0
	}
	return remote.commits[len(remote.commits)-1].Skipped[reason]
}

func fakeTargetID(key string) string { return "target:" + key }

func fakeTargetKey(id string) string { return strings.TrimPrefix(id, "target:") }

func (f *fakeRemote) BackupJSON(_ context.Context, method, route string, body, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	var answer any
	switch {
	case method == http.MethodPut && strings.HasPrefix(route, "/backup/devices/"):
		answer = map[string]any{"id": "device-1"}
	case method == http.MethodPost && route == "/backup/snapshots":
		f.creates++
		if f.unchanged {
			answer = map[string]any{"unchanged": true}
			break
		}
		raw, _ := json.Marshal(body)
		var request struct {
			BaseSnapshotID *string            `json:"baseSnapshotId"`
			Targets        []fakeBackupTarget `json:"targets"`
		}
		_ = json.Unmarshal(raw, &request)
		if lo.FromPtr(request.BaseSnapshotID) != f.latest {
			return &drive.BackupAPIError{Status: http.StatusConflict, Code: "base_mismatch", LatestSnapshotID: f.latest}
		}
		f.pending = fakePending{targets: request.Targets}
		ids := make([]string, len(request.Targets))
		for index, target := range request.Targets {
			ids[index] = fakeTargetID(target.Key)
		}
		answer = map[string]any{"snapshotId": fmt.Sprintf("snapshot-%d", f.snapshots+1), "targetIds": ids}
	case method == http.MethodGet && strings.HasSuffix(route, "/manifest"):
		f.manifests++
		targets := []map[string]string{}
		files := []map[string]any{}
		for key, paths := range f.files {
			targets = append(targets, map[string]string{"id": fakeTargetID(key), "key": key})
			for path, sha := range paths {
				metadata := f.metadata[key][path]
				files = append(
					files,
					map[string]any{
						"id": key + path, "targetId": fakeTargetID(key), "path": path,
						"sha256": sha, "size": metadata.size, "modifiedAt": metadata.modifiedAt,
					},
				)
			}
		}
		answer = map[string]any{"snapshot": map[string]any{"targets": targets}, "files": files}
	case strings.HasSuffix(route, "/commit"):
		raw, _ := json.Marshal(body)
		var commit commitBody
		_ = json.Unmarshal(raw, &commit)
		f.commits = append(f.commits, commit)
		// The first missingOnce upserts never arrived; a commit is refused
		// while one of them is not named failed.
		failed := lo.Keyify(lo.Map(commit.Failed, func(file failedFile, _ int) string {
			return file.TargetID + "\x00" + file.Path
		}))
		var missing []string
		for index, file := range f.pending.upserts {
			_, refused := f.pending.refused[file.ClientID]
			if index >= f.missingOnce && !refused {
				continue
			}
			if _, ok := failed[file.TargetID+"\x00"+file.RelPath]; !ok {
				missing = append(missing, file.SHA256)
			}
		}
		if f.missingCap > 0 && len(missing) > f.missingCap {
			missing = missing[:f.missingCap]
		}
		if len(missing) > 0 {
			return &drive.BackupAPIError{Status: http.StatusConflict, Code: "backup_incomplete", Missing: missing}
		}
		answer = f.commit(commit)
	case strings.HasSuffix(route, "/files:download"):
		f.downloadRequests++
		if f.storing > 0 {
			f.storing--
			return &drive.BackupAPIError{Status: http.StatusConflict, Code: "file_storing"}
		}
		raw, _ := json.Marshal(body)
		var request struct {
			IDs []string `json:"ids"`
		}
		_ = json.Unmarshal(raw, &request)
		answer = lo.Map(request.IDs, func(id string, _ int) map[string]any {
			return map[string]any{"id": id, "name": id, "url": "https://cdn.test/" + id, "size": 1}
		})
	case strings.HasSuffix(route, "/abort"):
		f.aborted = true
	default:
		return fmt.Errorf("unexpected %s %s", method, route)
	}
	if out == nil || answer == nil {
		return nil
	}
	raw, _ := json.Marshal(answer)
	return json.Unmarshal(raw, out)
}

// commit applies the pending changes, less the failed files, the way the
// server turns them into file versions.
func (f *fakeRemote) commit(commit commitBody) map[string]any {
	failed := lo.Keyify(lo.Map(commit.Failed, func(file failedFile, _ int) string {
		return file.TargetID + "\x00" + file.Path
	}))
	next := map[string]map[string]string{}
	for _, target := range f.pending.targets {
		key := target.Key
		next[key] = maps.Clone(f.files[key])
		if next[key] == nil {
			next[key] = map[string]string{}
		}
	}
	for _, file := range f.pending.deletes {
		delete(next[fakeTargetKey(file.TargetID)], file.RelPath)
	}
	for _, file := range f.pending.upserts {
		if _, gone := failed[file.TargetID+"\x00"+file.RelPath]; !gone {
			next[fakeTargetKey(file.TargetID)][file.RelPath] = file.SHA256
		}
	}
	f.files = next
	f.snapshots++
	f.latest = fmt.Sprintf("snapshot-%d", f.snapshots)
	count := lo.SumBy(lo.Values(next), func(paths map[string]string) int { return len(paths) })
	return map[string]any{"id": f.latest, "state": "COMPLETED", "fileCount": count}
}

func (f *fakeRemote) BackupRules(context.Context) (drive.BackupRules, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rules := drive.BackupRules{Filter: f.filter, Version: f.rulesVersion}
	if rules.Filter == nil {
		rules.Filter = func(string, int64) string { return "" }
	}
	return rules, nil
}

func (f *fakeRemote) UploadBackupFiles(
	ctx context.Context,
	_ string,
	files []drive.BackupUploadFile,
	deleted []drive.BackupDeletedFile,
	_ func(int64),
) ([]drive.BackupRejection, error) {
	if f.uploading != nil {
		close(f.uploading)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploaded = append(f.uploaded, files...)
	f.deleted = append(f.deleted, deleted...)
	f.pending.deletes = append(f.pending.deletes, deleted...)

	// A denied file is left out of the snapshot; a refused upload is still
	// missing when the snapshot commits.
	var rejections []drive.BackupRejection
	for _, file := range files {
		if reason, ok := f.deny[file.RelPath]; ok {
			rejections = append(
				rejections,
				drive.BackupRejection{ClientID: file.ClientID, Reason: reason, Denied: true, Permanent: !f.transient},
			)
			continue
		}
		f.pending.upserts = append(f.pending.upserts, file)
		if reason, ok := f.refuse[file.RelPath]; ok {
			rejections = append(
				rejections,
				drive.BackupRejection{ClientID: file.ClientID, Reason: reason, Permanent: true},
			)
			if f.pending.refused == nil {
				f.pending.refused = map[string]struct{}{}
			}
			f.pending.refused[file.ClientID] = struct{}{}
		}
	}
	if f.planningErr != nil {
		return rejections, errors.Join(drive.ErrBackupPlanning, f.planningErr)
	}
	if f.uploadErr != nil {
		return rejections, f.uploadErr
	}
	return rejections, nil
}

func (f *fakeRemote) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploaded, f.deleted, f.commits, f.creates, f.manifests = nil, nil, nil, 0, 0
}

// DownloadBackupFile writes bytes that match no manifest hash, so a restore
// fails its check once the first file lands.
func (f *fakeRemote) DownloadBackupFile(
	_ context.Context,
	_ string,
	_ drive.BackupDownload,
	destination string,
	_ func(int64),
) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	return os.WriteFile(destination, []byte("x"), 0o644)
}

func testClient(t *testing.T) *db.Client {
	t.Helper()
	client, err := db.New(filepath.Join(t.TempDir(), "backup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	return client
}

func testBackup(t *testing.T, client *db.Client, remote Remote) *Backup {
	t.Helper()
	backup := New(Options{Remote: remote, Settings: setting.New(client)})
	backup.UseClient(client)
	return backup
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A restore that meets a storing file waits a moment before it asks again; the
// tests do not need the moment to be a real one.
func init() { restoreStoringWait = time.Millisecond }
