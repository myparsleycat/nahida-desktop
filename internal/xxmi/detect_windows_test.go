//go:build windows

package xxmi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/platform"
)

func TestValidateGameFolder(t *testing.T) {
	game := t.TempDir()
	executable := filepath.Join(game, "GenshinImpact.exe")
	if err := os.WriteFile(executable, []byte("game"), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := New().ValidateGameFolder(context.Background(), "GIMI", game)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Path != game || candidate.ExePath != executable {
		t.Fatalf("candidate = %+v", candidate)
	}
	if _, err := New().ValidateGameFolder(context.Background(), "SRMI", game); err == nil {
		t.Fatal("accepted Genshin folder for SRMI")
	}
}

func TestValidateWWMIGameFolderNormalizesChildAndAncestor(t *testing.T) {
	for _, tc := range []struct {
		name string
		game string
	}{
		{name: "standalone", game: "Wuthering Waves Game"},
		{name: "steam direct", game: filepath.Join("steamapps", "common", "Wuthering Waves")},
		{
			name: "steam nested",
			game: filepath.Join("steamapps", "common", "Wuthering Waves", "Wuthering Waves Game"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			game := filepath.Join(root, tc.game)
			for _, folder := range []string{"Engine", filepath.Join("Client", "Binaries", "Win64"), filepath.Join("Saved", "Nested")} {
				if err := os.MkdirAll(filepath.Join(game, folder), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			executable := filepath.Join(game, "Wuthering Waves.exe")
			for _, path := range []string{executable, filepath.Join(game, "Client", "Binaries", "Win64", "Client-Win64-Shipping.exe")} {
				if err := os.WriteFile(path, []byte("game"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			for _, selected := range []string{root, game, filepath.Join(game, "Saved", "Nested")} {
				candidate, err := New().ValidateGameFolder(context.Background(), "WWMI", selected)
				if err != nil || candidate.Path != game || candidate.ExePath != executable {
					t.Fatalf("selected %s: candidate = %+v, err = %v", selected, candidate, err)
				}
			}
		})
	}
}

func TestFindStoreGameFolder(t *testing.T) {
	spec, _ := lookupImporterPackage("ZZMI")
	for _, tc := range []struct {
		name  string
		exes  []string
		found string
	}{
		{"game below the launcher", []string{"Game/ZenlessZoneZero.exe"}, "Game"},
		{"game at the top", []string{"ZenlessZoneZero.exe", "Game/ZenlessZoneZero.exe"}, "."},
		{"ambiguous copies", []string{"Game/ZenlessZoneZero.exe", "Backup/ZenlessZoneZero.exe"}, ""},
		{"below the search depth", []string{"a/b/c/d/ZenlessZoneZero.exe"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range append([]string{"launcher.exe"}, tc.exes...) {
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("game"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			candidate, err := findStoreGameFolder(context.Background(), "ZZMI", root, spec)
			if tc.found == "" {
				if err == nil {
					t.Fatalf("candidate = %+v, want an error", candidate)
				}
				return
			}
			game := filepath.Join(root, tc.found)
			if err != nil || candidate.Path != game || candidate.ExePath != filepath.Join(game, "ZenlessZoneZero.exe") {
				t.Fatalf("candidate = %+v, err = %v, want %s", candidate, err, game)
			}
		})
	}
}

func TestReadGamePathHints(t *testing.T) {
	root := t.TempDir()
	game := filepath.Join(root, "Genshin Impact game")
	logPath := filepath.Join(root, "output_log.txt")
	data := `TelemetryInterface path:` + filepath.Join(game, "GenshinImpact_Data", "SDKCaches")
	if err := os.WriteFile(logPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	var candidates []string
	readGamePathHints(logPath, func(path string) { candidates = append(candidates, path) })
	if len(candidates) != 1 || !platform.SamePathFold(strings.TrimRight(candidates[0], `\/`), game) {
		t.Fatalf("detected candidates = %q, want %q", candidates, game)
	}
}

func TestReadHoYoPlayKeepsOtherPathHints(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "gamedata.dat")
	game := filepath.Join(root, "ZenlessZoneZero Game")
	data, err := json.Marshal(map[string]string{"installPath": "relative", "otherPath": game})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var found bool
	readGamePathHints(path, func(candidate string) {
		found = found || platform.SamePathFold(candidate, game)
	})
	if !found {
		t.Fatalf("missing installation candidate %s", game)
	}
}

func TestReadHoYoPlayPathHint(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "gamedata.dat")
	game := filepath.Join(root, "ZenlessZoneZero 게임")
	pathJSON, err := json.Marshal(game)
	if err != nil {
		t.Fatal(err)
	}
	encoded := strings.ReplaceAll(string(pathJSON), "게임", `\uac8c\uc784`)
	data := "\xef\xbb\xbf" + `{"games":[{"\u0069nstallPath":` + encoded + `}]}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	var candidates []string
	readGamePathHints(path, func(path string) { candidates = append(candidates, path) })
	if len(candidates) != 1 || !platform.SamePathFold(candidates[0], game) {
		t.Fatalf("detected candidates = %q, want %q", candidates, game)
	}
}
