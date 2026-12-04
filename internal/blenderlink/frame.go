// Package blenderlink is the desktop end of the live link that streams evaluated meshes from the
// nahida_live_link Blender add-on. PROTOCOL.md is the wire contract.
package blenderlink

import (
	"errors"
	"io"

	"nahida.live/desktop/internal/linkframe"
)

const (
	ProtocolVersion = 1
	// MaxFrameSize bounds a whole frame, length field included.
	MaxFrameSize = linkframe.MaxFrameSize
	// MaxChunkData bounds the data of one MeshChunk.
	MaxChunkData = 1 << 20
)

var (
	ErrMalformed   = errors.New("malformed blender link frame")
	ErrUnknownType = errors.New("unknown blender link message type")
)

type Frame struct {
	Type      MessageType
	RequestID uint32
	Payload   []byte
}

func ReadFrame(r io.Reader) (Frame, error) {
	messageType, requestID, payloadSize, err := linkframe.ReadHeader(r, ErrMalformed)
	if err != nil {
		return Frame{}, err
	}
	frame := Frame{
		Type:      MessageType(messageType),
		RequestID: requestID,
		Payload:   make([]byte, payloadSize),
	}
	if _, err := io.ReadFull(r, frame.Payload); err != nil {
		return Frame{}, err
	}
	return frame, nil
}

// AppendFrame encodes a frame, which goes to the pipe in one write.
func AppendFrame(dst []byte, frame Frame) ([]byte, error) {
	dst, err := linkframe.AppendHeader(dst, uint16(frame.Type), frame.RequestID, len(frame.Payload), ErrMalformed)
	if err != nil {
		return dst, err
	}
	return append(dst, frame.Payload...), nil
}
