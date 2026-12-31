package infra

import (
	"archive/zip"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/bodgit/sevenzip"
	"github.com/creatorKoo/zipcrypt"
	"github.com/mholt/archives"
	"github.com/nwaples/rardecode/v2"
	"github.com/ulikunitz/xz"
)

func walkArchive(ctx context.Context, archivePath, password string, handler archives.FileHandler) error {
	input, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	format, stream, err := archives.Identify(ctx, "", input)
	if err != nil {
		return err
	}
	extractor, ok := format.(archives.Extractor)
	if !ok {
		return fmt.Errorf("format %T is not an archive", format)
	}

	switch format := extractor.(type) {
	case archives.SevenZip:
		format.Password = password
		extractor = format
	case archives.Rar:
		format.Password = password
		extractor = format
	case archives.Zip:
		// archives.Zip reads symlink targets before the handler can check encryption flags.
		return walkZIP(ctx, input, password, handler)
	}

	err = extractor.Extract(ctx, stream, handler)
	if err == nil {
		return nil
	}

	var readErr *sevenzip.ReadError
	switch {
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted):
		return ErrArchivePassword
	case password != "" && (errors.Is(err, rardecode.ErrBadFileChecksum) || errors.Is(err, rardecode.ErrBadHeaderCRC)):
		return ErrArchivePasswordOrCorrupt
	case errors.Is(err, rardecode.ErrBadPassword), errors.As(err, &readErr) && readErr.Encrypted:
		if password == "" {
			return ErrArchivePassword
		}
		return ErrArchivePasswordOrCorrupt
	default:
		return err
	}
}

type zipEntry struct {
	io.ReadCloser
	info fs.FileInfo
}

func (e zipEntry) Stat() (fs.FileInfo, error) { return e.info, nil }

type zipDecoderError struct{ err error }

func (e zipDecoderError) Read([]byte) (int, error) { return 0, e.err }

// zip.Decompressor can only report initialization errors through the returned reader.
func zipDecoder(reader io.ReadCloser, err error) io.ReadCloser {
	if err != nil {
		return io.NopCloser(zipDecoderError{err})
	}
	return reader
}

func walkZIP(ctx context.Context, input *os.File, password string, handler archives.FileHandler) error {
	stat, err := input.Stat()
	if err != nil {
		return err
	}
	reader, err := zip.NewReader(input, stat.Size())
	if err != nil {
		return err
	}
	reader.RegisterDecompressor(archives.ZipMethodZstd, func(r io.Reader) io.ReadCloser {
		return zipDecoder(archives.Zstd{}.OpenReader(r))
	})
	reader.RegisterDecompressor(archives.ZipMethodBzip2, func(r io.Reader) io.ReadCloser {
		return zipDecoder(archives.Bz2{}.OpenReader(r))
	})
	reader.RegisterDecompressor(archives.ZipMethodXz, func(r io.Reader) io.ReadCloser {
		// Match archives.Zip, since archives.Xz caps the dictionary at 64 MiB.
		decoder, err := xz.NewReader(r)
		return zipDecoder(io.NopCloser(decoder), err)
	})

	for _, entry := range reader.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		info := entry.FileInfo()
		err = handler(ctx, archives.FileInfo{
			FileInfo:      info,
			Header:        entry.FileHeader,
			NameInArchive: entry.Name,
			Open: func() (fs.File, error) {
				rc, err := zipcrypt.Open(entry, password)
				if err != nil {
					return nil, err
				}
				return zipEntry{rc, info}, nil
			},
		})
		if err != nil {
			var corrupt flate.CorruptInputError
			if entry.Flags&1 != 0 &&
				(errors.Is(err, zipcrypt.ErrPassword) || errors.Is(err, zipcrypt.ErrAuthentication) ||
					errors.Is(err, zip.ErrChecksum) || errors.As(err, &corrupt)) {
				return ErrArchivePasswordOrCorrupt
			}
			return err
		}
	}
	return nil
}
