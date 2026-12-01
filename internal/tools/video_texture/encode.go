package videotexture

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/infra"
)

const videoFilter = "pad=ceil(iw/2)*2:ceil(ih/2)*2,scale=out_color_matrix=bt709:out_range=tv,format=yuv420p"
const alphaFilter = "[0:v]format=rgba,split[c][a];[c]format=rgb24[c2];[a]alphaextract,format=rgb24[a2];[c2][a2]vstack"

func encodeArgs(v *video, output string, input ApplyInput) []string {
	args := []string{
		"-hide_banner", "-nostats", "-loglevel", "error", "-n", "-f", "rawvideo", "-pix_fmt", "rgba",
		"-s", fmt.Sprintf("%dx%d", v.Width, v.Height),
		"-framerate", strconv.FormatFloat(v.fps(input), 'f', -1, 64), "-i", "pipe:0",
	}
	if v.Alpha == alphaStacked {
		args = append(args, "-filter_complex", alphaFilter+","+videoFilter)
	} else {
		args = append(args, "-vf", videoFilter)
	}
	return append(args,
		"-an", "-c:v", "libx264", "-preset", "veryslow", "-crf", "18", "-x264-params", "ref=3",
		"-forced-idr", "1", "-force_key_frames", "expr:if(isnan(prev_forced_t),1,gte(t,prev_forced_t+0.5))",
		"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv",
		"-movflags", "+faststart", "-f", "mp4", output,
	)
}

type stderrTail struct{ data []byte }

func (s *stderrTail) Write(p []byte) (int, error) {
	const limit = 64 << 10
	size := len(p)
	if size >= limit {
		s.data = append(s.data[:0], p[size-limit:]...)
		return size, nil
	}
	if excess := len(s.data) + size - limit; excess > 0 {
		s.data = s.data[:copy(s.data, s.data[excess:])]
	}
	s.data = append(s.data, p...)
	return size, nil
}

func encoderError(ctx context.Context, code, stage, video string, cmd *exec.Cmd, stderr stderrTail, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if tail := strings.TrimSpace(string(stderr.data)); tail != "" {
		err = fmt.Errorf("%w: %s", err, tail)
	}
	detail := err.Error()
	return infra.AnnotateError(
		infra.WithCause(infra.ContractError(code+":"+detail), err),
		infra.Diagnostic{
			Stage:  stage,
			Fields: map[string]any{"exe": cmd.Path, "args": cmd.Args[1:], "video": video},
		},
	)
}

func encodeVideo(
	ctx context.Context, cmd *exec.Cmd, v *video, output string, progress func(int),
) (err error) {
	var stderr stderrTail
	cmd.Stderr = &stderr
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = fmt.Errorf("%w: %s", os.ErrExist, output)
		}
		return encoderError(ctx, ErrorEncoderFailed, "encode", v.ID, cmd, stderr, err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return encoderError(ctx, ErrorEncoderFailed, "encode", v.ID, cmd, stderr, err)
	}
	if err := cmd.Start(); err != nil {
		return encoderError(ctx, ErrorEncoderFailed, "encode", v.ID, cmd, stderr, err)
	}
	defer func() {
		if err != nil {
			if cleanup := os.Remove(output); cleanup != nil && !errors.Is(cleanup, os.ErrNotExist) {
				err = infra.AnnotateError(err, infra.Diagnostic{Fields: map[string]any{"cleanup": cleanup.Error()}})
			}
		}
	}()
	progress(0)
	readErr, writeErr := streamFrames(ctx, v, stdin, progress)
	_ = stdin.Close()
	if readErr != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case readErr != nil:
		err = readErr
	case waitErr != nil:
		err = waitErr
	case writeErr != nil:
		err = writeErr
	}
	if err != nil {
		return encoderError(ctx, ErrorEncoderFailed, "encode", v.ID, cmd, stderr, err)
	}
	return nil
}

func streamFrames(ctx context.Context, v *video, stdin io.Writer, progress func(int)) (readErr, writeErr error) {
	buffer := bufio.NewWriterSize(stdin, 64<<10)
	for index, path := range v.paths {
		if err := ctx.Err(); err != nil {
			return err, nil
		}
		frame, err := decodeFrame(ctx, path)
		if err != nil {
			return fmt.Errorf("decode %s: %w", path, err), nil
		}
		if int(frame.Width) != v.Width || int(frame.Height) != v.Height {
			return fmt.Errorf("unexpected frame dimensions in %s: %dx%d", path, frame.Width, frame.Height), nil
		}
		if _, err := buffer.Write(frame.Data); err != nil {
			return nil, err
		}
		if err := buffer.Flush(); err != nil {
			return nil, err
		}
		progress(index + 1)
	}
	return nil, nil
}
