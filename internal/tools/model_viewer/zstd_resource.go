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
	data     []byte
	decoded  bool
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
		reader: reader, readerAt: reader, closer: io.NopCloser(bytes.NewReader(nil)),
		size: int64(len(data)), data: data, decoded: true,
	}, nil
}

// modelViewerReadResourceFile reads either representation while enforcing the same
// limit for the stored file and its expanded contents.
func modelViewerReadResourceFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	return modelViewerReadResourceFileWithLimits(ctx, path, limit, limit)
}

// modelViewerReadResourceFileWithLimits allows compressed files to have a larger
// on-disk limit than their expanded content. The decoder stops as soon as the
// decoded limit is exceeded, before allocating the rest of an oversized asset.
func modelViewerReadResourceFileWithLimits(
	ctx context.Context,
	path string,
	compressedLimit, decodedLimit int64,
) ([]byte, error) {
	if compressedLimit <= 0 || decodedLimit <= 0 {
		return nil, fmt.Errorf("invalid model viewer resource limits: compressed=%d decoded=%d", compressedLimit, decodedLimit)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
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
	if !info.Mode().IsRegular() || info.Size() > compressedLimit {
		_ = file.Close()
		return nil, fmt.Errorf("viewer resource is too large or invalid: %s", path)
	}
	if !modelViewerIsZstdPath(path) {
		if info.Size() > decodedLimit {
			_ = file.Close()
			return nil, fmt.Errorf("viewer resource exceeds %d bytes: %s", decodedLimit, path)
		}
		data, readErr := io.ReadAll(io.LimitReader(
			modelViewerContextReader{ctx: ctx, reader: file},
			decodedLimit+1,
		))
		closeErr := file.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if int64(len(data)) > decodedLimit {
			return nil, fmt.Errorf("viewer resource exceeds %d bytes: %s", decodedLimit, path)
		}
		return data, ctx.Err()
	}
	decoder, err := zstd.NewReader(
		file,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(uint64(decodedLimit)),
	)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("open zstd resource %s: %w", path, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(
		modelViewerContextReader{ctx: ctx, reader: decoder},
		decodedLimit+1,
	))
	decoder.Close()
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("decode zstd resource %s: %w", path, readErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if int64(len(data)) > decodedLimit {
		return nil, fmt.Errorf("expanded viewer resource exceeds %d bytes: %s", decodedLimit, path)
	}
	return data, ctx.Err()
}

// modelViewerResourceDecodedSize returns the expanded size without retaining the
// decoded resource. It is used by safety checks and metadata probes that only
// need a byte length, not the resource contents.
func modelViewerResourceDecodedSize(ctx context.Context, path string, limit int64) (int64, error) {
	if limit <= 0 {
		return 0, fmt.Errorf("invalid model viewer resource limit: %d", limit)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		_ = file.Close()
		return 0, fmt.Errorf("viewer resource is too large or invalid: %s", path)
	}
	if !modelViewerIsZstdPath(path) {
		closeErr := file.Close()
		if closeErr != nil {
			return 0, closeErr
		}
		return info.Size(), ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		_ = file.Close()
		return 0, err
	}
	decoder, err := zstd.NewReader(
		file,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(uint64(limit)),
	)
	if err != nil {
		_ = file.Close()
		return 0, fmt.Errorf("open zstd resource %s: %w", path, err)
	}
	size, readErr := io.Copy(io.Discard, io.LimitReader(
		modelViewerContextReader{ctx: ctx, reader: decoder},
		limit+1,
	))
	decoder.Close()
	closeErr := file.Close()
	if readErr != nil {
		return 0, fmt.Errorf("measure zstd resource %s: %w", path, readErr)
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if size > limit {
		return 0, fmt.Errorf("expanded viewer resource exceeds %d bytes: %s", limit, path)
	}
	return size, ctx.Err()
}

// modelViewerReadResourcePrefix reads only the requested prefix of a resource.
// In particular, inspecting a .zst header does not expand and retain the whole
// file just to read a handful of bytes.
func modelViewerReadResourcePrefix(ctx context.Context, path string, length int, limit int64) ([]byte, error) {
	if length <= 0 {
		return []byte{}, nil
	}
	if limit <= 0 {
		return nil, fmt.Errorf("invalid model viewer resource limit: %d", limit)
	}
	if ctx == nil {
		ctx = context.Background()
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
	var source io.Reader = file
	var decoder *zstd.Decoder
	if modelViewerIsZstdPath(path) {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return nil, err
		}
		decoder, err = zstd.NewReader(
			file,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxMemory(uint64(limit)),
		)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("open zstd resource %s: %w", path, err)
		}
		source = decoder
	}
	buffer := make([]byte, length)
	n, readErr := io.ReadFull(modelViewerContextReader{ctx: ctx, reader: source}, buffer)
	if decoder != nil {
		decoder.Close()
	}
	closeErr := file.Close()
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return buffer[:n], nil
}
