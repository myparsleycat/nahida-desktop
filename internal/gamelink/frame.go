// Package gamelink is the desktop end of the channel to the forked 3DMigoto DLL
// running in a game. PROTOCOL.md is the wire contract.
package gamelink

import (
	"errors"
	"io"

	"nahida.live/desktop/internal/linkframe"
)

const (
	ProtocolVersion = 1
	// MaxFrameSize bounds a whole frame, length field included.
	MaxFrameSize = linkframe.MaxFrameSize
)

var (
	ErrMalformed   = errors.New("malformed desktop channel frame")
	ErrUnknownType = errors.New("unknown desktop channel message type")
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
