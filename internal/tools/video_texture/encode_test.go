package videotexture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nahida.live/desktop/internal/infra"
)

const ffmpegHelperEnv = "NHD_VT_TEST_FFMPEG"

func TestMain(m *testing.M) {
	switch os.Getenv(ffmpegHelperEnv) {
	case "exit":
		_, _ = fmt.Fprint(os.Stderr, strings.Repeat("x", 70<<10), "\nfake ffmpeg refused the stream\n")
		os.Exit(23)
	case "cancel":
		if err := runCancelHelper(os.Args[len(os.Args)-1]); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runCancelHelper(output string) error {
	if err := os.WriteFile(output, []byte("partial output"), 0o600); err != nil {
		return err
	}
	if _, err := io.CopyN(io.Discard, os.Stdin, 512*512*4); err != nil {
		return err
	}
	if _, err := os.Stdout.Write([]byte("1")); err != nil {
		return err
	}
	// Keep stdin open without consuming any more frames.
	time.Sleep(time.Minute)
	return nil
}

type cancelOnReady struct {
	cancel context.CancelFunc
	ready  bool
}

func (w *cancelOnReady) Write(p []byte) (int, error) {
	w.ready = true
	w.cancel()
	return len(p), nil
}

func TestEncodeVideo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "frame.dds")
	writeDDS(t, path, 512, 512, 255, false)
	v := &video{
		VideoSummary: VideoSummary{ID: "ResourceTest", Width: 512, Height: 512, Frames: 3},
		paths:        []string{path, path, path},
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("early exit uses ffmpeg diagnostics", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		output := filepath.Join(root, "exit.mp4")
		cmd := ffmpegCommand(ctx, exe, output)
		cmd.Env = append(os.Environ(), ffmpegHelperEnv+"=exit")
		err := encodeVideo(ctx, cmd, v, output, func(int) {})
		var contract infra.ContractError
		if !errors.As(err, &contract) || !strings.HasPrefix(string(contract), ErrorEncoderFailed+":") ||
			!strings.Contains(err.Error(), "exit status 23") ||
			!strings.Contains(err.Error(), "fake ffmpeg refused the stream") ||
			len(err.Error()) > (64<<10)+100 ||
			strings.Contains(strings.ToLower(err.Error()), "broken pipe") {
			t.Fatalf("expected bounded stderr and exit status, got %.160s", err)
		}
	})

	t.Run("cancellation kills and waits for the encoder", func(t *testing.T) {
		t.Parallel()
		ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
		defer stop()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		ready := &cancelOnReady{cancel: cancel}
		output := filepath.Join(root, "cancel.mp4")
		cmd := ffmpegCommand(ctx, exe, output)
		cmd.Env = append(os.Environ(), ffmpegHelperEnv+"=cancel")
		cmd.Stdout = ready
		err := encodeVideo(ctx, cmd, v, output, func(int) {})
		if !ready.ready || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled after the first frame = %t, encode error = %v", ready.ready, err)
		}
		if cmd.ProcessState == nil || !cmd.ProcessState.Exited() {
			t.Fatal("the encoder was not reaped")
		}
		if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial output still exists: %v", err)
		}
	})
}
