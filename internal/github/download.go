package github

import (
	"context"
	"errors"
	"net/http"

	"nahida.live/desktop/internal/infra"
)

const fileUserAgent = "nahida-desktop"

// FileRequest downloads a release file or tag archive of Repo to Destination.
type FileRequest struct {
	Repo        Repo
	URL         string
	Destination string
	// MaxSize fails the download with infra.ErrDownloadTooLarge once the file would exceed it; <= 0 is no limit.
	MaxSize  int64
	Progress func(downloaded, total int64)
}

// DownloadFile streams a file to disk through the shared download policy.
func (c *Client) DownloadFile(ctx context.Context, request FileRequest) error {
	download, err := c.downloadRequest(request)
	if err != nil {
		return err
	}
	return c.download.File(ctx, download)
}

func (c *Client) DownloadBytes(ctx context.Context, request FileRequest) ([]byte, error) {
	download, err := c.downloadRequest(request)
	if err != nil {
		return nil, err
	}
	return c.download.Bytes(ctx, download)
}

func (c *Client) downloadRequest(request FileRequest) (infra.DownloadRequest, error) {
	if err := request.Repo.Validate(); err != nil {
		return infra.DownloadRequest{}, err
	}
	if c.download == nil {
		return infra.DownloadRequest{}, errors.New("GitHub download client is not configured")
	}
	download := infra.DownloadRequest{
		URL:         request.URL,
		Destination: request.Destination,
		MaxSize:     request.MaxSize,
		Header:      fileHeader(request.Repo),
	}
	if request.Progress != nil {
		var downloaded, total int64
		download.OnResponse = func(length int64) {
			downloaded, total = 0, length
			request.Progress(downloaded, total)
		}
		download.Progress = func(bytes int64) {
			downloaded += bytes
			request.Progress(downloaded, total)
		}
	}
	return download, nil
}

// FetchFile reads a release file or raw repository file of at most limit bytes into memory.
func (c *Client) FetchFile(ctx context.Context, repo Repo, rawURL string, limit int64) ([]byte, error) {
	if err := repo.Validate(); err != nil {
		return nil, err
	}
	if c.http == nil {
		return nil, errHTTPNotConfigured
	}
	response, err := c.http.Fetch(
		ctx,
		rawURL,
		infra.FetchOptions{Method: http.MethodGet, Header: fileHeader(repo), DisableHTTPErrors: true},
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	return readResponse(response, rawURL, limit)
}

func fileHeader(repo Repo) http.Header {
	header := make(http.Header)
	header.Set("User-Agent", fileUserAgent)
	header.Set("Referer", repo.webURL())
	return header
}
