//go:build windows

package mod

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/samber/lo"
	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/diskio"
)

const (
	wofProviderFile                 = 2
	fileProviderCompressionXpress4K = 0
	fsctlGetExternalBacking         = 0x90310
	fsctlDeleteExternalBacking      = 0x90314
	hresultCompressionNotBeneficial = 0x80070158
)

var (
	wofutilDLL                 = windows.NewLazySystemDLL("wofutil.dll")
	procWofSetFileDataLocation = wofutilDLL.NewProc("WofSetFileDataLocation")
	procWofIsExternalFile      = wofutilDLL.NewProc("WofIsExternalFile")
	kernel32CompressionDLL     = windows.NewLazySystemDLL("kernel32.dll")
	procGetDiskFreeSpaceW      = kernel32CompressionDLL.NewProc("GetDiskFreeSpaceW")
	wofSetFileDataLocationCall = nativeWofSetFileDataLocation
	deleteExternalBackingCall  = nativeDeleteExternalBacking
	wofBackingProviderCall     = nativeWofBackingProvider
	wofStateCall               = nativeWofState
	unallocatedFilesCall       = nativeUnallocatedFiles
	fileIdentityCall           = nativeFileIdentity
	volumeClusterSizeCall      = volumeClusterSize
)

type wofCompressionInfoV1 struct {
	Algorithm uint32
	Flags     uint32
}

var xpressSkippedExtensions = map[string]struct{}{
	".dl_": {}, ".gif": {}, ".jpg": {}, ".jpeg": {}, ".png": {}, ".wmf": {},
	".mkv": {}, ".mp4": {}, ".wmv": {}, ".avi": {}, ".bik": {}, ".bk2": {},
	".flv": {}, ".ogg": {}, ".mpg": {}, ".m2v": {}, ".m4v": {}, ".vob": {},
	".mp3": {}, ".aac": {}, ".wma": {}, ".flac": {}, ".zip": {}, ".xap": {},
	".rar": {}, ".7z": {}, ".cab": {}, ".lzx": {}, ".docx": {}, ".xlsx": {},
	".pptx": {}, ".vssx": {}, ".vstx": {}, ".onepkg": {}, ".tar": {}, ".gz": {},
	".dmg": {}, ".bz2": {}, ".tgz": {}, ".lz": {}, ".xz": {}, ".txz": {}, ".zst": {}, ".nzst": {},
}

func applyXpress4K(
	ctx context.Context,
	roots []string,
	guard *compressionCoordinator,
	setTotals func(int, int64),
	progress func(string, int64, bool),
	ownership *compressionFileOwnership,
	declined *compressionDeclinedFiles,
	mark compressionMutationMarker,
	onError func(string, error),
) error {
	files, err := xpressCompressionFiles(ctx, roots, guard, declined)
	if err != nil {
		return err
	}
	setCompressionTotals(files, setTotals)
	return runXpressWorkers(ctx, files, progress, onError, func(file compressionFile) error {
		return runCompressionFile(ctx, guard, file.path, compressionRetryScope, func() error {
			handle, err := openXpressFile(file.path)
			if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				// Another program holds the file for writing; its writes raise
				// watcher events that bring the file back.
				return nil
			}
			if err != nil {
				return fmt.Errorf("open: %w", err)
			}
			defer func() { _ = windows.CloseHandle(handle) }()
			id, err := fileIdentityCall(handle)
			if err != nil {
				return fmt.Errorf("identify: %w", err)
			}
			external, provider, _, err := wofStateCall(file.path)
			if err != nil {
				return fmt.Errorf("inspect WOF state: %w", err)
			}
			if external && provider == wofProviderFile {
				return nil
			}

			// The change event arrives when WOF finishes, which can be long after
			// the call starts for a large texture, so the file is marked again then.
			mark(file.path)
			err = wofCompressHandle(handle)
			mark(file.path)
			if errors.Is(err, errCompressionNotBeneficial) {
				declined.add(file)
				return nil
			}
			if err != nil {
				return err
			}
			if !external {
				ownership.add(id)
			}
			return nil
		})
	})
}

func restoreWOF(
	ctx context.Context,
	roots []string,
	guard *compressionCoordinator,
	setTotals func(int, int64),
	progress func(string, int64, bool),
	ownership *compressionFileOwnership,
	mark compressionMutationMarker,
	onError func(string, error),
) error {
	if ownership.empty() {
		return ctx.Err()
	}
	files, err := walkCompressionFiles(ctx, roots, func(string, fs.FileInfo) bool { return true })
	if err != nil {
		return err
	}
	work, err := ownedWofRestoreFiles(ctx, files, guard, ownership, onError)
	if err != nil {
		return err
	}
	var totalBytes int64
	for _, item := range work {
		totalBytes += item.file.size
	}
	setTotals(len(work), totalBytes)
	for _, item := range work {
		if err := ctx.Err(); err != nil {
			return err
		}
		err = runCompressionFile(ctx, guard, item.file.path, compressionRetryRestore, func() error {
			return restoreOwnedWofFile(item, ownership, mark)
		})
		if err != nil && onError != nil {
			onError(item.file.path, err)
		}
		progress(item.file.path, item.file.size, false)
	}
	return ctx.Err()
}

type wofRestoreWork struct {
	file compressionFile
	id   string
}

func ownedWofRestoreFiles(
	ctx context.Context,
	files []compressionFile,
	guard *compressionCoordinator,
	ownership *compressionFileOwnership,
	onError func(string, error),
) ([]wofRestoreWork, error) {
	if len(files) == 0 {
		return nil, ctx.Err()
	}
	var mu sync.Mutex
	work := make([]wofRestoreWork, 0, len(files))
	err := runXpressJobs(ctx, files, func(file compressionFile) {
		release, err := diskio.Acquire(ctx, file.path)
		if err != nil {
			return
		}
		id, owned, err := isOwnedWofRestoreFile(file.path, ownership)
		release()
		if err != nil {
			if onError != nil {
				onError(file.path, err)
			}
			return
		}
		if owned && !guard.deferFile(file.path, compressionRetryRestore) {
			mu.Lock()
			work = append(work, wofRestoreWork{file: file, id: id})
			mu.Unlock()
		}
	})
	if err != nil {
		return work, err
	}
	slices.SortFunc(work, func(a, b wofRestoreWork) int {
		return strings.Compare(strings.ToLower(a.file.path), strings.ToLower(b.file.path))
	})
	return work, nil
}

func restoreOwnedWofFile(
	work wofRestoreWork,
	ownership *compressionFileOwnership,
	mark compressionMutationMarker,
) error {
	handle, err := openXpressFile(work.file.path)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	id, err := fileIdentityCall(handle)
	if err != nil {
		return fmt.Errorf("identify: %w", err)
	}
	if id != work.id {
		return fmt.Errorf("identify: identity changed")
	}
	mark(work.file.path)
	err = deleteExternalBackingCall(handle)
	mark(work.file.path)
	if err != nil {
		return fmt.Errorf("remove WOF backing: %w", err)
	}
	ownership.remove(work.id)
	return nil
}

func isOwnedWofRestoreFile(path string, ownership *compressionFileOwnership) (string, bool, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false, err
	}
	// This probe also runs in held folders, so its handle must allow a concurrent rename.
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return "", false, fmt.Errorf("open: %w", err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	provider, err := wofBackingProviderCall(handle)
	if err != nil {
		return "", false, fmt.Errorf("inspect WOF state: %w", err)
	}
	if provider != wofProviderFile {
		return "", false, nil
	}
	id, err := fileIdentityCall(handle)
	if err != nil {
		return "", false, fmt.Errorf("identify: %w", err)
	}
	return id, ownership.contains(id), nil
}

func nativeWofBackingProvider(handle windows.Handle) (uint32, error) {
	// WOF_EXTERNAL_INFO starts with Version and Provider, followed by provider-specific data.
	var backing [16]uint32
	var returned uint32
	err := windows.DeviceIoControl(handle, fsctlGetExternalBacking, nil, 0,
		(*byte)(unsafe.Pointer(&backing[0])), uint32(unsafe.Sizeof(backing)), &returned, nil)
	if errors.Is(err, windows.ERROR_OBJECT_NOT_EXTERNALLY_BACKED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) ||
		errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if returned < 8 {
		return 0, errors.New("incomplete WOF backing information")
	}
	return backing[1], nil
}

func xpressCompressionFiles(
	ctx context.Context,
	roots []string,
	guard *compressionCoordinator,
	declined *compressionDeclinedFiles,
) ([]compressionFile, error) {
	files, scanErr := walkCompressionFiles(ctx, roots, func(path string, _ fs.FileInfo) bool {
		_, skipped := xpressSkippedExtensions[strings.ToLower(filepath.Ext(path))]
		return !skipped && !isCompressionInProgressPath(path)
	})
	clusters := make(map[string]uint32)
	badVolumes := make(map[string]struct{})
	var errs []error
	if scanErr != nil {
		errs = append(errs, scanErr)
	}
	for _, file := range files {
		volume := strings.ToLower(filepath.VolumeName(file.path))
		if _, ok := clusters[volume]; ok {
			continue
		}
		if _, ok := badVolumes[volume]; ok {
			continue
		}
		cluster, err := volumeClusterSizeCall(file.path)
		if err != nil {
			badVolumes[volume] = struct{}{}
			errs = append(errs, fmt.Errorf("cluster size for volume %q: %w", filepath.VolumeName(file.path), err))
			continue
		}
		clusters[volume] = cluster
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	declined.retain(roots, files)
	candidates := make([]compressionFile, 0, len(files))
	for _, file := range files {
		if file.size > int64(clusters[strings.ToLower(filepath.VolumeName(file.path))]) && !declined.contains(file) {
			candidates = append(candidates, file)
		}
	}
	candidates = withoutUnallocatedFiles(ctx, candidates)

	// Files WOF already backs are left out before totals are published, so a
	// watcher pass over a compressed mod neither reports work nor rewrites data.
	// A file whose state cannot be read stays in; the worker inspects it again
	// and reports the failure instead of this scan dropping it silently.
	var mu sync.Mutex
	result := make([]compressionFile, 0, len(candidates))
	err := runXpressJobs(ctx, candidates, func(file compressionFile) {
		_ = runCompressionFile(ctx, guard, file.path, compressionRetryScope, func() error {
			external, provider, _, err := wofStateCall(file.path)
			if err == nil && external && provider == wofProviderFile {
				return nil
			}
			mu.Lock()
			result = append(result, file)
			mu.Unlock()
			return nil
		})
	})
	slices.SortFunc(result, func(a, b compressionFile) int { return strings.Compare(a.path, b.path) })
	return result, err
}

// withoutUnallocatedFiles drops files whose folder listing reports data but no
// allocation. WOF keeps a backed file's data outside its main stream, so one
// listing per folder rules out already compressed files without opening each
// of them, which costs a seek per file on a rotational disk. Files the listing
// cannot rule out are still inspected one by one.
func withoutUnallocatedFiles(ctx context.Context, files []compressionFile) []compressionFile {
	byDir := lo.GroupBy(files, func(file compressionFile) string { return filepath.Dir(file.path) })
	var mu sync.Mutex
	skipped := make(map[string]struct{})
	_ = runXpressJobs(ctx, lo.Keys(byDir), func(dir string) {
		release, err := diskio.AcquireDir(ctx, dir)
		if err != nil {
			return
		}
		names, err := unallocatedFilesCall(dir)
		release()
		if err != nil {
			return
		}

		mu.Lock()
		defer mu.Unlock()
		for _, file := range byDir[dir] {
			if _, ok := names[filepath.Base(file.path)]; ok {
				skipped[file.path] = struct{}{}
			}
		}
	})
	return lo.Filter(files, func(file compressionFile, _ int) bool {
		_, ok := skipped[file.path]
		return !ok
	})
}

func runXpressWorkers(
	ctx context.Context,
	files []compressionFile,
	progress func(string, int64, bool),
	onError func(string, error),
	process func(compressionFile) error,
) error {
	return runXpressJobs(ctx, files, func(file compressionFile) {
		if err := process(file); err != nil && onError != nil {
			onError(file.path, err)
		}
		progress(file.path, file.size, false)
	})
}

func runXpressJobs[T any](ctx context.Context, files []T, each func(T)) error {
	return runXpressJobsWithWorkers[T](ctx, files, xpressWorkerCount(runtime.GOMAXPROCS(0)), each)
}

func runXpressJobsWithWorkers[T any](ctx context.Context, files []T, workers int, each func(T)) error {
	if len(files) == 0 {
		return ctx.Err()
	}
	jobs := make(chan T)
	var wg sync.WaitGroup
	for range min(max(1, workers), len(files)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range jobs {
				if ctx.Err() != nil {
					continue
				}
				each(file)
			}
		}()
	}
	for _, file := range files {
		select {
		case jobs <- file:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()
	return ctx.Err()
}

func xpressWorkerCount(gomaxprocs int) int {
	return max(1, gomaxprocs)
}

func nativeWofState(path string) (bool, uint32, uint32, error) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, 0, 0, err
	}
	var external int32
	var provider uint32
	info := wofCompressionInfoV1{}
	infoSize := uint32(unsafe.Sizeof(info))
	hr, _, _ := procWofIsExternalFile.Call(
		uintptr(unsafe.Pointer(pathPtr)), uintptr(unsafe.Pointer(&external)), uintptr(unsafe.Pointer(&provider)),
		uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&infoSize)),
	)
	if int32(hr) < 0 {
		return false, 0, 0, hresultError(hr)
	}
	return external != 0, provider, info.Algorithm, nil
}

// fileFullDirInfo is FILE_FULL_DIR_INFO.
type fileFullDirInfo struct {
	NextEntryOffset uint32
	FileIndex       uint32
	CreationTime    int64
	LastAccessTime  int64
	LastWriteTime   int64
	ChangeTime      int64
	EndOfFile       int64
	AllocationSize  int64
	FileAttributes  uint32
	FileNameLength  uint32
	EaSize          uint32
	FileName        [1]uint16
}

// nativeUnallocatedFiles returns the names of files in dir that hold data but
// no allocation in their main stream, as WOF-backed files do.
func nativeUnallocatedFiles(dir string) (map[string]struct{}, error) {
	dirPtr, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		dirPtr, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	// uint64 elements keep the entries 8-byte aligned.
	buffer := make([]uint64, 8<<10)
	start := unsafe.Pointer(&buffer[0])
	names := make(map[string]struct{})
	class := uint32(windows.FileFullDirectoryRestartInfo)
	for {
		err := windows.GetFileInformationByHandleEx(handle, class, (*byte)(start), uint32(len(buffer)*8))
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return names, nil
		}
		if err != nil {
			return nil, err
		}
		class = windows.FileFullDirectoryInfo
		for offset := uintptr(0); ; {
			entry := (*fileFullDirInfo)(unsafe.Add(start, offset))
			if entry.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 && entry.EndOfFile > 0 &&
				entry.AllocationSize == 0 {
				names[windows.UTF16ToString(unsafe.Slice(&entry.FileName[0], entry.FileNameLength/2))] = struct{}{}
			}
			if entry.NextEntryOffset == 0 {
				break
			}
			offset += uintptr(entry.NextEntryOffset)
		}
	}
}

var errCompressionNotBeneficial = errors.New("compression not beneficial")

func wofCompress(path string) error {
	handle, err := openXpressFile(path)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	return wofCompressHandle(handle)
}

func wofCompressHandle(handle windows.Handle) error {
	info := wofCompressionInfoV1{Algorithm: fileProviderCompressionXpress4K}
	hr := wofSetFileDataLocationCall(handle, wofProviderFile, &info)
	if uint32(hr) == hresultCompressionNotBeneficial {
		return errCompressionNotBeneficial
	}
	if int32(hr) < 0 {
		return hresultError(hr)
	}
	return nil
}

func wofDecompress(path string) error {
	handle, err := openXpressFile(path)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	return deleteExternalBackingCall(handle)
}

func nativeWofSetFileDataLocation(handle windows.Handle, provider uint32, info *wofCompressionInfoV1) uintptr {
	hr, _, _ := procWofSetFileDataLocation.Call(
		uintptr(handle), uintptr(provider), uintptr(unsafe.Pointer(info)), unsafe.Sizeof(*info),
	)
	return hr
}

func nativeDeleteExternalBacking(handle windows.Handle) error {
	var returned uint32
	return windows.DeviceIoControl(handle, fsctlDeleteExternalBacking, nil, 0, nil, 0, &returned, nil)
}

func nativeFileIdentity(handle windows.Handle) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%08x:%08x%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

func openXpressFile(path string) (windows.Handle, error) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

func volumeClusterSize(path string) (uint32, error) {
	root := filepath.VolumeName(path) + `\`
	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return 0, err
	}
	var sectorsPerCluster, bytesPerSector uint32
	r1, _, callErr := procGetDiskFreeSpaceW.Call(
		uintptr(unsafe.Pointer(rootPtr)), uintptr(unsafe.Pointer(&sectorsPerCluster)),
		uintptr(unsafe.Pointer(&bytesPerSector)), 0, 0,
	)
	if r1 == 0 {
		return 0, callErr
	}
	return sectorsPerCluster * bytesPerSector, nil
}

func hresultError(value uintptr) error {
	code := uint32(value)
	if code&0xffff0000 == 0x80070000 {
		return syscall.Errno(code & 0xffff)
	}
	return fmt.Errorf("HRESULT 0x%08x", code)
}

func isReparsePoint(info fs.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
