package gamecontrol

import (
	"context"
	"errors"

	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/tools/texture"
)

type TextureRef struct {
	Resource
	Mip   uint32 `json:"mip,omitempty" jsonschema:"Zero-based mip within the dumped DDS"`
	Layer uint32 `json:"layer,omitempty" jsonschema:"Zero-based array layer or cube face"`
}

func (m *Monitor) loadTexture(ctx context.Context, owner string, ref TextureRef) (frameanalysis.Texture, error) {
	_, data, err := m.Resource(ctx, owner, ref.Resource, 0, 0)
	if err != nil {
		return frameanalysis.Texture{}, err
	}
	return frameanalysis.Decode(data, ref.Mip, ref.Layer)
}

func (m *Monitor) Preview(
	ctx context.Context,
	owner string,
	ref TextureRef,
	channel string,
) (frameanalysis.Texture, []byte, error) {
	select {
	case <-ctx.Done():
		return frameanalysis.Texture{}, nil, ctx.Err()
	case m.imageGate <- struct{}{}:
	}
	defer func() { <-m.imageGate }()
	t, err := m.loadTexture(ctx, owner, ref)
	if err != nil {
		return t, nil, err
	}
	data, err := texture.PreviewPixels(ctx, t.Pixels, t.Width, t.Height, channel)
	t.Pixels = nil
	return t, data, err
}

type TextureComparison struct {
	Before              frameanalysis.Texture     `json:"before"`
	After               frameanalysis.Texture     `json:"after"`
	FingerprintDistance int                       `json:"fingerprint_distance"`
	DHashDistance       int                       `json:"dhash_distance"`
	Difference          *frameanalysis.Difference `json:"difference,omitempty"`
}

func (m *Monitor) CompareTextures(
	ctx context.Context,
	owner string,
	before, after TextureRef,
	channel string,
) (TextureComparison, error) {
	var out TextureComparison
	select {
	case <-ctx.Done():
		return out, ctx.Err()
	case m.imageGate <- struct{}{}:
	}
	defer func() { <-m.imageGate }()
	a, err := m.loadTexture(ctx, owner, before)
	if err != nil {
		return out, err
	}
	b, err := m.loadTexture(ctx, owner, after)
	if err != nil {
		return out, err
	}
	if a.Width == b.Width && a.Height == b.Height {
		diff, err := frameanalysis.ComparePixels(ctx, a.Pixels, b.Pixels, channel)
		if err != nil {
			return out, err
		}
		out.Difference = &diff
	} else if channel != "rgba" {
		return out, errors.New("SIZE_MISMATCH: channel comparisons require the same dimensions")
	}
	a.Pixels, b.Pixels = nil, nil
	out.Before, out.After = a, b
	out.FingerprintDistance, err = frameanalysis.Distance(a.Fingerprint, b.Fingerprint)
	if err != nil {
		return out, err
	}
	out.DHashDistance, err = frameanalysis.Distance(a.DHash, b.DHash)
	return out, err
}
