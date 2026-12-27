package gamemcp

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

func TestGPUFaultDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &analysisFixture{root: t.TempDir()}
		g.state = gamelink.State{
			Importer: "GIMI",
			Status:   gamelink.StatusConnected,
			Session:  gamelink.SessionID{PID: 10, Generation: 2},
		}
		data, err := appdata.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		games := gamecontrol.New(g, g, g)
		games.UseLibrary(data, nil)
		stop := games.WatchGPUFaults(t.Context())
		defer stop()
		synctest.Wait()
		log := filepath.Join(g.root, "d3d11_gpu_watch.txt")
		if err := os.WriteFile(
			log,
			[]byte("[08:55:45.350] device removed: reason 0x887a0006, 20 ms after the last GPU progress\n"),
			0600,
		); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		g.state = gamelink.State{}
		for sub := range g.subs {
			sub.OnChange()
		}
		g.mu.Unlock()
		synctest.Wait()
		if err := os.Truncate(log, 0); err != nil {
			t.Fatal(err)
		}
		r, err := games.GPUFaults(t.Context(), gamecontrol.FaultQuery{Importer: "GIMI"})
		if err != nil || r.Fault == nil || r.Fault.Reason != "0x887a0006" {
			t.Fatalf("missing report after disconnect: %+v %v", r, err)
		}
	})
}

func TestGPUFaultOutsideLogTail(t *testing.T) {
	g := &analysisFixture{root: t.TempDir()}
	log := filepath.Join(g.root, "d3d11_gpu_watch.txt")
	report := "device removed: reason 0x887a0006\n" + strings.Repeat("output\n", 80000)
	if err := os.WriteFile(log, []byte(report), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := gamecontrol.New(g, g, g).GPUFaults(t.Context(), gamecontrol.FaultQuery{Importer: "GIMI"})
	if err != nil || !got.Incomplete || got.Status != "unavailable" {
		t.Fatalf("partial log scan: %+v, %v", got, err)
	}
}

func TestGPUFaultHistory(t *testing.T) {
	g := &analysisFixture{root: t.TempDir()}
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	games := gamecontrol.New(g, g, g)
	games.UseLibrary(data, nil)
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep := serve(
		t,
		listener,
		profile{Config: Config{Permissions: Permissions{Read: true, Analysis: true}}, Token: "fixture"},
		games,
	)
	t.Cleanup(ep.close)
	client := connect(t, "http://"+listener.Addr().String()+"/mcp", "fixture", "2025-11-25")
	call := func(action, id string) gamecontrol.FaultReport {
		return invoke[gamecontrol.FaultReport](
			t,
			client,
			"xxmi_get_gpu_fault",
			gamecontrol.FaultQuery{Importer: "GIMI", Action: action, ID: id},
		)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(g.root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(
		"dx12_report.txt",
		"*** Frame 34 (FRAME_NUMBER 123): nothing presented for 30 s with the game's window in front\n",
	)
	if result := call("latest", ""); result.Status != "no_report" {
		t.Fatalf("pause: %+v", result)
	}
	diag, err := gamelink.Encode(
		0,
		gamelink.DiagnosticsReply{
			LoadedInis:  12,
			ReloadFrame: 50,
			Diagnostics: []gamelink.Diagnostic{
				{
					Level:   gamelink.DiagnosticWarning,
					IniPath: "C:\\Users\\owner\\file.ini",
					Message: "bad slot C:\\Users\\owner\\file.ini",
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := gamelink.AppendFrame(nil, diag)
	if err != nil {
		t.Fatal(err)
	}
	ticks := time.Now().UTC().UnixNano()/100 + 116444736000000000
	header := fmt.Sprintf("XXMI_GPU_FAULT 1 1234 %d %d\n", ticks, len(frame))
	report := "device removed: reason 0x887a0006, 350 ms after the last GPU progress\n  finished markers: 16, submitted: 20, frame on the CPU: 502\n  STUCK ON #17 frame 501: mod draw or dispatch of [ShaderOverrideBlue], the game has bound ps=aaaa777777778888\n"
	write("desktop_gpu_fault_dx11.bin", header+string(frame)+report)
	write("d3d11_gpu_watch.txt", "[12:34:56.789] "+report)
	write("d3d11_gpu_crash_1.nv-gpudmp", "opaque dump")
	first := call("latest", "").Fault
	if first == nil || first.Frame != "502" || first.Reason != "0x887a0006" || len(first.Candidates) != 1 ||
		first.LoadedINIs != 12 ||
		len(first.Diagnostics) != 1 ||
		strings.Contains(fmt.Sprint(first), "owner") ||
		!first.Aftermath {
		t.Fatalf("fault: %+v", first)
	}
	if got := call("list", ""); len(got.History) != 1 {
		t.Fatalf("duplicate records: %+v", got)
	}
	later := time.Now().Add(2 * time.Minute)
	write("d3d11_gpu_watch.txt", "[12:34:56.789] "+report+"ordinary output\n")
	if err := os.Chtimes(filepath.Join(g.root, "d3d11_gpu_watch.txt"), later, later); err != nil {
		t.Fatal(err)
	}
	if latest := call("latest", "").Fault; latest == nil || latest.ID != first.ID || latest.PID != 1234 {
		t.Fatalf("growing log displaced the archive: %+v", latest)
	}
	write("desktop_gpu_fault_dx11.bin", header+string(frame[:3]))
	write("d3d11_gpu_watch.txt", "GPU watch started\n")
	write(
		"dx12_report.txt",
		"*** Frame 99 (FRAME_NUMBER 20): the D3D12 device has been removed, reason 0x887a0005\n  Page fault at 0x123456\n",
	)
	write(
		"d3d11_log.txt",
		"[VK] *** Frame 5 (FRAME_NUMBER 4): the game's Vulkan device has been lost, which a call on queue 0x1 returned.\n[VK]   The fault, as the driver tells it: synthetic fault\n[VK]   The last checkpoints the GPU got past on queue 0x1, by stage of the pipeline:\n[VK]     stage 0x40: checkpoint, frame 3, command buffer 12\n[OTHER] The unrelated output\n",
	)
	got := call("list", "")
	if len(got.History) != 3 || !got.Incomplete {
		t.Fatalf("legacy reports: %+v", got)
	}
	var legacyID string
	for _, item := range got.History {
		if item.API == "dx12" {
			legacyID = item.ID
		}
		f := call("get", item.ID).Fault
		if f == nil || item.API == "vulkan" && (len(f.Evidence) != 4 || f.Kind != "device_lost") ||
			item.API == "dx12" && (len(f.Evidence) != 2 || f.Frame != "20") {
			t.Fatalf("evidence: %+v", f)
		}
	}
	restarted := gamecontrol.New(g, g, g)
	restarted.UseLibrary(data, nil)
	persisted, err := restarted.GPUFaults(
		t.Context(),
		gamecontrol.FaultQuery{Importer: "GIMI", Action: "get", ID: first.ID},
	)
	if err != nil || persisted.Fault == nil || persisted.Fault.PID != 1234 {
		t.Fatalf("lost history: %+v %v", persisted, err)
	}
	write(
		"d3d11_gpu_watch.txt",
		"[12:34:56.700] no GPU progress for 1.00 s\n[12:34:57.001] the GPU went on after 1.30 s\n",
	)
	got = call("latest", "")
	if got.Fault == nil || got.Fault.Kind != "recovered" {
		t.Fatalf("recoverable stall: %+v", got.Fault)
	}
	changed := time.Now().Add(time.Second)
	if err := os.Chtimes(filepath.Join(g.root, "d3d11_log.txt"), changed, changed); err != nil {
		t.Fatal(err)
	}
	if got := call("list", ""); len(got.History) != 4 || got.History[0].Kind != "recovered" {
		t.Fatalf("duplicate after log update: %+v", got)
	}
	if err := os.Remove(filepath.Join(g.root, "desktop_gpu_fault_dx11.bin")); err != nil {
		t.Fatal(err)
	}
	write(
		"desktop_gpu_fault_dx12.bin",
		fmt.Sprintf("XXMI_GPU_FAULT 1 5678 %d 0\n", time.Now().UnixNano()/100+116444736000000000)+
			"*** Frame 99 (FRAME_NUMBER 20): the D3D12 device has been removed, reason 0x887a0005\n",
	)
	if got := call("list", ""); len(got.History) != 5 || got.Incomplete {
		t.Fatalf("distinct archive and legacy incidents: %+v", got)
	}
	if got := call("get", legacyID); got.Fault == nil || len(got.Fault.Evidence) != 2 {
		t.Fatalf("lost legacy incident after a later device removal: %+v", got)
	}
}
