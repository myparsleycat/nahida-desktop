package mod

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nahida.live/desktop/internal/gamebanana"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/metadata"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/transfer"
)

func TestValidateDownloadURLMatchesElectronErrors(t *testing.T) {
	for _, test := range []struct {
		url     string
		wantErr string
	}{
		{url: "https://example.com/file.zip"},
		{url: "HTTP://example.com/file.zip"},
		{url: "://broken", wantErr: "INVALID_DOWNLOAD_URL"},
		{url: "https://", wantErr: "INVALID_DOWNLOAD_URL"},
		{url: "relative/file.zip", wantErr: "INVALID_DOWNLOAD_URL"},
		{url: "ftp://example.com/file.zip", wantErr: "UNSUPPORTED_DOWNLOAD_URL_PROTOCOL"},
	} {
		err := validateDownloadURL(test.url)
		if test.wantErr == "" && err != nil {
			t.Fatalf("validateDownloadURL(%q) = %v", test.url, err)
		}
		if test.wantErr != "" && (err == nil || err.Error() != test.wantErr) {
			t.Fatalf("validateDownloadURL(%q) = %v, want %q", test.url, err, test.wantErr)
		}
	}
}

func TestCustomDownloadPublicRunnersEndToEnd(t *testing.T) {
	var customGets, gameBananaGets atomic.Int32
	customArchive := nteBootstrapZip(t, map[string]string{"CustomRoot/mod.ini": "custom"})
	gameBananaArchive := nteBootstrapZip(t, map[string]string{"OriginalGB/mod.ini": "gamebanana"})
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/apiv13/Mod/10/ProfilePage":
			if request.Header.Get("Cookie") != "" {
				t.Errorf("profile request sent cookie %q", request.Header.Get("Cookie"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(
				w,
				`{"_idRow":10,"_sName":"GB Mod","_sProfileUrl":"%s/mods/10","_aSubmitter":{"_sName":"author","_sProfileUrl":"%s/member/1"},"_aGame":{"_idRow":8552,"_sName":"Game"},"_aCategory":{"_sName":"Characters"},"_aFiles":[{"_idRow":20,"_sFile":"gb.zip","_tsDateAdded":1,"_nDownloadCount":1,"_sDownloadUrl":"%s/gb.zip","_sMd5Checksum":"abc","_sVersion":"1.0"}]}`,
				server.URL,
				server.URL,
				server.URL,
			)
		case "/custom.zip":
			if request.Method == http.MethodGet {
				customGets.Add(1)
			}
			serveCustomDownloadFixture(w, request, customArchive, "custom.zip", true)
		case "/gb.zip":
			if request.Method == http.MethodGet {
				gameBananaGets.Add(1)
			}
			serveCustomDownloadFixture(w, request, gameBananaArchive, "gb.zip", true)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()

	t.Run("custom URL", func(t *testing.T) {
		destination := t.TempDir()
		service, transfers := customDownloadTestService(t, server, destination, "", false)
		var inspectionPaths []string
		service.UseFixInspection(func(paths []string) {
			inspectionPaths = append([]string(nil), paths...)
		})
		status, err := service.DownloadFromURL(context.Background(), server.URL+"/custom.zip", destination)
		if err != nil || status != "started" {
			t.Fatalf("DownloadFromURL = %q, %v", status, err)
		}
		checkStagedDownloadWaits(t, transfers, filepath.Join(destination, "CustomRoot"))
		processCustomDownloadQueue(t, transfers, int64(len(customArchive)))
		if customGets.Load() != 1 {
			t.Fatalf("custom GET requests = %d", customGets.Load())
		}
		assertCustomDownloadFile(t, filepath.Join(destination, "CustomRoot", "mod.ini"), "custom")
		raw, err := metadata.Read(filepath.Join(destination, "CustomRoot"))
		if err != nil {
			t.Fatal(err)
		}
		var document metadata.DirectDownload
		if err := json.Unmarshal(raw, &document); err != nil || document.Source != metadata.DirectSource ||
			document.ID == "" || document.DownloadedAt == "" {
			t.Fatalf("metadata = %s, %v", raw, err)
		}
		if len(inspectionPaths) != 1 || inspectionPaths[0] != filepath.Join(destination, "CustomRoot") {
			t.Fatalf("queued inspection paths = %#v", inspectionPaths)
		}
	})

	t.Run("GameBanana", func(t *testing.T) {
		destination := t.TempDir()
		service, transfers := customDownloadTestService(t, server, destination, "Selected GB", true)
		status, err := service.DownloadGameBananaFile(
			context.Background(),
			GameBananaDownloadProps{ItemID: 10, FileID: 20},
		)
		if err != nil || status != "started" {
			t.Fatalf("DownloadGameBananaFile = %q, %v", status, err)
		}
		modPath := filepath.Join(destination, "Selected GB")
		checkStagedDownloadWaits(t, transfers, modPath)
		processCustomDownloadQueue(t, transfers, int64(len(gameBananaArchive)))
		if gameBananaGets.Load() != 1 {
			t.Fatalf("GameBanana GET requests = %d", gameBananaGets.Load())
		}
		assertCustomDownloadFile(t, filepath.Join(modPath, "mod.ini"), "gamebanana")
		raw, err := metadata.Read(modPath)
		if err != nil {
			t.Fatal(err)
		}
		var document metadata.GameBananaDownload
		if err := json.Unmarshal(raw, &document); err != nil || document.Source != metadata.GameBananaSource ||
			document.ID == "" || document.DownloadedAt == "" || document.Mod == nil || document.Mod.ID != 10 ||
			document.Mod.Version == nil || *document.Mod.Version != "1.0" || document.File.MD5 == nil ||
			*document.File.MD5 != "abc" {
			t.Fatalf("metadata = %s, %v", raw, err)
		}
	})
}

func checkStagedDownloadWaits(t *testing.T, transfers *transfer.Transfer, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	ini := filepath.Join(path, "mod.ini")
	if err := os.WriteFile(ini, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	physical, err := platform.FinalPath(path)
	if err != nil {
		t.Fatal(err)
	}
	release, err := transfers.ReserveDownloadPath(t.Context(), physical)
	if err != nil || release == nil {
		t.Fatalf("reserve: %v", err)
	}
	defer release()
	if err := transfers.ProcessQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertCustomDownloadFile(t, ini, "original")
	if record := transfers.List()[0]; record.Status != transfer.StatusPending ||
		!transfers.IsActiveDownloadDestination(ini) {
		t.Fatalf("staged transfer did not reserve its destination: %+v", record)
	}
}

func TestStagedDownloadDiscardedBeforeInstall(t *testing.T) {
	archive := nteBootstrapZip(t, map[string]string{"Pack/mod.ini": "download"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		serveCustomDownloadFixture(w, request, archive, "download.zip", true)
	}))
	defer server.Close()
	for _, action := range []string{"cancel", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			root := t.TempDir()
			storage := t.TempDir()
			destination := filepath.Join(root, "group")
			createJunction(t, storage, destination)
			t.Cleanup(func() { _ = os.Remove(destination) })
			service, transfers := customDownloadTestService(t, server, destination, "", false)
			if _, err := service.DownloadFromURL(t.Context(), server.URL+"/download.zip", destination); err != nil {
				t.Fatal(err)
			}
			checkStagedDownloadWaits(t, transfers, filepath.Join(destination, "Pack"))
			if action == "cancel" {
				if err := transfers.Cancel(transfers.List()[0].PID); err != nil {
					t.Fatal(err)
				}
			} else if err := transfers.ServiceShutdown(); err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
				t.Fatalf("staging not cleaned up: %v, %v", entries, err)
			}
			assertCustomDownloadFile(t, filepath.Join(storage, "Pack", "mod.ini"), "original")
		})
	}
}

func TestGameBananaDownloadRejectsHTMLResponse(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/apiv13/Mod/10/ProfilePage":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(
				w,
				`{"_idRow":10,"_sName":"GB Mod","_sProfileUrl":"%s/mods/10","_aSubmitter":{"_sName":"author","_sProfileUrl":"%s/member/1"},"_aGame":{"_idRow":8552,"_sName":"Game"},"_aCategory":{"_sName":"Characters"},"_aFiles":[{"_idRow":20,"_sFile":"gb.zip","_tsDateAdded":1,"_nDownloadCount":1,"_sDownloadUrl":"%s/login.html"}]}`,
				server.URL,
				server.URL,
				server.URL,
			)
		case "/login.html":
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			_, _ = io.WriteString(w, "<html><body>Sign in to GameBanana to download this file.</body></html>")
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()

	destination := t.TempDir()
	service, transfers := customDownloadTestService(t, server, destination, "Selected GB", true)
	status, err := service.DownloadGameBananaFile(
		context.Background(),
		GameBananaDownloadProps{ItemID: 10, FileID: 20},
	)
	if err != nil || status != "started" {
		t.Fatalf("DownloadGameBananaFile = %q, %v", status, err)
	}
	if err := transfers.ProcessQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := transfers.List()
	if len(records) != 1 {
		t.Fatalf("transfers = %#v", records)
	}
	record, ok := transfers.Get(records[0].PID)
	if !ok || record.Status != transfer.StatusError || !strings.Contains(record.Error, "DOWNLOAD_URL_HTML_PAGE") {
		t.Fatalf("transfer = %#v", record.Snapshot)
	}
	if _, err := os.Stat(filepath.Join(destination, "Selected GB", "mod.ini")); err == nil {
		t.Fatal("HTML login page was saved as a mod")
	}
}

func TestCanceledCustomDownloadCannotBeResumedOrRetried(t *testing.T) {
	requestStarted := make(chan struct{})
	var getRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="custom.bin"`)
		if request.Method == http.MethodHead {
			return
		}
		getRequests.Add(1)
		close(requestStarted)
		<-request.Context().Done()
	}))
	defer server.Close()

	destination := t.TempDir()
	service, transfers := customDownloadTestService(t, server, destination, "", false)
	status, err := service.DownloadFromURL(context.Background(), server.URL+"/custom.bin", destination)
	if err != nil || status != "started" {
		t.Fatalf("DownloadFromURL = %q, %v", status, err)
	}
	records := transfers.List()
	if len(records) != 1 {
		t.Fatalf("transfers = %#v", records)
	}
	pid := records[0].PID
	done := make(chan error, 1)
	go func() { done <- transfers.ProcessQueue(context.Background()) }()
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		t.Fatal("custom download did not start")
	}
	if err := transfers.Cancel(pid); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("custom download did not stop")
	}
	if err := transfers.Resume(pid); err != nil {
		t.Fatal(err)
	}
	if err := transfers.Retry(pid); err != nil {
		t.Fatal(err)
	}
	if err := transfers.ProcessQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, _ := transfers.Get(pid)
	if record.Status != transfer.StatusCanceled || getRequests.Load() != 1 {
		t.Fatalf("transfer = %#v, GET requests = %d", record.Snapshot, getRequests.Load())
	}
}

func serveCustomDownloadFixture(
	w http.ResponseWriter,
	request *http.Request,
	payload []byte,
	name string,
	knownSize bool,
) {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if knownSize {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	}
	if request.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func customDownloadTestService(
	t *testing.T,
	server *httptest.Server,
	destination, selectedName string,
	withGameBanana bool,
) (*Mod, *transfer.Transfer) {
	t.Helper()
	httpClient := infra.NewClientWithOptions(infra.ClientOptions{
		HTTPClient: server.Client(), BackendURL: server.URL, Status: infra.BackendOnline,
	})
	transfers := transfer.New()
	var service *Mod
	emit := func(name string, data ...any) {
		if name != "pathSelector:modeSelect" || len(data) == 0 {
			return
		}
		payload, _ := data[0].(map[string]any)
		selectionID, _ := payload["selectionId"].(string)
		var fileName *string
		if selectedName != "" {
			fileName = &selectedName
		}
		_ = service.SelectModManagerPath(context.Background(), selectionID, destination, fileName)
	}
	var gameBananaService *gamebanana.GameBanana
	if withGameBanana {
		gameBananaService = gamebanana.NewWithOptions(gamebanana.Options{
			HTTP: httpClient, BaseURL: server.URL + "/apiv13", SiteURL: server.URL,
		})
	}
	service = NewWithOptions(Options{
		FS: platform.NewFS(), Settings: testSettings{}, Archive: infra.NewArchive(), HTTP: httpClient,
		Transfer: transfers, GameBanana: gameBananaService, EventEmit: emit,
	})
	return service, transfers
}

func processCustomDownloadQueue(t *testing.T, transfers *transfer.Transfer, wantBytes int64) {
	t.Helper()
	if err := transfers.ProcessQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := transfers.List()
	if len(records) != 1 {
		t.Fatalf("transfers = %#v", records)
	}
	record, ok := transfers.Get(records[0].PID)
	if !ok || record.Status != transfer.StatusCompleted || record.Progress != 100 || record.TransferredFiles != 1 ||
		record.TransferredSize != wantBytes {
		t.Fatalf("transfer = %#v, exists=%v", record.Snapshot, ok)
	}
}

func assertCustomDownloadFile(t *testing.T, path, want string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != want {
		t.Fatalf("downloaded file %s = %q, %v", path, raw, err)
	}
}

func TestPreviewTargetDirRequiresStagedFolder(t *testing.T) {
	staging := t.TempDir()
	folder := filepath.Join(staging, "Furina_v1.2")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(staging, "Furina.ini")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if dir, ok := previewTargetDir(folder); !ok || dir != folder {
		t.Fatalf("dotted folder: dir = %q, ok = %v", dir, ok)
	}
	if _, ok := previewTargetDir(file); ok {
		t.Fatal("a single staged file should not receive a preview")
	}
}

func TestHeadDownloadIgnoresSizeOfRefusedHead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "13")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer server.Close()
	service := NewWithOptions(Options{
		HTTP: infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: server.Client()}),
	})

	head, err := service.headDownload(context.Background(), server.URL+"/file.zip")
	if err != nil {
		t.Fatal(err)
	}
	if head.ok || head.size != nil || head.supportsRange != nil {
		t.Fatalf("head = ok %v, size %v, range %v", head.ok, head.size, head.supportsRange)
	}
}

func TestCustomDownloadFallsBackToRequestedURLWhenHeadRedirectsToError(t *testing.T) {
	archive := nteBootstrapZip(t, map[string]string{"HeadRefused/mod.ini": "payload"})
	// The client refuses redirects to plain HTTP, so the server uses TLS.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/file.zip" && request.Method == http.MethodHead:
			http.Redirect(w, request, "/refused", http.StatusFound)
		case request.URL.Path == "/file.zip":
			serveCustomDownloadFixture(w, request, archive, "file.zip", true)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()

	destination := t.TempDir()
	service, transfers := customDownloadTestService(t, server, destination, "", false)
	status, err := service.DownloadFromURL(context.Background(), server.URL+"/file.zip", destination)
	if err != nil || status != "started" {
		t.Fatalf("DownloadFromURL = %q, %v", status, err)
	}
	processCustomDownloadQueue(t, transfers, int64(len(archive)))
	assertCustomDownloadFile(t, filepath.Join(destination, "HeadRefused", "mod.ini"), "payload")
}
