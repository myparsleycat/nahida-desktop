package videotexture

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/frameswap"
)

func selfCheck(ctx context.Context, p *plan, target string, bin encoderBin, report reportFunc) error {
	if err := checkINIs(ctx, p, target); err != nil {
		return err
	}
	report.send("self-check", 0, len(p.videos), 0, len(p.videos))
	for index, v := range p.videos {
		if err := checkVideo(ctx, v, filepath.Join(target, filepath.FromSlash(v.File)), bin); err != nil {
			return fmt.Errorf("%s: %w", v.ID, err)
		}
		report.send("self-check", index+1, len(p.videos), index+1, len(p.videos))
	}
	return nil
}

func checkINIs(ctx context.Context, p *plan, target string) error {
	mod, err := frameswap.Load(ctx, target)
	if err != nil {
		return err
	}
	output := make(map[string]*frameswap.File)
	source := make(map[string]*frameswap.File)
	removed := make(map[string]bool)
	for _, resources := range p.deleted {
		for name := range resources {
			removed[name] = true
		}
	}

	for _, files := range [][]*frameswap.File{p.mod.Files, p.mod.Disabled} {
		for _, file := range files {
			source[platform.PathFoldKey(file.Rel)] = file
		}
	}
	for _, files := range [][]*frameswap.File{mod.Files, mod.Disabled} {
		for _, file := range files {
			key := platform.PathFoldKey(file.Rel)
			output[key] = file
			old := source[key]
			for _, r := range file.Resources {
				isVideo := strings.EqualFold(r.Typ, "Video")
				if r.Path != "" || r.Filename == "" && !isVideo {
					continue
				}
				if !isVideo && old != nil {
					if previous := old.Resources[r.Key]; previous != nil &&
						previous.Path == "" && previous.Filename == r.Filename {
						continue
					}
				}
				return fmt.Errorf("%s [%s] is missing %s", file.Rel, r.Name, r.Filename)
			}
			var dropped string
			resourceReferences(file, nil, func(key string) {
				if removed[key] && file.Resources[key] == nil && dropped == "" {
					dropped = key
				}
			})
			if dropped != "" {
				return fmt.Errorf("%s still references dropped resource %s", file.Rel, dropped)
			}
		}
	}
	for _, v := range p.videos {
		file := output[platform.PathFoldKey(v.INI)]
		if file == nil {
			return fmt.Errorf("missing INI %s", v.INI)
		}
		r := file.Resources[frameswap.ResourceKey(v.ID)]
		if r == nil || !strings.EqualFold(r.Typ, "Video") ||
			!platform.SamePathFold(r.Path, filepath.Join(target, filepath.FromSlash(v.File))) {
			return fmt.Errorf("%s is missing video resource %s for %s", v.INI, v.ID, v.File)
		}
	}
	return ctx.Err()
}

func checkVideo(ctx context.Context, v *video, path string, bin encoderBin) error {
	width, height := encodedSize(v.VideoSummary)
	if err := probeVideo(ctx, bin.ffprobe, v, path, width, height); err != nil {
		return err
	}
	for _, index := range []int{0, len(v.paths) - 1} {
		source, err := decodeFrame(ctx, v.paths[index])
		if err != nil {
			return err
		}
		decoded, err := readVideoFrame(ctx, bin.ffmpeg, path, v.ID, index)
		if err != nil {
			return err
		}
		if len(decoded) != width*height*4 || int(source.Width) != v.Width || int(source.Height) != v.Height {
			return fmt.Errorf("unexpected image size for frame %d", index)
		}
		errors := pixelErrors(v, width, decoded, source.Data)
		for channel, total := range errors {
			if total > 12*int64(v.Width)*int64(v.Height) {
				mean := float64(total) / float64(v.Width*v.Height)
				return fmt.Errorf(
					"frame %d channel %c mean absolute error %.3f exceeds 12",
					index,
					"RGBA"[channel],
					mean,
				)
			}
		}
	}
	return nil
}

func probeVideo(ctx context.Context, exe string, v *video, path string, width, height int) error {
	cmd := ffmpegCommand(ctx, exe,
		"-v", "error", "-select_streams", "v:0", "-count_packets", "-show_entries",
		"stream=codec_name,width,height,pix_fmt,nb_read_packets", "-of", "json", path,
	)
	var stderr stderrTail
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		return encoderError(ctx, ErrorEncoderFailed, "self-check", v.ID, cmd, stderr, err)
	}
	var probe struct {
		Streams []struct {
			Codec       string `json:"codec_name"`
			Width       int    `json:"width"`
			Height      int    `json:"height"`
			PixelFormat string `json:"pix_fmt"`
			Packets     string `json:"nb_read_packets"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return fmt.Errorf("parse ffprobe output: %w", err)
	}
	if len(probe.Streams) != 1 {
		return fmt.Errorf("ffprobe found %d video streams", len(probe.Streams))
	}
	stream := probe.Streams[0]
	if stream.Codec != "h264" || stream.PixelFormat != "yuv420p" || stream.Width != width ||
		stream.Height != height || stream.Packets != strconv.Itoa(v.Frames) {
		return fmt.Errorf(
			"unexpected video stream: %s %s %dx%d with %s packets", stream.Codec, stream.PixelFormat,
			stream.Width, stream.Height, stream.Packets,
		)
	}
	return nil
}

func readVideoFrame(ctx context.Context, exe, path, id string, index int) ([]byte, error) {
	filter := fmt.Sprintf(`select=eq(n\,%d),scale=in_color_matrix=bt709:in_range=tv:out_range=pc,format=rgba`, index)
	cmd := ffmpegCommand(ctx, exe, "-v", "error", "-i", path, "-vf", filter, "-frames:v", "1", "-f", "rawvideo", "-")
	var stderr stderrTail
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		return nil, encoderError(ctx, ErrorEncoderFailed, "self-check", id, cmd, stderr, err)
	}
	return data, nil
}

func pixelErrors(v *video, width int, decoded, source []byte) [4]int64 {
	var totals [4]int64
	for y := range v.Height {
		for x := range v.Width {
			original := (y*v.Width + x) * 4
			top := (y*width + x) * 4
			for c := range 3 {
				totals[c] += pixelDelta(decoded[top+c], source[original+c])
			}
			alpha := byte(255)
			if v.Alpha == alphaStacked {
				alpha = decoded[top+v.Height*width*4]
			}
			totals[3] += pixelDelta(alpha, source[original+3])
		}
	}
	return totals
}

func pixelDelta(a, b byte) int64 {
	return int64(max(a, b) - min(a, b))
}
