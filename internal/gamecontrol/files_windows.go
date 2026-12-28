package gamecontrol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi"
)

type CaptureFile struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

func (m *Monitor) captureRoot(ctx context.Context, owner, session, handle string) (*os.Root, error) {
	if handle == "" {
		return nil, errors.New("UNKNOWN_CAPTURE")
	}
	_, state, err := m.Analyse(ctx, owner, AnalysisRequest{Session: session, Capture: handle})
	if err != nil {
		return nil, err
	}
	if state.Phase < gamelink.AnalysisComplete || state.Phase > gamelink.AnalysisCancelled {
		return nil, errors.New("NOT_READY: capture is not finalized")
	}
	m.mu.Lock()
	job := m.history[handle]
	m.mu.Unlock()
	if job.session != session || !job.owned(owner, handle) || time.Now().After(job.expires) {
		return nil, errors.New("UNKNOWN_CAPTURE")
	}
	return m.openCapture(ctx, job)
}

func (job captureLease) validDirectory(dir string) bool {
	if job.parent != "" {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !platform.SamePathFold(filepath.Dir(dir), job.parent) {
			return false
		}
		dir = filepath.Base(dir)
	}
	date, ok := strings.CutPrefix(dir, "FrameAnalysis-")
	date, exact := strings.CutSuffix(date, fmt.Sprintf("-%016x", job.id))
	_, err := time.Parse("2006-01-02-150405", date)
	return ok && exact && err == nil && filepath.IsLocal(dir) && filepath.Base(dir) == dir
}

func (m *Monitor) captureRuntime(ctx context.Context, session string) (xxmi.HuntingRuntime, string, error) {
	var empty xxmi.HuntingRuntime
	for _, game := range m.games.links.States() {
		if game.Status != gamelink.StatusConnected || m.games.sessionID(game.Session) != session {
			continue
		}
		if m.games.importer == nil {
			return empty, "", errors.New("UNAVAILABLE: importer resolver")
		}
		runtime, err := m.games.importer.ResolveHuntingRuntime(ctx, game.Importer)
		if err != nil {
			return empty, "", errors.New("UNAVAILABLE: importer folder")
		}
		base, err := platform.FinalPath(runtime.ImporterFolder)
		if err != nil || !filepath.IsAbs(game.Info.ImporterFolder) {
			return empty, "", errors.New("UNTRUSTED_CAPTURE: invalid importer folder")
		}
		if platform.SamePathFold(game.Info.ImporterFolder, base) {
			runtime.ImporterFolder = base
		} else if !platform.SamePathFold(game.Info.ImporterFolder, runtime.ImporterFolder) {
			return empty, "", errors.New("UNTRUSTED_CAPTURE: runtime directory does not match importer")
		}
		return runtime, base, nil
	}
	return empty, "", ErrDisconnected
}

func (m *Monitor) openCapture(ctx context.Context, record captureRecord) (*os.Root, error) {
	runtime, importer, err := m.captureRuntime(ctx, record.session)
	if err != nil {
		return nil, err
	}
	base := record.parent
	if base == "" {
		base = importer
	} else if platform.SameOrChildPath(runtime.ImporterFolder, base) {
		rel, err := filepath.Rel(runtime.ImporterFolder, base)
		if err != nil {
			return nil, err
		}
		base = filepath.Join(importer, rel)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	parent, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	final, err := platform.FinalPathOfHandle(windows.Handle(parent.Fd()))
	if err != nil {
		return nil, err
	}
	expected, err := platform.LongPath(base)
	if err != nil || !platform.SamePathFold(expected, final) {
		return nil, errors.New("UNTRUSTED_CAPTURE: linked capture parent")
	}
	dir := filepath.Base(record.state.Directory)
	info, err := root.Lstat(dir)
	if err != nil || !info.IsDir() || reparse(info) {
		return nil, errors.New("UNTRUSTED_CAPTURE: missing or linked directory")
	}
	return root.OpenRoot(dir)
}

func reparse(info os.FileInfo) bool {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func (m *Monitor) CaptureFiles(ctx context.Context, owner, session, handle string) ([]CaptureFile, error) {
	root, err := m.captureRoot(ctx, owner, session, handle)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return captureFiles(ctx, root)
}

func captureFiles(ctx context.Context, root *os.Root) ([]CaptureFile, error) {
	release, err := diskio.AcquireDir(ctx, root.Name())
	if err != nil {
		return nil, err
	}
	defer release()
	files := make([]CaptureFile, 0)
	folders := []string{"."}
	seen := 0
	for len(folders) > 0 {
		dir := folders[0]
		folders = folders[1:]
		f, err := root.Open(dir)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			entries, err := f.Readdir(128)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			seen += len(entries)
			if seen > 32768 {
				return nil, errors.New("RESPONSE_TOO_LARGE: capture exceeds the 32768 entry limit")
			}
			for _, item := range entries {
				if reparse(item) {
					continue
				}
				if item.IsDir() && dir == "." && item.Name() == "deduped" {
					folders = append(folders, item.Name())
					continue
				}
				if !item.Mode().IsRegular() {
					continue
				}
				if dir == "." && frameanalysis.MetadataName(item.Name()) {
					files = append(files, CaptureFile{Name: item.Name(), Bytes: item.Size()})
					continue
				}
				switch strings.ToLower(filepath.Ext(item.Name())) {
				case ".txt", ".dds", ".buf", ".jpg", ".jps", ".bin", ".json":
					files = append(
						files,
						CaptureFile{Name: filepath.ToSlash(filepath.Join(dir, item.Name())), Bytes: item.Size()},
					)
				}
			}
		}
	}
	slices.SortFunc(files, func(a, b CaptureFile) int { return strings.Compare(a.Name, b.Name) })
	return files, nil
}
