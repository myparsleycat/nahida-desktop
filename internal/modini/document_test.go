package modini

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nahida.live/desktop/internal/platform"
)

func TestRuntimeSections(t *testing.T) {
	t.Parallel()
	text := "\ufeffnamespace = Shared\n; [ResourceHidden]\n" +
		"[ TextureOverrideBody ] trailing\nHash = aa\nhash=bb\nfingerprint =\nif $mode\nrun = A\nrun = B\nendif\n" +
		"[TEXTUREOVERRIDEBODY]\nhash=cc\n[Rendering]\nmode=old\nmode=\n[RENDERING]\nMODE=new\n"
	sections := RuntimeSections(text, "mod.ini")
	if len(sections) != 2 || sections[0].Value("hash") != "aa" || sections[1].Value("mode") != "new" {
		t.Fatalf("sections = %#v", sections)
	}
	if want := []string{
		"Hash = aa",
		"hash=bb",
		"fingerprint =",
		"if $mode",
		"run = A",
		"run = B",
		"endif",
	}; !slices.Equal(
		sections[0].Lines,
		want,
	) {
		t.Fatalf("ordered commands = %#v", sections[0].Lines)
	}
	if !slices.Equal(sections[1].Lines, []string{"mode=old", "mode=", "MODE=new"}) {
		t.Fatalf("global entries = %#v", sections[1].Lines)
	}
	root := RuntimeSections("namespace =\n[Rendering]\nmode=old\nmode=\n[Rendering]\nmode=new", "included.ini")
	if len(root) != 1 || root[0].Value("MODE") != "old" {
		t.Fatalf("explicit global namespace = %#v", root)
	}
}

func TestBatchEditsKeepUnmodifiedLines(t *testing.T) {
	t.Parallel()
	original := "\ufeff[CommandListX]\r\n\tif $on\r\nrun = A\n\tendif\r\nrun = B"
	doc := ParseString(original)
	e := NewEditor(doc)
	e.InsertBlock(2, "run = Start")
	e.InsertBlock(len(doc.Lines), "run = End")
	got, err := e.Apply()
	if err != nil {
		t.Fatal(err)
	}
	want := "\ufeff[CommandListX]\r\n\tif $on\r\nrun = Start\r\nrun = A\n\tendif\r\nrun = B\r\nrun = End"
	if string(got) != want || doc.String() != original {
		t.Fatalf("edited = %q, original = %q", got, doc.String())
	}
	e.DropLines(1, 3)
	e.SetLine(2, "run = Other")
	if data, err := e.Apply(); err == nil || data != nil {
		t.Fatalf("overlapping edits returned %q, %v", data, err)
	}
}

func TestSaveCanceledAfterStaging(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "user settings.ini")
	const original = "\ufeff[KeyX]\r\nKey = ctrl ;\nKey = F2"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := SaveWithOptions(ctx, path, []byte("replacement"), 0o600, platform.AtomicWriteOptions{
		BeforeReplace: func(string) error { cancel(); return nil },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("save returned %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("after cancellation: %v, %v", entries, err)
	}
	doc, err := Load(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if doc.String() != original {
		t.Fatalf("destination changed to %q", doc.String())
	}
}

func TestRuntimeKeyValuesKeepSemicolons(t *testing.T) {
	t.Parallel()
	for _, value := range []string{";", "ctrl ;", "x", "0 ; note"} {
		sections := RuntimeSections("; full line comment\n[KeyToggle]\n; key = ignored\nkey = "+value+"\n", "mod.ini")
		if len(sections) != 1 || len(sections[0].Lines) != 1 || sections[0].Value("key") != value {
			t.Fatalf("binding %q parsed as %#v", value, sections)
		}
	}
}

func TestExpandCommandListsKeepsSubsequentCallsAfterCycle(t *testing.T) {
	t.Parallel()
	lists := map[string]Section{
		"commandlista": {Lines: []string{"ib = ResourceBody", "run = CommandListB"}},
		"commandlistb": {Lines: []string{"run = CommandListA", "drawindexed = auto"}},
	}
	got := ExpandCommandLists([]string{"run = CommandListA", "run = commandlistA ; repeat"}, lists)
	one := []string{"ib = ResourceBody", "run = CommandListA", "drawindexed = auto"}
	if !slices.Equal(got, slices.Concat(one, one)) {
		t.Fatalf("expanded commands = %#v", got)
	}
}
