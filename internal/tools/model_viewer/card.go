package modelviewer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/image/draw"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// CardPose applies saved texture choices and returns the requested INI state.
type CardPose func(*ModelViewerTransport) map[string]any

type CardPreview struct {
	ModelViewerTransport
	States []ViewerMeshState
	// Cacheable means the mod folder signature covers the resources used for this preview.
	Cacheable bool
}

type cardPlan struct {
	pose      CardPose
	states    []ViewerMeshState
	loaded    map[string]modelViewerTexturePayload
	transient bool
}

func (t *Service) LoadCardPreview(
	ctx context.Context,
	path string,
	pose CardPose,
) (CardPreview, error) {
	plan := &cardPlan{pose: pose, loaded: make(map[string]modelViewerTexturePayload)}
	transport, err := t.loadModViewer(ctx, path, false, modelViewerPayloadOptions{
		includeAllStateVariables: true,
		card:                     plan,
	})
	if err != nil {
		return CardPreview{}, err
	}
	return CardPreview{ModelViewerTransport: transport, States: plan.states, Cacheable: !plan.transient}, nil
}

func (p *cardPlan) selectMeshes(
	transport *ModelViewerTransport,
	meshes []modelViewerMeshPayload,
) ([]modelViewerMeshPayload, error) {
	state := p.pose(transport)
	_, states := EvaluateViewerState(*transport, state, transport.InitialForm(state))
	visible := make([]ModelViewerMeshTransport, 0, len(meshes))
	for i, current := range states {
		if !current.Visible {
			continue
		}
		item, payload := transport.Meshes[i], meshes[i]
		// A still only needs the selected frame. Retain its source indices until position remapping is done.
		if current.PositionVariant >= 0 {
			j := current.PositionVariant
			switch {
			case j < len(payload.Frames):
				payload.Frames = payload.Frames[j : j+1]
			case len(payload.Frames) == 0 && j < len(payload.PositionSources):
				payload.PositionSources = payload.PositionSources[j : j+1]
			default:
				return nil, fmt.Errorf("missing position variant %d for mesh %s", j, item.ID)
			}
			item.PositionVariants = item.PositionVariants[j : j+1]
			current.PositionVariant = 0
		} else {
			item.PositionVariants = nil
			payload.Frames, payload.PositionSources = nil, nil
		}
		meshes[len(visible)] = payload
		visible = append(visible, item)
		p.states = append(p.states, current)
	}
	if len(visible) == 0 {
		return nil, errors.New("the mod draws no mesh in this toggle state")
	}
	transport.Meshes = visible
	transport.ComputeDeformers = nil
	clear(meshes[len(visible):])
	return meshes[:len(visible)], nil
}

func (p *cardPlan) loadTexture(
	ctx context.Context,
	files *modFiles,
	path string,
	diagnostics *infra.DiagnosticBatch,
) modelViewerTexturePayload {
	key := platform.PathFoldKey(path)
	if data, seen := p.loaded[key]; seen {
		return data
	}
	var data modelViewerTexturePayload
	resolved, err := files.path(path)
	if err == nil {
		data, err = files.dds().cardTexture(ctx, resolved)
	}
	if err != nil && ctx.Err() == nil {
		p.transient = true
		diagnostics.Add(fmt.Errorf("prepare card texture %q: %w", path, err))
	}
	p.loaded[key] = data
	return data
}

func (p *cardPlan) prepareTextures(
	ctx context.Context,
	files *modFiles,
	sources map[string]modelViewerTexturePayload,
	diagnostics *infra.DiagnosticBatch,
) (map[string]modelViewerTexturePayload, modelViewerTextureRunStats, error) {
	started := time.Now()
	var stats modelViewerTextureRunStats
	result := make(map[string]modelViewerTexturePayload)
	for _, state := range p.states {
		for _, key := range [...]string{state.TexKey, state.CutoutMapKey} {
			src, ok := sources[key]
			if !ok || key == "" {
				continue
			}
			delete(sources, key)
			data := p.loadTexture(ctx, files, src.Path, diagnostics)
			if ctx.Err() != nil {
				return nil, stats, ctx.Err()
			}
			if len(data.Bytes) == 0 {
				continue
			}
			data.Role, data.Key = src.Role, key
			data.InvertAlpha = data.InvertAlpha || modelViewerTextureNameRequestsAlphaInvert(src.ResourceName)
			data.CoverageMask = data.CoverageMask && src.Role == "diffuse" &&
				wwmiDumpTexRE.MatchString(slashPath(src.Path))
			result[key] = data
		}
	}
	for _, data := range p.loaded {
		if data.DDS != nil {
			stats.DirectDDS++
		} else if len(data.Bytes) > 0 {
			stats.PreparedImages++
		}
	}
	stats.LogicalTextures = len(result)
	stats.TotalWallMs = time.Since(started).Milliseconds()
	return result, stats, ctx.Err()
}

func (d ddsDecoder) cardTexture(ctx context.Context, path string) (modelViewerTexturePayload, error) {
	const limit = modelViewerGridPreviewDDSDimension
	var decoded *modelViewerDecodedTexture
	var coverageMask bool
	if strings.EqualFold(filepath.Ext(path), ".dds") {
		meta, err := d.inspect(ctx, path)
		if err != nil {
			return modelViewerTexturePayload{}, err
		}
		if meta.Format != "" {
			var data []byte
			if plan, needed := modelViewerDDSPreviewPlanFor(meta, limit); needed {
				data, err = prepareModelViewerDDSPreviewWithLimit(ctx, path, meta, limit)
				meta.Width, meta.Height, meta.MipCount = plan.width, plan.height, 1
			} else {
				data, err = readModFile(ctx, path)
			}
			if err == nil {
				_, err = ParseDDS(data)
			}
			if err == nil {
				return modelViewerTexturePayload{
					Bytes:        data,
					DDS:          &meta,
					InvertAlpha:  meta.AutoInvertAlpha,
					CoverageMask: meta.AutoCoverageMask,
				}, nil
			}
		}
		decoded, err = d.fallbackSource(ctx, path, limit)
		if err != nil {
			return modelViewerTexturePayload{}, err
		}
		coverageMask = meta.AutoCoverageMask
	} else {
		release, err := diskio.Acquire(ctx, path)
		if err != nil {
			return modelViewerTexturePayload{}, err
		}
		raw, err := readModelViewerTextureFile(path)
		release()
		if err != nil {
			return modelViewerTexturePayload{}, err
		}
		width, height, err := modelViewerTextureDimensions(raw, filepath.Ext(path))
		if err != nil {
			return modelViewerTexturePayload{}, err
		}
		if err := ctx.Err(); err != nil {
			return modelViewerTexturePayload{}, err
		}
		src, _, err := infra.DecodeImage(bytes.NewReader(raw))
		if err != nil {
			return modelViewerTexturePayload{}, err
		}
		w, h := fitModelViewerDDSPreview(uint32(width), uint32(height), limit)
		decoded = analyzeModelViewerTexture(scaleCardTexture(src, int(w), int(h)))
	}

	rgba := decoded.rgba
	return modelViewerTexturePayload{
		Bytes:        rgba.Pix,
		Width:        uint32(rgba.Rect.Dx()),
		Height:       uint32(rgba.Rect.Dy()),
		InvertAlpha:  modelViewerTextureShouldInvertAlpha("", decoded),
		CoverageMask: coverageMask,
	}, nil
}

func scaleCardTexture(src image.Image, width, height int) *image.NRGBA {
	bounds := src.Bounds()

	// Premultiplication discards RGB at zero alpha before the viewer can detect inverted alpha.
	var sample func(int, int) color.NRGBA
	switch img := src.(type) {
	case *image.NRGBA:
		if bounds.Dx() == width && bounds.Dy() == height {
			return imageToNRGBA(img)
		}
		sample = img.NRGBAAt
	case *image.NRGBA64:
		sample = func(x, y int) color.NRGBA {
			c := img.NRGBA64At(x, y)
			return color.NRGBA{R: uint8(c.R >> 8), G: uint8(c.G >> 8), B: uint8(c.B >> 8), A: uint8(c.A >> 8)}
		}
	case *image.Paletted:
		sample = func(x, y int) color.NRGBA {
			return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
		}
	}

	dst := image.NewNRGBA(image.Rect(0, 0, width, height))
	if sample == nil {
		draw.NearestNeighbor.Scale(dst, dst.Rect, src, bounds, draw.Src, nil)
		return dst
	}
	for y := range height {
		sy := bounds.Min.Y + (2*y+1)*bounds.Dy()/(2*height)
		for x := range width {
			sx := bounds.Min.X + (2*x+1)*bounds.Dx()/(2*width)
			dst.SetNRGBA(x, y, sample(sx, sy))
		}
	}
	return dst
}
