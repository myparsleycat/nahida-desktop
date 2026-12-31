package zzmi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEmbeddedPack(t *testing.T) {
	t.Parallel()
	loaded, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	pack := loaded.rules
	if pack.SchemaVersion != 2 {
		t.Fatalf("unexpected embedded schema: %d", pack.SchemaVersion)
	}
	if pack.UpstreamTag != EmbeddedTag || pack.CommitSHA != EmbeddedCommit ||
		pack.ReleasePublishedAt != EmbeddedPublished {
		t.Fatalf("unexpected embedded identity: %s %s %s", pack.UpstreamTag, pack.CommitSHA, pack.ReleasePublishedAt)
	}
	if len(pack.HashCommands) != 5924 {
		t.Fatalf("expected 5924 hashes, got %d", len(pack.HashCommands))
	}
	if pack.Jane.Mapping[26] != 4 || pack.Jane.Secondary[4] != 0 || pack.Dialyn.Mapping[18] != 20 {
		t.Fatal("embedded remapper mappings are incomplete")
	}
}

func TestParseCharacterModuleRejectsExecutablePython(t *testing.T) {
	t.Parallel()
	_, err := ParseCharacterModule([]byte(`
def get_hash_commands(log, **kwargs):
    return {'12345678': [(log, (danger(),))]}
`))
	if err == nil || !strings.Contains(err.Error(), "expected") && !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("expected executable expression rejection, got %v", err)
	}
}

func TestParseCharacterModuleSupportsAdjacentStrings(t *testing.T) {
	t.Parallel()
	commands, err := ParseCharacterModule([]byte(`
def get_hash_commands(log, **kwargs):
    return {'12345678': [(log, ('hello ' 'world',))]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := commands["12345678"][0].Args[0]; got != "hello world" {
		t.Fatalf("unexpected adjacent string result: %v", got)
	}
}

func TestParseRemapperDistinguishesGroupingFromSequences(t *testing.T) {
	t.Parallel()
	values, err := ParseRemapper([]byte(`
GROUPED = ('value')
SINGLE = ('value',)
EMPTY = ()
LIST = ['value']
NESTED = (('12345678', 'abcdef00'),)
`), "GROUPED", "SINGLE", "EMPTY", "LIST", "NESTED")
	if err != nil {
		t.Fatal(err)
	}
	if values["GROUPED"] != "value" {
		t.Errorf("grouped value = %#v", values["GROUPED"])
	}
	for _, name := range []string{"SINGLE", "LIST"} {
		if got, ok := values[name].([]any); !ok || len(got) != 1 || got[0] != "value" {
			t.Errorf("%s = %#v, want one-element sequence", name, values[name])
		}
	}
	if got, ok := values["EMPTY"].([]any); !ok || len(got) != 0 {
		t.Errorf("empty tuple = %#v", values["EMPTY"])
	}
	if err := validateCommand(Command{
		Op: "multiply_section_if_missing", Args: []any{values["NESTED"], "Texture"},
	}); err == nil {
		t.Error("accepted a nested list of equivalent hashes")
	}
}

func TestCompileZipVerifiesGitBlob(t *testing.T) {
	t.Parallel()
	module := []byte(`
def get_hash_commands(multiply_section_if_missing, **kwargs):
    return {'12345678': [(multiply_section_if_missing, ((("abcdef00", "abcdef01")), 'Texture'))]}
`)
	files := map[string][]byte{
		"repo/Source Codes/Assets/PlayerCharacterPYData/Test.py": module,
		"repo/Source Codes/Jane.remapper.py":                     testJaneSource,
		"repo/Source Codes/Dialyn.remapper.py":                   testDialynSource,
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	expected := map[string]string{}
	for name, data := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
		expected[strings.TrimPrefix(name, "repo/")] = gitBlobSHA(data)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	pack, err := CompileZip(
		bytes.NewReader(buffer.Bytes()),
		int64(buffer.Len()),
		"tag",
		strings.Repeat("a", 40),
		"",
		expected,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(pack.HashCommands) != 1 {
		t.Fatalf("unexpected hash count: %d", len(pack.HashCommands))
	}
	hashes, err := hashArgs(pack.HashCommands["12345678"][0].Args, 0)
	if err != nil || len(hashes) != 2 || hashes[0] != "abcdef00" || hashes[1] != "abcdef01" {
		t.Fatalf("equivalent hashes = %v, err = %v", hashes, err)
	}
	expected["Source Codes/Assets/PlayerCharacterPYData/Missing.py"] = gitBlobSHA(module)
	if _, err := CompileZip(
		bytes.NewReader(buffer.Bytes()),
		int64(buffer.Len()),
		"tag",
		strings.Repeat("a", 40),
		"",
		expected,
	); err == nil ||
		!strings.Contains(err.Error(), "is missing") {
		t.Fatalf("expected missing rule rejection, got %v", err)
	}
	delete(expected, "Source Codes/Assets/PlayerCharacterPYData/Missing.py")
	expected["Source Codes/Jane.remapper.py"] = strings.Repeat("0", 40)
	if _, err := CompileZip(
		bytes.NewReader(buffer.Bytes()),
		int64(buffer.Len()),
		"tag",
		strings.Repeat("a", 40),
		"",
		expected,
	); err == nil {
		t.Fatal("expected blob mismatch rejection")
	}
}

var (
	testJaneSource = []byte(`
HAIR_MAPPINGS={26:4}
HAND_MAPPINGS={4:0}
POSITION_TO_BLEND={'33a09cfe':'e42171df','82e7c056':'d06a9206'}
STRIDE=32
`)
	testDialynSource = []byte(`
BLEND_MAPPING={18:20}
POSITION_TO_BLEND={'ff36809b':'3d7e53cf'}
STRIDE=32
VALID_BLEND_HASHES={'3d7e53cf'}
`)
)

// Expected values come from the upstream v2.4.0 loader run on the same two modules.
func TestCompileFilesKeepsFixCheckOnBaseModule(t *testing.T) {
	t.Parallel()
	base := []byte(`
def get_hash_commands(log, update_hash, transfer_indexed_sections, **kwargs):
    return {
        'aaaaaaa1': [
            (transfer_indexed_sections, {'src_indices': ('0', '10'), 'trg_indices': ('0', '12'),
                                         'trg_counts': ('12', '30'), 'fix': True}),
            (update_hash, ('bbbbbbb1',)),
        ],
        'bbbbbbb1': [(log, ('base',))],
    }
`)
	skin := []byte(`
def get_hash_commands(log, add_section_if_missing, **kwargs):
    return {
        'bbbbbbb1': [(log, ('skin',))],
        'eeeeeee1': [(add_section_if_missing, ('bbbbbbb1', 'BaseSkin.Hair.IB', 'match_priority = 0
'))],
    }
`)
	pack, err := compileFiles(map[string][]byte{
		"Source Codes/Assets/PlayerCharacterPYData/Base.py":     base,
		"Source Codes/Assets/PlayerCharacterPYData/BaseSkin.py": skin,
		"Source Codes/Jane.remapper.py":                         testJaneSource,
		"Source Codes/Dialyn.remapper.py":                       testDialynSource,
	}, "tag", strings.Repeat("a", 40), "")
	if err != nil {
		t.Fatal(err)
	}

	commands := pack.HashCommands["bbbbbbb1"]
	if len(commands) != 2 || commands[0].Op != "log" || commands[0].Args[0] != "base" ||
		commands[1].Op != "check_indexed_sections" || commands[1].Kwargs["fix"] != true ||
		commands[1].Kwargs["trg_counts"] == nil {
		t.Fatalf("bbbbbbb1 commands = %+v", commands)
	}
	anchor, ok := pack.Variants["bbbbbbb1"]
	if !ok || !slices.Equal(anchor.Titles, []string{"BaseSkin.Hair.IB"}) ||
		!slices.Equal(pack.VariantGroups[anchor.Group], []string{"eeeeeee1"}) {
		t.Fatalf("variant anchor = %+v, groups = %v", anchor, pack.VariantGroups)
	}
}

func TestRunJaneRemapProducesBufferChange(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ini := `[TextureOverrideJane]
hash = 33a09cfe
vb2 = ResourceHairBlend

[ResourceHairBlend]
type = Buffer
stride = 32
filename = hair.buf
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 32)
	binary.LittleEndian.PutUint32(buffer[16:], 26)
	if err := os.WriteFile(filepath.Join(dir, "hair.buf"), buffer, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolJane, pack, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChangedBUF != 1 || len(result.Changes) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := binary.LittleEndian.Uint32(result.Changes[0].Data[16:]); got != 4 {
		t.Fatalf("expected mapped index 4, got %d", got)
	}
	original, err := os.ReadFile(filepath.Join(dir, "hair.buf"))
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(original[16:]) != 26 {
		t.Fatal("engine wrote the source buffer directly")
	}
}

func TestRunHashFixProducesINIChangeWithoutWritingSource(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	var oldHash string
	var update Command
	for hash, commands := range pack.rules.HashCommands {
		for _, command := range commands {
			if command.Op == "update_hash" {
				oldHash = hash
				update = command
				break
			}
		}
		if oldHash != "" {
			break
		}
	}
	if oldHash == "" {
		t.Fatal("embedded rules contain no update_hash command")
	}
	rules := *pack.rules
	rules.HashCommands = map[string][]Command{oldHash: {update}}
	newHash := update.Args[0].(string)
	dir := t.TempDir()
	original := []byte("[TextureOverrideTest]\r\nhash = " + oldHash + "\r\n")
	path := filepath.Join(dir, "mod.ini")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolHash, validateRulesForTest(t, &rules), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChangedINI != 1 || len(result.Changes) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if !bytes.Contains(result.Changes[0].Data, []byte("hash = "+newHash+"\r\n")) {
		t.Fatalf("updated INI does not contain %s: %q", newHash, result.Changes[0].Data)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(current, original) {
		t.Fatal("engine wrote the source INI directly")
	}
}

func TestRunDialynRemapProducesBufferChange(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	var source, mapped uint32
	for candidate, replacement := range pack.rules.Dialyn.Mapping {
		if candidate != replacement {
			source, mapped = candidate, replacement
			break
		}
	}
	if source == mapped {
		t.Fatal("embedded Dialyn rules contain no effective mapping")
	}
	dir := t.TempDir()
	ini := `[TextureOverrideDialyn]
hash = ` + pack.rules.Dialyn.ValidHashes[0] + `
vb2 = ResourceDialynBlend

[ResourceDialynBlend] ; index remap
type = Buffer
stride = 32
filename = dialyn.buf
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 32)
	binary.LittleEndian.PutUint32(buffer[16:], source)
	if err := os.WriteFile(filepath.Join(dir, "dialyn.buf"), buffer, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolDialyn, pack, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChangedBUF != 1 || len(result.Changes) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := binary.LittleEndian.Uint32(result.Changes[0].Data[16:]); got != mapped {
		t.Fatalf("expected mapped index %d, got %d", mapped, got)
	}
}

func TestRunDialynFallbackRemapsUnknownHashResource(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ini := `[TextureOverrideUnknown]
hash = 12345678
vb2 = resourceGenericBlend

[ResourceGenericBlend]
type = Buffer
stride = 32
filename = generic.buf
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 32)
	binary.LittleEndian.PutUint32(buffer[16:], 18)
	if err := os.WriteFile(filepath.Join(dir, "generic.buf"), buffer, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolDialyn, pack, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChangedBUF != 1 || binary.LittleEndian.Uint32(result.Changes[0].Data[16:]) != 20 {
		t.Fatalf("Dialyn fallback did not remap the buffer: %+v", result)
	}
}

func TestRunRemapsSharedBufferOnlyOnce(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		folder := filepath.Join(dir, name)
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		ini := `[TextureOverrideDialyn]
hash = 3d7e53cf
vb2 = ResourceSharedBlend

[ResourceSharedBlend]
type = Buffer
stride = 32
filename = ../shared.buf
`
		if err := os.WriteFile(filepath.Join(folder, "mod.ini"), []byte(ini), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	buffer := make([]byte, 32)
	binary.LittleEndian.PutUint32(buffer[16:], 18)
	if err := os.WriteFile(filepath.Join(dir, "shared.buf"), buffer, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolDialyn, pack, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChangedBUF != 1 || len(result.Changes) != 1 {
		t.Fatalf("unexpected shared-buffer result: %+v", result)
	}
	if got := binary.LittleEndian.Uint32(result.Changes[0].Data[16:]); got != 20 {
		t.Fatalf("shared buffer was remapped more than once: got %d", got)
	}
}

func TestRunDiscardsBufferChangesWhenINIProcessingFails(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	const hash = "12345678"
	rules := *pack.rules
	rules.HashCommands = map[string][]Command{
		hash: {
			{Op: "update_buffer_blend_indices", Args: []any{hash, []any{int64(18)}, []any{int64(20)}}},
			{Op: "zzz_13_remap_texcoord", Args: []any{"broken-after-buffer-change", []any{"4B", "2e"}, []any{"4f"}}},
		},
	}
	dir := t.TempDir()
	ini := `[TextureOverrideTest]
hash = 12345678
vb2 = ResourceBlend
vb1 = ResourceMissing

[ResourceBlend]
type = Buffer
stride = 32
filename = blend.buf
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 32)
	binary.LittleEndian.PutUint32(buffer[16:], 18)
	if err := os.WriteFile(filepath.Join(dir, "blend.buf"), buffer, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolHash, validateRulesForTest(t, &rules), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedFiles != 1 || result.ChangedBUF != 0 || len(result.Changes) != 0 {
		t.Fatalf("failed INI leaked staged buffer changes: %+v", result)
	}
}

func TestRunWarnsOnPartialBlendVertex(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	const hash = "12345678"
	rules := *pack.rules
	rules.HashCommands = map[string][]Command{
		hash: {{Op: "update_buffer_blend_indices", Args: []any{hash, []any{int64(18)}, []any{int64(20)}}}},
	}
	dir := t.TempDir()
	ini := `[TextureOverrideTest]
hash = 12345678
vb2 = ResourceBlend

[ResourceBlend]
type = Buffer
stride = 48
filename = blend.buf
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 48)
	binary.LittleEndian.PutUint32(buffer[16:], 18)
	if err := os.WriteFile(filepath.Join(dir, "blend.buf"), buffer, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolHash, validateRulesForTest(t, &rules), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedFiles != 0 || len(result.Changes) != 0 ||
		!strings.Contains(strings.Join(result.Warnings, "\n"), "32 byte blend stride") {
		t.Fatalf("expected a blend stride warning with no edits: %+v", result)
	}
}

func TestRunRerunLeavesConvertedBuffersAlone(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	rules := *pack.rules
	rules.HashCommands = map[string][]Command{
		"11111111": {
			{Op: "update_hash", Args: []any{"22222222"}},
			{Op: "zzz_12_shrink_texcoord_color", Args: []any{"test"}},
			{Op: "update_buffer_blend_indices", Args: []any{"22222222", []any{int64(18)}, []any{int64(20)}}},
		},
	}
	dir := t.TempDir()
	ini := `[TextureOverrideTest]
hash = 11111111
vb1 = ResourceTexcoord
vb2 = ResourceBlend

[ResourceTexcoord]
type = Buffer
stride = 32
filename = texcoord.buf

[ResourceBlend]
type = Buffer
stride = 32
filename = blend.buf
`
	texcoord := make([]byte, 3*32)
	for offset := 0; offset < len(texcoord); offset += 32 {
		for i := range 4 {
			binary.LittleEndian.PutUint32(texcoord[offset+4*i:], math.Float32bits(0.5))
		}
	}
	blend := make([]byte, 32)
	binary.LittleEndian.PutUint32(blend[16:], 18)
	for name, data := range map[string][]byte{"mod.ini": []byte(ini), "texcoord.buf": texcoord, "blend.buf": blend} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	first, err := Run(context.Background(), dir, ToolHash, validateRulesForTest(t, &rules), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.ChangedINI != 1 || first.ChangedBUF != 2 {
		t.Fatalf("first run changed %d INI and %d buffer files, want 1 and 2", first.ChangedINI, first.ChangedBUF)
	}
	for _, change := range first.Changes {
		if err := os.WriteFile(change.Path, change.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	converted, err := os.ReadFile(filepath.Join(dir, "texcoord.buf"))
	if err != nil {
		t.Fatal(err)
	}
	if len(converted) != 3*20 {
		t.Fatalf("texcoord buffer was not shrunk under the updated hash: %d bytes", len(converted))
	}

	rules.HashCommands = map[string][]Command{
		"11111111": {
			{Op: "update_hash", Args: []any{"22222222"}},
			{Op: "zzz_12_shrink_texcoord_color", Args: []any{"test"}},
			{Op: "update_buffer_blend_indices", Args: []any{"22222222", []any{int64(20)}, []any{int64(24)}}},
		},
	}
	second, err := Run(context.Background(), dir, ToolHash, validateRulesForTest(t, &rules), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range second.Changes {
		t.Errorf("second run changed %s again", filepath.Base(change.Path))
	}
}

func TestRunEditsSectionSharedByCaseFoldedResourceNamesOnce(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	rules := *pack.rules
	rules.HashCommands = map[string][]Command{
		"abcd1234": {{Op: "zzz_12_shrink_texcoord_color", Args: []any{"test"}}},
	}
	dir := t.TempDir()
	// σ and ς differ under ToLower but match one section header case-insensitively.
	ini := `[TextureOverrideX]
hash = abcd1234
vb1 = ResourceTσ
vb1 = ResourceTς

[ResourceTσ]
type = Buffer
stride = 44
filename = t.buf
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "t.buf"), make([]byte, 44), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolHash, validateRulesForTest(t, &rules), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range result.Changes {
		if change.Kind == "ini" && strings.Count(string(change.Data), "stride = 32") != 1 {
			t.Fatalf("stride line edited more than once: %q", change.Data)
		}
	}
}

func TestRunRollsBackIBCheckWhenSectionsCannotBeRecreated(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	rules := *pack.rules
	rules.HashCommands = map[string][]Command{"abcd1234": {{Op: "add_ib_check_if_missing"}}}
	dir := t.TempDir()
	// The command's internal placeholders are 🍰, 🌲 and 🤍; one left in the text blocks re-insertion.
	ini := `[TextureOverrideA]
hash = abcd1234
match_first_index = 0
; 🍰 note
drawindexed = auto
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolHash, validateRulesForTest(t, &rules), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedFiles != 1 || len(result.Changes) != 0 {
		t.Fatalf("expected the file to be skipped without changes: %+v", result)
	}
}

func TestCheckIndexedFindsAutoInLaterBranch(t *testing.T) {
	t.Parallel()
	const header = "[TextureOverrideBody]\nhash = abcd1234\n"
	const body = `handling = skip
if $mode
    drawindexed = 100, 0, 0
else
    DrawIndexed = Auto
endif
`
	const other = "[TextureOverrideHair]\nhash = abcd1234\nhandling = skip\n; drawindexed = auto\n"
	block := hashBlock{hashINI: &hashINI{content: header + body + other}, active: "abcd1234"}
	block.checkIndexed(
		indexedCheckOptions{sourceIndices: []string{"0"}, targetIndices: []string{"0", "100"}, fix: true},
	)
	if want := header + "match_first_index = 0\nmatch_index_count = 100\n" + body + other; block.content != want {
		t.Fatalf("fixed INI = %q, want %q", block.content, want)
	}
}

func TestTransferIndexedSectionsPreservesUnrelatedSections(t *testing.T) {
	t.Parallel()
	const hash = "0f82a13e"
	transfer := func(content string, source, target []any) string {
		t.Helper()
		ini := hashINI{engine: &engine{ctx: t.Context()}, content: content}
		block := hashBlock{hashINI: &ini, active: hash, data: map[string]string{}}
		command := Command{Op: "transfer_indexed_sections", Kwargs: map[string]any{
			"src_indices": source, "trg_indices": target,
		}}
		if err := block.execute([]Command{command}); err != nil {
			t.Fatal(err)
		}
		return ini.content
	}

	content := `[TextureOverrideGraceBodyIB]
hash = 0f82a13e
ib = ResourceGraceBodyIB

[ResourceKeep]
type = Buffer
filename = keep.buf

[TextureOverrideGraceBodyA]
hash = 0f82a13e
match_first_index = 0
ib = ResourceGraceBodyA

[CommandListKeep]
run = CommandListSomething

[TextureOverrideGraceBodyB]
hash = 0f82a13e
match_first_index = 42885
ib = ResourceGraceBodyB
`
	updated := transfer(content, []any{"0", "42885"}, []any{"0", "42927"})
	for _, expected := range []string{
		"[TextureOverrideGraceBodyIB]", "[TextureOverrideGraceBodyA]", "[TextureOverrideGraceBodyB]",
		"match_first_index = 42927", "[ResourceKeep]", "[CommandListKeep]",
	} {
		if !strings.Contains(updated, expected) {
			t.Fatalf("updated INI is missing %q:\n%s", expected, updated)
		}
	}
	if strings.Contains(updated, "GraceBodyIBIB") || strings.Contains(updated, "GraceBodyAA") {
		t.Fatalf("indexed section base title was not restored:\n%s", updated)
	}

	onlyUnindexed := "[TextureOverrideGraceBodyIB]\nhash = " + hash + "\n"
	if unchanged := transfer(onlyUnindexed, []any{"0"}, []any{"1"}); unchanged != onlyUnindexed {
		t.Fatalf("unindexed-only input should be unchanged:\n%s", unchanged)
	}
}

func TestReferencedResourcesStopsCommandListCycles(t *testing.T) {
	t.Parallel()
	content := `[TextureOverrideCycle] ; root
hash = 12345678
run = CommandListA

[CommandListA]
run = CommandListB

[CommandListB] ; cycle
run = CommandListA
vb1 = ResourceTexcoord
`
	resources := referencedResources(content, "12345678", "vb1")
	if len(resources) != 1 || resources[0] != "ResourceTexcoord" {
		t.Fatalf("unexpected cyclic command-list resources: %#v", resources)
	}
}

func TestRunRejectsEscapingResource(t *testing.T) {
	t.Parallel()
	pack, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "mod")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.buf")
	if err := os.WriteFile(outside, make([]byte, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	ini := `[TextureOverrideJane]
hash = 33a09cfe
vb2 = ResourceHairBlend
[ResourceHairBlend]
type = Buffer
stride = 32
filename = ../outside.buf
`
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), dir, ToolJane, pack, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChangedBUF != 0 || len(result.Warnings) == 0 {
		t.Fatalf("expected unsafe resource warning: %+v", result)
	}
}

func TestCompileJaneRejectsUint32Overflow(t *testing.T) {
	t.Parallel()
	_, err := compileJane([]byte(`
HAIR_MAPPINGS={0:4294967296}
HAND_MAPPINGS={4:0}
POSITION_TO_BLEND={'33a09cfe':'e42171df','82e7c056':'d06a9206'}
STRIDE=32
`))
	if err == nil || err.Error() != "invalid remapper index" {
		t.Fatalf("expected invalid remapper index, got %v", err)
	}
}

func validateRulesForTest(t *testing.T, rules *RulePack) *ValidatedRulePack {
	t.Helper()
	pack, err := newValidatedRulePack(rules)
	if err != nil {
		t.Fatal(err)
	}
	return pack
}
