package modelviewer

import (
	"encoding/binary"
	"fmt"
	"math"
)

func bindRecordKernel(d ModelViewerComputeDeformerTransport, sources *computeSources) (computeKernel, error) {
	type records struct {
		track   ModelViewerRecordTrack
		indices []uint32
		frames  []byte
	}
	var tracks []records
	frame := newComputeFrame(d.VertexCount, false)
	offset := 0
	for _, track := range d.RecordTracks {
		stride := track.Base.Stride
		if stride != 24 && stride != 40 && stride != 56 || track.FrameCount < 2 || track.Frames.Stride != stride ||
			track.Map.Stride != 4 {
			return nil, fmt.Errorf("invalid frame record layout")
		}
		base, err := sources.load("record base", track.Base)
		if err != nil {
			return nil, err
		}
		frames, err := sources.load("record frames", track.Frames)
		if err != nil {
			return nil, err
		}
		rawMap, err := sources.load("record map", track.Map)
		if err != nil {
			return nil, err
		}
		count := len(base) / stride
		moving := len(rawMap) / 4
		if count > d.VertexCount-offset || moving == 0 || len(frames)/stride/track.FrameCount != moving ||
			len(frames)/stride%track.FrameCount != 0 {
			return nil, fmt.Errorf("invalid frame record dimensions")
		}
		if stride >= 40 && frame.Tangents == nil {
			frame.Tangents = make([]float32, 4*d.VertexCount)
		}
		if stride == 56 && frame.SecondTangents == nil {
			frame.SecondTangents = make([]float32, 4*d.VertexCount)
		}
		for i := range count {
			frame.setRecord(offset+i, base[i*stride:(i+1)*stride])
		}
		indices := make([]uint32, moving)
		for i := range indices {
			v := binary.LittleEndian.Uint32(rawMap[i*4:])
			if v != math.MaxUint32 && (uint64(v) < uint64(offset) || uint64(v) >= uint64(offset+count)) {
				return nil, fmt.Errorf("frame record vertex %d outside track", v)
			}
			indices[i] = v
		}
		tracks = append(tracks, records{track, indices, frames})
		offset += count
	}
	if offset != d.VertexCount {
		return nil, fmt.Errorf("incomplete frame record base")
	}
	return func(index, _ float64, _ []float64) (ComputeFrame, error) {
		for _, r := range tracks {
			local := int(index) - r.track.FrameStart
			if local < 0 || local >= r.track.FrameCount {
				return ComputeFrame{}, fmt.Errorf("frame %d outside record track", int(index))
			}
			stride := r.track.Frames.Stride
			start := local * len(r.indices) * stride
			data := r.frames[start : start+len(r.indices)*stride]
			for i, v := range r.indices {
				if v != math.MaxUint32 {
					frame.setRecord(int(v), data[i*stride:(i+1)*stride])
				}
			}
		}
		return frame, nil
	}, nil
}

func (f *ComputeFrame) setRecord(vertex int, data []byte) {
	read := func(dst []float32, offset int) {
		for i := range dst {
			dst[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[offset+i*4:]))
		}
	}
	read(f.Positions[vertex*3:vertex*3+3], 0)
	read(f.Normals[vertex*3:vertex*3+3], 12)
	if len(data) >= 40 {
		read(f.Tangents[vertex*4:vertex*4+4], 24)
	}
	if len(data) == 56 {
		read(f.SecondTangents[vertex*4:vertex*4+4], 40)
	}
}
