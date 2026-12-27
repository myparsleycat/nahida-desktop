package gamecontrol

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type GPUFaultSummary struct {
	ID       string    `json:"fault_id"`
	API      string    `json:"api"`
	Kind     string    `json:"kind"`
	Recorded time.Time `json:"recorded_at"`
	PID      uint32    `json:"pid,omitempty"`
	Source   string    `json:"source"`
	Reason   string    `json:"reason,omitempty"`
	Frame    string    `json:"frame,omitempty"`
}

type FaultDiagnostic struct {
	Level   gamelink.DiagnosticLevel `json:"level"`
	File    string                   `json:"ini,omitempty"`
	Line    uint32                   `json:"line,omitempty"`
	Section string                   `json:"section,omitempty"`
	Message string                   `json:"message"`
}

type GPUFault struct {
	GPUFaultSummary
	Candidates  []string          `json:"candidate_markers,omitempty"`
	Evidence    []string          `json:"evidence,omitempty"`
	Diagnostics []FaultDiagnostic `json:"diagnostics,omitempty"`
	LoadedINIs  uint32            `json:"loaded_inis,omitempty"`
	ReloadFrame string            `json:"reload_frame,omitempty"`
	Aftermath   bool              `json:"aftermath_dump_observed,omitempty"`
	Truncated   bool              `json:"truncated,omitempty"`
}

var (
	faultPath   = regexp.MustCompile(`(?i)(?:[a-z]:[\\/]|\\\\|//|/(?:home|users|mnt)/).*`)
	faultReason = regexp.MustCompile(`(?i)reason (0x[0-9a-f]+)`)
	faultFrame  = regexp.MustCompile(`(?:FRAME_NUMBER |frame on the CPU: )([0-9]+)`)
)

func faultText(text string) string {
	text = faultPath.ReplaceAllString(text, "<path>")
	if len(text) > 384 {
		text = text[:384] + "..."
	}
	return strings.ToValidUTF8(strings.TrimSpace(text), "\uFFFD")
}

func (f *GPUFault) readHeader(data []byte) ([]byte, bool) {
	header, body, ok := bytes.Cut(data, []byte{'\n'})
	if !ok || len(header) > 128 {
		return nil, false
	}
	var ticks int64
	var size int
	n, err := fmt.Sscanf(string(header), "XXMI_GPU_FAULT 1 %d %d %d", &f.PID, &ticks, &size)
	if n != 3 || err != nil || f.PID == 0 || ticks < 116444736000000000 || size < 0 || size > 32<<10 ||
		len(body) < size {
		return nil, false
	}
	f.Recorded = time.Unix(ticks/10000000-11644473600, ticks%10000000*100).UTC()
	if f.Recorded.After(time.Now().Add(time.Minute)) {
		return nil, false
	}
	if size > 0 {
		r := bytes.NewReader(body[:size])
		frame, err := gamelink.ReadFrame(r)
		if err != nil || frame.Type != gamelink.TypeDiagnosticsReply || r.Len() != 0 {
			return nil, false
		}
		msg, err := gamelink.Decode(frame)
		if err != nil {
			return nil, false
		}
		reply := msg.(gamelink.DiagnosticsReply)
		f.LoadedINIs = reply.LoadedInis
		f.ReloadFrame = fmt.Sprint(reply.ReloadFrame)
		for _, d := range reply.Diagnostics {
			if len(f.Diagnostics) >= 24 {
				f.Truncated = true
				break
			}
			var name string
			if d.IniPath != "" {
				name = faultText(filepath.Base(d.IniPath))
			}
			f.Diagnostics = append(
				f.Diagnostics,
				FaultDiagnostic{d.Level, name, d.Line, faultText(d.Section), faultText(d.Message)},
			)
		}
	}
	return body[size:], true
}

func parseGPUFault(api, name string, data []byte, modified time.Time, created int64) (GPUFault, bool) {
	f := GPUFault{GPUFaultSummary: GPUFaultSummary{API: api, Source: name, Recorded: modified.UTC()}}
	archive := strings.HasSuffix(name, ".bin")
	if archive {
		var ok bool
		data, ok = f.readHeader(data)
		if !ok {
			return GPUFault{}, false
		}
		f.Truncated = f.Truncated || len(data) >= 64<<10
	}
	var headline string
	var lines []string
	for raw := range strings.Lines(string(data)) {
		line := strings.TrimSpace(raw)
		if name == "d3d11_log.txt" {
			_, vk, ok := strings.Cut(line, "[VK] ")
			if !ok {
				continue
			}
			line = strings.TrimSpace(vk)
		}
		kind := ""
		switch api {
		case "dx11":
			if strings.HasPrefix(line, "[") {
				if _, tail, ok := strings.Cut(line, "] "); ok {
					line = tail
				}
			}
			switch {
			case strings.HasPrefix(line, "device removed: reason "):
				kind = "device_removed"
			case strings.HasPrefix(line, "Aftermath wrote ") && f.Kind == "" && !strings.Contains(line, "did not open"):
				kind = "aftermath_dump"
			case strings.HasPrefix(line, "no GPU progress for "):
				kind = "stall"
			case strings.HasPrefix(line, "the GPU went on after ") && f.Kind == "stall":
				f.Kind = "recovered"
			}
		case "dx12":
			if strings.HasPrefix(line, "*** Frame ") && strings.Contains(line, "the D3D12 device has been removed") {
				kind = "device_removed"
			}
		case "vulkan":
			if strings.HasPrefix(line, "*** Frame ") &&
				strings.Contains(line, "the game's Vulkan device has been lost") {
				kind = "device_lost"
			}
		}
		if kind != "" {
			f.Kind = kind
			headline = raw
			lines = nil
		}
		if f.Kind == "" || line == "" {
			continue
		}
		if len(lines) < 512 {
			lines = append(lines, line)
		} else {
			f.Truncated = true
		}
	}
	if f.Kind == "" {
		return GPUFault{}, false
	}
	for i, line := range lines {
		if f.Frame == "" {
			if m := faultFrame.FindStringSubmatch(line); m != nil {
				f.Frame = m[1]
			}
		}
		if f.Reason == "" {
			if m := faultReason.FindStringSubmatch(line); m != nil {
				f.Reason = m[1]
			}
		}
		if strings.HasPrefix(line, "STUCK ON #") {
			if len(f.Candidates) < 24 {
				f.Candidates = append(f.Candidates, faultText(line))
			} else {
				f.Truncated = true
			}
			continue
		}
		if i > 0 && !isFaultEvidence(line) {
			continue
		}
		if len(f.Evidence) < 32 {
			f.Evidence = append(f.Evidence, faultText(line))
		} else {
			f.Truncated = true
		}
	}
	// Legacy logs keep growing after an incident. Their write time cannot identify the event.
	if archive {
		created = f.Recorded.UnixNano()
	}
	digest := sha256.Sum256(fmt.Appendf(nil, "%s/%d/%d/%s", name, f.PID, created, headline))
	f.ID = fmt.Sprintf("%x", digest[:12])
	return f, true
}

func isFaultEvidence(line string) bool {
	for _, prefix := range []string{
		"finished ", "pending ", "video memory", "the GPU went on", "->", "stage ", "list ", "GPU memory",
		"The game's window", "The D3D12 device", "The fault,", "The last checkpoints", "DRED ", "Page fault",
		"What the fault", "Command lists", "at the address:", "Recently freed", "Existing allocations",
	} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
