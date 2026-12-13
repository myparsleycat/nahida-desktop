package modelviewer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/nzst"
	"nahida.live/desktop/internal/platform"
)

const (
	modelViewerZstdExtension           = ".zst"
	modelViewerInspectionDecoderMemory = 64 << 20
)

var errModelViewerInspectionLimit = errors.New("decoded viewer inspection exceeds its byte limit")

func modelViewerIsZstdPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), modelViewerZstdExtension)
}

// modelViewerResourceExtension returns the underlying asset extension for
// names such as Body.buf.zst and Diffuse.dds.zst.
func modelViewerResourceExtension(path string) string {
	if modelViewerIsZstdPath(path) {
		path = strings.TrimSuffix(path, filepath.Ext(path))
	}
	return strings.ToLower(filepath.Ext(path))
}

func modelViewerResourceNameWithoutCompressionSuffix(path string) string {
	if modelViewerIsZstdPath(path) {
		return strings.TrimSuffix(path, filepath.Ext(path))
	}
	return path
}

func modelViewerResourceStem(filename string) string {
	name := filepath.Base(modelViewerResourceNameWithoutCompressionSuffix(filename))
	return strings.TrimSuffix(name, filepath.Ext(name))
}

type modFiles struct {
	ctx       context.Context
	root      string
	requested string
	store     *appdata.Store
	mu        sync.Mutex
	readers   sync.RWMutex
	closed    bool
	dir       string
	pending   map[string]*decodedModFile
	bytes     int64
	used      bool
	failure   error
}

type decodedModFile struct {
	done chan struct{}
	path string
	err  error
}

type modFileEntry struct {
	fs.DirEntry
	name string
}

func (e modFileEntry) Name() string { return e.name }

func (s *modFiles) readDir(path string) ([]fs.DirEntry, error) {
	if s == nil {
		return os.ReadDir(path)
	}
	release, err := diskio.AcquireDir(s.ctx, path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	release()
	if err != nil {
		return nil, err
	}
	return s.logicalEntries(path, entries), nil
}

func (s *modFiles) logicalEntries(path string, entries []fs.DirEntry) []fs.DirEntry {
	if s == nil || s.bound(path) == "" {
		return entries
	}
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		names[strings.ToLower(entry.Name())] = true
	}
	returnEntries := entries[:0]
	logicalNames := make(map[string]bool, len(entries))
	for _, entry := range entries {
		name, compressed := nzst.OriginalName(entry.Name())
		if !compressed || entry.IsDir() {
			returnEntries = append(returnEntries, entry)
			continue
		}
		key := strings.ToLower(name)
		if names[key] || logicalNames[key] || !entry.Type().IsRegular() ||
			!platform.NewFS().IsValidWindowsFilename(name) {
			continue
		}
		logicalNames[key] = true
		returnEntries = append(returnEntries, modFileEntry{DirEntry: entry, name: name})
	}
	return returnEntries
}

func (s *modFiles) probe(logical string) (fs.FileInfo, error) {
	info, err := os.Stat(logical)
	if s != nil && errors.Is(err, fs.ErrNotExist) && s.bound(logical) != "" {
		if archive, archiveErr := os.Lstat(logical + nzst.Extension); archiveErr != nil || !archive.IsDir() {
			return archive, archiveErr
		}
	}
	return info, err
}

func (s *modFiles) stat(logical string) (fs.FileInfo, error) {
	if s == nil {
		return os.Stat(logical)
	}
	path, err := s.path(logical)
	if err != nil {
		return nil, err
	}
	return os.Stat(path)
}

func (s *modFiles) readFile(logical string) ([]byte, error) {
	path, err := s.path(logical)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return os.ReadFile(path)
	}
	data, err := readModFile(s.ctx, path)
	if errors.Is(err, fs.ErrNotExist) && platform.SamePathFold(path, logical) {
		path, pathErr := s.path(logical)
		if pathErr != nil {
			return nil, pathErr
		}
		if !platform.SamePathFold(path, logical) {
			return readModFile(s.ctx, path)
		}
	}
	return data, err
}

func readModFile(ctx context.Context, path string) ([]byte, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	return os.ReadFile(path)
}

// path uses the load context for resources restored while loading the mod.
func (s *modFiles) path(logical string) (string, error) {
	if s == nil {
		return logical, nil
	}
	return s.pathContext(s.ctx, logical)
}

// inspectionPath restores a compressed candidate only for a bounded inspection.
// Unlike pathContext, the temporary output is ephemeral and does not consume the
// session's retained decoded-byte budget or register a persistent restoration failure.
func (s *modFiles) inspectionPath(
	ctx context.Context,
	logical string,
	limit int64,
) (string, func(), int64, error) {
	cleanup := func() {}
	if s == nil {
		return logical, cleanup, 0, nil
	}
	if limit <= 0 {
		return "", cleanup, 0, errors.New("invalid viewer inspection limit")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", cleanup, 0, err
	}
	bound := s.bound(logical)
	if bound == "" || !platform.NewFS().IsValidWindowsFilename(filepath.Base(logical)) {
		return logical, cleanup, 0, nil
	}

	archive, decodedName := "", logical
	info, statErr := os.Lstat(logical)
	if !errors.Is(statErr, fs.ErrNotExist) {
		if statErr != nil {
			return "", cleanup, 0, statErr
		}
		if info.IsDir() || !modelViewerIsZstdPath(logical) {
			return logical, cleanup, 0, nil
		}
		archive = logical
		decodedName = modelViewerResourceNameWithoutCompressionSuffix(logical)
	} else {
		archive = logical + nzst.Extension
		archiveInfo, archiveErr := os.Lstat(archive)
		if errors.Is(archiveErr, fs.ErrNotExist) || archiveErr == nil && archiveInfo.IsDir() {
			return logical, cleanup, 0, nil
		}
		if archiveErr != nil {
			return "", cleanup, 0, archiveErr
		}
	}
	return s.decodeForInspection(ctx, archive, decodedName, bound, limit)
}

// pathContext resolves a seekable resource using the lifetime of the operation
// requesting it. Draw sources outlive the load operation, so they must not use
// the load context retained by modFiles.
func (s *modFiles) pathContext(ctx context.Context, logical string) (string, error) {
	if s == nil {
		return logical, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	bound := s.bound(logical)
	if bound == "" || !platform.NewFS().IsValidWindowsFilename(filepath.Base(logical)) {
		return logical, nil
	}
	archive, decodedName := "", logical
	info, statErr := os.Lstat(logical)
	if !errors.Is(statErr, fs.ErrNotExist) {
		if statErr != nil {
			return "", statErr
		}
		if info.IsDir() || !modelViewerIsZstdPath(logical) {
			return logical, nil
		}
		archive = logical
		decodedName = modelViewerResourceNameWithoutCompressionSuffix(logical)
	} else {
		archive = logical + nzst.Extension
		archiveInfo, archiveErr := os.Lstat(archive)
		if errors.Is(archiveErr, fs.ErrNotExist) || archiveErr == nil && archiveInfo.IsDir() {
			return logical, nil
		}
		if archiveErr != nil {
			return "", archiveErr
		}
	}

	key := platform.PathFoldKey(logical)
	for {
		s.mu.Lock()
		if decoded := s.pending[key]; decoded != nil {
			s.mu.Unlock()
			select {
			case <-decoded.done:
				if errors.Is(decoded.err, context.Canceled) || errors.Is(decoded.err, context.DeadlineExceeded) {
					continue
				}
				return decoded.path, decoded.err
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		if s.pending == nil {
			s.pending = make(map[string]*decodedModFile)
		}
		decoded := &decodedModFile{done: make(chan struct{})}
		s.pending[key] = decoded
		s.mu.Unlock()

		decoded.path, decoded.err = s.decode(ctx, archive, decodedName, bound)
		if decoded.err != nil {
			if errors.Is(decoded.err, fs.ErrNotExist) {
				if _, err := os.Stat(logical); err == nil {
					decoded.path, decoded.err = logical, nil
				}
			}
			if decoded.err != nil {
				decoded.err = fmt.Errorf("restore viewer resource %q: %w", archive, decoded.err)
			}
		}

		s.mu.Lock()
		if decoded.err != nil && (errors.Is(decoded.err, context.Canceled) || errors.Is(decoded.err, context.DeadlineExceeded)) {
			if s.pending[key] == decoded {
				delete(s.pending, key)
			}
		} else if decoded.err != nil && s.failure == nil {
			s.failure = decoded.err
		}
		s.used = s.used || decoded.err == nil && !platform.SamePathFold(decoded.path, logical)
		close(decoded.done)
		s.mu.Unlock()
		return decoded.path, decoded.err
	}
}

func (s *modFiles) bound(path string) string {
	if platform.SameOrChildPath(s.root, path) {
		return s.root
	}
	parent := filepath.Dir(s.requested)
	if !platform.SameOrChildPath(parent, path) {
		return ""
	}
	relative, err := filepath.Rel(parent, path)
	if err != nil {
		return ""
	}
	sibling, _, nested := strings.Cut(relative, string(filepath.Separator))
	if !nested {
		return parent
	}
	return filepath.Join(parent, sibling)
}

func (s *modFiles) tempDir() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir != "" {
		return s.dir, nil
	}
	if s.store == nil {
		return "", errors.New("model viewer temporary storage is unavailable")
	}
	root, err := s.store.EnsureDir(appdata.ModelViewerSpoolDir)
	if err != nil {
		return "", err
	}
	s.dir, err = os.MkdirTemp(root, "mod-files-")
	return s.dir, err
}

func (s *modFiles) decodeForInspection(
	ctx context.Context,
	archive, logical, bound string,
	limit int64,
) (path string, cleanup func(), decodedBytes int64, err error) {
	cleanup = func() {}
	finalBound, err := platform.FinalPath(bound)
	if err != nil {
		return "", cleanup, 0, err
	}
	dir, err := s.tempDir()
	if err != nil {
		return "", cleanup, 0, err
	}
	destination, err := os.MkdirTemp(dir, "inspect-")
	if err != nil {
		return "", cleanup, 0, err
	}
	cleanup = func() { _ = os.RemoveAll(destination) }
	keep := false
	defer func() {
		if !keep {
			cleanup()
		}
	}()

	release, err := diskio.Acquire(ctx, archive, filepath.Join(destination, filepath.Base(logical)))
	if err != nil {
		return "", cleanup, 0, err
	}
	defer release()

	source, err := os.Open(archive)
	if err != nil {
		return "", cleanup, 0, err
	}
	defer func() { _ = source.Close() }()
	final, err := platform.FinalPathOfHandle(windows.Handle(source.Fd()))
	if err != nil {
		return "", cleanup, 0, err
	}
	info, err := source.Stat()
	if err != nil {
		return "", cleanup, 0, err
	}
	if !platform.SameOrChildPath(finalBound, final) || !info.Mode().IsRegular() {
		return "", cleanup, 0, errors.New("compressed file is outside the resource folder or is not a regular file")
	}
	if info.Size() > maxModelViewerBufferFileBytes {
		return "", cleanup, 0, errors.New("compressed viewer file exceeds the 512 MiB limit")
	}
	if info.Size() == 0 {
		return "", cleanup, 0, io.ErrUnexpectedEOF
	}

	path = filepath.Join(destination, filepath.Base(logical))
	output, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", cleanup, 0, err
	}
	count, copyErr := nzst.CopyWithMaxMemory(
		ctx,
		output,
		source,
		limit,
		uint64(modelViewerInspectionDecoderMemory),
	)
	decodedBytes = count
	closeErr := output.Close()
	decodeErr := errors.Join(copyErr, closeErr)
	if count > limit {
		decodeErr = errors.Join(decodeErr, errModelViewerInspectionLimit)
	}
	if decodeErr != nil {
		return "", cleanup, decodedBytes, decodeErr
	}
	if err := ctx.Err(); err != nil {
		return "", cleanup, decodedBytes, err
	}
	keep = true
	return path, cleanup, decodedBytes, nil
}

func (s *modFiles) decode(ctx context.Context, archive, logical, bound string) (path string, err error) {
	finalBound, err := platform.FinalPath(bound)
	if err != nil {
		return "", err
	}
	dir, err := s.tempDir()
	if err != nil {
		return "", err
	}
	release, err := diskio.Acquire(ctx, archive, filepath.Join(dir, filepath.Base(logical)))
	if err != nil {
		return "", err
	}
	defer release()
	source, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer func() { _ = source.Close() }()
	final, err := platform.FinalPathOfHandle(windows.Handle(source.Fd()))
	if err != nil {
		return "", err
	}
	info, err := source.Stat()
	if err != nil {
		return "", err
	}
	if !platform.SameOrChildPath(finalBound, final) || !info.Mode().IsRegular() {
		return "", errors.New("compressed file is outside the resource folder or is not a regular file")
	}
	if info.Size() > maxModelViewerBufferFileBytes {
		return "", errors.New("compressed viewer file exceeds the 512 MiB limit")
	}
	if info.Size() == 0 {
		return "", io.ErrUnexpectedEOF
	}
	destination, err := os.MkdirTemp(dir, "file-")
	if err != nil {
		return "", err
	}
	path = filepath.Join(destination, filepath.Base(logical))
	output, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(destination))
	}
	writer := &modFileWriter{files: s, output: output}
	defer func() {
		if err != nil {
			s.mu.Lock()
			s.bytes -= writer.bytes
			s.mu.Unlock()
			err = errors.Join(err, os.RemoveAll(destination))
		}
	}()
	count, copyErr := nzst.CopyWithMaxMemory(ctx, writer, source, maxModelViewerBufferFileBytes, uint64(maxModelViewerBufferFileBytes))
	if count > maxModelViewerBufferFileBytes {
		copyErr = errors.New("decoded viewer file exceeds the 512 MiB limit")
	}
	if err := errors.Join(copyErr, output.Close()); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return path, nil
}

type modFileWriter struct {
	files  *modFiles
	output io.Writer
	bytes  int64
}

func (w *modFileWriter) Write(data []byte) (int, error) {
	s := w.files
	s.mu.Lock()
	size := int64(len(data))
	if size > maxModelViewerTotalBufferBytes-s.bytes {
		s.mu.Unlock()
		return 0, errors.New("decoded viewer files exceed the 2 GiB limit")
	}
	s.bytes += size
	w.bytes += size
	s.mu.Unlock()
	return w.output.Write(data)
}

func (s *modFiles) staged(path string) bool {
	if s == nil {
		return false
	}
	dir := s.stagingDir()
	return dir != "" && platform.SameOrChildPath(dir, path)
}

func (s *modFiles) stagingDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dir
}

func (s *modFiles) restorationStatus() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used, s.failure
}

func (s *modFiles) guard(load func(context.Context) ([]byte, error)) func(context.Context) ([]byte, error) {
	if s == nil {
		return load
	}
	return func(ctx context.Context) ([]byte, error) {
		s.readers.RLock()
		defer s.readers.RUnlock()
		if s.closed {
			return nil, context.Canceled
		}
		return load(ctx)
	}
}

func (s *modFiles) close() error {
	if s == nil {
		return nil
	}
	s.readers.Lock()
	defer s.readers.Unlock()
	s.closed = true
	if dir := s.stagingDir(); dir != "" {
		return os.RemoveAll(dir)
	}
	return nil
}
