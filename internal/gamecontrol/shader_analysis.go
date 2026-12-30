package gamecontrol

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

func (c *Controller) ShaderStatus(
	ctx context.Context,
	session string,
	cmd gamelink.ShaderAnalysis,
) (gamelink.ShaderAnalysisState, error) {
	return request[gamelink.ShaderAnalysisState](ctx, c, session, gamelink.CapabilityShaderAnalysis, cmd)
}

func (m *Monitor) ShaderAnalysis(
	ctx context.Context,
	owner, session, handle string,
	action uint8,
) (string, gamelink.ShaderAnalysisState, error) {
	var empty gamelink.ShaderAnalysisState
	if _, err := m.games.resolve(session, gamelink.CapabilityShaderAnalysis); err != nil {
		return "", empty, err
	}
	if action == gamelink.ShaderStatus && handle == "" {
		state, err := m.games.ShaderStatus(ctx, session, gamelink.ShaderAnalysis{})
		return "", state, err
	}
	release, err := m.games.acquire(ctx, session, 0)
	if err != nil {
		return "", empty, err
	}
	defer release()
	m.mu.Lock()
	job := m.shaderSessions[session]
	m.mu.Unlock()
	begin := action == gamelink.ShaderBegin
	if begin {
		if job.id != 0 && time.Now().Before(job.expires) {
			return "", empty, errors.New("BUSY: shader collection active")
		}
		job = newLease(owner)
		job.expires = time.Now().Add(5 * time.Minute)
	} else if !job.owned(owner, handle) || !time.Now().Before(job.expires) {
		return "", empty, errors.New("UNKNOWN_SHADER_ANALYSIS")
	}
	state, err := m.games.ShaderStatus(ctx, session, gamelink.ShaderAnalysis{Action: action, ID: job.id})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && state.Active != (begin || action == gamelink.ShaderStatus) {
		err = errors.New("PROTOCOL_ERROR: inconsistent collection state")
	}
	if err != nil {
		var remote *gamelink.RemoteError
		if begin && !errors.As(err, &remote) {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if !m.stop(cleanup, stopRequest{session, job.id, gamelink.TypeShaderAnalysis}) {
				return "", empty, fmt.Errorf("CANCEL_UNCONFIRMED: %w", err)
			}
		}
		return "", empty, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if begin {
		m.shaderSessions[session] = job
	} else if action != gamelink.ShaderStatus {
		delete(m.shaderSessions, session)
	}
	return job.handle, state, nil
}

type shaderOwner struct{ owner, session string }

type shaderSource struct {
	id     uint64
	record []byte
	key    [32]byte
}

type ShaderExamples struct {
	Mode                     uint8
	Include, Exclude, Review []string
}

type shaderRule struct {
	examples ShaderExamples
	body     []byte
	live     []uint64
}

type shaderHandle struct {
	source shaderSource
	recent *list.Element // nil while a stored rule needs this source
}

type shaderStore struct {
	recent  list.List
	expires time.Time
	sources map[string]*shaderHandle
	handles map[uint64]string
	records map[[32]byte]string
	rules   map[string]shaderRule
	bytes   int
}

const externalShader uint64 = 1 << 63
const shaderChunk = 256 << 10
const shaderStoreLimit = 64 << 20
const shaderHandleLimit = 16384

var errShaderLimit = errors.New("SHADER_LIMIT: narrow the selection")
var errShaderProtocol = errors.New("PROTOCOL_ERROR: inconsistent shader reply")

// One transfer owns both the upload and the reply artifact on this game connection.
type ShaderBatch struct {
	monitor  *Monitor
	key      shaderOwner
	store    *shaderStore
	imported []shaderSource
	indexes  map[[32]byte]uint64
	bytes    int
}

func (m *Monitor) Shaders(owner, session string) (*ShaderBatch, error) {
	if _, err := m.games.resolve(session, gamelink.CapabilityShaderAnalysis); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shaderTransfers[session] {
		return nil, errors.New("BUSY: shader query in progress")
	}
	key := shaderOwner{owner, session}
	store := m.shaderStores[key]
	if store == nil && len(m.shaderStores) >= 16 {
		return nil, errShaderLimit
	}
	if store == nil || !time.Now().Before(store.expires) {
		store = &shaderStore{
			sources: make(map[string]*shaderHandle),
			handles: make(map[uint64]string),
			records: make(map[[32]byte]string),
			rules:   make(map[string]shaderRule),
		}
		m.shaderStores[key] = store
	}
	store.expires = time.Now().Add(5 * time.Minute)
	m.shaderTransfers[session] = true
	return &ShaderBatch{monitor: m, key: key, store: store, indexes: make(map[[32]byte]uint64)}, nil
}

func (b *ShaderBatch) Close() {
	b.monitor.mu.Lock()
	defer b.monitor.mu.Unlock()
	delete(b.monitor.shaderTransfers, b.key.session)
}

func (b *ShaderBatch) ID(handle string) (uint64, error) {
	item, ok := b.store.sources[handle]
	if !ok {
		return 0, errors.New("UNKNOWN_SHADER: refresh the shader selection")
	}
	if item.recent != nil {
		b.store.recent.MoveToFront(item.recent)
	}
	source := item.source
	if source.id != 0 {
		return source.id, nil
	}
	return b.Import(source.record)
}

func (b *ShaderBatch) Import(data []byte) (uint64, error) {
	key := sha256.Sum256(data)
	if id, ok := b.indexes[key]; ok {
		return id, nil
	}
	if len(data) == 0 || len(data) > 4<<20 || len(b.imported) >= 8192 || b.bytes+4+len(data) > 32<<20 {
		return 0, errShaderLimit
	}
	id := externalShader | uint64(len(b.imported))
	b.imported = append(b.imported, shaderSource{record: data, key: key})
	b.indexes[key] = id
	b.bytes += 4 + len(data)
	return id, nil
}

func (s *shaderStore) evict() bool {
	oldest := s.recent.Back()
	if oldest == nil {
		return false
	}
	key := s.recent.Remove(oldest).(string)
	old := s.sources[key].source
	delete(s.sources, key)
	if old.id != 0 {
		delete(s.handles, old.id)
	} else {
		delete(s.records, old.key)
		s.bytes -= len(old.record)
	}
	return true
}

func (b *ShaderBatch) Handle(id uint64) (string, error) {
	store := b.store
	var source shaderSource
	var h string
	if id&externalShader != 0 {
		i := id ^ externalShader
		if i >= uint64(len(b.imported)) {
			return "", errShaderProtocol
		}
		source = b.imported[i]
		h = store.records[source.key]
	} else {
		if id == 0 {
			return "", errShaderProtocol
		}
		source.id = id
		h = store.handles[id]
	}
	if h != "" {
		if item := store.sources[h]; item.recent != nil {
			store.recent.MoveToFront(item.recent)
		}
		return h, nil
	}
	for store.recent.Len() >= shaderHandleLimit || store.bytes+len(source.record) > shaderStoreLimit {
		if !store.evict() {
			return "", errShaderLimit
		}
	}
	h = rand.Text()
	store.sources[h] = &shaderHandle{source, store.recent.PushFront(h)}
	store.bytes += len(source.record)
	if source.id == 0 {
		store.records[source.key] = h
	} else {
		store.handles[id] = h
	}
	return h, nil
}

func (b *ShaderBatch) Scope(ctx context.Context, capture string) ([]uint64, bool, error) {
	if capture == "" {
		return nil, false, nil
	}
	_, inv, _, err := b.monitor.inventory(ctx, b.key.owner, b.key.session, capture, []string{"shaders"})
	if err != nil {
		return nil, false, err
	}
	var ids []uint64
	partial := len(inv.Issues) != 0
	for _, r := range inv.Resources {
		if len(r.ShaderRecord) == 0 {
			partial = true
			continue
		}
		id, err := b.Import(r.ShaderRecord)
		if err != nil {
			return nil, false, err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, true, errors.New("NO_SHADER_RECORDS: enable capture_shader_fingerprints before capture")
	}
	return ids, partial, nil
}

func (b *ShaderBatch) transfer(ctx context.Context, part gamelink.ShaderArtifact) (gamelink.ShaderArtifact, error) {
	reply, err := request[gamelink.ShaderArtifact](
		ctx,
		b.monitor.games,
		b.key.session,
		gamelink.CapabilityShaderAnalysis,
		part,
	)
	if err == nil &&
		(reply.ID != part.ID || reply.Size != part.Size || reply.Offset != part.Offset+uint32(len(part.Data))) {
		err = errShaderProtocol
	}
	return reply, err
}

func (b *ShaderBatch) run(ctx context.Context, cmd gamelink.Message) (gamelink.ShaderPage, []byte, error) {
	var empty gamelink.ShaderPage
	if b.bytes > 0 {
		data := make([]byte, 0, b.bytes)
		for _, src := range b.imported {
			data = binary.LittleEndian.AppendUint32(data, uint32(len(src.record)))
			data = append(data, src.record...)
		}
		id := operationID()
		for start := 0; start < len(data); start += shaderChunk {
			part := gamelink.ShaderArtifact{
				ID:     id,
				Size:   uint32(len(data)),
				Offset: uint32(start),
				Data:   data[start:min(len(data), start+shaderChunk)],
			}
			ack, err := b.transfer(ctx, part)
			if err != nil {
				return empty, nil, err
			}
			if len(ack.Data) != 0 {
				return empty, nil, errShaderProtocol
			}
		}
		switch v := cmd.(type) {
		case gamelink.ShaderQuery:
			v.Upload = id
			cmd = v
		case gamelink.ShaderCompare:
			v.Upload = id
			cmd = v
		case gamelink.ShaderRule:
			v.Upload = id
			cmd = v
		}
	}
	reply, err := request[gamelink.ShaderPage](
		ctx,
		b.monitor.games,
		b.key.session,
		gamelink.CapabilityShaderAnalysis,
		cmd,
	)
	if err != nil {
		return empty, nil, err
	}
	if reply.Size > 8<<20 || (reply.Size == 0) != (reply.Artifact == 0) || len(reply.Rows) > 512 ||
		reply.Expected > reply.Total || reply.Inconclusive > reply.Evaluated || reply.Inconclusive != 0 && !reply.Incomplete {
		return empty, nil, errShaderProtocol
	}
	for _, row := range reply.Rows {
		if row.ID == 0 || row.ID&externalShader != 0 && row.ID^externalShader >= uint64(len(b.imported)) ||
			row.OperationOverlap > 1000 ||
			row.TripleOverlap > 1000 {
			return empty, nil, errShaderProtocol
		}
	}
	data := make([]byte, 0, reply.Size)
	for len(data) < int(reply.Size) {
		part := gamelink.ShaderArtifact{ID: reply.Artifact, Size: reply.Size, Offset: uint32(len(data))}
		chunk, err := b.transfer(ctx, part)
		if err != nil {
			return empty, nil, err
		}
		if len(chunk.Data) != min(shaderChunk, int(reply.Size)-len(data)) {
			return empty, nil, errShaderProtocol
		}
		data = append(data, chunk.Data...)
	}
	return reply, data, nil
}

func (b *ShaderBatch) Query(ctx context.Context, q gamelink.ShaderQuery) (gamelink.ShaderPage, []byte, error) {
	reply, data, err := b.run(ctx, q)
	if err == nil &&
		(len(reply.Rows) > int(q.Limit) || len(reply.Rows) > int(reply.Total) || (q.Inspect && reply.Total == 1) != (len(data) > 0) || len(q.Scope) == 0 && reply.Generation == 0 || q.Generation != 0 && reply.Generation != q.Generation) {
		err = errShaderProtocol
	}
	return reply, data, err
}

func (b *ShaderBatch) Compare(ctx context.Context, ref, candidate uint64, slots string) (gamelink.ShaderPage, error) {
	reply, _, err := b.run(ctx, gamelink.ShaderCompare{Reference: ref, Candidate: candidate, Slots: slots})
	if err == nil && (len(reply.Rows) != 2 || reply.Rows[0].ID != ref || reply.Rows[1].ID != candidate) {
		err = errShaderProtocol
	}
	return reply, err
}

func (b *ShaderBatch) ruleRequest(examples ShaderExamples) (gamelink.ShaderRule, error) {
	q := gamelink.ShaderRule{Mode: examples.Mode}
	if len(examples.Include) == 0 || len(examples.Include) > 64 || len(examples.Exclude)+len(examples.Review) > 512 {
		return q, errShaderLimit
	}
	for _, group := range []struct {
		handles []string
		ids     *[]uint64
	}{{examples.Include, &q.Include}, {examples.Exclude, &q.Exclude}, {examples.Review, &q.Review}} {
		for _, handle := range group.handles {
			id, err := b.ID(handle)
			if err != nil {
				return q, err
			}
			*group.ids = append(*group.ids, id)
		}
	}
	return q, nil
}

func (b *ShaderBatch) Generate(ctx context.Context, examples ShaderExamples) (string, gamelink.ShaderPage, error) {
	q, err := b.ruleRequest(examples)
	if err != nil {
		return "", gamelink.ShaderPage{}, err
	}
	reply, body, err := b.run(ctx, q)
	if err != nil {
		return "", reply, err
	}
	if len(body) == 0 || len(reply.Rows) != len(q.Review) || reply.Tested != (len(q.Exclude) > 0) {
		return "", reply, errShaderProtocol
	}
	if len(b.store.rules) >= 64 || b.store.bytes+len(body) > shaderStoreLimit {
		return "", reply, errShaderLimit
	}
	id := rand.Text()
	rule := shaderRule{examples: examples, body: body}
	for _, group := range [][]string{examples.Include, examples.Exclude, examples.Review} {
		for _, h := range group {
			item := b.store.sources[h]
			if item.source.id != 0 {
				rule.live = append(rule.live, item.source.id)
			}
			if item.recent != nil {
				b.store.recent.Remove(item.recent)
				item.recent = nil
			}
		}
	}
	b.store.rules[id] = rule
	b.store.bytes += len(body)
	return id, reply, nil
}

func (b *ShaderBatch) Validate(
	ctx context.Context,
	id string,
	scope []uint64,
	generation uint64,
	offset uint32,
	limit uint16,
) (gamelink.ShaderPage, error) {
	rule, ok := b.store.rules[id]
	if !ok {
		return gamelink.ShaderPage{}, errors.New("UNKNOWN_SHADER_RULE")
	}
	q, err := b.ruleRequest(rule.examples)
	if err != nil {
		return gamelink.ShaderPage{}, err
	}
	q.Validate, q.Scope, q.Generation, q.Offset, q.Limit = true, scope, generation, offset, limit
	reply, _, err := b.run(ctx, q)
	if err == nil &&
		(len(reply.Rows) > int(limit) || len(reply.Rows) > int(reply.Total) || len(scope) == 0 && reply.Generation == 0 || generation != 0 && reply.Generation != generation) {
		err = errShaderProtocol
	}
	return reply, err
}

func (b *ShaderBatch) Export(ctx context.Context, id, section string) (string, error) {
	rule, ok := b.store.rules[id]
	if !ok {
		return "", errors.New("UNKNOWN_SHADER_RULE")
	}
	suffix, ok := strings.CutPrefix(section, "FingerprintOverride")
	if !ok || len(suffix) == 0 || len(section) > 128 ||
		strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
		return "", errors.New("INVALID_ARGUMENT: expected FingerprintOverride and an alphanumeric or underscore suffix")
	}
	if len(rule.live) > 0 {
		if _, err := b.Validate(ctx, id, rule.live, 0, 0, 1); err != nil {
			return "", err
		}
	}
	store := b.monitor.games.data
	if store == nil {
		return "", errors.New("UNAVAILABLE: app data")
	}
	dir, err := store.EnsureDir(appdata.ShaderDraftsDir)
	if err != nil {
		return "", err
	}
	root, err := platform.FinalPath(store.Root())
	if err != nil {
		return "", err
	}
	physical, err := platform.FinalPath(dir)
	if err != nil || !platform.SamePathFold(filepath.Join(root, appdata.ShaderDraftsDir), physical) {
		return "", errors.New("INVALID_DRAFT_LOCATION")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path := filepath.Join(physical, rand.Text()+".ini.disabled")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString("[" + section + "]\n")
	if err == nil {
		_, err = f.Write(rule.body)
	}
	if err = errors.Join(err, f.Close(), ctx.Err()); err != nil {
		return "", errors.Join(err, os.Remove(path))
	}
	return path, nil
}

func (m *Monitor) ShaderAPI(session string) (string, error) {
	for _, s := range m.games.Sessions() {
		if s.ID == session && s.ID != "" {
			return s.API, nil
		}
	}
	return "", ErrDisconnected
}

func (m *Monitor) SaveShaderBaseline(
	ctx context.Context,
	owner, session, label string,
	hashes []uint64,
) (Baseline, error) {
	if len(hashes) == 0 || len(hashes) > 64 || len(label) > 128 {
		return Baseline{}, errShaderLimit
	}
	importer, err := m.sessionImporter(session)
	if err != nil {
		return Baseline{}, err
	}
	api, err := m.ShaderAPI(session)
	if err != nil {
		return Baseline{}, err
	}
	b, err := m.Shaders(owner, session)
	if err != nil {
		return Baseline{}, err
	}
	defer b.Close()
	inv := frameanalysis.Inventory{API: api}
	var size int
	var generation uint64
	slices.Sort(hashes)
	for _, hash := range slices.Compact(hashes) {
		page, data, err := b.Query(
			ctx,
			gamelink.ShaderQuery{Generation: generation, Hash: hash, Inspect: true, Limit: 2},
		)
		if err != nil {
			return Baseline{}, err
		}
		if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].Status != "ready" || page.Rows[0].Hash != hash {
			return Baseline{}, errors.New("UNRESOLVED_SHADER: an unambiguous ready shader is required")
		}
		row := page.Rows[0]
		generation = page.Generation
		size += len(data)
		if size > baselineLimit {
			return Baseline{}, errShaderLimit
		}
		report, err := frameanalysis.LiveShader(api, row.ID, data, frameanalysis.ShaderOptions{Stage: row.Stage})
		if err != nil {
			return Baseline{}, err
		}
		if report.Hash != fmt.Sprintf("%016x", hash) {
			return Baseline{}, errShaderProtocol
		}
		inv.Resources = append(
			inv.Resources,
			frameanalysis.ResourceFeatures{
				Kind:         "shader",
				Hash:         report.Hash,
				Slot:         row.Stage,
				ShaderRecord: data,
				Usage:        report.Usage,
				Format:       report.Format,
			},
		)
	}
	return m.saveInventory(ctx, importer, label, inv)
}
