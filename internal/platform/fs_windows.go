package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	errorSharingViolation syscall.Errno = 32
	errorLockViolation    syscall.Errno = 33
)

// traverseCheckBypassed reports whether the process token has SeChangeNotifyPrivilege enabled. Windows
// then skips the FILE_TRAVERSE check on folders along a path, so a folder that refuses it stays usable.
var traverseCheckBypassed = sync.OnceValue(func() bool {
	name, err := windows.UTF16PtrFromString("SeChangeNotifyPrivilege")
	if err != nil {
		return false
	}
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, name, &luid); err != nil {
		return false
	}

	token := windows.GetCurrentProcessToken()
	var size uint32
	_ = windows.GetTokenInformation(token, windows.TokenPrivileges, nil, 0, &size)
	if size == 0 {
		return false
	}
	buffer := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, &buffer[0], size, &size); err != nil {
		return false
	}
	for _, privilege := range (*windows.Tokenprivileges)(unsafe.Pointer(&buffer[0])).AllPrivileges() {
		if privilege.Luid == luid {
			return privilege.Attributes&windows.SE_PRIVILEGE_ENABLED != 0
		}
	}
	return false
})

func fileTimesFromSys(info os.FileInfo) (ctime, birth time.Time) {
	stat, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return
	}
	ctime = time.Unix(0, stat.CreationTime.Nanoseconds())
	birth = ctime
	return
}

func HasMultipleLinks(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return false, &os.PathError{Op: "get link count", Path: path, Err: err}
	}
	return info.NumberOfLinks > 1, nil
}

// FileIdentity identifies an open file across renames without conflating copies with matching metadata.
func FileIdentity(file *os.File) (string, error) {
	id, err := fileIdentityOfHandle(windows.Handle(file.Fd()))
	runtime.KeepAlive(file)
	return id, err
}

func fileIdentityOfHandle(handle windows.Handle) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return "", err
	}
	return fileIdentity(info)
}

func fileIdentity(info windows.ByHandleFileInformation) (string, error) {
	if info.FileIndexHigh == 0 && info.FileIndexLow == 0 {
		return "", errors.New("file identity is unavailable")
	}
	return fmt.Sprintf("%08x:%08x%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

func SameFileIdentityVolume(a, b string) bool {
	volumeA, _, okA := strings.Cut(a, ":")
	volumeB, _, okB := strings.Cut(b, ":")
	return okA && okB && volumeA == volumeB
}

func isBusy(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == errorSharingViolation || errno == errorLockViolation
}

// HideFile preserves the current Windows file attributes and adds the hidden
// attribute, matching `attrib +h` without starting a child process.
func HideFile(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_HIDDEN != 0 {
		return nil
	}
	return windows.SetFileAttributes(name, attrs|windows.FILE_ATTRIBUTE_HIDDEN)
}

// AccessDenied reports whether the permissions of an existing entry refuse the current account the
// access the app uses: reading and writing a file, or listing a directory and creating entries in it.
// A junction or symbolic link is checked at the entry it points at, which is where reads and writes
// through it land. A missing entry, a read-only file, and an entry another process holds open are
// not reported, because restoring permissions does not change them.
func AccessDenied(path string) bool {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}

	// GENERIC_WRITE on a directory also covers changing its own attributes, which a folder the app
	// only creates entries in can refuse without breaking anything. A file keeps it because SQLite
	// opens its database files with GENERIC_READ|GENERIC_WRITE.
	access := uint32(windows.GENERIC_READ | windows.GENERIC_WRITE)
	if info, err := os.Stat(path); err == nil {
		if info.Mode().IsRegular() && info.Mode().Perm()&0o200 == 0 {
			return false
		}
		if info.IsDir() {
			// FILE_WRITE_DATA and FILE_APPEND_DATA are FILE_ADD_FILE and FILE_ADD_SUBDIRECTORY on a directory.
			access = windows.FILE_LIST_DIRECTORY | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA
			if !traverseCheckBypassed() {
				access |= windows.FILE_TRAVERSE
			}
		}
	}
	handle, err := windows.CreateFile(
		name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, 0,
	)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	_ = windows.CloseHandle(handle)
	return false
}

// LongPath expands 8.3 names while retaining junction and symbolic link path components.
func LongPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	name, err := windows.UTF16PtrFromString(absolute)
	if err != nil {
		return "", err
	}
	buffer := make([]uint16, windows.MAX_PATH)
	for {
		length, err := windows.GetLongPathName(name, &buffer[0], uint32(len(buffer)))
		if err != nil {
			return "", &os.PathError{Op: "expand", Path: path, Err: err}
		}
		if int(length) < len(buffer) {
			return windows.UTF16ToString(buffer[:length]), nil
		}
		buffer = make([]uint16, length+1)
	}
}

// FinalPath returns the path Windows resolves an existing file or directory to, following every
// junction and symbolic link on the way. filepath.EvalSymlinks leaves junctions in place, so it
// cannot tell where a write below one really lands.
func FinalPath(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(
		name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0,
	)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	final, err := FinalPathOfHandle(handle)
	if err != nil {
		return "", &os.PathError{Op: "resolve", Path: path, Err: err}
	}
	return final, nil
}

// FinalEntryPath follows the links above path and keeps its last name, which is where the directory entry of a link
// at path sits. A mod folder linked into Mods is inside Mods by this location, though its contents are elsewhere.
func FinalEntryPath(path string) (string, error) {
	clean := filepath.Clean(path)
	parent := filepath.Dir(clean)
	if parent == clean {
		return FinalPath(clean)
	}
	final, err := FinalPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(final, filepath.Base(clean)), nil
}

// ResolveLinks is filepath.EvalSymlinks that also works below a junction, where EvalSymlinks fails with a path not
// found error. Without a junction above path the result is that of EvalSymlinks, so a mapped drive keeps its letter
// and a value derived from the path stays stable. A junction at path itself stays in place, as in EvalSymlinks.
func ResolveLinks(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if _, statErr := os.Stat(path); statErr != nil {
		return "", err
	}
	entry, entryErr := FinalEntryPath(path)
	if entryErr != nil {
		return "", err
	}
	return filepath.EvalSymlinks(entry)
}

// FinalPathOfHandle returns the path of an open file or directory in the form FinalPath does.
func FinalPathOfHandle(handle windows.Handle) (string, error) {
	buffer := make([]uint16, windows.MAX_PATH)
	for {
		length, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", err
		}
		if int(length) < len(buffer) {
			break
		}
		buffer = make([]uint16, length+1)
	}

	return TrimExtendedPathPrefix(windows.UTF16ToString(buffer)), nil
}

// TrimExtendedPathPrefix removes the \\?\ prefix from an extended-length drive-letter or UNC path. A path in
// another namespace, such as a volume GUID path, has no form without the prefix and is returned unchanged.
func TrimExtendedPathPrefix(path string) string {
	rest, extended := strings.CutPrefix(path, `\\?\`)
	if !extended {
		return path
	}
	if len(rest) >= 4 && strings.EqualFold(rest[:4], `UNC\`) {
		return `\\` + rest[4:]
	}
	if volume := filepath.VolumeName(rest); len(volume) == 2 && volume[1] == ':' && filepath.IsAbs(rest) {
		return rest
	}
	return path
}

// PhysicalPath is FinalPath for a path that may not exist yet: the deepest existing ancestor is resolved and the
// missing names are appended to it, so links above an entry not created yet are still followed.
func PhysicalPath(path string) (string, error) {
	missing := []string{}
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		final, err := FinalPath(current)
		if err == nil {
			slices.Reverse(missing)
			return filepath.Join(append([]string{final}, missing...)...), nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(current) == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
	}
}
