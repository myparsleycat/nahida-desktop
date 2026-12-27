package frameanalysis

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// The layout precedes a potentially multi-gigabyte text expansion of the buffer.
func BufferHeader(r io.Reader) (string, error) {
	limited := &io.LimitedReader{R: r, N: 64 << 10}
	scanner := bufio.NewScanner(limited)
	var header strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		key, _, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || key == "vertex-data" || key == "instance-data" ||
			strings.Contains(key, "[") && !strings.HasPrefix(key, "element[") {
			return header.String(), nil
		}
		header.WriteString(line)
		header.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if limited.N == 0 {
		return "", errors.New("INVALID_LAYOUT: buffer header exceeds 64 KiB")
	}
	return header.String(), nil
}
