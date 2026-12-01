package videotexture

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/infra"
)

func TestInstallEncoderRejectsChecksumBeforeExtraction(t *testing.T) {
	t.Parallel()
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	entry, err := zipWriter.Create("ffmpeg-9.1-essentials_build/bin/ffmpeg.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("unexpected executable")); err != nil {
		t.Fatal(err)
	}
	if err := zipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive.Bytes())
	}))
	t.Cleanup(server.Close)

	retryLimit := 0
	download := infra.NewDownload()
	download.UseClient(infra.NewClientWithOptions(infra.ClientOptions{
		HTTPClient: server.Client(), RetryLimit: &retryLimit,
	}))
	var stagesMu sync.Mutex
	var stages []string
	service := NewWithOptions(Options{
		Download: download, Archive: infra.NewArchive(),
		EventEmit: func(event string, args ...any) {
			if event == EncoderProgressEvent {
				stagesMu.Lock()
				stages = append(stages, args[0].(EncoderProgress).Stage)
				stagesMu.Unlock()
			}
		},
	})
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service.UseAppData(data)
	release := pinnedEncoder
	release.url, release.size = server.URL+"/ffmpeg.zip", int64(archive.Len())
	err = service.installEncoder(t.Context(), release)
	var contract infra.ContractError
	if !errors.As(err, &contract) || !strings.HasPrefix(string(contract), ErrorEncoderChecksum+":") {
		t.Fatalf("install error = %v, want %s", err, ErrorEncoderChecksum)
	}

	stagesMu.Lock()
	defer stagesMu.Unlock()
	if len(stages) < 2 || stages[0] != "download" || stages[len(stages)-1] != "verify" {
		t.Fatalf("progress = %v, want download and verification only", stages)
	}
	for _, stage := range stages {
		if stage == "extract" || stage == "install" {
			t.Fatalf("unverified archive reached %s", stage)
		}
	}
	toolsRoot, err := data.Resolve(appdata.ToolsDir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(toolsRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("tools directory contains entries after failure: %v, %v", entries, err)
	}
}

func TestInstallEncoderResumesDownloadAcrossCutRequests(t *testing.T) {
	t.Parallel()
	content := bytes.Repeat([]byte("ffmpeg archive "), 4096)
	chunk := len(content)/4 + 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := 0
		if value, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
			start, _ = strconv.Atoi(strings.TrimSuffix(value, "-"))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(content)-1, len(content)))
			w.Header().Set("Content-Length", strconv.Itoa(len(content)-start))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		}
		end := min(start+chunk, len(content))
		_, _ = w.Write(content[start:end])
		if end == len(content) {
			return
		}
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(server.Close)

	download := infra.NewDownload()
	download.UseClient(infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: server.Client()}))
	var progressMu sync.Mutex
	var last EncoderProgress
	service := NewWithOptions(Options{
		Download: download, Archive: infra.NewArchive(),
		EventEmit: func(event string, args ...any) {
			if progress, ok := args[0].(EncoderProgress); ok && event == EncoderProgressEvent && progress.Stage == "download" {
				progressMu.Lock()
				last = progress
				progressMu.Unlock()
			}
		},
	})
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service.UseAppData(data)
	release := encoderRelease{
		version: pinnedEncoder.version, url: server.URL + "/ffmpeg.zip",
		sha256: strings.Repeat("0", 64), size: int64(len(content)),
	}
	err = service.installEncoder(t.Context(), release)
	var contract infra.ContractError
	if !errors.As(err, &contract) || !strings.HasPrefix(string(contract), ErrorEncoderChecksum+":") {
		t.Fatalf("install error = %v, want the downloaded archive to reach %s", err, ErrorEncoderChecksum)
	}
	progressMu.Lock()
	defer progressMu.Unlock()
	if last.Done != release.size || last.Total != release.size {
		t.Fatalf("download progress = %d/%d, want %d", last.Done, last.Total, release.size)
	}
}
