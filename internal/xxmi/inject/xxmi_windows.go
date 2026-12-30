//go:build windows

package inject

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func Launch(ctx context.Context, spec LaunchSpec) (_ LaunchResult, err error) {
	if err := ValidateLaunchSpec(spec); err != nil {
		return LaunchResult{}, err
	}
	if spec.ParentExe != "" {
		spec.parent = &parentProcess{path: spec.ParentExe}
		defer func() { spec.parent.stop(ctx, err == nil) }()
	}
	if spec.InjectionMethod == "Native" {
		return launchNative(ctx, spec)
	}
	if spec.InjectMode == "Bypass" {
		return launchBypass(ctx, spec)
	}
	if spec.Mode == ModeLegacy {
		return launchLegacy(ctx, spec)
	}
	result := make(chan struct {
		value LaunchResult
		err   error
	}, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		value, err := launchXXMI(ctx, spec)
		result <- struct {
			value LaunchResult
			err   error
		}{value, err}
	}()
	// The helper must not exit while the thread still owns a hook or DLL.
	// Cancellation reaches launchXXMI; wait for its deferred cleanup as well.
	outcome := <-result
	return outcome.value, outcome.err
}

func launchBypass(ctx context.Context, spec LaunchSpec) (LaunchResult, error) {
	if pid, err := findProcessPID(spec.ProcessName); err != nil {
		return LaunchResult{}, err
	} else if pid != 0 {
		return LaunchResult{}, errors.New("XXMI_GAME_RUNNING")
	}
	pid, warnings, err := startGameProcess(ctx, spec)
	if err != nil {
		return LaunchResult{}, err
	}
	if additional := slices.Concat(spec.PreloadDLLs, spec.ExtraDLLs); len(additional) > 0 {
		library, err := loadInjectorDLL(spec.LoaderDLL.Path)
		if err != nil {
			return LaunchResult{}, fmt.Errorf("load XXMI extra DLL injector: %w", err)
		}
		injectProc, err := library.FindProc("Inject")
		if err != nil {
			_ = library.Release()
			return LaunchResult{}, errors.New("XXMI_LOADER_TOO_OLD")
		}
		err = injectExtraDLLs(injectProc, pid, additional, spec.TimeoutSeconds)
		_ = library.Release()
		if err != nil {
			return LaunchResult{}, err
		}
	}
	late, err := spec.waitForWindow(ctx, pid, spec.timeout(), alwaysInjected)
	if err != nil {
		return LaunchResult{}, err
	}
	return LaunchResult{PID: pid, InjectionVerified: false, LateWindow: late, Warnings: warnings}, nil
}

func launchXXMI(ctx context.Context, spec LaunchSpec) (LaunchResult, error) {
	if pid, err := findProcessPID(spec.ProcessName); err != nil {
		return LaunchResult{}, err
	} else if pid != 0 {
		return LaunchResult{}, errors.New("XXMI_GAME_RUNNING")
	}
	library, err := loadInjectorDLL(spec.LoaderDLL.Path)
	if err != nil {
		return LaunchResult{}, fmt.Errorf("load XXMI injector DLL: %w", err)
	}
	defer func() { _ = library.Release() }()
	hookProc, hookErr := library.FindProc("HookLibrary")
	waitProc, waitErr := library.FindProc("WaitForInjection")
	unhookProc, unhookErr := library.FindProc("UnhookLibrary")
	injectProc, injectErr := library.FindProc("Inject")
	if injectErr != nil {
		return LaunchResult{}, errors.New("XXMI_LOADER_TOO_OLD")
	}
	useHook := spec.UseHook && spec.InjectMode == "Hook"
	if useHook && (hookErr != nil || waitErr != nil || unhookErr != nil) {
		return LaunchResult{}, errors.New("XXMI_LOADER_TOO_OLD")
	}
	module, err := windows.UTF16PtrFromString(spec.ModuleDLL)
	if err != nil {
		return LaunchResult{}, err
	}
	process, err := windows.UTF16PtrFromString(spec.ProcessName)
	if err != nil {
		return LaunchResult{}, err
	}
	var hook, mutex windows.Handle
	if useHook {
		code, _, _ := hookProc.Call(
			uintptr(unsafe.Pointer(module)),
			uintptr(unsafe.Pointer(&hook)),
			uintptr(unsafe.Pointer(&mutex)),
		)
		if code != 0 || hook == 0 {
			if code == 0 {
				return LaunchResult{}, errors.New("XXMI_INJECT_FAILED: HookLibrary returned a null hook")
			}
			return LaunchResult{}, fmt.Errorf("XXMI_INJECT_FAILED: HookLibrary returned %d (%s)",
				code, hookFailureReason(code))
		}
		defer func() { _, _, _ = unhookProc.Call(uintptr(unsafe.Pointer(&hook)), uintptr(unsafe.Pointer(&mutex))) }()
	}
	pid, warnings, err := startGameProcess(ctx, spec)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := injectExtraDLLs(injectProc, pid, spec.PreloadDLLs, spec.TimeoutSeconds); err != nil {
		return LaunchResult{}, err
	}
	if !useHook {
		// Match the reference injector: the XXMI DLL goes in first, and an extra library entry for the
		// same DLL is not injected a second time.
		code, _, _ := injectProc.Call(uintptr(pid), uintptr(unsafe.Pointer(module)), uintptr(spec.TimeoutSeconds))
		if code != 0 {
			return LaunchResult{}, fmt.Errorf("XXMI_INJECT_FAILED: Inject returned %d (%s)",
				code, injectFailureReason(code))
		}
		extras := slices.DeleteFunc(slices.Clone(spec.ExtraDLLs), func(dll string) bool {
			return strings.EqualFold(filepath.Clean(dll), filepath.Clean(spec.ModuleDLL))
		})
		if err := injectExtraDLLs(injectProc, pid, extras, spec.TimeoutSeconds); err != nil {
			return LaunchResult{}, err
		}
		late, err := spec.waitForWindow(ctx, pid, spec.timeout(), alwaysInjected)
		if err != nil {
			return LaunchResult{}, err
		}
		return LaunchResult{PID: pid, InjectionVerified: true, LateWindow: late, Warnings: warnings}, nil
	}
	if err := injectExtraDLLs(injectProc, pid, spec.ExtraDLLs, spec.TimeoutSeconds); err != nil {
		return LaunchResult{}, err
	}
	earlyCode, _, _ := waitProc.Call(uintptr(unsafe.Pointer(module)), uintptr(unsafe.Pointer(process)), 5)
	// The hook stays until the window wait ends, so only a DLL the hook already loaded lets a late window pass.
	late, err := spec.waitForWindow(ctx, pid, spec.windowTimeout(), func() bool { return earlyCode == 0 })
	if err != nil {
		return LaunchResult{}, err
	}
	lateCode, _, _ := waitProc.Call(uintptr(unsafe.Pointer(module)), uintptr(unsafe.Pointer(process)), 5)
	verified, warning := summarizeHookVerification(earlyCode, lateCode)
	if warning != "" {
		warnings = append(warnings, warning)
	}
	return LaunchResult{PID: pid, InjectionVerified: verified, LateWindow: late, Warnings: warnings}, nil
}

func summarizeHookVerification(earlyCode, lateCode uintptr) (bool, string) {
	if earlyCode == 0 || lateCode == 0 {
		return true, ""
	}
	return false, fmt.Sprintf("Could not verify XXMI hook injection (early code %d, late code %d)", earlyCode, lateCode)
}

// loadInjectorDLL loads the injector by its absolute path. Its own folder is searched for its dependencies
// alongside System32, which the elevated helper otherwise restricts every load to.
func loadInjectorDLL(path string) (*windows.DLL, error) {
	handle, err := windows.LoadLibraryEx(
		path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32,
	)
	if err != nil {
		return nil, fmt.Errorf("load %q: %w", path, err)
	}
	return &windows.DLL{Name: path, Handle: handle}, nil
}

func injectExtraDLLs(proc *windows.Proc, pid int, dlls []string, timeoutSeconds int) error {
	for _, dll := range dlls {
		pointer, err := windows.UTF16PtrFromString(dll)
		if err != nil {
			return err
		}
		code, _, _ := proc.Call(uintptr(pid), uintptr(unsafe.Pointer(pointer)), uintptr(timeoutSeconds))
		if code != 0 {
			return fmt.Errorf("XXMI_INJECT_FAILED: extra DLL Inject returned %d (%s): %s",
				code, injectFailureReason(code), dll)
		}
	}
	return nil
}

func startGame(spec LaunchSpec) (int, error) {
	if spec.StartMethod == "Manual" {
		return 0, nil
	}
	if spec.CustomLaunchCmd != "" {
		command, err := ShellCommand(context.Background(), spec.CustomLaunchCmd)
		if err != nil {
			return 0, err
		}
		command.Dir = spec.WorkDir
		command.SysProcAttr.CreationFlags = windows.CREATE_NEW_CONSOLE
		if err := command.Start(); err != nil {
			return 0, err
		}
		return 0, command.Process.Release()
	}
	if spec.ReadyEvent != "" {
		name, err := windows.UTF16PtrFromString(spec.ReadyEvent)
		if err != nil {
			return 0, err
		}
		event, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
		if err != nil {
			return 0, fmt.Errorf("open launch ready event: %w", err)
		}
		defer func() { _ = windows.CloseHandle(event) }()
		return 0, windows.SetEvent(event)
	}
	if spec.StartMethod == "Shell" {
		verb, _ := windows.UTF16PtrFromString("open")
		file, _ := windows.UTF16PtrFromString(spec.StartExe)
		escaped := make([]string, len(spec.StartArgs))
		for i, arg := range spec.StartArgs {
			escaped[i] = windows.EscapeArg(arg)
		}
		args, _ := windows.UTF16PtrFromString(strings.Join(escaped, " "))
		workDir, _ := windows.UTF16PtrFromString(spec.WorkDir)
		return 0, windows.ShellExecute(0, verb, file, args, workDir, 1)
	}
	command := exec.Command(spec.StartExe, spec.StartArgs...)
	command.Dir = spec.WorkDir
	priority, err := priorityClass(spec.Priority)
	if err != nil {
		return 0, err
	}
	command.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_CONSOLE | windows.CREATE_DEFAULT_ERROR_MODE | priority,
	}
	if spec.parent != nil {
		parent, err := spec.parent.start()
		if err != nil {
			return 0, err
		}
		command.SysProcAttr.ParentProcess = syscall.Handle(parent)
	}
	if err := command.Start(); err != nil {
		return 0, err
	}
	// An intermediate launcher can start a different executable. Only reuse the
	// PID if we started the requested game itself.
	pid := 0
	if strings.EqualFold(filepath.Base(spec.StartExe), spec.ProcessName) {
		pid = command.Process.Pid
	}
	return pid, command.Process.Release()
}

func setProcessPriority(pid int, priority string) error {
	class, err := priorityClass(priority)
	if err != nil {
		return err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_INFORMATION, false, uint32(pid))
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(process) }()
	return windows.SetPriorityClass(process, class)
}

func startGameProcess(ctx context.Context, spec LaunchSpec) (int, []string, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	pid, err := startGame(spec)
	if err != nil || pid != 0 {
		return pid, nil, err
	}

	wait, err := spec.beginWait(processWait)
	if err != nil {
		return 0, nil, err
	}
	defer wait.end()
	deadline := time.Now().Add(spec.timeout())
	for {
		if wait.canceled() {
			return 0, nil, context.Canceled
		}
		pid, err = findProcessPID(spec.ProcessName)
		if err != nil {
			return 0, nil, err
		}
		if pid != 0 {
			break
		}
		if time.Now().After(deadline) {
			return 0, nil, errors.New("XXMI_GAME_START_TIMEOUT")
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, nil, ctx.Err()
		case <-timer.C:
		}
	}
	var warnings []string
	if err := setProcessPriority(pid, spec.Priority); err != nil {
		warnings = append(warnings, "Could not set game process priority: "+err.Error())
	}
	return pid, warnings, nil
}

func findProcessPID(name string) (int, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, err
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(name)) {
			return int(entry.ProcessID), nil
		}
	}
	if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return 0, nil
	}
	return 0, err
}
