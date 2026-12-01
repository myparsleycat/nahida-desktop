//go:build manual

package videotexture

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/platform"
)

func TestRealMods(t *testing.T) {
	sources, encoder, output := os.Getenv("NHD_VT_MODS"), os.Getenv("NHD_VT_FFMPEG"), os.Getenv("NHD_VT_OUT")
	if sources == "" || encoder == "" || output == "" {
		t.Skip("set NHD_VT_MODS, NHD_VT_FFMPEG and NHD_VT_OUT")
	}
	service := NewWithOptions(Options{EncoderOverride: encoder})
	bin, ok := service.encoder()
	if !ok {
		t.Fatal("the override directory must contain ffmpeg.exe and ffprobe.exe")
	}
	output, err := resolveOutputPath(output)
	if err != nil {
		t.Fatal(err)
	}
	input, err := normalizeInput(ApplyInput{})
	if err != nil {
		t.Fatal(err)
	}
	var roots []string
	for _, path := range strings.Split(sources, "|") {
		root, err := platform.FinalPath(strings.TrimSpace(path))
		if err != nil {
			t.Fatal(err)
		}
		if platform.SameOrChildPath(root, output) {
			t.Fatal("NHD_VT_OUT overlaps the source mod")
		}
		roots = append(roots, root)
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		t.Run(filepath.Base(root), func(t *testing.T) {
			ctx := t.Context()
			mod, err := loadMod(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			p, err := analyzeMod(ctx, mod, service.fs, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, video := range p.summaries() {
				t.Logf("%s: %d frames, %dx%d, %s, %s, %s period=%d fps=%g, warnings=%v",
					video.ID, video.Frames, video.Width, video.Height, video.Alpha, video.ColorSpace, video.Clock,
					video.Period, video.FPS, video.Warnings)
			}
			for _, kept := range p.kept {
				t.Logf("kept %s: %s %s", kept.Part, kept.Reason, kept.Detail)
			}
			if len(p.videos) == 0 {
				t.Fatal("no videos detected")
			}
			target, err := os.MkdirTemp(output, "video-texture-")
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d videos, %d DDS bytes dropped", len(p.videos), p.removedBytes)
			for _, file := range mod.Files {
				if hasVideo(p, file) {
					t.Logf("rewritten INI: %s", filepath.Join(target, filepath.FromSlash(file.Rel)))
				}
			}
			report := func(progress Progress) {
				if progress.Stage == "encode" && progress.Done == 0 {
					t.Logf("encoding %d/%d: %s", progress.Video, progress.Videos, p.videos[progress.Video-1].ID)
				}
			}
			if err := generate(ctx, p, target, input, bin, report); err != nil {
				t.Fatal(err)
			}
			if err := selfCheck(ctx, p, target, bin, report); err != nil {
				t.Fatal(err)
			}
			t.Log("self-check passed")
		})
	}
}

func resolveOutputPath(path string) (string, error) {
	final, err := platform.FinalPath(path)
	parent := filepath.Dir(path)
	if !errors.Is(err, os.ErrNotExist) || platform.SamePathFold(parent, path) {
		return final, err
	}
	root, err := resolveOutputPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.Base(path)), nil
}
