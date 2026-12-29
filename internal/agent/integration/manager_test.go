package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/gamemcp"
	"nahida.live/desktop/internal/platform"
)

func testManager(t *testing.T) (*Manager, fstest.MapFS) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PATH", home)
	client, err := db.New(filepath.Join(home, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	games := gamemcp.New(client.AppState, gamecontrol.New(gamelink.NewManager(gamelink.Options{}), nil, nil))
	t.Cleanup(games.Close)
	skills := fstest.MapFS{}
	for _, skill := range Skills() {
		skills["skills/"+skill+"/SKILL.md"] = &fstest.MapFile{Data: []byte("fixture")}
	}
	m := New(client.AppState, games, skills, home)
	m.codexHome, m.claudeHome = "", ""
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return m, skills
}

func TestInstallRepairAndUnregister(t *testing.T) {
	for _, client := range []string{Codex, Claude, Antigravity} {
		t.Run(client, func(t *testing.T) {
			m, skills := testManager(t)
			ctx := t.Context()
			loc := Location{Client: client, Project: m.home}
			view, err := m.Inspect(ctx, loc)
			if err != nil {
				t.Fatal(err)
			}
			if client == Antigravity {
				root := filepath.Join(loc.Project, ".agents")
				if !platform.SamePathFold(view.ConfigFile, filepath.Join(root, "mcp_config.json")) ||
					!platform.SamePathFold(view.SkillDirectory, filepath.Join(root, "skills")) {
					t.Fatalf("project paths: %s, %s", view.ConfigFile, view.SkillDirectory)
				}
			}
			original := []byte("# retained\n[mcp_servers.other]\ncommand = 'my other tool'\n")
			if client != Codex {
				original = []byte(`{"mcpServers":{"other":{"command":"my other tool"}},"keep":123456789123456789}`)
			}
			if err := os.MkdirAll(filepath.Dir(view.ConfigFile), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(view.ConfigFile, original, 0600); err != nil {
				t.Fatal(err)
			}
			cfg := Config{
				Location:    loc,
				MCP:         true,
				Skills:      CoreSkills(),
				AutoUpdate:  true,
				Permissions: gamemcp.Permissions{Read: true},
			}
			skills["skills/xxmi-runtime/references/example.md"] = &fstest.MapFile{Data: []byte("original example")}
			skills["skills/xxmi-profiling/references/old.md"] = &fstest.MapFile{Data: []byte("old reference")}
			if _, err := m.Save(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			if n, err := m.Test(ctx, loc); err != nil || n < 2 {
				t.Fatalf("test: %d %v", n, err)
			}
			changed := filepath.Join(view.SkillDirectory, "xxmi-runtime", "references", "example.md")
			missing := filepath.Join(view.SkillDirectory, "xxmi-validation", "SKILL.md")
			upgrade := filepath.Join(view.SkillDirectory, "xxmi-profiling", "SKILL.md")
			if err := os.WriteFile(changed, []byte("local edits"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(missing); err != nil {
				t.Fatal(err)
			}
			skills["skills/xxmi-profiling/SKILL.md"].Data = []byte("new release")
			delete(skills, "skills/xxmi-profiling/references/old.md")
			view, err = m.Inspect(ctx, loc)
			if err != nil || view.Server != Installed || view.States["xxmi-profiling"] != Update ||
				view.States["xxmi-runtime"] != Conflict ||
				view.States["xxmi-validation"] != Missing {
				t.Fatalf("state: %+v %v", view, err)
			}
			if err := m.Start(ctx); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(upgrade)
			if _, e := os.Stat(filepath.Join(filepath.Dir(upgrade), "references", "old.md")); !os.IsNotExist(e) {
				t.Fatal("obsolete reference retained")
			}
			if err != nil || string(data) != "new release" {
				t.Fatalf("upgrade: %s %v", data, err)
			}
			if _, err := os.Stat(missing); err != nil {
				t.Fatal(err)
			}
			preserved, err := m.Save(ctx, Config{Location: loc})
			if err != nil || !slices.Contains(preserved, changed) {
				t.Fatalf("preserved: %v %v", preserved, err)
			}
			data, err = os.ReadFile(changed)
			if err != nil || string(data) != "local edits" {
				t.Fatalf("local skill overwritten: %s %v", data, err)
			}
			if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
				t.Fatal("unregistered skill directory not cleaned")
			}
			data, err = os.ReadFile(view.ConfigFile)
			if err != nil || !bytes.Equal(data, original) {
				t.Fatalf("unrelated config changed: %s, %v", data, err)
			}
		})
	}
}

func TestStartAfterExecutableChange(t *testing.T) {
	for _, client := range []string{Codex, Claude, Antigravity} {
		t.Run(client, func(t *testing.T) {
			m, _ := testManager(t)
			ctx := t.Context()
			loc := Location{Client: client, Project: m.home}
			cfg := Config{Location: loc, MCP: true, Permissions: gamemcp.Permissions{Read: true}}
			paths, err := m.paths(loc)
			if err != nil {
				t.Fatal(err)
			}
			r := registration{
				Config: cfg, ID: uuid.NewString(), Destination: paths,
				Executable: filepath.Join(m.home, "Other build", "nahida-desktop.exe"),
			}
			if err := m.persist(ctx, []registration{r}); err != nil {
				t.Fatal(err)
			}
			if err := m.Start(ctx); err != nil {
				t.Fatal(err)
			}
			path := paths.Config
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("removed configuration restored: %v", err)
			}

			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			startWith := func(entry registration) []byte {
				t.Helper()
				data, err := editConfig(nil, registration{}, entry, Missing)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := m.Start(ctx); err != nil {
					t.Fatal(err)
				}
				return data
			}
			custom := r
			custom.Executable = filepath.Join(m.home, "custom.exe")
			edited := startWith(custom)
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(edited, after) {
				t.Fatalf("edited configuration changed: %s, %v", after, err)
			}
			if running, _ := m.server.LocalStatus(r.ID); running {
				t.Fatal("started a server for an edited entry")
			}

			startWith(r)
			if _, err := m.server.TestLocal(ctx, r.ID); err != nil {
				t.Fatal(err)
			}
			m.server.CloseLocal(r.ID)
			if err := m.Start(ctx); err != nil {
				t.Fatal(err)
			}
			view, err := m.Inspect(ctx, loc)
			if err != nil || !view.Running || view.Server != Installed || view.Permissions != cfg.Permissions {
				t.Fatalf("registration after restart: %+v, %v", view, err)
			}
		})
	}
}

func TestSkillUpdateAfterExecutableRepairFails(t *testing.T) {
	m, skills := testManager(t)
	ctx := t.Context()
	loc := Location{Client: Codex}
	cfg := Config{Location: loc, MCP: true, AutoUpdate: true, Skills: []string{"xxmi-runtime"}}
	m.executable = filepath.Join(m.home, "Other build", "nahida-desktop.exe")
	if _, err := m.Save(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	_, r := m.find(loc)
	m.server.CloseLocal(r.ID)
	skills["skills/xxmi-runtime/SKILL.md"].Data = []byte("updated")
	if err := os.Chmod(r.Destination.Config, 0400); err != nil {
		t.Fatal(err)
	}
	err := m.Start(ctx)
	if e := os.Chmod(r.Destination.Config, 0600); e != nil {
		t.Fatal(e)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected configuration replacement to fail, got %v", err)
	}
	view, err := m.Inspect(ctx, loc)
	if err != nil || view.Server != Update || view.Running || view.States["xxmi-runtime"] != Installed {
		t.Fatalf("expected updated skill and pending server repair: %+v, %v", view, err)
	}
}

func TestSharedProjectSkillOwnership(t *testing.T) {
	m, _ := testManager(t)
	ctx := t.Context()
	owner := Config{Location: Location{Client: Codex, Project: m.home}, Skills: []string{"xxmi-runtime"}}
	other := Config{Location: Location{Client: Antigravity, Project: m.home}, Skills: owner.Skills}
	if _, err := m.Save(ctx, owner); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.home, ".agents", "skills", "xxmi-runtime", "SKILL.md")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	view, err := m.Inspect(ctx, other.Location)
	if err != nil || view.States["xxmi-runtime"] != Conflict {
		t.Errorf("missing skill owned by Codex: %v, %v", view.States, err)
	}
	if _, err := m.Save(ctx, other); err == nil {
		t.Fatal("Antigravity claimed a missing skill still managed by Codex")
	}
	if _, err := m.Save(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Save(ctx, Config{Location: owner.Location}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Save(ctx, other); err != nil {
		t.Fatalf("released skill could not be installed: %v", err)
	}
}

func TestAntigravityScopes(t *testing.T) {
	m, _ := testManager(t)
	loc := Location{Client: Antigravity}
	t.Setenv("PATHEXT", ".EXE")
	cli := filepath.Join(m.home, "agy.exe")
	if err := os.WriteFile(cli, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Save(t.Context(), Config{Location: loc, MCP: true, Skills: CoreSkills()}); err != nil {
		t.Fatal(err)
	}
	view, err := m.Inspect(t.Context(), loc)
	if err != nil || !platform.SamePathFold(view.CLI, cli) || view.Server != Installed {
		t.Fatalf("registration: %+v, %v", view, err)
	}

	root := filepath.Join(m.home, ".gemini", "config")
	if _, err := os.Stat(filepath.Join(root, "skills", "xxmi-runtime", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "mcp_config.json")
	userID := antigravityRegistrationID(t, path, "xxmi")
	project := Location{Client: Antigravity, Project: t.TempDir()}
	cfg := Config{Location: project, MCP: true, Permissions: gamemcp.Permissions{Read: true}}
	if _, err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	projectPath := filepath.Join(project.Project, ".agents", "mcp_config.json")
	projectID := antigravityRegistrationID(t, projectPath, "xxmi-project")
	userTools, err := m.server.TestLocal(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	projectTools, err := m.server.TestLocal(t.Context(), projectID)
	if err != nil || projectTools <= userTools {
		t.Fatalf("read access not isolated: user=%d project=%d, %v", userTools, projectTools, err)
	}

	if _, err := m.Save(t.Context(), Config{Location: loc}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("generated configuration retained: %v", err)
	}
	if _, err := m.server.TestLocal(t.Context(), projectID); err != nil {
		t.Fatal(err)
	}
}

func antigravityRegistrationID(t *testing.T, path, name string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		t.Fatal(err)
	}

	if len(config.Servers) != 1 {
		t.Fatalf("expected only %s in %s", name, data)
	}
	entry := config.Servers[name]
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !platform.SamePathFold(entry.Command, exe) || len(entry.Args) != 2 || entry.Args[0] != gamemcp.StdioFlag {
		t.Fatalf("expected stdio server %s in %s", name, data)
	}
	return entry.Args[1]
}

func TestAntigravityLegacyProject(t *testing.T) {
	m, _ := testManager(t)
	ctx := t.Context()
	loc := Location{Client: Antigravity, Project: m.home}
	cfg := Config{Location: loc, MCP: true}
	if _, err := m.Save(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	_, r := m.find(loc)
	path := r.Destination.Config
	writeConfig := func(servers map[string]command) []byte {
		t.Helper()
		data, err := json.Marshal(map[string]map[string]command{"mcpServers": servers})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return data
	}

	original := writeConfig(map[string]command{"xxmi": r.command(), "xxmi-project": {Command: "custom"}})
	if _, err := m.Save(ctx, cfg); err == nil {
		t.Fatal("accepted an occupied project server name")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(original, after) {
		t.Fatalf("changed conflicting configuration: %s, %v", after, err)
	}

	writeConfig(map[string]command{"xxmi": r.command()})
	view, err := m.Inspect(ctx, loc)
	if err != nil || view.Server != Update {
		t.Fatalf("legacy server: %s, %v", view.Server, err)
	}
	if _, err := m.Save(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if id := antigravityRegistrationID(t, path, "xxmi-project"); id != r.ID {
		t.Fatalf("registration ID changed from %s to %s", r.ID, id)
	}

	writeConfig(map[string]command{"xxmi": r.command()})
	if _, err := m.Save(ctx, Config{Location: loc}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("legacy configuration retained: %v", err)
	}
}

func TestRegistrationConflict(t *testing.T) {
	for _, client := range []string{Codex, Claude, Antigravity} {
		t.Run(client, func(t *testing.T) {
			m, _ := testManager(t)
			ctx := t.Context()
			loc := Location{Client: client}
			view, err := m.Inspect(ctx, loc)
			if err != nil {
				t.Fatal(err)
			}
			original := []byte("[mcp_servers.xxmi]\ncommand = 'custom'\n")
			if client != Codex {
				original = []byte(`{"mcpServers":{"xxmi":{"command":"custom"}}}`)
			}
			if err := os.MkdirAll(filepath.Dir(view.ConfigFile), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(view.ConfigFile, original, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Save(ctx, Config{Location: loc, MCP: true, Skills: CoreSkills()}); err == nil {
				t.Fatal("duplicate server accepted")
			}
			data, err := os.ReadFile(view.ConfigFile)
			if err != nil || !bytes.Equal(data, original) {
				t.Fatalf("user configuration changed: %s, %v", data, err)
			}
			if _, err := os.Stat(view.SkillDirectory); !os.IsNotExist(err) {
				t.Fatal("partial installation")
			}
		})
	}
}

func TestInstallRevocationAfterExternalChanges(t *testing.T) {
	m, _ := testManager(t)
	ctx := t.Context()
	loc := Location{Client: Claude}
	cfg := Config{Location: loc, MCP: true, Permissions: gamemcp.Permissions{Read: true}}
	if _, err := m.Save(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	view, err := m.Inspect(ctx, loc)
	if err != nil || !view.Running {
		t.Fatalf("listener state: %v %v", view, err)
	}
	_, r := m.find(loc)
	m.server.CloseLocal(r.ID)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Test(ctx, loc); err != nil {
		t.Fatal(err)
	}
	broken := []byte("{")
	if err := os.WriteFile(view.ConfigFile, broken, 0600); err != nil {
		t.Fatal(err)
	}
	if view, err = m.Inspect(ctx, loc); err == nil || !view.Managed {
		t.Fatal("missing recovery for malformed config")
	}
	if err := m.Forget(ctx, loc); err != nil {
		t.Fatal(err)
	}
	if open, _ := m.server.LocalStatus(r.ID); open {
		t.Fatal("access survived revocation")
	}
	if data, err := os.ReadFile(view.ConfigFile); err != nil || !bytes.Equal(data, broken) {
		t.Fatalf("unreadable configuration changed: %s %v", data, err)
	}
}

func TestClaudeAutoUpdateOwnership(t *testing.T) {
	for _, original := range []string{"", `{"mcpServers":{}}`} {
		t.Run(original, func(t *testing.T) {
			m, skills := testManager(t)
			loc := Location{Client: Claude, Project: m.home}
			path := filepath.Join(m.home, ".mcp.json")
			if original != "" {
				if err := os.WriteFile(path, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := Config{Location: loc, MCP: true, Skills: CoreSkills(), AutoUpdate: true}
			if _, err := m.Save(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			skills["skills/xxmi-runtime/SKILL.md"].Data = []byte("updated")
			if err := m.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Save(t.Context(), Config{Location: loc}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if original == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("generated config retained: %s, %v", data, err)
				}
			} else if err != nil || string(data) != original {
				t.Fatalf("user config changed: %s, %v", data, err)
			}
		})
	}
}

func TestRegistrationRollback(t *testing.T) {
	testRegistrationRollback(t, t.TempDir())
}

func TestShortPathRollback(t *testing.T) {
	root := t.TempDir()
	name, err := windows.UTF16PtrFromString(root)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, 32768)
	n, err := windows.GetShortPathName(name, &buf[0], uint32(len(buf)))
	if err != nil || n >= uint32(len(buf)) {
		t.Fatalf("short path: %d %v", n, err)
	}
	short := windows.UTF16ToString(buf[:n])
	if platform.SamePathFold(short, root) {
		t.Skip("volume did not create a short name")
	}
	testRegistrationRollback(t, short)
}

func testRegistrationRollback(t *testing.T, root string) {
	t.Helper()
	config := filepath.Join(root, "config.toml")
	skill := filepath.Join(root, "agent", "skill", "SKILL.md")
	if err := os.WriteFile(config, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	fail := errors.New("database write failed")
	err := apply(
		context.Background(),
		[]change{{config, []byte("original"), []byte("registered")}, {skill, nil, []byte("new")}},
		func([]string) error { return fail },
	)
	data, readErr := os.ReadFile(config)
	if !errors.Is(err, fail) || readErr != nil || string(data) != "original" {
		t.Fatalf("rollback: %s %v %v", data, readErr, err)
	}
	if _, err := os.Stat(filepath.Join(root, "agent")); !os.IsNotExist(err) {
		t.Fatalf("skill directory left after rollback: %v", err)
	}
}
