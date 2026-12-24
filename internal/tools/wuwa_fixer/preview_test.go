package wuwafixer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadPreview(t *testing.T) {
	const start = `{"event":"finish","success":true}
{"event":"fix_report","report":{"target_dir":"C:/Mods/테스트 A","dry_run":true,"cancelled":false,"summary":{"failure_count":0},"packages":[`
	const end = `]}}`
	const change = `{"root_dir":"C:/Mods/테스트 A","status":"preview_modified","asset_changes":[{"path":"C:/Mods/테스트 A/a.buf","kind":"created"}]}`
	const ini = `{"root_dir":"C:/Mods/테스트 A","status":"preview_modified","modified_inis":["C:/Mods/테스트 A/b.ini"],"applied_fixers":["texture","hash"]}`
	read := func(input string) Preview {
		t.Helper()
		got, err := readPreview(strings.NewReader(input), `C:\Mods\테스트 A`)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(start + `{"root_dir":"C:/Mods/테스트 A","status":"preview_clean"}` + end); got != (Preview{}) {
		t.Fatalf("clean = %+v", got)
	}
	if got := read(start + change + end); got.Signature == "" || got.INIs != 0 || got.Assets != 1 {
		t.Fatalf("asset only = %+v", got)
	}
	input := start + change + "," + ini + end
	got := read(input)
	reordered := start + strings.Replace(ini, `"texture","hash"`, `"hash","texture"`, 1) + "," + change + end
	if other := read(reordered); other != got || got.INIs != 1 || got.Assets != 1 {
		t.Fatalf("changed order: %+v vs %+v", got, other)
	}
	for _, value := range []string{strings.Replace(input, "created", "modified", 1), strings.Replace(input, "a.buf", "x.buf", 1), strings.Replace(input, "texture", "geometry", 1)} {
		if read(value).Signature == got.Signature {
			t.Fatal("changed report did not rearm warning")
		}
	}
	for name, value := range map[string]string{
		"missing":       `{"event":"finish","success":true}`,
		"truncated":     input[:len(input)-1],
		"duplicate":     input + input,
		"failed finish": strings.Replace(input, `"success":true`, `"success":false`, 1),
		"failed ini":    strings.Replace(input, `"asset_changes":`, `"failed_inis":["broken.ini"],"asset_changes":`, 1),
		"cancelled":     strings.Replace(input, `"cancelled":false`, `"cancelled":true`, 1),
		"wrong target":  strings.Replace(input, "테스트 A", "B", 1),
		"not preview":   strings.Replace(input, `"dry_run":true`, `"dry_run":false`, 1),
		"failure":       strings.Replace(input, `"failure_count":0`, `"failure_count":1`, 1),
		"partial":       strings.Replace(input, "preview_modified", "partial_error", 1),
		"escaped path":  strings.Replace(input, "a.buf", "../a.buf", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readPreview(strings.NewReader(value), `C:\Mods\테스트 A`); err == nil {
				t.Fatal("accepted invalid result")
			}
		})
	}
}

func TestPreviewCompatibility(t *testing.T) {
	for _, v := range []struct {
		version   string
		supported bool
	}{{"v3.8.0", false}, {"v4.0.0", false}, {"v4.0.1", true}, {"vNext", false}} {
		t.Run(v.version, func(t *testing.T) {
			service := New()
			service.UseClient(openToolsTestDB(t))
			useToolsTestAppData(t, service, t.TempDir())
			dir, err := service.wuwaToolDir()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{
				"Wuwa_Mod_Fixer_" + v.version + ".exe": "fixture",
				"config.json":                          `{"version":{"current_version":"4","min_required_version":"4.0.1"},"settings":{},"characters":{"test":{}}}`,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = service.previewTool(context.Background()); (err == nil) != v.supported {
				t.Fatalf("preview compatibility: %v", err)
			}
		})
	}
}
