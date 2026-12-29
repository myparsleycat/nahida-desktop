package integration

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
	"github.com/tidwall/sjson"

	"nahida.live/desktop/internal/gamemcp"
	"nahida.live/desktop/internal/platform"
)

type Location struct {
	Client  string
	Project string
}

type paths struct {
	Config string
	Skills string
}

func (p paths) same(other paths) bool {
	return platform.SamePathFold(p.Config, other.Config) && platform.SamePathFold(p.Skills, other.Skills)
}

func (m *Manager) paths(loc Location) (paths, error) {
	home := m.home
	if loc.Project != "" {
		if !filepath.IsAbs(loc.Project) || !filepath.IsLocal(filepath.Base(loc.Project)) {
			return paths{}, errors.New("invalid project directory")
		}
		home = filepath.Clean(loc.Project)
	}
	switch loc.Client {
	case Codex:
		root := filepath.Join(home, ".codex")
		if loc.Project == "" && m.codexHome != "" {
			root = m.codexHome
		}
		return paths{filepath.Join(root, "config.toml"), filepath.Join(home, ".agents", "skills")}, nil
	case Claude:
		root := filepath.Join(home, ".claude")
		config := filepath.Join(home, ".claude.json")
		if loc.Project != "" {
			config = filepath.Join(home, ".mcp.json")
		} else if m.claudeHome != "" {
			root = m.claudeHome
			config = filepath.Join(root, ".claude.json")
		}
		return paths{config, filepath.Join(root, "skills")}, nil
	case Antigravity:
		root := filepath.Join(home, ".gemini", "config")
		if loc.Project != "" {
			root = filepath.Join(home, ".agents")
		}
		return paths{filepath.Join(root, "mcp_config.json"), filepath.Join(root, "skills")}, nil
	case gamemcp.Builtin:
		if loc.Project == "" {
			return paths{}, nil
		}
	}
	return paths{}, errors.New("invalid XXMI integration")
}

type command struct {
	Type    string   `json:"type,omitempty" toml:"-"`
	Command string   `json:"command" toml:"command"`
	Args    []string `json:"args" toml:"args"`
}

func (r registration) command() command {
	cmd := command{Command: r.Executable, Args: []string{gamemcp.StdioFlag, r.ID}}
	if r.Client == Claude {
		cmd.Type = "stdio"
	}
	return cmd
}

func (r registration) section() ([]byte, error) {
	data, err := toml.Marshal(r.command())
	if err != nil {
		return nil, err
	}
	return append([]byte("\n[mcp_servers.xxmi]\n"), data...), nil
}

func (loc Location) serverName() string {
	if loc.Client == Antigravity && loc.Project != "" {
		return "xxmi-project"
	}
	return "xxmi"
}

func configState(data []byte, r registration) (State, error) {
	if data == nil {
		return Missing, nil
	}
	var root map[string]any
	key := "mcpServers"
	if r.Client == Codex {
		key = "mcp_servers"
		if toml.Unmarshal(data, &root) != nil {
			return Conflict, errors.New("invalid Codex TOML configuration")
		}
	} else if !jsontext.Value(data).IsValid() || json.Unmarshal(data, &root) != nil || root == nil {
		return Conflict, errors.New("invalid MCP JSON configuration")
	}
	servers, exists := root[key]
	if !exists {
		return Missing, nil
	}
	entries, ok := servers.(map[string]any)
	if !ok {
		return Conflict, fmt.Errorf("invalid %s table", key)
	}
	name := r.serverName()
	entry, ok := entries[name]
	state := Installed
	if legacy, exists := entries["xxmi"]; exists && name != "xxmi" {
		if ok {
			return Conflict, nil
		}
		entry, ok, state = legacy, true, Update
	}
	if !ok {
		return Missing, nil
	}
	if !r.MCP {
		return Conflict, nil
	}
	fields, ok := entry.(map[string]any)
	if !ok {
		return Conflict, nil
	}
	switch r.Client {
	case Codex:
		section, err := r.section()
		if err != nil {
			return Conflict, err
		}
		if len(fields) != 2 || bytes.Count(data, section) != 1 {
			return Conflict, nil
		}
	case Claude:
		if len(fields) != 3 || fields["type"] != "stdio" {
			return Conflict, nil
		}
	case Antigravity:
		if len(fields) != 2 {
			return Conflict, nil
		}
	}
	args, ok := fields["args"].([]any)
	if !ok || len(args) != 2 || args[0] != gamemcp.StdioFlag || args[1] != r.ID || fields["command"] != r.Executable {
		return Conflict, nil
	}
	return state, nil
}

func editConfig(data []byte, old, next registration, state State) ([]byte, error) {
	if state == Conflict {
		return nil, errors.New("XXMI server entry is not managed by Desktop or has been edited")
	}
	if state == Installed && next.MCP && platform.SamePathFold(old.Executable, next.Executable) && old.ID == next.ID {
		return data, nil
	}
	var err error
	if next.Client == Codex {
		var section []byte
		if next.MCP {
			section, err = next.section()
			if err != nil {
				return nil, err
			}
		}
		if state == Installed {
			previous, e := old.section()
			if e != nil {
				return nil, e
			}
			data = bytes.Replace(data, previous, section, 1)
		} else if next.MCP {
			data = append(bytes.Clone(data), section...)
		}
	} else {
		key := "mcpServers." + next.serverName()
		if state == Update {
			data, err = sjson.DeleteBytes(data, "mcpServers.xxmi")
			if err != nil {
				return nil, err
			}
		}
		if next.MCP && state == Installed && old.ID == next.ID {
			data, err = sjson.SetBytes(data, key+".command", next.Executable)
		} else if next.MCP {
			data, err = sjson.SetBytes(data, key, next.command())
		} else if state == Installed {
			data, err = sjson.DeleteBytes(data, key)
		}
		if err == nil && !next.MCP && state != Missing && old.CreatedTable {
			var root struct {
				Servers map[string]json.RawMessage `json:"mcpServers"`
			}
			if json.Unmarshal(data, &root) == nil && len(root.Servers) == 0 {
				data, err = sjson.DeleteBytes(data, "mcpServers")
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if !next.MCP && old.CreatedConfig {
		if next.Client == Codex && len(data) == 0 {
			return nil, nil
		}
		if next.Client != Codex {
			var root map[string]json.RawMessage
			if json.Unmarshal(data, &root) == nil && len(root) == 0 {
				return nil, nil
			}
		}
	}
	want := Missing
	if next.MCP {
		want = Installed
	}
	if checked, err := configState(data, next); err != nil || checked != want {
		return nil, errors.New("cannot edit the existing MCP configuration safely")
	}
	return data, nil
}

func readFile(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("expected an absolute integration path")
	}
	dir := filepath.Dir(path)
	for {
		err := checkDirectory(dir)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) || platform.SamePathFold(filepath.Dir(dir), dir) {
			return nil, err
		}
		dir = filepath.Dir(dir)
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return nil, fmt.Errorf("expected a regular file up to 16 MiB: %s", path)
	}
	return os.ReadFile(path)
}
