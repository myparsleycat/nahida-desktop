//go:build windows

package fixtool

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/infra"
)

func (r *Run) ReadOutput(path string, args []string, stderr io.Writer, read func(io.Reader) error) error {
	var ctx context.Context
	var cancel context.CancelFunc
	if r.preview {
		ctx, cancel = context.WithTimeout(r.ctx, 2*time.Minute)
	} else {
		ctx, cancel = context.WithCancel(r.ctx)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stderr = stderr
	cmd.Dir = filepath.Dir(path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Cancel = func() error { return killProcessTree(cmd) }
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	readErr := read(stdout)
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ctx.Err()
	}
	return errors.Join(readErr, waitErr)
}

func killProcessTree(cmd *exec.Cmd) error {
	kill := exec.Command("taskkill", "/pid", strconv.Itoa(cmd.Process.Pid), "/f", "/t")
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	treeErr := kill.Run()
	killErr := cmd.Process.Kill()
	if treeErr == nil || errors.Is(killErr, os.ErrProcessDone) {
		return nil
	}
	return infra.AnnotateError(
		infra.WithCause(treeErr, killErr),
		infra.Diagnostic{
			Operation: "execute-script",
			Stage:     "terminate-tree",
			Fields: map[string]any{
				"pid":              cmd.Process.Pid,
				"executable":       cmd.Path,
				"parentTerminated": killErr == nil,
			},
		},
	)
}
