package gamecontrol

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
)

type ModLibrary interface {
	CaptureOwners(ctx context.Context, importer string, paths []string) map[string]string
	OverrideHashes(ctx context.Context, importer, directory string) ([]string, error)
}

type Baseline struct {
	ID        string   `json:"baseline"`
	Label     string   `json:"label"`
	Version   int      `json:"version"`
	Importer  string   `json:"importer"`
	API       string   `json:"api"`
	Created   string   `json:"created"`
	Resources int      `json:"resources"`
	Issues    []string `json:"issues,omitempty"`
}

const baselineLimit = 16 << 20

var errInvalidBaseline = errors.New("INVALID_BASELINE")

func (m *Monitor) sessionImporter(session string) (string, error) {
	for _, s := range m.games.links.States() {
		if s.Status == gamelink.StatusConnected && m.games.sessionID(s.Session) == session {
			return s.Importer, nil
		}
	}
	return "", ErrDisconnected
}

func (m *Monitor) OverrideHashes(ctx context.Context, session, mod string) ([]string, error) {
	importer, err := m.sessionImporter(session)
	if err != nil {
		return nil, err
	}
	if m.games.modLibrary == nil {
		return nil, errors.New("UNAVAILABLE: mod library")
	}
	return m.games.modLibrary.OverrideHashes(ctx, importer, mod)
}

func (m *Monitor) inventory(
	ctx context.Context,
	owner, session, capture string,
	include []string,
) (*frameanalysis.Index, frameanalysis.Inventory, frameanalysis.ReadBuffer, error) {
	for _, s := range include {
		if s != "buffers" && s != "textures" && s != "shaders" {
			return nil, frameanalysis.Inventory{}, nil, errors.New("INVALID_ARGUMENT: unknown resource type")
		}
	}
	idx, err := m.Index(ctx, owner, session, capture)
	if err != nil {
		return nil, frameanalysis.Inventory{}, nil, err
	}
	read := func(f frameanalysis.File, read func(io.ReaderAt) error) error {
		return m.readCaptureFile(ctx, owner, session, capture, f, read)
	}
	inv, err := idx.Inventory(ctx, include, read)
	if err == nil {
		m.mu.Lock()
		state := m.history[capture].state
		m.mu.Unlock()
		if state.Phase != gamelink.AnalysisComplete {
			inv.Issues = append(inv.Issues, "INCOMPLETE_CAPTURE")
		}
	}
	return idx, inv, read, err
}

func (m *Monitor) Reference(
	ctx context.Context,
	owner, session, capture string,
	include []string,
) (frameanalysis.Inventory, error) {
	idx, inv, read, err := m.inventory(ctx, owner, session, capture, include)
	if err != nil {
		return inv, err
	}
	if len(inv.Resources) == 0 {
		return inv, errors.New("NO_RESOURCES: capture game bindings with hashes")
	}
	all := make([]int, len(inv.Resources))
	for i := range all {
		all[i] = i
	}
	err = idx.Enrich(ctx, &inv, all, read)
	return inv, err
}

func (m *Monitor) MatchHashes(
	ctx context.Context,
	owner, session, capture string,
	before frameanalysis.Inventory,
	hashes []string,
	topK int,
	evidence bool,
) ([]frameanalysis.HashMatch, []string, error) {
	idx, after, read, err := m.inventory(ctx, owner, session, capture, nil)
	if err != nil {
		return nil, nil, err
	}
	return idx.Match(ctx, before, after, hashes, topK, evidence, read)
}

func (m *Monitor) SaveBaseline(
	ctx context.Context,
	owner, session, capture, label string,
	include []string,
) (Baseline, error) {
	var out Baseline
	if len(label) > 128 {
		return out, errors.New("INVALID_ARGUMENT: label exceeds 128 bytes")
	}
	importer, err := m.sessionImporter(session)
	if err != nil {
		return out, err
	}
	inv, err := m.Reference(ctx, owner, session, capture, include)
	if err != nil {
		return out, err
	}
	return m.saveInventory(ctx, importer, label, inv)
}

func (m *Monitor) saveInventory(
	ctx context.Context,
	importer, label string,
	inv frameanalysis.Inventory,
) (Baseline, error) {
	out := Baseline{
		ID:        rand.Text(),
		Label:     label,
		Version:   1,
		Importer:  importer,
		API:       inv.API,
		Created:   time.Now().UTC().Format(time.RFC3339Nano),
		Resources: len(inv.Resources),
		Issues:    inv.Issues,
	}
	header, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	data, err := json.Marshal(inv.Resources)
	if err != nil {
		return out, err
	}
	if len(header)+len(data)+1 > baselineLimit {
		return out, errors.New("BASELINE_LIMIT: narrow the capture")
	}
	c := m.games
	c.baselineMu.Lock()
	defer c.baselineMu.Unlock()
	if c.data == nil {
		return out, errors.New("UNAVAILABLE: app data")
	}
	dir, err := c.data.EnsureDir(appdata.HashBaselinesDir)
	if err != nil {
		return out, err
	}
	release, err := diskio.AcquireDir(ctx, dir)
	if err != nil {
		return out, err
	}
	defer release()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	if len(entries) >= 16 {
		return out, errors.New("BASELINE_LIMIT: delete a baseline before saving another")
	}
	if err = ctx.Err(); err != nil {
		return out, err
	}
	return out, c.data.WriteFile(
		filepath.Join(appdata.HashBaselinesDir, out.ID+".jsonl"),
		append(append(header, '\n'), data...),
		0600,
	)
}

func (c *Controller) baselineDir() (string, error) {
	if c.data == nil {
		return "", errors.New("UNAVAILABLE: app data")
	}
	return c.data.Resolve(appdata.HashBaselinesDir)
}

func readBaseline(ctx context.Context, dir, id string, full bool) (Baseline, frameanalysis.Inventory, error) {
	var meta Baseline
	var inv frameanalysis.Inventory
	if len(id) != 26 || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return meta, inv, errors.New("INVALID_ARGUMENT: invalid baseline ID")
	}
	path := filepath.Join(dir, id+".jsonl")
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return meta, inv, err
	}
	defer release()
	info, err := os.Lstat(path)
	if err != nil || reparse(info) || !info.Mode().IsRegular() || info.Size() > baselineLimit {
		return meta, inv, errors.New("UNKNOWN_BASELINE")
	}
	f, err := os.Open(path)
	if err != nil {
		return meta, inv, err
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(io.LimitReader(f, baselineLimit))
	if dec.Decode(&meta) != nil || meta.ID != id || meta.Version != 1 || meta.Resources <= 0 || meta.Resources > 16384 {
		return meta, inv, errInvalidBaseline
	}
	if full {
		inv.API, inv.Issues = meta.API, meta.Issues
		if dec.Decode(&inv.Resources) != nil || len(inv.Resources) != meta.Resources ||
			dec.Decode(new(json.RawMessage)) != io.EOF {
			return meta, inv, errInvalidBaseline
		}
	}
	return meta, inv, ctx.Err()
}

func (m *Monitor) LoadBaseline(ctx context.Context, session, id string) (frameanalysis.Inventory, error) {
	var empty frameanalysis.Inventory
	importer, err := m.sessionImporter(session)
	if err != nil {
		return empty, err
	}
	dir, err := m.games.baselineDir()
	if err != nil {
		return empty, err
	}
	meta, inv, err := readBaseline(ctx, dir, id, true)
	if err != nil {
		return empty, err
	}
	if !strings.EqualFold(importer, meta.Importer) {
		return empty, errors.New("INCOMPATIBLE: baseline belongs to a different importer")
	}
	return inv, nil
}

func (m *Monitor) ListBaselines(ctx context.Context) ([]Baseline, error) {
	dir, err := m.games.baselineDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Baseline{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Baseline
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), ".jsonl"); ok {
			meta, _, err := readBaseline(ctx, dir, id, false)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				meta = Baseline{ID: id, Issues: []string{"INVALID_BASELINE"}}
			}
			out = append(out, meta)
		}
	}
	slices.SortFunc(out, func(a, b Baseline) int { return strings.Compare(b.Created, a.Created) })
	return out, nil
}

func (m *Monitor) DeleteBaseline(ctx context.Context, id string) error {
	c := m.games
	c.baselineMu.Lock()
	defer c.baselineMu.Unlock()
	dir, err := c.baselineDir()
	if err != nil {
		return err
	}
	_, _, err = readBaseline(ctx, dir, id, false)
	if err != nil && !errors.Is(err, errInvalidBaseline) {
		return err
	}
	return os.Remove(filepath.Join(dir, id+".jsonl"))
}
