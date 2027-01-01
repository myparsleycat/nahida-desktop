package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var ErrDirectoryIdentity = errors.New("directory identity could not be verified")

func openDirectoryEntry(path string, access, sharing uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	handle, err := windows.CreateFile(name, access, sharing, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open directory", Path: path, Err: err}
	}
	return handle, nil
}

func directoryIdentity(handle windows.Handle) (physical, id string, err error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return "", "", err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", "", ErrDirectoryIdentity
	}
	physical, err = FinalPathOfHandle(handle)
	if err != nil {
		return "", "", err
	}
	id, err = fileIdentity(info)
	return physical, id, err
}

func RegularDirectoryIdentity(path string) (physical, id string, err error) {
	handle, err := openDirectoryEntry(path, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	return directoryIdentity(handle)
}

type DirectoryRef struct {
	Path string
	ID   string
}

// Hold prevents replacement during a path-based operation. Windows ignores the sharing
// restriction on a handle opened for attributes alone.
func (d DirectoryRef) Hold() (*os.File, error) {
	handle, err := openDirectoryEntry(
		d.Path,
		windows.FILE_READ_ATTRIBUTES|windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
	)
	if err != nil {
		return nil, err
	}
	physical, id, err := directoryIdentity(handle)
	if err != nil || id != d.ID || !SamePathFold(physical, d.Path) {
		_ = windows.CloseHandle(handle)
		return nil, errors.Join(ErrDirectoryIdentity, err)
	}
	return os.NewFile(uintptr(handle), physical), nil
}

var ErrDirectoryOverlap = errors.New("protected directory and deletion target overlap")

// RemoveVerifiedDirectory uses the verified target handle for the final unlink and keeps the
// protected directory out of the deletion tree for the entire operation.
func RemoveVerifiedDirectory(root string, target, preserve DirectoryRef) error {
	return withVerifiedDirectoryPair(root, target, preserve, func(handle windows.Handle, physical string) error {
		relative, err := filepath.Rel(root, physical)
		if err != nil {
			return err
		}
		parent, err := os.OpenRoot(root)
		if err != nil {
			return err
		}
		defer func() { _ = parent.Close() }()
		dir, err := parent.OpenRoot(relative)
		if err != nil {
			return err
		}
		if err := errors.Join(emptyVerifiedDirectory(dir, target.ID), dir.Close()); err != nil {
			return err
		}
		remove := byte(1)
		if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &remove, 1); err != nil {
			return &os.PathError{Op: "delete directory", Path: physical, Err: err}
		}
		return nil
	})
}

func withVerifiedDirectoryPair(
	root string, target, preserve DirectoryRef, use func(windows.Handle, string) error,
) error {
	const read = windows.FILE_READ_ATTRIBUTES | windows.FILE_LIST_DIRECTORY
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE

	if target.ID == "" || preserve.ID == "" {
		return ErrDirectoryIdentity
	}
	if target.ID == preserve.ID {
		return ErrDirectoryOverlap
	}
	protected, err := openDirectoryEntry(preserve.Path, read, share)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(protected) }()
	handle, err := openDirectoryEntry(target.Path, read|windows.DELETE, share)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	source, err := verifiedHandlePath(protected, root, preserve)
	if err != nil {
		return err
	}
	physical, err := verifiedHandlePath(handle, root, target)
	if err != nil {
		return err
	}
	if SameOrChildPath(source, physical) || SameOrChildPath(physical, source) {
		return ErrDirectoryOverlap
	}

	// Moving a parent would move a pinned leaf without renaming the leaf itself.
	var parents []windows.Handle
	defer func() {
		for _, parent := range parents {
			_ = windows.CloseHandle(parent)
		}
	}()
	seen := map[string]bool{}
	for _, path := range []string{source, physical} {
		for dir := filepath.Dir(path); !seen[PathFoldKey(dir)]; dir = filepath.Dir(dir) {
			parent, err := openDirectoryEntry(dir, read, share)
			if err != nil {
				return err
			}
			parents = append(parents, parent)
			actual, _, err := directoryIdentity(parent)
			if err != nil || !SamePathFold(dir, actual) {
				return fmt.Errorf("%w: %q", ErrDirectoryIdentity, dir)
			}
			seen[PathFoldKey(dir)] = true
			if SamePathFold(root, dir) {
				break
			}
		}
	}
	for _, leaf := range []struct {
		handle windows.Handle
		path   string
	}{{protected, source}, {handle, physical}} {
		actual, err := FinalPathOfHandle(leaf.handle)
		if err != nil || !SamePathFold(leaf.path, actual) {
			return fmt.Errorf("%w: %q", ErrDirectoryIdentity, leaf.path)
		}
	}
	return use(handle, physical)
}

func verifiedHandlePath(handle windows.Handle, root string, directory DirectoryRef) (string, error) {
	physical, id, err := directoryIdentity(handle)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrDirectoryIdentity, err)
	}
	if id != directory.ID || !SameOrChildPath(root, physical) || SamePathFold(root, physical) {
		return "", fmt.Errorf("%w: %q", ErrDirectoryIdentity, directory.Path)
	}
	return physical, nil
}

func emptyVerifiedDirectory(dir *os.Root, expectedID string) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	id, err := FileIdentity(file)
	closeErr := file.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return err
	}
	if id != expectedID {
		return fmt.Errorf("%w: %q", ErrDirectoryIdentity, dir.Name())
	}
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		if err := dir.RemoveAll(entry.Name()); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

var openFileByID = modKernel32.NewProc("OpenFileById")

// FindDirectoryByID returns the moved directory path relative to root without walking the volume.
func FindDirectoryByID(root, id string) (string, error) {
	_, index, ok := strings.Cut(id, ":")
	if !ok {
		return "", ErrDirectoryIdentity
	}
	number, err := strconv.ParseUint(index, 16, 64)
	if err != nil {
		return "", err
	}
	volume, err := os.Open(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = volume.Close() }()
	// FILE_ID_DESCRIPTOR contains a 16-byte union even for a 64-bit FileId.
	descriptor := struct {
		Size uint32
		Type uint32
		ID   [2]uint64
	}{ID: [2]uint64{number}}
	descriptor.Size = uint32(unsafe.Sizeof(descriptor))
	raw, _, callErr := openFileByID.Call(
		volume.Fd(),
		uintptr(unsafe.Pointer(&descriptor)),
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		0,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
	)
	handle := windows.Handle(raw)
	if handle == windows.InvalidHandle {
		return "", callErr
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	path, actual, err := directoryIdentity(handle)
	if err != nil {
		return "", err
	}
	if actual != id {
		return "", ErrDirectoryIdentity
	}
	physical, err := FinalPathOfHandle(windows.Handle(volume.Fd()))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(physical, path)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		return "", ErrDirectoryIdentity
	}
	return relative, nil
}
