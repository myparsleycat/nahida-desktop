package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/gamemcp"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const (
	Codex       = "codex"
	Claude      = "claude"
	Antigravity = "antigravity"
	storeKey    = "agent.xxmi.integrations"
)

type State string

const (
	Missing   State = "missing"
	Installed State = "installed"
	Update    State = "update"
	Conflict  State = "conflict"
)

type Config struct {
	Location
	MCP         bool
	Permissions gamemcp.Permissions
	Skills      []string
	AutoUpdate  bool
}

type registration struct {
	Config
	Destination   paths
	ID            string
	Executable    string
	CreatedConfig bool
	CreatedTable  bool
	Directories   []string
	Files         map[string][32]byte
}

type Status struct {
	Config
	Managed        bool
	Server         State
	Running        bool
	Connections    int
	CLI            string
	ConfigFile     string
	SkillDirectory string
	States         map[string]State
	Projects       []string
}

type Manager struct {
	mu                          sync.Mutex
	store                       db.AppStateStore
	server                      *gamemcp.Service
	executable                  string
	home, codexHome, claudeHome string
	skills                      fs.FS
	records                     []registration
	ready                       bool
}

func New(store db.AppStateStore, server *gamemcp.Service, skills fs.FS, home string) *Manager {
	return &Manager{
		store:      store,
		server:     server,
		skills:     skills,
		home:       home,
		codexHome:  os.Getenv("CODEX_HOME"),
		claudeHome: os.Getenv("CLAUDE_CONFIG_DIR"),
	}
}

func (m *Manager) ConnectBuiltin(ctx context.Context) (*mcp.ClientSession, error) {
	return m.server.ConnectBuiltin(ctx)
}

func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	data, err := m.store.GetValue(ctx, storeKey)
	if err != nil {
		return err
	}
	if data != nil {
		if err := json.Unmarshal([]byte(*data), &m.records); err != nil {
			return err
		}
	}
	m.executable = exe
	m.ready = true
	var failures []error
	for i, r := range m.records {
		if r.MCP {
			if err := m.startServer(ctx, i, r); err != nil {
				failures = append(failures, err)
			}
		}
		if r.AutoUpdate && len(r.Skills) > 0 {
			if _, err := m.save(ctx, r.Config, true); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (m *Manager) startServer(ctx context.Context, i int, r registration) (err error) {
	if r.Client == gamemcp.Builtin {
		return m.server.OpenLocal(r.ID, r.Permissions)
	}
	stage := "read-config"
	defer func() {
		if err != nil {
			err = infra.AnnotateError(err, infra.Diagnostic{
				Operation: "start-xxmi-mcp", Stage: stage,
				Fields: map[string]any{
					"client": r.Client, "configPath": r.Destination.Config,
					"registeredExecutable": r.Executable, "currentExecutable": m.executable,
				},
			})
		}
	}()

	paths, err := m.paths(r.Location)
	if err != nil || !r.Destination.same(paths) {
		return err
	}
	release, err := diskio.Acquire(ctx, paths.Config)
	if err != nil {
		return err
	}
	defer release()
	data, state, err := readServerConfig(paths.Config, r)
	if err != nil || state != Installed {
		return err
	}
	if platform.SamePathFold(m.executable, r.Executable) {
		stage = "open-server"
		return m.server.OpenLocal(r.ID, r.Permissions)
	}

	// Both ends of the local pipe must run from the same executable.
	stage = "restore-executable"
	next := r
	next.Executable = m.executable
	updated, err := editConfig(data, r, next, state)
	if err != nil {
		return err
	}
	return apply(ctx, []change{{paths.Config, data, updated}}, func([]string) error {
		stage = "commit-executable"
		return m.commit(ctx, i, r, next, false, false)
	})
}

func (m *Manager) find(loc Location) (int, registration) {
	for i, r := range m.records {
		if r.Client == loc.Client &&
			(r.Project == "" && loc.Project == "" || platform.SamePathFold(r.Project, loc.Project)) {
			return i, r
		}
	}
	return -1, registration{Config: Config{Location: loc, Permissions: gamemcp.Permissions{Read: true}}}
}

func (m *Manager) claimedSkills(root, ownID string) map[string]bool {
	claimed := make(map[string]bool)
	physical, _ := platform.PhysicalPath(root)
	for _, r := range m.records {
		if r.ID == ownID || len(r.Skills) == 0 {
			continue
		}
		if !platform.SamePathFold(root, r.Destination.Skills) {
			other, err := platform.PhysicalPath(r.Destination.Skills)
			if err != nil || !platform.SamePathFold(physical, other) {
				continue
			}
		}
		for _, name := range r.Skills {
			claimed[name] = true
		}
	}
	return claimed
}

func readServerConfig(path string, r registration) ([]byte, State, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, Conflict, err
	}
	state, err := configState(data, r)
	return data, state, err
}

func (m *Manager) Inspect(ctx context.Context, loc Location) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ready {
		return Status{}, errors.New("XXMI integrations could not be loaded")
	}
	paths, err := m.paths(loc)
	if err != nil {
		return Status{}, err
	}
	index, r := m.find(loc)
	view := Status{
		Config:         r.Config,
		Managed:        index >= 0,
		ConfigFile:     paths.Config,
		SkillDirectory: paths.Skills,
		Server:         Missing,
		States:         map[string]State{},
	}
	view.Skills = slices.Clone(r.Skills)
	view.Running, view.Connections = m.server.LocalStatus(r.ID)
	if loc.Client == gamemcp.Builtin {
		if r.MCP {
			view.Server = Installed
		}
		return view, nil
	}
	for _, item := range m.records {
		if item.Client == loc.Client && item.Project != "" {
			view.Projects = append(view.Projects, item.Project)
		}
	}
	if index >= 0 && !r.Destination.same(paths) {
		return view, errors.New("agent configuration location changed")
	}
	if loc.Client == Antigravity {
		view.CLI, _ = exec.LookPath("agy")
	}
	if view.CLI == "" {
		view.CLI, _ = exec.LookPath(loc.Client)
	}
	release, err := diskio.AcquireDir(ctx, filepath.Dir(paths.Config), paths.Skills)
	if err != nil {
		return view, err
	}
	defer release()
	_, view.Server, err = readServerConfig(paths.Config, r)
	if err != nil {
		return view, err
	}
	if view.Server == Installed && !platform.SamePathFold(m.executable, r.Executable) {
		view.Server = Update
	}
	claimed := m.claimedSkills(paths.Skills, r.ID)
	for _, skill := range Skills() {
		if claimed[skill] {
			view.States[skill] = Conflict
			continue
		}
		state, _, err := m.skill(paths.Skills, skill, r)
		if err != nil {
			return view, err
		}
		view.States[skill] = state
	}
	return view, nil
}

func (m *Manager) Test(ctx context.Context, loc Location) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, r := m.find(loc)
	if !r.MCP {
		return 0, errors.New("XXMI integration is disabled")
	}
	return m.server.TestLocal(ctx, r.ID)
}

func (m *Manager) Forget(ctx context.Context, loc Location) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ready {
		return errors.New("XXMI integrations could not be loaded")
	}
	i, r := m.find(loc)
	if i < 0 {
		return nil
	}
	rows := slices.Delete(slices.Clone(m.records), i, i+1)
	if err := m.persist(ctx, rows); err != nil {
		return err
	}
	m.server.CloseLocal(r.ID)
	m.records = rows
	return nil
}

func (m *Manager) persist(ctx context.Context, rows []registration) error {
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return m.store.Upsert(ctx, storeKey, string(data), time.Now().UTC().Format(time.RFC3339Nano))
}

func (m *Manager) Save(ctx context.Context, c Config) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.save(ctx, c, false)
}

func (m *Manager) save(ctx context.Context, c Config, automatic bool) ([]string, error) {
	if !m.ready {
		return nil, errors.New("XXMI integrations could not be loaded")
	}
	paths, err := m.paths(c.Location)
	if err != nil {
		return nil, err
	}
	i, old := m.find(c.Location)
	removing := !c.MCP && len(c.Skills) == 0
	if i < 0 && removing {
		return nil, nil
	}
	builtin := c.Client == gamemcp.Builtin
	if builtin && len(c.Skills) > 0 {
		return nil, errors.New("built-in agent bundles all skills")
	}
	for _, name := range c.Skills {
		if !slices.Contains(Skills(), name) {
			return nil, errors.New("unknown XXMI skill")
		}
	}
	if len(c.Skills) == 0 {
		c.AutoUpdate = false
	}
	c.Skills = slices.Clone(c.Skills)
	next := registration{
		Config:        c,
		Destination:   paths,
		ID:            old.ID,
		Files:         make(map[string][32]byte),
		Executable:    old.Executable,
		CreatedConfig: old.CreatedConfig,
		CreatedTable:  automatic && old.CreatedTable,
	}
	if next.ID == "" || c.MCP && !old.MCP {
		next.ID = uuid.NewString()
	}
	if builtin {
		next.ID = gamemcp.Builtin
	}
	var plan installationPlan
	if !builtin {
		if i >= 0 && !old.Destination.same(paths) {
			return nil, errors.New("agent configuration location changed")
		}
		release, err := diskio.AcquireDir(ctx, filepath.Dir(paths.Config), paths.Skills)
		if err != nil {
			return nil, err
		}
		defer release()
		if c.Project != "" && !removing {
			if info, err := os.Stat(c.Project); err != nil || !info.IsDir() {
				return nil, errors.New("project folder is unavailable")
			}
		}
		if !automatic && (old.MCP || c.MCP) {
			next.Executable = m.executable
			if err := plan.server(paths.Config, old, &next); err != nil {
				return nil, err
			}
		}
		if err := plan.skills(m, paths.Skills, old, &next); err != nil {
			return nil, err
		}
	}
	if automatic && len(plan.changes) == 0 {
		return plan.kept, nil
	}
	var stale []string
	err = apply(ctx, plan.changes, func(created []string) error {
		if !builtin {
			next.Directories, stale = next.skillDirectories(append(slices.Clone(old.Directories), created...))
		}
		return m.commit(ctx, i, old, next, automatic, removing)
	})
	if err == nil {
		removeEmpty(stale)
	}
	return plan.kept, err
}

func (r registration) skillDirectories(dirs []string) (keep, stale []string) {
	root := r.Destination.Skills
	for _, dir := range dirs {
		if !platform.SameOrChildPath(root, dir) {
			continue
		}
		if slices.ContainsFunc(r.Skills, func(name string) bool {
			return platform.SameOrChildPath(filepath.Join(root, name), dir) || platform.SamePathFold(dir, root)
		}) {
			if !slices.Contains(keep, dir) {
				keep = append(keep, dir)
			}
		} else {
			stale = append(stale, dir)
		}
	}
	return keep, stale
}

func (m *Manager) commit(ctx context.Context, i int, old, next registration, automatic, removing bool) error {
	rows := slices.Clone(m.records)
	switch {
	case removing:
		rows = slices.Delete(rows, i, i+1)
	case i < 0:
		rows = append(rows, next)
	default:
		rows[i] = next
	}
	running, _ := m.server.LocalStatus(old.ID)
	if !automatic && next.MCP {
		if err := m.server.OpenLocal(next.ID, next.Permissions); err != nil {
			if running {
				return errors.Join(err, m.server.OpenLocal(old.ID, old.Permissions))
			}
			return err
		}
	}
	if err := m.persist(ctx, rows); err != nil {
		if !automatic && next.MCP {
			if running {
				return errors.Join(err, m.server.OpenLocal(old.ID, old.Permissions))
			}
			m.server.CloseLocal(next.ID)
		}
		return err
	}
	if !next.MCP && old.MCP {
		m.server.CloseLocal(old.ID)
	}
	m.records = rows
	return nil
}

type installationPlan struct {
	changes []change
	kept    []string
}

func (plan *installationPlan) server(path string, old registration, next *registration) error {
	data, state, err := readServerConfig(path, old)
	if err != nil {
		return err
	}
	if state == Conflict && !next.MCP {
		plan.kept = append(plan.kept, path)
	} else {
		next.CreatedConfig = next.MCP && (data == nil || old.CreatedConfig)
		if next.Client != Codex && next.MCP {
			var root map[string]json.RawMessage
			if data != nil {
				if err := json.Unmarshal(data, &root); err != nil {
					return err
				}
			}
			next.CreatedTable = old.CreatedTable || root["mcpServers"] == nil
		}
		updated, err := editConfig(data, old, *next, state)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, updated) || (data == nil) != (updated == nil) {
			plan.changes = append(plan.changes, change{path, data, updated})
		}
	}
	return nil
}

func (plan *installationPlan) skills(m *Manager, dir string, old registration, next *registration) error {
	claimed := m.claimedSkills(dir, old.ID)
	for _, name := range Skills() {
		selected := slices.Contains(next.Skills, name)
		if !selected && !slices.Contains(old.Skills, name) {
			continue
		}
		if claimed[name] {
			if selected {
				return fmt.Errorf("skill already managed by another registration: %s", name)
			}
			continue
		}
		state, files, err := m.skill(dir, name, old)
		if err != nil {
			return err
		}
		if selected && state == Conflict {
			if !slices.Contains(old.Skills, name) {
				return fmt.Errorf("skill already exists: %s", name)
			}
			plan.kept = append(plan.kept, name)
			for path, hash := range old.Files {
				if strings.HasPrefix(path, name+"/") {
					next.Files[path] = hash
				}
			}
			continue
		}
		for path, file := range files {
			if !selected || file.after == nil {
				if hash, managed := old.Files[path]; !managed || file.before == nil {
					continue
				} else if sha256.Sum256(file.before) != hash {
					plan.kept = append(plan.kept, file.path)
					continue
				}
				file.after = nil
			} else {
				next.Files[path] = sha256.Sum256(file.after)
			}
			if !bytes.Equal(file.before, file.after) || (file.before == nil) != (file.after == nil) {
				plan.changes = append(plan.changes, file)
			}
		}
	}
	return nil
}
