package linkframe

import (
	"encoding/binary"
	"fmt"
	"io"
)

const (
	MaxFrameSize = 4 << 20
	headerSize   = 12
)

func ReadHeader(r io.Reader, malformed error) (messageType uint16, requestID uint32, payloadSize int, err error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, 0, 0, err
	}
	length := binary.LittleEndian.Uint32(header[0:4])
	if length < headerSize-4 || length > MaxFrameSize-4 {
		return 0, 0, 0, fmt.Errorf("%w: length %d", malformed, length)
	}
	if flags := binary.LittleEndian.Uint16(header[6:8]); flags != 0 {
		return 0, 0, 0, fmt.Errorf("%w: flags %#x", malformed, flags)
	}
	messageType = binary.LittleEndian.Uint16(header[4:6])
	requestID = binary.LittleEndian.Uint32(header[8:12])
	return messageType, requestID, int(length) - (headerSize - 4), nil
}

func AppendHeader(dst []byte, messageType uint16, requestID uint32, payloadSize int, malformed error) ([]byte, error) {
	if payloadSize > MaxFrameSize-headerSize {
		return dst, fmt.Errorf("%w: payload of %d bytes", malformed, payloadSize)
	}
	dst = binary.LittleEndian.AppendUint32(dst, uint32(headerSize-4+payloadSize))
	dst = binary.LittleEndian.AppendUint16(dst, messageType)
	dst = binary.LittleEndian.AppendUint16(dst, 0)
	return binary.LittleEndian.AppendUint32(dst, requestID), nil
}
