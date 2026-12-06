package modelviewer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const modelViewerZstdExtension = ".zst"

type modelViewerResourceReader struct {
	reader   io.ReadSeeker
	readerAt io.ReaderAt
	closer   io.Closer
	size     int64
}

func (r *modelViewerResourceReader) Read(buffer []byte) (int, error) {
	return r.reader.Read(buffer)
}

func (r *modelViewerResourceReader) Seek(offset int64, whence int) (int64, error) {
	return r.reader.Seek(offset, whence)
}

func (r *modelViewerResourceReader) ReadAt(buffer []byte, offset int64) (int, error) {
	return r.readerAt.ReadAt(buffer, offset)
}

func (r *modelViewerResourceReader) Close() error {
	if r == nil || r.closer == nil {
		return nil
	}
	return r.closer.Close()
}

func modelViewerIsZstdPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), modelViewerZstdExtension)
}

// modelViewerResourceExtension returns the original asset extension for names
// such as Body.buf.zst and Diffuse.dds.zst.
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

// openModelViewerResource opens a normal resource or a .zst resource as a
// bounded, seekable, random-access stream. Compressed resources are expanded
// into memory only; the source file is never rewritten or extracted to disk.
func openModelViewerResource(
	ctx context.Context,
	path string,
	limit int64,
) (*modelViewerResourceReader, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("invalid model viewer resource limit: %d", limit)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		_ = file.Close()
		return nil, fmt.Errorf("viewer resource is too large or invalid: %s", path)
	}
	if !modelViewerIsZstdPath(path) {
		return &modelViewerResourceReader{
			reader: file, readerAt: file, closer: file, size: info.Size(),
		}, nil
	}
	if err := ctx.Err(); err != nil {
		_ = file.Close()
		return nil, err
	}

	decoder, err := zstd.NewReader(
		file,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(uint64(limit)),
	)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("open zstd resource %s: %w", path, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(
		modelViewerContextReader{ctx: ctx, reader: decoder},
		limit+1,
	))
	decoder.Close()
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("decode zstd resource %s: %w", path, readErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("expanded viewer resource exceeds %d bytes: %s", limit, path)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reader := bytes.NewReader(data)
	return &modelViewerResourceReader{
		reader: reader, readerAt: reader, closer: io.NopCloser(bytes.NewReader(nil)), size: int64(len(data)),
	}, nil
}

// modelViewerReadResourceFile reads either representation while enforcing a
// maximum decoded size. This is also used for textures and overlay assets.
func modelViewerReadResourceFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	reader, err := openModelViewerResource(ctx, path, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(
		modelViewerContextReader{ctx: ctx, reader: reader},
		limit+1,
	))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("viewer resource exceeds %d bytes: %s", limit, path)
	}
	return data, ctx.Err()
}
