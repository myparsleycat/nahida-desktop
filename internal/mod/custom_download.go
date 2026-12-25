package mod

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"nahida.live/desktop/internal/gamebanana"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/metadata"
	"nahida.live/desktop/internal/transfer"
)

type GameBananaDownloadProps struct {
	ItemID    int    `json:"itemId"`
	FileID    int    `json:"fileId"`
	ModelName string `json:"modelName,omitempty"`
}

func (m *Mod) DownloadFromURL(ctx context.Context, rawURL, groupPath string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("DOWNLOAD_URL_REQUIRED")
	}
	if m.http == nil || m.transfer == nil {
		return "", errors.New("download services are not configured")
	}
	if err := validateDownloadURL(trimmed); err != nil {
		return "", err
	}
	if err := os.MkdirAll(groupPath, 0o755); err != nil {
		return "", err
	}
	head, err := m.headDownload(ctx, trimmed)
	if err != nil {
		return "", err
	}
	if !head.ok {
		// Servers that refuse HEAD answer with an error page, possibly after a redirect; the download of the
		// requested URL decides.
		head.header = http.Header{}
		head.finalURL = trimmed
	}
	if isHTMLContentType(head.header) {
		return "", errors.New("DOWNLOAD_URL_HTML_PAGE")
	}
	suggested := parseDownloadFileName(head.finalURL, m.sanitizeName, head.header.Get("Content-Disposition"))
	savePath := createSiblingTempPath(groupPath, "download"+getDownloadTempExtension(suggested))
	stagingPath := createSiblingTempPath(groupPath, "staging")
	if err := m.queueDownload(downloadTarget{
		head: head, downloadPath: savePath, stagingPath: stagingPath, destinationDir: groupPath,
		suggestedName: suggested, finalName: suggested,
	}); err != nil {
		return "", err
	}
	return "started", nil
}

func (m *Mod) DownloadGameBananaFile(ctx context.Context, props GameBananaDownloadProps) (string, error) {
	if props.ItemID <= 0 || props.FileID <= 0 {
		return "", errors.New("invalid GameBanana download payload")
	}
	if m.gamebanana == nil {
		return "", errors.New("gamebanana service is not configured")
	}
	payload, err := m.gamebanana.GetDownloadFilePayload(ctx, gamebanana.DownloadFileInput{
		ItemID: props.ItemID, FileID: props.FileID, ModelName: props.ModelName,
	})
	if err != nil {
		return "", err
	}
	head, err := m.headDownload(ctx, payload.FileURL)
	if err != nil {
		return "", fmtGBHead(err)
	}
	if !head.ok {
		return "", errors.New(
			"GAMEBANANA_DOWNLOAD_HEAD_FAILED:" + strconv.Itoa(head.status) + ":" + orUnknown(head.statusText),
		)
	}
	suggested := parseDownloadFileName(head.finalURL, m.sanitizeName, head.header.Get("Content-Disposition"))
	result, err := m.paths.getSelectedPathWithModeModal(
		ctx,
		suggested,
		ptrString(payload.CategoryName),
		payload.ImporterKey,
		"gamebanana",
		nil,
		false,
	)
	if err != nil {
		return "", err
	}
	if result.Path == nil {
		return "canceled", nil
	}
	destination := *result.Path
	finalName := suggested
	if result.FileName != nil && *result.FileName != "" {
		finalName = m.sanitizeName(*result.FileName)
	}
	stagingPath, stagedDownloadPath := getStagingPaths(finalName, m.sanitizeName)
	if err := m.queueDownload(downloadTarget{
		head: head, downloadPath: stagedDownloadPath, stagingPath: stagingPath, destinationDir: destination,
		suggestedName: suggested, finalName: finalName, gameBanana: &payload,
	}); err != nil {
		return "", err
	}
	return "started", nil
}

func validateDownloadURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" {
		return errors.New("INVALID_DOWNLOAD_URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Host == "" {
			return errors.New("INVALID_DOWNLOAD_URL")
		}
		return nil
	default:
		return errors.New("UNSUPPORTED_DOWNLOAD_URL_PROTOCOL")
	}
}

func (m *Mod) ResolveArchiveExtractPrompt(requestID string, mode *string) error {
	m.extractMu.Lock()
	ch := m.extractPrompts[requestID]
	delete(m.extractPrompts, requestID)
	m.extractMu.Unlock()
	if ch == nil {
		return errors.New("pending archive extract prompt not found")
	}
	if mode == nil {
		select {
		case ch <- "":
		default:
		}
		return nil
	}
	ch <- *mode
	return nil
}

type downloadHead struct {
	finalURL      string
	size          *int64
	supportsRange *bool
	header        http.Header
	ok            bool
	status        int
	statusText    string
}

func (m *Mod) headDownload(ctx context.Context, rawURL string) (downloadHead, error) {
	response, err := m.http.Fetch(ctx, rawURL, infra.FetchOptions{Method: http.MethodHead, DisableHTTPErrors: true})
	if err != nil {
		return downloadHead{}, err
	}
	defer func() { _ = response.Body.Close() }()
	finalURL := rawURL
	if response.Request != nil && response.Request.URL != nil {
		finalURL = response.Request.URL.String()
	}
	statusText := http.StatusText(response.StatusCode)
	if statusText == "" {
		statusText = strings.TrimSpace(strings.TrimPrefix(response.Status, strconv.Itoa(response.StatusCode)))
	}
	head := downloadHead{
		finalURL: finalURL, header: response.Header.Clone(),
		ok:     response.StatusCode >= 200 && response.StatusCode < 300,
		status: response.StatusCode, statusText: statusText,
	}
	if head.ok {
		head.size = parseContentLength(response.Header.Get("Content-Length"))
		supported := strings.ToLower(strings.TrimSpace(response.Header.Get("Accept-Ranges"))) == "bytes"
		head.supportsRange = &supported
	}
	return head, nil
}

type downloadTarget struct {
	pid            string
	head           downloadHead
	downloadPath   string
	stagingPath    string
	destinationDir string
	suggestedName  string
	finalName      string
	gameBanana     *gamebanana.DownloadFilePayload
	downloaded     int64
	staged         []transfer.DestinationTarget
}

func (m *Mod) queueDownload(target downloadTarget) error {
	pid := uuid.NewString()
	target.pid = pid
	name := target.finalName
	var size int64
	if target.head.size != nil {
		size = *target.head.size
	}
	parent := pid
	data := transfer.Data{
		Root: &transfer.Root{ID: pid, Name: name},
		Files: []transfer.DownloadFile{{
			ID: pid, FileID: pid, ParentID: &parent, Name: name, Size: size, URL: target.head.finalURL,
		}},
		Dirs: []transfer.Directory{},
	}
	if _, err := m.transfer.Create(transfer.CreateParams{
		PID: pid, Type: "download", Name: name, Path: filepath.ToSlash(target.destinationDir),
		CurrentID: pid, InitialStatus: transfer.StatusPending, Data: data,
	}); err != nil {
		return err
	}
	return m.transfer.RegisterRunner(pid, func(ctx context.Context, transfers *transfer.Transfer, _ string) error {
		return m.runCustomDownload(ctx, transfers, &target)
	})
}

func (m *Mod) runCustomDownload(ctx context.Context, transfers *transfer.Transfer, target *downloadTarget) error {
	where := "CustomDownloader:downloadToGroup"
	if target.gameBanana != nil {
		where = "GameBanana:downloadFromGB:context"
	}
	cleanup := func() {
		target.staged = nil
		m.reportDownloadStep(os.RemoveAll(target.stagingPath), target.pid, "cleanup-staging", target.stagingPath)
	}
	var deferred bool
	defer func() {
		if !deferred {
			cleanup()
		}
	}()

	progress := transfer.StatusProgress
	if err := transfers.UpdateRunning(target.pid, transfer.Updates{Status: &progress}); err != nil {
		return err
	}
	if target.staged == nil {
		if err := m.stageDownload(ctx, target); err != nil {
			return m.finishDownloadError(ctx, transfers, target.pid, err, where)
		}
		targets, err := stagedDownloadTargets(ctx, target.stagingPath, target.destinationDir)
		if err != nil {
			return m.finishDownloadError(ctx, transfers, target.pid, err, where)
		}
		target.staged = targets
		if err := transfers.UpdateRunning(target.pid, transfer.Updates{DestinationTargets: targets}); err != nil {
			return err
		}
	}
	var err error
	deferred, err = transfers.DeferDownload(ctx, target.pid, cleanup)
	if err != nil || deferred {
		return err
	}

	defer m.InvalidateLibraries()
	if err := os.MkdirAll(target.destinationDir, 0o755); err != nil {
		return m.finishDownloadError(ctx, transfers, target.pid, err, where)
	}
	finalized, err := finalizeStagedDownload(target.stagingPath, target.staged)
	if err != nil {
		return m.finishDownloadError(ctx, transfers, target.pid, err, where)
	}
	downloadedAt := time.Now().UTC().Format(time.RFC3339Nano)
	if payload := target.gameBanana; payload != nil {
		err = writeDownloadMetadataToPaths(
			finalized.DestinationPaths,
			m.reportMetadataCleanup,
			func() metadata.GameBananaDownload {
				return metadata.GameBananaDownload{
					ID:           uuid.NewString(),
					Source:       metadata.GameBananaSource,
					DownloadedAt: downloadedAt,
					Mod: &metadata.GameBananaMod{
						ID: int64(payload.ModID), PageURL: payload.ModPageURL, Version: payload.Version,
					},
					Author: metadata.GameBananaAuthor{Name: payload.AuthorName, URL: payload.AuthorURL},
					File: metadata.GameBananaFile{
						DownloadURL: payload.FileURL, MD5: payload.FileMD5,
					},
				}
			},
		)
	} else {
		err = writeDownloadMetadataToPaths(
			finalized.DestinationPaths,
			m.reportMetadataCleanup,
			func() metadata.DirectDownload {
				return metadata.DirectDownload{
					ID:           uuid.NewString(),
					Source:       metadata.DirectSource,
					DownloadedAt: downloadedAt,
				}
			},
		)
	}
	if err != nil {
		return m.finishDownloadError(
			ctx, transfers, target.pid,
			infra.WithCause(err, infra.AnnotateError(finalized.Restore(), infra.Diagnostic{Stage: "rollback"})),
			where,
		)
	}
	m.reportDownloadStep(finalized.Commit(), target.pid, "commit-cleanup", target.destinationDir)
	return m.finishDownloadOK(
		transfers,
		target.pid,
		target.head,
		target.downloaded,
		target.destinationDir,
		target.finalName,
		finalized.DestinationPaths,
	)
}

func (m *Mod) stageDownload(ctx context.Context, target *downloadTarget) error {
	payload := target.gameBanana
	cohort := "custom"
	if payload != nil {
		cohort = "gamebanana"
		if err := os.MkdirAll(target.stagingPath, 0o755); err != nil {
			return err
		}
	} else {
		defer func() {
			m.reportDownloadStep(os.RemoveAll(target.downloadPath), target.pid, "cleanup-download", target.downloadPath)
		}()
	}
	if err := m.downloadFileTo(ctx, target.head, target.downloadPath, target.pid, cohort, func(bytes int64) {
		target.downloaded += bytes
		now := target.downloaded
		_ = m.transfer.Update(target.pid, transfer.Updates{TransferredSize: &now})
	}); err != nil {
		return err
	}
	html, err := isHTMLResponseOrContent(target.head.header, target.downloadPath)
	if err != nil {
		return err
	}
	if html {
		return errors.New("DOWNLOAD_URL_HTML_PAGE")
	}
	if payload == nil {
		if err := os.MkdirAll(target.stagingPath, 0o755); err != nil {
			return err
		}
		if !isArchiveByResponseOrContent(
			ctx,
			target.head.header,
			target.suggestedName,
			target.downloadPath,
			m.archive,
		) {
			return movePathOverwrite(target.downloadPath, filepath.Join(target.stagingPath, target.suggestedName))
		}
		extracted, err := m.extractDownloadedArchive(ctx, target.downloadPath, target.stagingPath)
		if err != nil {
			return err
		}
		_, err = os.Stat(extracted)
		return err
	}

	stagedPath := target.downloadPath
	if isArchiveByResponseOrContent(
		ctx, target.head.header, target.suggestedName, target.downloadPath, m.archive,
	) {
		extracted, err := m.extractGBArchive(ctx, target.downloadPath)
		if err != nil {
			return err
		}
		renamed, err := applySelectedExtractedName(
			extracted, target.stagingPath, target.finalName, target.suggestedName, m.sanitizeName,
		)
		if err != nil {
			return err
		}
		stagedPath = renamed
	}
	if previewDir, ok := previewTargetDir(stagedPath); ok && payload.PreviewURL != nil && *payload.PreviewURL != "" {
		previewPath := filepath.Join(previewDir, "preview.jpg")
		previewHead := downloadHead{finalURL: *payload.PreviewURL, header: http.Header{}}
		if err := m.downloadFileTo(
			ctx,
			previewHead,
			previewPath,
			target.pid+":preview",
			"gamebanana-preview",
			nil,
		); err != nil {
			return err
		}
	}
	return nil
}

func (m *Mod) downloadFileTo(
	ctx context.Context,
	head downloadHead,
	savePath, fileID, cohort string,
	onProgress func(int64),
) error {
	adapter := modRangeDownloader{inner: m.downloader}
	return downloadCustomFile(ctx, customDownloadFileOptions{
		ReportCleanup: func(err error) { m.reportDownloadStep(err, fileID, "cleanup-attempt", savePath) },
		URL:           head.finalURL, SavePath: savePath, FileSize: head.size, SupportsRange: head.supportsRange,
		Downloader: adapter, HTTP: m.http, OnProgress: onProgress,
		BandwidthLimiter: m.transfer, SlowChunkMonitor: m.transfer.SlowChunks(), FileID: fileID, CohortKey: cohort,
	})
}

type modRangeDownloader struct {
	inner *infra.ParallelDownloader
}

func (a modRangeDownloader) CheckRangeSupport(ctx context.Context, rawURL string) (bool, error) {
	if a.inner == nil {
		return false, nil
	}
	return a.inner.CheckRangeSupport(ctx, rawURL)
}

func (a modRangeDownloader) Download(ctx context.Context, request parallelDownloadRequest) error {
	if a.inner == nil {
		return errors.New("range downloader is not configured")
	}
	return a.inner.Download(ctx, infra.ParallelDownloadOptions{
		URL: request.URL, SavePath: request.SavePath, FileSize: request.FileSize, MaxChunks: 8, Adaptive: true,
		Header: request.Header, OnProgress: request.OnProgress, BandwidthLimiter: request.BandwidthLimiter,
		SlowChunkMonitor: request.SlowChunkMonitor, FileID: request.FileID, CohortKey: request.CohortKey,
	})
}

func (m *Mod) extractDownloadedArchive(ctx context.Context, archivePath, groupPath string) (string, error) {
	mode, err := m.resolveArchiveExtractMode(ctx, archivePath)
	if err != nil {
		return "", err
	}
	flatten := mode == "flatten_single_root"
	return m.archive.Extract(ctx, archivePath, groupPath, infra.ExtractOptions{FlattenSingleRoot: &flatten}, nil)
}

func (m *Mod) extractGBArchive(ctx context.Context, archivePath string) (string, error) {
	extracted, err := m.archive.Extract(ctx, archivePath, filepath.Dir(archivePath), infra.ExtractOptions{}, nil)
	if err != nil {
		return "", err
	}
	m.reportDownloadStep(os.Remove(archivePath), "", "cleanup-archive", archivePath)
	return extracted, nil
}

func (m *Mod) resolveArchiveExtractMode(ctx context.Context, archivePath string) (string, error) {
	if m.settings == nil {
		return "flatten_single_root", nil
	}
	mode, err := m.settings.GetArchiveExtractPathMode(ctx)
	if err != nil {
		return "", err
	}
	if mode != "ask_every_time" {
		return mode, nil
	}
	single, err := m.archive.HasSingleTopLevelDirectory(ctx, archivePath)
	if err != nil {
		return "", err
	}
	if !single {
		return "flatten_single_root", nil
	}
	return m.promptArchiveExtractMode(ctx, archivePath)
}

func (m *Mod) promptArchiveExtractMode(ctx context.Context, archivePath string) (string, error) {
	requestID := uuid.NewString()
	ch := make(chan string, 1)
	m.extractMu.Lock()
	m.extractPrompts[requestID] = ch
	m.extractMu.Unlock()
	if m.emit != nil {
		m.emit("mod:archiveExtractPrompt", map[string]string{
			"requestId": requestID, "fileName": filepath.Base(archivePath),
		})
	}
	var mode string
	select {
	case mode = <-ch:
	case <-ctx.Done():
		m.extractMu.Lock()
		_, pending := m.extractPrompts[requestID]
		delete(m.extractPrompts, requestID)
		m.extractMu.Unlock()
		if pending && m.emit != nil {
			m.emit("mod:archiveExtractPromptDismissed", map[string]string{"requestId": requestID})
		}
		return "", ctx.Err()
	}
	if mode == "" {
		return "", errors.New("aborted")
	}
	return mode, nil
}

func (m *Mod) finishDownloadOK(
	transfers *transfer.Transfer,
	pid string,
	head downloadHead,
	downloaded int64,
	dest, name string,
	inspectionPaths []string,
) error {
	m.reportDownloadStep(transfers.MarkFileCompleted(pid, pid), pid, "mark-completed", dest)
	completed := transfer.StatusCompleted
	hundred := 100.0
	transferred := downloaded
	if head.size != nil {
		transferred = *head.size
	}
	one := 1
	m.reportDownloadStep(
		transfers.Update(
			pid,
			transfer.Updates{
				Status:           &completed,
				Progress:         &hundred,
				TransferredSize:  &transferred,
				TransferredFiles: &one,
			},
		),
		pid,
		"record-completion",
		dest,
	)
	directories := existingDownloadDirectories(inspectionPaths)
	m.queueFixInspection(directories...)
	if m.emit != nil {
		m.emit("download:completed", map[string]string{"path": dest, "name": name})
	}
	return nil
}

func existingDownloadDirectories(paths []string) []string {
	directories := make([]string, 0, len(paths))
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			directories = append(directories, path)
		}
	}
	return directories
}

func (m *Mod) finishDownloadError(
	ctx context.Context,
	transfers *transfer.Transfer,
	pid string,
	err error,
	where string,
) error {
	canceled := ctx.Err() != nil || isAbortErr(err)
	if canceled {
		status := transfer.StatusCanceled
		if updateErr := transfers.Update(pid, transfer.Updates{Status: &status}); updateErr != nil {
			_ = infra.ReportError(m.log, updateErr, "Mod", infra.Diagnostic{
				Severity:  infra.DiagnosticError,
				Operation: "custom-download",
				Stage:     "record-cancellation",
				Fields:    map[string]any{"pid": pid},
			})
		}
		return nil
	}
	fields := map[string]any{"pid": pid, "boundary": where}
	if record, ok := transfers.Get(pid); ok {
		fields["name"] = record.Name
		fields["path"] = record.Path
		fields["currentId"] = record.CurrentID
		fields["totalBytes"] = record.TotalSize
		fields["transferredBytes"] = record.TransferredSize
	}
	_ = infra.ReportError(m.log, err, "Mod", infra.Diagnostic{
		Severity:  infra.DiagnosticError,
		Operation: "custom-download",
		Stage:     "execute",
		Fields:    fields,
	})
	failed := transfer.StatusError
	msg := err.Error()
	if updateErr := transfers.Update(pid, transfer.Updates{Status: &failed, Error: &msg}); updateErr != nil {
		_ = infra.ReportError(m.log, updateErr, "Mod", infra.Diagnostic{
			Severity:  infra.DiagnosticError,
			Operation: "custom-download",
			Stage:     "record-failure",
			Fields:    fields,
		})
	}
	return nil
}

func (m *Mod) sanitizeName(name string) string {
	return m.fs.SanitizeWindowsFilename(name, " ")
}

func isAbortErr(err error) bool {
	var aborted abortError
	return errors.As(err, &aborted) || errors.Is(err, context.Canceled) || (err != nil && err.Error() == "Aborted")
}

func fmtGBHead(err error) error {
	if err == nil {
		return nil
	}
	if strings.HasPrefix(err.Error(), "GAMEBANANA_DOWNLOAD_HEAD_FAILED:") {
		return err
	}
	return errors.New("GAMEBANANA_DOWNLOAD_HEAD_FAILED:" + err.Error())
}

func ptrString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func orUnknown(value string) string {
	if strings.TrimSpace(value) == "" {
		return "UNKNOWN"
	}
	return value
}

func (m *Mod) reportDownloadStep(err error, pid, stage, path string) {
	if err == nil {
		return
	}
	_ = infra.ReportError(
		m.log,
		err,
		"Mod",
		infra.Diagnostic{Operation: "custom-download", Stage: stage, Fields: map[string]any{"pid": pid, "path": path}},
	)
}
