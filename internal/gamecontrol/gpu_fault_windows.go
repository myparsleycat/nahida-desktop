package gamecontrol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

type FaultQuery struct {
	Importer string `json:"importer" jsonschema:"Configured importer key, such as GIMI. No live session required."`
	Action   string `json:"action,omitempty" jsonschema:"latest (default), list or get"`
	ID       string `json:"fault_id,omitempty"`
}

type FaultReport struct {
	Status     string            `json:"status"`
	History    []GPUFaultSummary `json:"history,omitempty"`
	Fault      *GPUFault         `json:"fault,omitempty"`
	Incomplete bool              `json:"incomplete,omitempty"`
}

type faultScan struct {
	fault   GPUFault
	created time.Time
	partial bool
}

func readFaultFile(root *os.Root, name string) (faultScan, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return faultScan{}, nil
	}
	if err != nil || !info.Mode().IsRegular() || reparse(info) {
		return faultScan{}, errors.New("invalid report file")
	}
	file, err := root.Open(name)
	if err != nil {
		return faultScan{}, err
	}
	defer func() { _ = file.Close() }()
	const limit = 512 << 10
	if info.Size() > limit {
		if strings.HasSuffix(name, ".bin") {
			return faultScan{}, errors.New("oversized archive")
		}
		if _, err = file.Seek(-limit, io.SeekEnd); err != nil {
			return faultScan{}, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return faultScan{}, err
	}
	api := "dx11"
	if strings.Contains(name, "dx12") {
		api = "dx12"
	} else if strings.Contains(name, "vk") || name == "d3d11_log.txt" {
		api = "vulkan"
	}
	created := info.Sys().(*syscall.Win32FileAttributeData).CreationTime.Nanoseconds()
	f, ok := parseGPUFault(api, name, data, info.ModTime(), created)
	if !ok && strings.HasSuffix(name, ".bin") {
		return faultScan{}, errors.New("invalid archive")
	}
	if ok && api == "dx11" {
		for i := 1; i <= 8; i++ {
			dump, e := root.Lstat(fmt.Sprintf("d3d11_gpu_crash_%d.nv-gpudmp", i))
			if e == nil && dump.Mode().IsRegular() && !reparse(dump) && dump.Size() > 0 &&
				dump.ModTime().Sub(f.Recorded).Abs() < time.Minute {
				f.Aftermath = true
				break
			}
		}
	}
	return faultScan{fault: f, created: time.Unix(0, created), partial: info.Size() > limit}, nil
}

func (c *Controller) GPUFaults(ctx context.Context, q FaultQuery) (FaultReport, error) {
	var result FaultReport
	if q.Importer == "" || len(q.Importer) > 128 || strings.ContainsAny(q.Importer, "/\\:") ||
		(q.Action != "latest" && q.Action != "list" && q.Action != "get" && q.Action != "") || (q.Action == "get") != (q.ID != "") {
		return result, errors.New("INVALID_ARGUMENT: specify importer and latest, list or get with fault_id")
	}
	if c.importer == nil {
		return result, errors.New("UNAVAILABLE: importer resolver")
	}
	runtime, err := c.importer.ResolveHuntingRuntime(ctx, q.Importer)
	if err != nil {
		return result, errors.New("UNAVAILABLE: unknown importer")
	}
	base, err := platform.FinalPath(runtime.ImporterFolder)
	if err != nil {
		return result, errors.New("UNAVAILABLE: importer folder")
	}
	c.faultMu.Lock()
	defer c.faultMu.Unlock()
	root, err := os.OpenRoot(base)
	if err != nil {
		return result, errors.New("UNAVAILABLE: importer folder")
	}
	defer func() { _ = root.Close() }()
	release, err := diskio.AcquireDir(ctx, base)
	if err != nil {
		return result, err
	}
	defer release()
	var history []GPUFault
	digest := sha256.Sum256([]byte(strings.ToLower(base)))
	path := filepath.Join(appdata.GPUFaultsDir, fmt.Sprintf("%x.json", digest[:16]))
	var stored []byte
	if c.data != nil {
		cache, err := c.data.Resolve(path)
		if err != nil {
			return result, errors.New("UNAVAILABLE: fault history")
		}
		info, err := os.Lstat(cache)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil || !info.Mode().IsRegular() || reparse(info) || info.Size() > 4<<20:
			result.Incomplete = true
		default:
			stored, err = c.data.ReadFile(path)
			if err != nil || json.Unmarshal(stored, &history) != nil || len(history) > 16 {
				history = nil
				result.Incomplete = true
			}
		}
	}
	cacheAccessible := !result.Incomplete
	for _, names := range [][]string{
		{"desktop_gpu_fault_dx11.bin", "d3d11_gpu_watch.txt"},
		{"desktop_gpu_fault_dx12.bin", "dx12_report.txt"},
		{"desktop_gpu_fault_vk.bin", "vk_report.txt", "d3d11_log.txt"},
	} {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		var archived GPUFault
		for _, name := range names {
			scan, err := readFaultFile(root, name)
			if err != nil || scan.partial {
				result.Incomplete = true
			}
			f := scan.fault
			if f.ID == "" {
				continue
			}
			if archived.ID != "" {
				// The legacy log keeps growing after a recovery. Its creation time
				// and the frame stay stable when unrelated lines are appended.
				same := f.Evidence[0] == archived.Evidence[0] && f.Frame == archived.Frame ||
					f.Kind == "aftermath_dump" && archived.Aftermath
				if same && scan.created.Before(archived.Recorded.Add(time.Minute)) {
					history = slices.DeleteFunc(history, func(old GPUFault) bool { return old.ID == f.ID })
					continue
				}
				if f.Recorded.Before(archived.Recorded) {
					continue
				}
			}
			if i := slices.IndexFunc(history, func(old GPUFault) bool { return old.ID == f.ID }); i >= 0 {
				f.Recorded = history[i].Recorded
				f.Aftermath = f.Aftermath || history[i].Aftermath
				history = slices.Delete(history, i, i+1)
			}
			archived = f
			history = append(history, f)
		}
	}
	slices.SortStableFunc(history, func(a, b GPUFault) int { return b.Recorded.Compare(a.Recorded) })
	if len(history) > 16 {
		history = history[:16]
	}
	if len(history) == 0 {
		result.Status = "no_report"
		if result.Incomplete {
			result.Status = "unavailable"
		}
		return result, nil
	}
	if c.data != nil && cacheAccessible {
		data, e := json.Marshal(history)
		if e != nil || len(data) > 4<<20 || !bytes.Equal(data, stored) && c.data.WriteFile(path, data, 0600) != nil {
			result.Incomplete = true
		}
	}
	result.Status = "ok"
	switch q.Action {
	case "list":
		for _, f := range history {
			result.History = append(result.History, f.GPUFaultSummary)
		}
	case "get":
		for i := range history {
			if history[i].ID == q.ID {
				result.Fault = &history[i]
				break
			}
		}
		if result.Fault == nil {
			result.Status = "not_found"
		}
	default:
		result.Fault = &history[0]
	}
	return result, nil
}

func (c *Controller) WatchGPUFaults(parent context.Context) func() {
	if c == nil || c.data == nil || c.importer == nil || c.links == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	changed := make(chan struct{}, 1)
	notify := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	unsubscribe := c.links.Subscribe(gamelink.Subscriber{OnChange: notify})
	notify()
	go func() {
		defer close(done)
		defer unsubscribe()
		previous := make(map[gamelink.SessionID]string)
		for {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				next := make(map[gamelink.SessionID]string)
				for _, state := range c.links.States() {
					if state.Status == gamelink.StatusConnected {
						next[state.Session] = state.Importer
						delete(previous, state.Session)
					}
				}
				for _, importer := range previous {
					_, _ = c.GPUFaults(ctx, FaultQuery{Importer: importer, Action: "list"})
				}
				previous = next
			}
		}
	}()
	return func() { cancel(); <-done }
}
