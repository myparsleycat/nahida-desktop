package videotexture

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const encoderDirPrefix = "ffmpeg-"

type encoderRelease struct {
	version, url, sha256 string
	size                 int64
}

var pinnedEncoder = encoderRelease{
	version: "9.1",
	url:     "https://github.com/GyanD/codexffmpeg/releases/download/9.1/ffmpeg-9.1-essentials_build.zip",
	sha256:  "b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd",
	size:    119467219,
}

type encoderBin struct {
	ffmpeg, ffprobe string
}

func findEncoder(dir string) (encoderBin, bool) {
	bin := encoderBin{ffmpeg: filepath.Join(dir, "ffmpeg.exe"), ffprobe: filepath.Join(dir, "ffprobe.exe")}
	return bin, regularFile(bin.ffmpeg) && regularFile(bin.ffprobe)
}

func regularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func (s *Service) EncoderStatus(ctx context.Context) (EncoderStatus, error) {
	status := EncoderStatus{PinnedVersion: pinnedEncoder.version, DownloadBytes: pinnedEncoder.size}
	if err := ctx.Err(); err != nil {
		return status, err
	}
	if _, ok := s.encoder(); ok {
		status.Installed = true
		if s.encoderOverride != "" {
			status.Version = "override"
		} else {
			status.Version = pinnedEncoder.version
		}
		return status, nil
	}
	if s.appData == nil || s.encoderOverride != "" {
		return status, nil
	}
	toolsRoot, err := s.appData.Resolve(appdata.ToolsDir)
	if err != nil {
		return status, err
	}
	entries, err := os.ReadDir(toolsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return status, err
	}
	for _, entry := range entries {
		version, match := strings.CutPrefix(entry.Name(), encoderDirPrefix)
		if !entry.IsDir() || !match || !semver.IsValid("v"+version) ||
			semver.Compare("v"+version, "v"+pinnedEncoder.version) >= 0 {
			continue
		}
		if _, ok := findEncoder(filepath.Join(toolsRoot, entry.Name(), "bin")); ok &&
			semver.Compare("v"+version, "v"+status.Version) > 0 {
			status.Outdated, status.Version = true, version
		}
	}
	return status, nil
}

func (s *Service) encoder() (encoderBin, bool) {
	if s.encoderOverride != "" {
		return findEncoder(s.encoderOverride)
	}
	if s.appData == nil {
		return encoderBin{}, false
	}
	path, err := s.appData.Resolve(filepath.Join(appdata.ToolsDir, encoderDirPrefix+pinnedEncoder.version, "bin"))
	if err != nil {
		return encoderBin{}, false
	}
	return findEncoder(path)
}

func (s *Service) InstallEncoder(ctx context.Context) (EncoderStatus, error) {
	if s.encoderOverride == "" {
		if err := s.installEncoder(ctx, pinnedEncoder); err != nil {
			return EncoderStatus{}, err
		}
	}
	return s.EncoderStatus(ctx)
}

func (s *Service) encoderProgress(stage string, done, total int64) {
	if s.emit != nil {
		s.emit(EncoderProgressEvent, EncoderProgress{Stage: stage, Done: done, Total: total})
	}
}

func (s *Service) installEncoder(ctx context.Context, release encoderRelease) (err error) {
	s.encoderMu.Lock()
	defer s.encoderMu.Unlock()
	stage, installRoot, staging := "resolve-tools-directory", "", ""
	defer func() {
		if err == nil || infra.IsCancellationError(err) {
			return
		}
		err = infra.ReportError(s.log, err, kind.DiagnosticWhere, infra.Diagnostic{
			Operation: kind.OperationPrefix + "install-encoder", Stage: stage,
			Fields: map[string]any{
				"url": infra.SanitizeLogURL(release.url), "version": release.version,
				"installPath": installRoot, "stagingPath": staging,
			},
		})
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.appData == nil || s.download == nil || s.archive == nil {
		return infra.ContractError(ErrorEncoderMissing + ":installer unavailable")
	}
	toolsRoot, err := s.appData.EnsureDir(appdata.ToolsDir)
	if err != nil {
		return err
	}
	toolsRoot, err = platform.FinalPath(toolsRoot)
	if err != nil {
		return err
	}
	installRoot = filepath.Join(toolsRoot, encoderDirPrefix+release.version)
	if _, ok := findEncoder(filepath.Join(installRoot, "bin")); ok {
		return nil
	}

	staging, err = os.MkdirTemp(toolsRoot, ".ffmpeg-install-")
	if err != nil {
		return err
	}
	defer func() { s.cleanupEncoder(toolsRoot, staging) }()
	archivePath := filepath.Join(staging, "ffmpeg.zip")
	stage = "download"
	if err := s.downloadEncoder(ctx, release, archivePath); err != nil {
		return err
	}

	stage = "verify"
	s.encoderProgress(stage, 0, release.size)
	sum, err := hashArchive(ctx, archivePath)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(sum), []byte(release.sha256)) != 1 {
		return infra.ContractError(ErrorEncoderChecksum + ":" + sum)
	}
	s.encoderProgress(stage, release.size, release.size)

	stage = "extract"
	releaseDisk, err := diskio.Acquire(ctx, archivePath)
	if err != nil {
		return err
	}
	flatten := false
	extracted, err := s.archive.Extract(
		ctx, archivePath, filepath.Join(staging, "extract"), infra.ExtractOptions{FlattenSingleRoot: &flatten},
		func(percent int, _ string) { s.encoderProgress("extract", int64(percent), 100) },
	)
	releaseDisk()
	if err != nil {
		return err
	}
	root, err := extractedEncoderRoot(ctx, extracted)
	if err != nil {
		return err
	}

	stage = "install"
	s.encoderProgress(stage, 0, 1)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := removeEncoderDir(toolsRoot, installRoot); err != nil {
		return err
	}
	if err := os.Rename(root, installRoot); err != nil {
		return err
	}
	entries, err := os.ReadDir(toolsRoot)
	if err != nil {
		_ = infra.ReportError(s.log, err, kind.DiagnosticWhere, infra.Diagnostic{Stage: "cleanup"})
	}
	for _, entry := range entries {
		version, ok := strings.CutPrefix(entry.Name(), encoderDirPrefix)
		if entry.IsDir() && ok && semver.IsValid("v"+version) &&
			semver.Compare("v"+version, "v"+release.version) < 0 {
			s.cleanupEncoder(toolsRoot, filepath.Join(toolsRoot, entry.Name()))
		}
	}
	s.encoderProgress(stage, 1, 1)
	return nil
}

// downloadEncoder repeats the resumable download while each call adds bytes. The shared HTTP client ends a request
// after its timeout even while the body is still arriving, which on a slow link is before the archive completes.
func (s *Service) downloadEncoder(ctx context.Context, release encoderRelease, path string) error {
	var received int64
	s.encoderProgress("download", 0, release.size)
	for {
		before := received
		err := s.download.File(ctx, infra.DownloadRequest{
			URL: release.url, Destination: path, Size: release.size, MaxSize: release.size, Resume: true,
			Progress: func(bytes int64) {
				received += bytes
				s.encoderProgress("download", received, release.size)
			},
		})
		if err == nil || ctx.Err() != nil || received <= before {
			return err
		}
	}
}

func extractedEncoderRoot(ctx context.Context, extracted string) (string, error) {
	entries, err := os.ReadDir(extracted)
	if err != nil {
		return "", err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return "", infra.ContractError(ErrorEncoderInvalid + ":expected one archive root")
	}
	root := filepath.Join(extracted, entries[0].Name())
	bin, ok := findEncoder(filepath.Join(root, "bin"))
	if !ok {
		return "", infra.ContractError(ErrorEncoderInvalid + ":missing ffmpeg.exe or ffprobe.exe")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := ffmpegCommand(probeCtx, bin.ffmpeg, "-hide_banner", "-encoders")
	var stderr stderrTail
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", encoderError(ctx, ErrorEncoderInvalid, "validate", "", cmd, stderr, err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "libx264" {
			return root, nil
		}
	}
	return "", infra.ContractError(ErrorEncoderInvalid + ":missing libx264")
}

func hashArchive(ctx context.Context, path string) (string, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return "", err
	}
	defer release()
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), ctx.Err()
}

func (s *Service) cleanupEncoder(root, path string) {
	_ = infra.ReportError(s.log, removeEncoderDir(root, path), kind.DiagnosticWhere, infra.Diagnostic{
		Stage: "cleanup", Fields: map[string]any{"path": path},
	})
}

func removeEncoderDir(root, path string) error {
	entry, err := platform.FinalEntryPath(path)
	if err != nil {
		return err
	}
	if !platform.SamePathFold(filepath.Dir(entry), root) {
		return fmt.Errorf("encoder entry is outside tools directory: %s", entry)
	}
	return os.RemoveAll(entry)
}
