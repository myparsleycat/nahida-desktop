package nzst

import (
	"context"
	"io"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const Extension = ".nzst"

var decoders sync.Pool

func OriginalName(name string) (string, bool) {
	if len(name) <= len(Extension) || !strings.EqualFold(name[len(name)-len(Extension):], Extension) {
		return name, false
	}
	return name[:len(name)-len(Extension)], true
}

// Copy reads at most limit+1 decoded bytes so callers can distinguish an oversized file from a corrupt stream.
func Copy(ctx context.Context, destination io.Writer, source io.Reader, limit int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	decoder, ok := decoders.Get().(*zstd.Decoder)
	if !ok {
		var err error
		decoder, err = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return 0, err
		}
	}
	if err := decoder.Reset(source); err != nil {
		decoder.Close()
		return 0, err
	}
	written, err := io.Copy(destination, io.LimitReader(contextReader{ctx: ctx, reader: decoder}, limit+1))
	if err == nil && written <= limit {
		_ = decoder.Reset(nil)
		decoders.Put(decoder)
	} else {
		decoder.Close()
	}
	return written, err
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}
