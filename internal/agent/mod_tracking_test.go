package agent

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/mod/metadata"
	"nahida.live/desktop/internal/platform"
)

func setupModTrackingFixture(t *testing.T) (*Service, *db.Client, string) {
	t.Helper()
	ctx := t.Context()
	base := t.TempDir()
	client, err := db.New(filepath.Join(base, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	modsRoot := filepath.Join(base, "Mods")
	if err := os.MkdirAll(modsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := client.GamePaths.Insert(ctx, db.GamePathRow{Game: "Game", ModFolderPath: modsRoot}); err != nil {
		t.Fatal(err)
	}
	service := New(Options{})
	t.Cleanup(func() { _ = service.ServiceShutdown() })
	if err := service.UseClient(ctx, client); err != nil {
		t.Fatal(err)
	}
	return service, client, modsRoot
}

func TestModTrackingPreservesMetadataAndTracksToggleRenameAndMove(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, client, modsRoot := setupModTrackingFixture(t)

	charDir := filepath.Join(modsRoot, "Furina")
	modDir := filepath.Join(charDir, "CoolMod")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := metadata.Write(modDir, []byte(`{"preview":"shot.png"}`)); err != nil {
		t.Fatal(err)
	}

	first, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: modDir, ModName: "CoolMod"})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if first.Scope.ModID == "" {
		t.Fatal("OpenSession did not assign a mod tracking ID")
	}
	if preview, err := metadata.ReadKey(modDir, "preview"); err != nil || string(preview) != `"shot.png"` {
		t.Fatalf("preview metadata = %s, %v; want preserved shot.png", preview, err)
	}
	if storedID, err := readModTrackingID(ctx, modDir); err != nil || storedID != first.Scope.ModID {
		t.Fatalf("stored agentModId = %q, %v; want %q", storedID, err, first.Scope.ModID)
	}

	second, err := service.CreateSession(ctx, AgentScope{Type: "mod", ModPath: modDir, ModName: "CoolMod"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if second.Scope.ModID != first.Scope.ModID {
		t.Fatalf("second session ModID = %q, want %q", second.Scope.ModID, first.Scope.ModID)
	}
	initialSnapshot, err := service.GetSession(ctx, first.ID)
	if err != nil || len(initialSnapshot.Roots) == 0 {
		t.Fatalf("initial GetSession = %#v, %v", initialSnapshot, err)
	}
	initialRootID := initialSnapshot.Roots[0].ID

	// Toggle off: CoolMod -> DISABLED CoolMod.
	disabledDir := filepath.Join(charDir, "DISABLED CoolMod")
	if err := os.Rename(modDir, disabledDir); err != nil {
		t.Fatal(err)
	}
	opened, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: disabledDir, ModName: "CoolMod"})
	if err != nil {
		t.Fatalf("OpenSession after toggle: %v", err)
	}
	if opened.ID != second.ID {
		t.Fatalf("OpenSession after toggle = %q, want latest session %q", opened.ID, second.ID)
	}
	canonicalDisabled, err := canonicalExistingDir(disabledDir)
	if err != nil {
		t.Fatal(err)
	}
	if !platform.SamePathFold(opened.Scope.ModPath, canonicalDisabled) {
		t.Fatalf("opened ModPath = %q, want %q", opened.Scope.ModPath, canonicalDisabled)
	}
	firstRow, err := client.AgentSessions.Get(ctx, first.ID)
	if err != nil || firstRow == nil || firstRow.ModPath == nil ||
		!platform.SamePathFold(*firstRow.ModPath, canonicalDisabled) {
		t.Fatalf("sibling session ModPath was not updated: %#v, %v", firstRow, err)
	}

	// Toggle to underscore style: DISABLED CoolMod -> DISABLED_CoolMod.
	underscoreDir := filepath.Join(charDir, "DISABLED_CoolMod")
	if err := os.Rename(disabledDir, underscoreDir); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSession(ctx, first.ID)
	if err != nil {
		t.Fatalf("GetSession after underscore toggle: %v", err)
	}
	if snapshot.UnavailableReason != "" {
		t.Fatalf("UnavailableReason = %q, want empty", snapshot.UnavailableReason)
	}
	canonicalUnderscore, err := canonicalExistingDir(underscoreDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Roots) == 0 || !platform.SamePathFold(snapshot.Roots[0].Path, canonicalUnderscore) {
		t.Fatalf("relocated roots = %#v, want %q", snapshot.Roots, canonicalUnderscore)
	}
	if snapshot.Roots[0].ID != initialRootID {
		t.Fatalf("root ID changed across toggle: got %q, want %q", snapshot.Roots[0].ID, initialRootID)
	}

	// Rename folder and verify display name updates.
	renamedDir := filepath.Join(charDir, "BetterMod")
	if err := os.Rename(underscoreDir, renamedDir); err != nil {
		t.Fatal(err)
	}
	snapshot, err = service.GetSession(ctx, first.ID)
	if err != nil || snapshot.UnavailableReason != "" || snapshot.Summary.Scope.ModName != "BetterMod" {
		t.Fatalf("GetSession after rename = %#v, %v", snapshot.Summary, err)
	}

	// Move to another character folder and toggle the parent character folder.
	otherCharDir := filepath.Join(modsRoot, "DISABLED OtherChar")
	if err := os.MkdirAll(otherCharDir, 0o755); err != nil {
		t.Fatal(err)
	}
	movedDir := filepath.Join(otherCharDir, "BetterMod")
	if err := os.Rename(renamedDir, movedDir); err != nil {
		t.Fatal(err)
	}
	snapshot, err = service.GetSession(ctx, first.ID)
	if err != nil || snapshot.UnavailableReason != "" {
		t.Fatalf("GetSession after cross-folder move = %q, %v", snapshot.UnavailableReason, err)
	}
	canonicalMoved, err := canonicalExistingDir(movedDir)
	if err != nil {
		t.Fatal(err)
	}
	if !platform.SamePathFold(snapshot.Summary.Scope.ModPath, canonicalMoved) {
		t.Fatalf("moved ModPath = %q, want %q", snapshot.Summary.Scope.ModPath, canonicalMoved)
	}

	// Creating a new chat from a stale UI scope carrying ModID still resolves the relocated folder.
	third, err := service.CreateSession(ctx, AgentScope{
		Type:    "mod",
		ModID:   first.Scope.ModID,
		ModPath: modDir,
		ModName: "CoolMod",
	})
	if err != nil {
		t.Fatalf("CreateSession from stale ModPath with ModID: %v", err)
	}
	if third.Scope.ModID != first.Scope.ModID || !platform.SamePathFold(third.Scope.ModPath, canonicalMoved) {
		t.Fatalf("third session scope = %#v, want ModID %q at %q", third.Scope, first.Scope.ModID, canonicalMoved)
	}
}

func TestModTrackingPendingApprovalSurvivesToggle(t *testing.T) {
	t.Parallel()
	t.Run("tracked", func(t *testing.T) { testModTrackingPendingApproval(t, false) })
	t.Run("upgrade", func(t *testing.T) { testModTrackingPendingApproval(t, true) })
}

func testModTrackingPendingApproval(t *testing.T, legacy bool) {
	t.Helper()
	t.Parallel()
	ctx := t.Context()
	service, client, modsRoot := setupModTrackingFixture(t)

	modDir := filepath.Join(modsRoot, "Char", "ApprovalMod")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(modDir, "obsolete.ini")
	if err := os.WriteFile(targetFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	sessionID := "legacy"
	canonical, err := canonicalExistingDir(modDir)
	if err != nil {
		t.Fatal(err)
	}
	modName := "ApprovalMod"
	approvalRoot := rootID(modName, canonical)
	if legacy {
		if err := client.AgentSessions.Insert(ctx, db.AgentSessionRow{
			ID: sessionID, ScopeType: "mod", ModPath: &canonical, ModName: &modName, CreatedAt: "1", UpdatedAt: "1",
		}); err != nil {
			t.Fatal(err)
		}
	} else {
		session, err := service.CreateSession(ctx, AgentScope{Type: "mod", ModPath: modDir, ModName: modName})
		if err != nil {
			t.Fatal(err)
		}
		sessionID = session.ID
		snapshot, err := service.GetSession(ctx, sessionID)
		if err != nil || len(snapshot.Roots) == 0 {
			t.Fatalf("GetSession = %#v, %v", snapshot, err)
		}
		approvalRoot = snapshot.Roots[0].ID
	}
	args, err := json.Marshal(map[string]any{
		"rootId":     approvalRoot,
		"operations": []PatchOperation{{Type: "delete", Path: "obsolete.ini"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	approval := db.AgentApprovalRow{
		ID:         "approval-1",
		SessionID:  sessionID,
		TurnID:     "turn-1",
		ToolCallID: "call-1",
		ActionID:   "sandbox.apply_patch",
		Arguments:  string(args),
		Summary:    "Delete obsolete.ini",
		Target:     "obsolete.ini",
		Impact:     "Deletes a file",
		Status:     "pending",
		CreatedAt:  "1",
	}
	if err := client.AgentApprovals.Insert(ctx, approval); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AgentEvents.Append(ctx, db.AgentEventRow{
		SessionID: sessionID, TurnID: "turn-1", EventType: "tool/start",
		Payload: `{"id":"call-1","name":"apply_patch","arguments":{}}`, CreatedAt: "1",
	}); err != nil {
		t.Fatal(err)
	}
	approvalPayload, err := json.Marshal(agentApproval(approval))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AgentEvents.Append(ctx, db.AgentEventRow{
		SessionID: sessionID, TurnID: "turn-1", EventType: "approval/requested",
		Payload: string(approvalPayload), CreatedAt: "2",
	}); err != nil {
		t.Fatal(err)
	}

	if legacy {
		if err := service.UseClient(ctx, client); err != nil {
			t.Fatal(err)
		}
	}

	// Toggle the mod while the approval is pending.
	disabledDir := filepath.Join(modsRoot, "Char", "DISABLED ApprovalMod")
	if err := os.Rename(modDir, disabledDir); err != nil {
		t.Fatal(err)
	}

	if err := service.ApproveAction(ctx, approval.ID); err != nil {
		t.Fatalf("ApproveAction after toggle: %v", err)
	}
	storedApproval, err := client.AgentApprovals.Get(ctx, approval.ID)
	if err != nil || storedApproval == nil || storedApproval.Status != "completed" {
		t.Fatalf("approval after toggle = %#v, %v", storedApproval, err)
	}
	if _, err := os.Stat(filepath.Join(disabledDir, "obsolete.ini")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("approved deletion did not remove toggled mod file: %v", err)
	}
}

func TestModTrackingCloneProtectionAndReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, _, modsRoot := setupModTrackingFixture(t)

	charDir := filepath.Join(modsRoot, "Char")
	originalDir := filepath.Join(charDir, "Hero")
	if err := os.MkdirAll(originalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	originalSession, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: originalDir, ModName: "Hero"})
	if err != nil {
		t.Fatal(err)
	}
	originalMeta, err := metadata.Read(originalDir)
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: direct Explorer copy alongside the live original must not hijack the session.
	copyDir := filepath.Join(charDir, "Hero - Copy")
	if err := os.MkdirAll(copyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := metadata.Write(copyDir, originalMeta); err != nil {
		t.Fatal(err)
	}
	copySession, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: copyDir, ModName: "Hero - Copy"})
	if err != nil {
		t.Fatalf("OpenSession on copy: %v", err)
	}
	if copySession.ID == originalSession.ID || copySession.Scope.ModID == originalSession.Scope.ModID {
		t.Fatalf("copy hijacked original session: copy=%#v original=%#v", copySession, originalSession)
	}

	// Case 2: derived-mod copy created while original was disabled must not hijack the session.
	disabledOriginal := filepath.Join(charDir, "DISABLED Hero")
	if err := os.Rename(originalDir, disabledOriginal); err != nil {
		t.Fatal(err)
	}
	otherCopy := filepath.Join(modsRoot, "Other", "Hero")
	if err := os.MkdirAll(otherCopy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := metadata.Write(otherCopy, originalMeta); err != nil {
		t.Fatal(err)
	}
	otherSession, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: otherCopy})
	if err != nil || otherSession.Scope.ModID == originalSession.Scope.ModID {
		t.Errorf("same-name copy of disabled mod = %#v, %v", otherSession, err)
	}
	derivedDir := filepath.Join(charDir, "Hero (ComputeAnim)")
	if err := os.MkdirAll(derivedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := metadata.Write(derivedDir, originalMeta); err != nil {
		t.Fatal(err)
	}
	derivedSession, err := service.OpenSession(ctx, AgentScope{
		Type: "mod", ModPath: derivedDir, ModName: "Hero (ComputeAnim)",
	})
	if err != nil {
		t.Fatalf("OpenSession on derived mod: %v", err)
	}
	if derivedSession.ID == originalSession.ID || derivedSession.Scope.ModID == originalSession.Scope.ModID {
		t.Fatalf("derived mod hijacked original session: derived=%#v original=%#v", derivedSession, originalSession)
	}

	// Case 3: a different mod installed at the original path must not steal the disabled original's session.
	replacementDir := filepath.Join(charDir, "Hero")
	if err := os.MkdirAll(replacementDir, 0o755); err != nil {
		t.Fatal(err)
	}
	replacementSession, err := service.OpenSession(ctx, AgentScope{
		Type: "mod", ModPath: replacementDir, ModName: "Hero",
	})
	if err != nil {
		t.Fatalf("OpenSession on replacement mod: %v", err)
	}
	if replacementSession.ID == originalSession.ID || replacementSession.Scope.ModID == originalSession.Scope.ModID {
		t.Fatalf("replacement mod hijacked original session: replacement=%#v original=%#v",
			replacementSession, originalSession)
	}
	newChat, err := service.CreateSession(ctx, originalSession.Scope)
	if err != nil || newChat.Scope.ModID != originalSession.Scope.ModID ||
		!samePhysicalDir(newChat.Scope.ModPath, disabledOriginal) {
		t.Errorf("new chat from stale scope = %#v, %v", newChat, err)
	}

	// Opening the original session from the sidebar still tracks DISABLED Hero, not the replacement.
	snapshot, err := service.GetSession(ctx, originalSession.ID)
	if err != nil || snapshot.UnavailableReason != "" {
		t.Fatalf("original GetSession = %q, %v", snapshot.UnavailableReason, err)
	}
	canonicalDisabled, err := canonicalExistingDir(disabledOriginal)
	if err != nil {
		t.Fatal(err)
	}
	if !platform.SamePathFold(snapshot.Summary.Scope.ModPath, canonicalDisabled) {
		t.Fatalf("original session tracked %q, want %q", snapshot.Summary.Scope.ModPath, canonicalDisabled)
	}
}

func TestModTrackingMovedOriginalWithCopies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, _, root := setupModTrackingFixture(t)
	original := filepath.Join(root, "A", "Hero")
	if err := os.MkdirAll(original, 0o755); err != nil {
		t.Fatal(err)
	}
	session, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: original})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := metadata.Read(original)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(root, "A", "Hero - Copy"), filepath.Join(root, "B", "Hero")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := metadata.Write(dir, raw); err != nil {
			t.Fatal(err)
		}
	}
	moved := filepath.Join(root, "C", "Hero")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSession(ctx, session.ID)
	if err != nil || len(snapshot.Roots) == 0 || !samePhysicalDir(snapshot.Roots[0].Path, moved) {
		t.Fatalf("relocated roots = %#v, %v; want original at %s", snapshot.Roots, err, moved)
	}
}

func TestModTrackingMissingOriginalDoesNotClaimReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, _, root := setupModTrackingFixture(t)
	dir := filepath.Join(root, "Hero")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	session, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(filepath.Dir(root), "offline")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSession(ctx, session.ID)
	if err != nil || snapshot.UnavailableReason == "" || len(snapshot.Roots) != 0 {
		t.Errorf(
			"missing original: roots = %#v, reason = %q, err = %v",
			snapshot.Roots,
			snapshot.UnavailableReason,
			err,
		)
	}
	if _, err := service.CreateSession(ctx, session.Scope); err == nil {
		t.Error("created chat in a replacement folder from a tracked scope")
	}
	if _, err := metadata.Read(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected metadata on replacement: %v", err)
	}
}

func TestModTrackingConcurrentCreation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, _, root := setupModTrackingFixture(t)
	dir := filepath.Join(root, "Hero")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var ids [8]string
	var workers sync.WaitGroup
	start := make(chan struct{})
	for i := range ids {
		workers.Go(func() {
			<-start
			session, err := service.CreateSession(ctx, AgentScope{Type: "mod", ModPath: dir})
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = session.Scope.ModID
		})
	}
	close(start)
	workers.Wait()
	stored, err := readModTrackingID(ctx, dir)
	if err != nil || stored == "" {
		t.Fatalf("stored tracking ID = %q, %v", stored, err)
	}
	for _, id := range ids {
		if id != stored {
			t.Fatalf("session's mod ID %q differs from stored mod ID %q", id, stored)
		}
	}
}

func TestModTrackingStartupBackfillAndCorruptMetadataFallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	client, err := db.New(filepath.Join(base, "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	modsRoot := filepath.Join(base, "Mods")
	legacyDir := filepath.Join(modsRoot, "Char", "LegacyMod")
	corruptDir := filepath.Join(modsRoot, "Char", "CorruptMod")
	for _, dir := range []string{legacyDir, corruptDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(corruptDir, metadata.FileName), []byte(`[1]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := client.GamePaths.Insert(ctx, db.GamePathRow{Game: "Game", ModFolderPath: modsRoot}); err != nil {
		t.Fatal(err)
	}
	canonicalLegacy, err := canonicalExistingDir(legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	legacyName := "LegacyMod"
	if err := client.AgentSessions.Insert(ctx, db.AgentSessionRow{
		ID:        "legacy-session",
		ScopeType: "mod",
		ModPath:   &canonicalLegacy,
		ModName:   &legacyName,
		Title:     "Legacy chat",
		CreatedAt: "1",
		UpdatedAt: "1",
	}); err != nil {
		t.Fatal(err)
	}

	service := New(Options{})
	if err := service.UseClient(ctx, client); err != nil {
		t.Fatal(err)
	}

	// Startup backfill must have tagged LegacyMod so toggling before opening Agent still tracks it.
	backfilledID, err := readModTrackingID(ctx, legacyDir)
	if err != nil || backfilledID == "" {
		t.Fatalf("backfilled agentModId = %q, %v", backfilledID, err)
	}
	disabledLegacy := filepath.Join(modsRoot, "Char", "DISABLED LegacyMod")
	if err := os.Rename(legacyDir, disabledLegacy); err != nil {
		t.Fatal(err)
	}
	opened, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: disabledLegacy, ModName: "LegacyMod"})
	if err != nil || opened.ID != "legacy-session" {
		t.Fatalf("OpenSession after legacy backfill toggle = %#v, %v; want legacy-session", opened, err)
	}

	// Corrupt nhd.json must not block opening a session and must remain untouched.
	corruptSession, err := service.OpenSession(ctx, AgentScope{
		Type: "mod", ModPath: corruptDir, ModName: "CorruptMod",
	})
	if err != nil {
		t.Fatalf("OpenSession with corrupt nhd.json: %v", err)
	}
	if corruptSession.Scope.ModID != "" {
		t.Fatalf("corrupt nhd.json session ModID = %q, want empty", corruptSession.Scope.ModID)
	}
	raw, err := os.ReadFile(filepath.Join(corruptDir, metadata.FileName))
	if err != nil || string(raw) != `[1]` {
		t.Fatalf("corrupt nhd.json was modified: %q, %v", raw, err)
	}
}

func TestModTrackingToggledJunction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, _, modsRoot := setupModTrackingFixture(t)

	externalTarget := t.TempDir()
	charDir := filepath.Join(modsRoot, "Char")
	if err := os.MkdirAll(charDir, 0o755); err != nil {
		t.Fatal(err)
	}
	junctionDir := filepath.Join(charDir, "LinkedMod")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", junctionDir, externalTarget).
		CombinedOutput(); err != nil {
		t.Skipf("filesystem cannot create a junction: %v (%s)", err, output)
	}

	session, err := service.OpenSession(ctx, AgentScope{Type: "mod", ModPath: junctionDir, ModName: "LinkedMod"})
	if err != nil {
		t.Fatalf("OpenSession on junction: %v", err)
	}
	disabledJunction := filepath.Join(charDir, "DISABLED LinkedMod")
	if err := os.Rename(junctionDir, disabledJunction); err != nil {
		t.Fatal(err)
	}

	snapshot, err := service.GetSession(ctx, session.ID)
	if err != nil || snapshot.UnavailableReason != "" {
		t.Fatalf("GetSession on toggled junction = %q, %v", snapshot.UnavailableReason, err)
	}
	if len(snapshot.Roots) == 0 || !samePhysicalDir(snapshot.Roots[0].Path, externalTarget) {
		t.Fatalf("toggled junction roots = %#v, want target %q", snapshot.Roots, externalTarget)
	}
	sandbox, err := NewSandbox(snapshot.Roots)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sandbox.Close() })
	resolved, err := sandbox.Writable().ResolveExisting(snapshot.Roots[0].ID, ".")
	if err != nil {
		t.Fatalf("toggled junction is not writable: %v", err)
	}
	if !samePhysicalDir(resolved, externalTarget) {
		t.Fatalf("resolved toggled junction = %q, want physical target %q", resolved, externalTarget)
	}
}
