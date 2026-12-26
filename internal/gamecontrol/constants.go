package gamecontrol

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
)

type DrawRef struct {
	Capture string `json:"capture"`
	Draw    string `json:"draw"`
}

type ConstantRef struct {
	DrawRef
	Slot string `json:"slot,omitempty" jsonschema:"Stage and logical slot such as vs-cb0. Omit on both sides to compare all CBs."`
}

func (m *Monitor) ConstantBuffers(
	ctx context.Context,
	owner, session string,
	ref ConstantRef,
	stages []string,
	options frameanalysis.ConstantOptions,
) (map[string]frameanalysis.ConstantBuffer, error) {
	idx, err := m.Index(ctx, owner, session, ref.Capture)
	if err != nil {
		return nil, err
	}
	d, ok := idx.Draw(ref.Draw)
	if !ok {
		return nil, errors.New("UNKNOWN_DRAW")
	}
	out := make(map[string]frameanalysis.ConstantBuffer)
	declarations := make(map[string]frameanalysis.ShaderReport)
	var bytes int64
	for _, b := range d.Bindings {
		stage, _, cb := strings.Cut(b.Slot, "-cb")
		if !cb || ref.Slot != "" && ref.Slot != b.Slot || len(stages) > 0 && !slices.Contains(stages, stage) {
			continue
		}
		source := frameanalysis.ConstantSource{Slot: b.Slot, API: idx.API}
		if shader, ok := d.Binding(stage); ok {
			source.Shader = shader.Hash
		}
		f, found := b.File("buf")
		if !found {
			source.Missing = "BUFFER_NOT_DUMPED"
			out[b.Slot] = frameanalysis.ConstantBuffer{Source: source}
			continue
		}
		source.Resource = f.ID
		source.Bytes = f.Bytes
		source.Scope = "bound"
		if b.Native != nil {
			source.Native = b.Native
			source.Offset = b.Native.Offset
			source.Bytes = b.Native.Bytes
		} else if idx.API == "D3D11" {
			source.Scope = "dump"
			if b.Constants != nil {
				source.Scope = "logged_window"
				source.Offset = int64(b.Constants.First) * 16
				source.Bytes = int64(b.Constants.Count) * 16
			}
		}
		start := int64(options.First) * 16
		size := min(source.Bytes-start, int64(options.Count)*16)
		if source.Offset+source.Bytes > f.Bytes {
			source.Missing = "INCOMPLETE_WINDOW"
		} else if size <= 0 {
			source.Missing = "OUTSIDE_WINDOW"
		}
		buf := frameanalysis.ConstantBuffer{Source: source}
		if source.Native != nil && idx.API == "Vulkan" && source.Shader != "" &&
			(options.Interpretation == "auto" || options.DetectMatrices || options.Interpretation == "matrix4x4") {
			report, exists := declarations[stage]
			if !exists {
				report, err = m.InspectShader(
					ctx,
					owner,
					session,
					ref.Capture,
					frameanalysis.ShaderOptions{Draw: ref.Draw, Stage: stage, Include: []string{"resources"}},
				)
				if err != nil {
					return nil, err
				}
				declarations[stage] = report
			}
			for _, mapping := range report.ResourceSlots {
				if mapping.Slot == b.Slot {
					buf.Declaration = &report.Resources[mapping.Resource]
					break
				}
			}
		}
		if source.Missing == "" {
			bytes += size
			if bytes > 4<<20 {
				return nil, errors.New("RESPONSE_TOO_LARGE: select fewer CBs or registers")
			}
			err = m.readCaptureFile(ctx, owner, session, ref.Capture, f, func(file io.ReaderAt) error {
				buf.Data = make([]byte, size)
				_, err := file.ReadAt(buf.Data, source.Offset+start)
				return err
			})
			if err != nil {
				return nil, err
			}
		}
		out[b.Slot] = buf
	}
	return out, nil
}
