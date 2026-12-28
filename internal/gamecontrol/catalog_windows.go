package gamecontrol

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

const captureLifetime = 30 * time.Minute

type captureRecord struct {
	owners map[string]string
	lease
	session  string
	state    gamelink.AnalysisState
	index    *frameanalysis.Index
	accessed time.Time
}

type Capture struct {
	ID      string
	State   gamelink.AnalysisState
	Expires time.Time
}

func (m *Monitor) captureOwners(ctx context.Context, session, dir string) map[string]string {
	if m.games.modLibrary == nil {
		return nil
	}
	importer, err := m.sessionImporter(session)
	if err != nil {
		return nil
	}
	root, err := m.openCapture(ctx, session, dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	file, err := openResult(ctx, root, frameanalysis.PassFile)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	paths, err := frameanalysis.PassPaths(ctx, file)
	if err != nil || len(paths) == 0 {
		return nil
	}
	return m.games.modLibrary.CaptureOwners(ctx, importer, paths)
}

func (m *Monitor) rememberCapture(ctx context.Context, session string, job lease, state gamelink.AnalysisState) {
	if !validDirectory(state.Directory, job.id) {
		return
	}
	var owners map[string]string
	if state.Phase == gamelink.AnalysisComplete || state.Phase == gamelink.AnalysisPartial {
		owners = m.captureOwners(ctx, session, state.Directory)
		if ctx.Err() != nil {
			return
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.captures[session] != job || time.Now().After(job.expires) {
		return
	}
	if _, ok := m.history[job.handle]; ok {
		return
	}
	if len(m.history) >= 16 {
		var oldest captureRecord
		for _, entry := range m.history {
			if oldest.id == 0 || entry.expires.Before(oldest.expires) {
				oldest = entry
			}
		}
		delete(m.history, oldest.handle)
	}
	m.history[job.handle] = captureRecord{lease: job, session: session, state: state, owners: owners}
}

func (m *Monitor) Captures(ctx context.Context, owner, session string, handles []string) ([]Capture, error) {
	if _, err := m.games.resolve(session, gamelink.CapabilityAnalysis); err != nil {
		return nil, err
	}
	if len(handles) > 16 || (owner == "" || owner == StatelessOwner) && len(handles) == 0 {
		return nil, errors.New("INVALID_ARGUMENT: supply up to 16 private IDs, required for stateless clients")
	}
	m.mu.Lock()
	current := m.captures[session]
	_, archived := m.history[current.handle]
	m.mu.Unlock()
	var refreshErr error
	if !archived && current.owner == owner && time.Now().Before(current.expires) &&
		(len(handles) == 0 || slices.Contains(handles, current.handle)) {
		_, _, refreshErr = m.Analyse(ctx, owner, AnalysisRequest{Session: session, Capture: current.handle})
	}

	out := make([]Capture, 0)
	m.mu.Lock()
	for id, entry := range m.history {
		if entry.owner == owner && entry.session == session && time.Now().Before(entry.expires) &&
			(len(handles) == 0 || slices.Contains(handles, id)) {
			out = append(out, Capture{ID: id, State: entry.state, Expires: entry.expires})
		}
	}
	m.mu.Unlock()
	if refreshErr != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var remote *gamelink.RemoteError
		transient := errors.Is(refreshErr, errGameTimeout) || errors.As(refreshErr, &remote) && remote.Code == "BUSY"
		if len(out) == 0 || !transient {
			return nil, refreshErr
		}
	}
	slices.SortFunc(out, func(a, b Capture) int { return b.Expires.Compare(a.Expires) })
	return out, nil
}

func openResult(ctx context.Context, root *os.Root, name string) (*os.File, error) {
	entry, err := root.Lstat(name)
	if err != nil || !entry.Mode().IsRegular() || reparse(entry) {
		return nil, errors.New("UNTRUSTED_CAPTURE: expected a regular file")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if err := verifyLinks(ctx, root, file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func verifyLinks(ctx context.Context, root *os.Root, file *os.File) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return err
	}
	if info.NumberOfLinks == 1 {
		return nil
	}
	if name := filepath.Base(file.Name()); name == "log.txt" || frameanalysis.MetadataName(name) {
		return errors.New("UNTRUSTED_CAPTURE: linked log or metadata")
	}
	id, err := platform.FileIdentity(file)
	if err != nil {
		return err
	}
	files, err := captureFiles(ctx, root)
	if err != nil {
		return err
	}
	release, err := diskio.AcquireDir(ctx, root.Name())
	if err != nil {
		return err
	}
	defer release()
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	var found uint32
	for _, candidate := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if candidate.Bytes != size {
			continue
		}
		other, err := root.Open(filepath.FromSlash(candidate.Name))
		if err != nil {
			return err
		}
		identity, err := platform.FileIdentity(other)
		_ = other.Close()
		if err != nil {
			return err
		}
		if identity == id {
			found++
			if found == info.NumberOfLinks {
				return nil
			}
		}
	}
	return errors.New("UNTRUSTED_CAPTURE: file has links outside the capture")
}

func (m *Monitor) Index(ctx context.Context, owner, session, handle string) (*frameanalysis.Index, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case m.indexGate <- struct{}{}:
	}
	defer func() { <-m.indexGate }()
	root, err := m.captureRoot(ctx, owner, session, handle)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	m.mu.Lock()
	record, exists := m.history[handle]
	if exists && record.index != nil {
		record.accessed = time.Now()
		m.history[handle] = record
	}
	m.mu.Unlock()
	if !exists {
		return nil, errors.New("UNKNOWN_CAPTURE")
	}
	if record.index != nil {
		return record.index, nil
	}

	log, err := openResult(ctx, root, "log.txt")
	if err != nil {
		return nil, err
	}
	defer func() { _ = log.Close() }()
	files, err := captureFiles(ctx, root)
	if err != nil {
		return nil, err
	}
	release, err := diskio.AcquireDir(ctx, root.Name())
	if err != nil {
		return nil, err
	}
	defer release()
	index, err := frameanalysis.Parse(ctx, log)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		index.Attach(file.Name, file.Bytes)
		if file.Name == frameanalysis.PassFile {
			metadata, err := openResult(ctx, root, file.Name)
			if err == nil {
				err = index.LoadPasses(ctx, metadata, record.owners)
				_ = metadata.Close()
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				index.BindingIssues = append(index.BindingIssues, "PASS_METADATA_UNAVAILABLE")
			}
		}
		if file.Name == "bindings.jsonl" {
			bindings, err := openResult(ctx, root, file.Name)
			if err == nil {
				err = index.LoadBindings(ctx, bindings)
				_ = bindings.Close()
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				index.BindingIssues = append(index.BindingIssues, "BINDING_METADATA_UNAVAILABLE")
			}
		}
	}
	if err := index.Finalize(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.history[handle]; !ok {
		return nil, errors.New("UNKNOWN_CAPTURE")
	}
	var oldest captureRecord
	cached := 0
	for _, entry := range m.history {
		if entry.index == nil {
			continue
		}
		cached++
		if oldest.index == nil || entry.accessed.Before(oldest.accessed) {
			oldest = entry
		}
	}
	if cached >= 2 {
		oldest.index = nil
		m.history[oldest.handle] = oldest
	}
	record.accessed = time.Now()
	record.index = index
	m.history[handle] = record
	return index, nil
}

type Resource struct {
	Session string `json:"session"`
	Capture string `json:"capture"`
	ID      string `json:"resource" jsonschema:"Resource ID from a draw binding, scoped to this capture"`
}

func (m *Monitor) Resource(
	ctx context.Context,
	owner string,
	ref Resource,
	offset int64,
	length int,
) (frameanalysis.File, []byte, error) {
	var empty frameanalysis.File
	if length < 0 || length > 65536 || offset < 0 {
		return empty, nil, errors.New("INVALID_ARGUMENT: invalid byte range")
	}
	index, err := m.Index(ctx, owner, ref.Session, ref.Capture)
	if err != nil {
		return empty, nil, err
	}
	result, ok := index.File(ref.ID)
	if !ok {
		return empty, nil, errors.New("UNKNOWN_RESOURCE")
	}
	if offset > result.Bytes {
		return empty, nil, errors.New("INVALID_ARGUMENT: offset exceeds size")
	}
	if length == 0 {
		if result.Format != "dds" {
			return empty, nil, errors.New("UNSUPPORTED: expected a DDS resource")
		}
		if result.Bytes > 128<<20 {
			return empty, nil, errors.New("IMAGE_TOO_LARGE: DDS exceeds 128 MiB")
		}
		length = int(result.Bytes)
	}
	var data []byte
	err = m.readCaptureFile(ctx, owner, ref.Session, ref.Capture, result, func(file io.ReaderAt) error {
		data = make([]byte, min(int64(length), result.Bytes-offset))
		_, err := file.ReadAt(data, offset)
		return err
	})
	if err != nil {
		return empty, nil, err
	}
	return result, data, nil
}

func (m *Monitor) TraceOverride(
	ctx context.Context,
	owner, session string,
	ref DrawRef,
	o frameanalysis.TraceOptions,
) (frameanalysis.Trace, error) {
	idx, err := m.Index(ctx, owner, session, ref.Capture)
	if err != nil {
		return frameanalysis.Trace{}, err
	}
	return idx.Trace(ctx, ref.Draw, o, func(f frameanalysis.File, read func(io.ReaderAt) error) error {
		return m.readCaptureFile(ctx, owner, session, ref.Capture, f, read)
	})
}

func (m *Monitor) InspectShader(
	ctx context.Context,
	owner, session, capture string,
	o frameanalysis.ShaderOptions,
) (frameanalysis.ShaderReport, error) {
	idx, err := m.Index(ctx, owner, session, capture)
	if err != nil {
		return frameanalysis.ShaderReport{}, err
	}
	return idx.InspectShader(ctx, o, func(f frameanalysis.File, read func(io.ReaderAt) error) error {
		return m.readCaptureFile(ctx, owner, session, capture, f, read)
	})
}

func (m *Monitor) InspectBuffer(
	ctx context.Context,
	owner, session, capture string,
	o frameanalysis.BufferOptions,
) (frameanalysis.BufferReport, []byte, error) {
	idx, err := m.Index(ctx, owner, session, capture)
	if err != nil {
		return frameanalysis.BufferReport{}, nil, err
	}
	return idx.InspectBuffer(ctx, o, func(f frameanalysis.File, read func(io.ReaderAt) error) error {
		return m.readCaptureFile(ctx, owner, session, capture, f, read)
	})
}

func (m *Monitor) readCaptureFile(
	ctx context.Context,
	owner, session, capture string,
	result frameanalysis.File,
	read func(io.ReaderAt) error,
) error {
	root, err := m.captureRoot(ctx, owner, session, capture)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	file, err := openResult(ctx, root, result.Name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	stat, err := file.Stat()
	if err != nil || stat.Size() != result.Bytes {
		return errors.New("RESOURCE_CHANGED: check the capture folder")
	}
	release, err := diskio.Acquire(ctx, file.Name())
	if err != nil {
		return err
	}
	defer release()
	if err := read(file); err != nil {
		return err
	}
	return ctx.Err()
}
