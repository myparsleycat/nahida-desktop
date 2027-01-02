package platform

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// ReplaceAtomic renames source over destination, replacing any existing file
// and flushing the change through to disk.
func ReplaceAtomic(source, destination string) error {
	sourcePtr, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	destinationPtr, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(
		sourcePtr, destinationPtr,
		windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH,
	)
	if err != nil {
		return &os.LinkError{Op: "replace file", Old: source, New: destination, Err: err}
	}
	return nil
}

// ReplaceAtomicAt renames temporary over name, both entries of dir, replacing any existing file. The rename
// is relative to the directory dir holds open, so a link swapped into the path after dir was opened cannot
// redirect it.
func ReplaceAtomicAt(dir *os.Root, temporary, name string) error {
	if err := dir.Rename(temporary, name); err != nil {
		return fmt.Errorf("replace file: %w", err)
	}
	return nil
}

// WriteFileAtomic writes content to a temporary file next to path and replaces path with it, so a reader
// sees either the old or the new content. reports receives cleanup failures that do not fail the write.
func WriteFileAtomic(path string, content []byte, mode os.FileMode, reports ...func(error)) error {
	return WriteFileAtomicFunc(path, mode, func(w io.Writer) error {
		_, err := w.Write(content)
		return err
	}, reports...)
}

// WriteFileAtomicFunc is WriteFileAtomic for content that write streams into the temporary file, so large
// content need not be held in memory first.
func WriteFileAtomicFunc(path string, mode os.FileMode, write func(io.Writer) error, reports ...func(error)) error {
	report := func(err error) {
		if !errors.Is(err, os.ErrNotExist) {
			for _, callback := range reports {
				if callback != nil {
					callback(err)
				}
			}
		}
	}
	return writeFileAtomic(path, mode, write, AtomicWriteOptions{
		ReportCloseError:  report,
		ReportRemoveError: report,
	})
}

// AtomicWriteOptions controls staging and secondary errors. A nil error reporter
// joins that error with the write failure.
type AtomicWriteOptions struct {
	// BeforeReplace runs after closing the staged file. An error aborts replacement.
	BeforeReplace      func(staged string) error
	ReportCloseError   func(error)
	ReportRemoveError  func(error)
	IncludeReplacePath bool
}

func WriteFileAtomicWithOptions(path string, content []byte, mode os.FileMode, opts AtomicWriteOptions) error {
	return writeFileAtomic(path, mode, func(w io.Writer) error {
		_, err := w.Write(content)
		return err
	}, opts)
}

func writeFileAtomic(path string, mode os.FileMode, write func(io.Writer) error, opts AtomicWriteOptions) (err error) {
	handleSecondary := func(secondary error, report func(error)) {
		if secondary == nil {
			return
		}
		if report != nil {
			report(secondary)
		} else {
			err = errors.Join(err, secondary)
		}
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".nhd-write-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() {
		if removeErr := os.Remove(temporaryPath); !errors.Is(removeErr, os.ErrNotExist) {
			handleSecondary(removeErr, opts.ReportRemoveError)
		}
	}()
	err = write(temporary)
	if err == nil {
		err = temporary.Sync()
	}
	if err == nil && mode != 0o600 {
		err = temporary.Chmod(mode)
	}
	closeErr := temporary.Close()
	if err != nil {
		handleSecondary(closeErr, opts.ReportCloseError)
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if opts.BeforeReplace != nil {
		if err := opts.BeforeReplace(temporaryPath); err != nil {
			return err
		}
	}
	if err = ReplaceAtomic(temporaryPath, path); err != nil && opts.IncludeReplacePath {
		return fmt.Errorf("replace %q: %w", path, err)
	}
	return err
}

// MoveNoReplace renames source to destination and fails with an error wrapping fs.ErrExist when
// destination already exists, instead of replacing it as os.Rename does on Windows.
func MoveNoReplace(source, destination string) error {
	sourcePtr, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	destinationPtr, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(sourcePtr, destinationPtr, windows.MOVEFILE_WRITE_THROUGH)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
		return fmt.Errorf("move file: %w: %w", fs.ErrExist, err)
	}
	if err != nil {
		return fmt.Errorf("move file: %w", err)
	}
	return nil
}
