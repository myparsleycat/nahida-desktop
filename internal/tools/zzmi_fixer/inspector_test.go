package zzmifixer

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nahida.live/desktop/internal/db"
	fixinspection "nahida.live/desktop/internal/tools/fix_inspection"
	zzmiengine "nahida.live/desktop/internal/tools/zzmi"
)

func TestZZMIFixInspector(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	appDataDir := t.TempDir()
	client := openToolsTestDB(t)

	service := NewWithOptions(Options{})
	service.UseClient(client)
	useToolsTestAppData(t, service, appDataDir)
	inspections := fixinspection.NewWithOptions(fixinspection.Options{})
	inspections.UseClient(client)
	inspections.Register(NewInspector(service))
	t.Cleanup(func() {
		if err := inspections.Shutdown(); err != nil {
			t.Errorf("shutdown fix inspections: %v", err)
		}
	})
	importer := "ZZMI"
	if err := client.GamePaths.Insert(ctx, db.GamePathRow{
		Game:          "ZZZ",
		ModFolderPath: root,
		Importer:      &importer,
	}); err != nil {
		t.Fatal(err)
	}

	cleanTarget := filepath.Join(root, "CleanMod")
	if err := os.Mkdir(cleanTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(cleanTarget, "mod.ini"),
		[]byte("[TextureOverrideClean]\nhash = aabbccdd\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	res, err := inspections.InspectModForFix(ctx, cleanTarget, "ZZMI")
	if err != nil {
		t.Fatal(err)
	}
	if res.NeedsFix {
		t.Fatalf("expected NeedsFix: false for clean mod, got %+v", res)
	}

	janeTarget := filepath.Join(root, "JaneMod")
	if err := os.Mkdir(janeTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	ini := `[TextureOverrideJane]
hash = 33a09cfe
vb2 = ResourceHairBlend

[ResourceHairBlend]
type = Buffer
stride = 32
filename = hair.buf
`
	if err := os.WriteFile(filepath.Join(janeTarget, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	bufferPath := filepath.Join(janeTarget, "hair.buf")
	buffer := make([]byte, 32)
	binary.LittleEndian.PutUint32(buffer[16:], 26) // Index 26 maps to 4 in Jane rules
	if err := os.WriteFile(bufferPath, buffer, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err = inspections.InspectModForFix(ctx, janeTarget, "ZZMI")
	if err != nil {
		t.Fatal(err)
	}
	if !res.NeedsFix || !slices.Contains(res.Details, "Jane Doe blend remapping required") {
		t.Fatalf("expected NeedsFix: true with Jane Doe remap in details, got %+v", res)
	}

	originalContent, err := os.ReadFile(bufferPath)
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(originalContent[16:]) != 26 {
		t.Fatal("inspection modified the file on disk! Dry-run invariant violated")
	}

	otherTarget := filepath.Join(root, "OtherMod")
	if err := os.Mkdir(otherTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	otherIni := `[TextureOverrideHair]
hash = 12345678
vb2 = ResourceHairBlend

[ResourceHairBlend]
type = Buffer
stride = 32
filename = hair.buf
`
	if err := os.WriteFile(filepath.Join(otherTarget, "mod.ini"), []byte(otherIni), 0o644); err != nil {
		t.Fatal(err)
	}
	otherBuf := make([]byte, 32)
	binary.LittleEndian.PutUint32(otherBuf[16:], 18) // Dialyn remapping candidate
	if err := os.WriteFile(filepath.Join(otherTarget, "hair.buf"), otherBuf, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = inspections.InspectModForFix(ctx, otherTarget, "ZZMI")
	if err != nil {
		t.Fatal(err)
	}
	if res.NeedsFix {
		t.Fatalf("expected NeedsFix: false when ini lacks Jane/Dialyn hashes, got %+v", res)
	}

	dialynTarget := filepath.Join(root, "DialynMod")
	if err := os.Mkdir(dialynTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	dialynIni := `[TextureOverrideCustom]
hash = ff36809b
vb2 = ResourceBlend

[ResourceBlend]
type = Buffer
stride = 32
filename = body.buf
`
	if err := os.WriteFile(filepath.Join(dialynTarget, "mod.ini"), []byte(dialynIni), 0o644); err != nil {
		t.Fatal(err)
	}
	dialynBuf := make([]byte, 32)
	binary.LittleEndian.PutUint32(dialynBuf[16:], 18)
	if err := os.WriteFile(filepath.Join(dialynTarget, "body.buf"), dialynBuf, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = inspections.InspectModForFix(ctx, dialynTarget, "ZZMI")
	if err != nil {
		t.Fatal(err)
	}
	if !res.NeedsFix || !slices.Contains(res.Details, "Dialyn blend remapping required") {
		t.Fatalf("expected NeedsFix: true with Dialyn remap in details, got %+v", res)
	}

	legacyJaneTarget := filepath.Join(root, "LegacyJaneMod")
	if err := os.Mkdir(legacyJaneTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyJaneIni := `[TextureOverrideHair]
hash = e7a3b7dc
vb2 = ResourceHairBlend

[ResourceHairBlend]
type = Buffer
stride = 32
filename = hair.buf
`
	if err := os.WriteFile(filepath.Join(legacyJaneTarget, "mod.ini"), []byte(legacyJaneIni), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyBuf := make([]byte, 32)
	binary.LittleEndian.PutUint32(legacyBuf[16:], 26)
	if err := os.WriteFile(filepath.Join(legacyJaneTarget, "hair.buf"), legacyBuf, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = inspections.InspectModForFix(ctx, legacyJaneTarget, "ZZMI")
	if err != nil {
		t.Fatal(err)
	}
	// Since v2.4.0 the upstream rules mark this hash unfixable instead of moving it to the Jane hash.
	if !res.NeedsFix || slices.Contains(res.Details, "Jane Doe blend remapping required") {
		t.Fatalf("expected an outdated-hash fix without Jane remap for legacy hash, got %+v", res)
	}

	pack := testZZMIRulePack()
	data, err := zzmiengine.EncodePack(pack)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.zzmiStorePack(data, pack); err != nil {
		t.Fatal(err)
	}

	hashTarget := filepath.Join(root, "OutdatedHashMod")
	if err := os.Mkdir(hashTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	hashINI := []byte("[TextureOverrideOld]\nhash = fedcba98\n")
	if err := os.WriteFile(filepath.Join(hashTarget, "mod.ini"), hashINI, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = inspections.InspectModForFix(ctx, hashTarget, "ZZMI")
	if err != nil {
		t.Fatal(err)
	}
	if !res.NeedsFix || res.ActionTool != "hash" {
		t.Fatalf("expected NeedsFix: true with ActionTool: 'hash', got %+v", res)
	}
}
