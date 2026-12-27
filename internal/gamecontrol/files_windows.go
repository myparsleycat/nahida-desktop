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
	return m.openCapture(ctx, session, job.state.Directory)
}

func validDirectory(dir string, id uint64) bool {
	date, ok := strings.CutPrefix(dir, "FrameAnalysis-")
	date, exact := strings.CutSuffix(date, fmt.Sprintf("-%016x", id))
	_, err := time.Parse("2006-01-02-150405", date)
	return ok && exact && err == nil && filepath.IsLocal(dir) && filepath.Base(dir) == dir
}

func (m *Monitor) openCapture(ctx context.Context, session, dir string) (*os.Root, error) {
	for _, game := range m.games.links.States() {
		if game.Status != gamelink.StatusConnected || m.games.sessionID(game.Session) != session {
			continue
		}
		if m.games.importer == nil {
			return nil, errors.New("UNAVAILABLE: importer resolver")
		}
		runtime, err := m.games.importer.ResolveHuntingRuntime(ctx, game.Importer)
		if err != nil {
			return nil, errors.New("UNAVAILABLE: importer folder")
		}
		base, err := platform.FinalPath(runtime.ImporterFolder)
		if err != nil ||
			!strings.EqualFold(filepath.Clean(game.Info.ImporterFolder), filepath.Clean(runtime.ImporterFolder)) &&
				!strings.EqualFold(filepath.Clean(game.Info.ImporterFolder), base) {
			return nil, errors.New("UNTRUSTED_CAPTURE: runtime directory does not match importer")
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		info, err := root.Lstat(dir)
		if err != nil || !info.IsDir() || reparse(info) {
			return nil, errors.New("UNTRUSTED_CAPTURE: missing or linked directory")
		}
		return root.OpenRoot(dir)
	}
	return nil, ErrDisconnected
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
