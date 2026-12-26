package meshfmt

import (
	"encoding/binary"
	"fmt"
	"math"
	"regexp"
	"strings"
)

var formatChannelPattern = regexp.MustCompile(`[RGBA]\d+`)

func ComponentCount(format string) int {
	normalized := strings.TrimPrefix(strings.ToUpper(format), "DXGI_FORMAT_")
	count := len(formatChannelPattern.FindAllString(normalized, -1))
	if count == 0 {
		return 1
	}
	return count
}

func ByteSize(format string) int {
	d, _ := Resolve(format)
	return d.Size
}

// Decoder is a DXGI format resolved once so hot per-vertex
// loops can decode without re-running ToUpper/regex per value.
type Decoder struct {
	Size       int
	Components int
	kind       int
}

const (
	formatF32 = iota
	formatF16
	formatUnorm16
	formatUnorm8
	formatSnorm16
	formatSnorm8
	formatUint32
	formatUint16
	formatUint8
	formatSint32
	formatSint16
	formatSint8
	formatR10G10B10A2
	formatPackedUint
)

func Resolve(format string) (Decoder, error) {
	upper := strings.ToUpper(format)
	if strings.TrimPrefix(upper, "DXGI_FORMAT_") == "R10G10B10A2_UNORM" {
		return Decoder{Size: 4, Components: 4, kind: formatR10G10B10A2}, nil
	}
	if strings.TrimPrefix(upper, "DXGI_FORMAT_") == "R10G10B10A2_UINT" {
		return Decoder{Size: 4, Components: 4, kind: formatPackedUint}, nil
	}
	components := ComponentCount(upper)
	byteSize := 0
	switch {
	case strings.Contains(upper, "32"):
		byteSize = components * 4
	case strings.Contains(upper, "16"):
		byteSize = components * 2
	case strings.Contains(upper, "8"):
		byteSize = components
	default:
		return Decoder{}, fmt.Errorf("unsupported DXGI format: %s", format)
	}
	var kind int
	switch {
	case strings.Contains(upper, "_FLOAT") && strings.Contains(upper, "32"):
		kind = formatF32
	case strings.Contains(upper, "_FLOAT") && strings.Contains(upper, "16"):
		kind = formatF16
	case strings.Contains(upper, "_UNORM") && strings.Contains(upper, "16"):
		kind = formatUnorm16
	case strings.Contains(upper, "_UNORM") && strings.Contains(upper, "8"):
		kind = formatUnorm8
	case strings.Contains(upper, "_SNORM") && strings.Contains(upper, "16"):
		kind = formatSnorm16
	case strings.Contains(upper, "_SNORM") && strings.Contains(upper, "8"):
		kind = formatSnorm8
	case strings.Contains(upper, "_UINT") && strings.Contains(upper, "32"):
		kind = formatUint32
	case strings.Contains(upper, "_UINT") && strings.Contains(upper, "16"):
		kind = formatUint16
	case strings.Contains(upper, "_UINT") && strings.Contains(upper, "8"):
		kind = formatUint8
	case strings.Contains(upper, "_SINT") && strings.Contains(upper, "32"):
		kind = formatSint32
	case strings.Contains(upper, "_SINT") && strings.Contains(upper, "16"):
		kind = formatSint16
	case strings.Contains(upper, "_SINT") && strings.Contains(upper, "8"):
		kind = formatSint8
	default:
		return Decoder{}, fmt.Errorf("unsupported DXGI format: %s", format)
	}
	return Decoder{Size: byteSize, Components: components, kind: kind}, nil
}

func (d Decoder) Float32() bool { return d.kind == formatF32 }

func Decode(data []byte, offset int, decoder Decoder, out []float32) error {
	if offset < 0 || decoder.Size <= 0 || offset > len(data)-decoder.Size || len(out) < decoder.Components {
		return fmt.Errorf("out-of-bounds read at offset %d", offset)
	}
	switch decoder.kind {
	case formatPackedUint:
		v := binary.LittleEndian.Uint32(data[offset:])
		out[0], out[1], out[2], out[3] = float32(v&1023), float32(v>>10&1023), float32(v>>20&1023), float32(v>>30)
	case formatR10G10B10A2:
		value := binary.LittleEndian.Uint32(data[offset:])
		out[0] = float32(value&0x3ff) / 1023
		out[1] = float32((value>>10)&0x3ff) / 1023
		out[2] = float32((value>>20)&0x3ff) / 1023
		out[3] = float32((value>>30)&3) / 3
	case formatF32:
		for i := range decoder.Components {
			out[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[offset+i*4:]))
		}
	case formatF16:
		for i := range decoder.Components {
			out[i] = HalfToFloat(binary.LittleEndian.Uint16(data[offset+i*2:]))
		}
	case formatUnorm16:
		for i := range decoder.Components {
			out[i] = float32(binary.LittleEndian.Uint16(data[offset+i*2:])) / 65535
		}
	case formatUnorm8:
		for i := range decoder.Components {
			out[i] = float32(data[offset+i]) / 255
		}
	case formatSnorm16:
		for i := range decoder.Components {
			out[i] = max(-1, float32(int16(binary.LittleEndian.Uint16(data[offset+i*2:])))/32767)
		}
	case formatSnorm8:
		for i := range decoder.Components {
			out[i] = max(-1, float32(int8(data[offset+i]))/127)
		}
	case formatUint32:
		for i := range decoder.Components {
			out[i] = float32(binary.LittleEndian.Uint32(data[offset+i*4:]))
		}
	case formatUint16:
		for i := range decoder.Components {
			out[i] = float32(binary.LittleEndian.Uint16(data[offset+i*2:]))
		}
	case formatUint8:
		for i := range decoder.Components {
			out[i] = float32(data[offset+i])
		}
	case formatSint32:
		for i := range decoder.Components {
			out[i] = float32(int32(binary.LittleEndian.Uint32(data[offset+i*4:])))
		}
	case formatSint16:
		for i := range decoder.Components {
			out[i] = float32(int16(binary.LittleEndian.Uint16(data[offset+i*2:])))
		}
	case formatSint8:
		for i := range decoder.Components {
			out[i] = float32(int8(data[offset+i]))
		}
	default:
		return fmt.Errorf("unsupported DXGI format")
	}
	return nil
}

func Read(bytes []byte, offset int, format string) ([]float32, error) {
	decoder, err := Resolve(format)
	if err != nil {
		return nil, err
	}
	out := make([]float32, decoder.Components)
	if readErr := Decode(bytes, offset, decoder, out); readErr != nil {
		return nil, readErr
	}
	return out, nil
}

func HalfToFloat(value uint16) float32 {
	sign := float32(1)
	if value&0x8000 != 0 {
		sign = -1
	}
	exponent := int((value >> 10) & 0x1f)
	fraction := float32(value & 0x03ff)
	if exponent == 0 {
		return sign * float32(math.Ldexp(1, -14)) * fraction / 1024
	}
	if exponent == 31 {
		if fraction != 0 {
			return float32(math.NaN())
		}
		return sign * float32(math.Inf(1))
	}
	return sign * float32(math.Ldexp(1, exponent-15)) * (1 + fraction/1024)
}

func DecodeIndices(bytes []byte, format string) ([]uint32, error) {
	upper := strings.ToUpper(format)
	switch {
	case strings.Contains(upper, "R16_UINT"):
		if len(bytes)%2 != 0 {
			return nil, fmt.Errorf("R16_UINT index buffer has an odd byte length")
		}
		out := make([]uint32, len(bytes)/2)
		for i := range out {
			out[i] = uint32(binary.LittleEndian.Uint16(bytes[i*2:]))
		}
		return out, nil
	case strings.Contains(upper, "R32_UINT"), strings.Contains(upper, "UNKNOWN"):
		if len(bytes)%4 != 0 {
			return nil, fmt.Errorf("R32_UINT index buffer byte length is not divisible by 4")
		}
		out := make([]uint32, len(bytes)/4)
		for i := range out {
			out[i] = binary.LittleEndian.Uint32(bytes[i*4:])
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported IB format: %s", format)
	}
}
