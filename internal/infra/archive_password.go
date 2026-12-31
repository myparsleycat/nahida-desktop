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
		if password != "" {
			return walkProtectedZIP(ctx, input, password, handler)
		}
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

func walkProtectedZIP(ctx context.Context, input *os.File, password string, handler archives.FileHandler) error {
	stat, err := input.Stat()
	if err != nil {
		return err
	}
	reader, err := zip.NewReader(input, stat.Size())
	if err != nil {
		return err
	}

	for _, entry := range reader.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		info := entry.FileInfo()
		err = handler(ctx, archives.FileInfo{
			FileInfo:      info,
			NameInArchive: entry.Name,
			Open: func() (fs.File, error) {
				rc, err := zipcrypt.Open(entry, password)
				if err != nil {
					return nil, err
				}
				return zipEntry{rc, info}, nil
			},
		})
		var corrupt flate.CorruptInputError
		if errors.Is(err, zipcrypt.ErrPassword) || errors.Is(err, zipcrypt.ErrAuthentication) ||
			errors.Is(err, zip.ErrChecksum) || errors.As(err, &corrupt) {
			return ErrArchivePasswordOrCorrupt
		}
		if err != nil {
			return err
		}
	}
	return nil
}
