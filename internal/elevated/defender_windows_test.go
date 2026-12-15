package elevated

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/platform"
)

func TestWaitForDefenderExclusions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		paths := xxmiExclusions{final: "d3d11.dll", staging: ".nahida-write"}
		var queried []string
		err := waitForDefenderExclusions(t.Context(), paths, func(_ context.Context, path string) (bool, error) {
			queried = append(queried, path)
			return path == paths.final || len(queried) > 2, nil
		})
		if want := []string{paths.final, paths.staging, paths.final, paths.staging}; err != nil ||
			!slices.Equal(queried, want) {
			t.Fatalf("queries = %v, error = %v, want %v", queried, err, want)
		}

		err = waitForDefenderExclusions(t.Context(), paths, func(_ context.Context, path string) (bool, error) {
			return path == paths.final, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), paths.staging) {
			t.Fatalf("inactive staging exclusion = %v", err)
		}
	})
}

func TestDefenderRequestAllowsSlowHelperResponse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clientPipe, serverPipe := net.Pipe()
		defer func() { _ = clientPipe.Close() }()
		client := &Client{conn: clientPipe, secret: "test"}
		done := make(chan error, 1)
		reserved := make(chan struct{})
		go func() {
			defer func() { _ = serverPipe.Close() }()
			request, err := readMessage(serverPipe)
			if err != nil {
				done <- err
				return
			}
			if err := writeMessage(serverPipe, message{
				Version: protocolVersion, ID: request.ID, OK: true,
				Payload: json.RawMessage(`{"ID":1,"Ownership":{"Final":true,"Staging":true}}`),
			}); err != nil {
				done <- err
				return
			}
			request, err = readMessage(serverPipe)
			if err != nil {
				done <- err
				return
			}
			var apply xxmiExclusionRequest
			if err := json.Unmarshal(request.Payload, &apply); err != nil || !apply.Apply {
				done <- errors.New("expected apply request")
				return
			}
			select {
			case <-reserved:
			default:
				done <- errors.New("Defender write requested before ownership was reserved")
				return
			}
			time.Sleep(11 * time.Second)
			if err := writeMessage(serverPipe, message{
				Version: protocolVersion, ID: request.ID, OK: true,
				Payload: json.RawMessage(`{"Ownership":{"Staging":true}}`),
			}); err != nil {
				done <- err
				return
			}
			request, err = readMessage(serverPipe)
			if err != nil {
				done <- err
				return
			}
			done <- writeMessage(serverPipe, message{
				Version: protocolVersion, ID: request.ID, OK: true,
				Payload: json.RawMessage(`{"Retained":false,"Ownership":{"Staging":true},"Failure":"staging cleanup failed"}`),
			})
		}()
		var recorded []XXMIDLLExclusionOwnership
		var confirmations []bool
		finish, err := client.BeginXXMIDLLExclusion(context.Background(), XXMIDLLExclusion{File: "d3d11.dll"},
			func(ownership XXMIDLLExclusionOwnership, confirmed bool) error {
				recorded = append(recorded, ownership)
				confirmations = append(confirmations, confirmed)
				if len(recorded) == 1 {
					close(reserved)
				}
				return nil
			})
		var settled *XXMIDLLExclusionSettlement
		var finishErr error
		if err == nil {
			settled, finishErr = finish(true)
		} else {
			_ = clientPipe.Close()
		}
		serverErr := <-done
		if err != nil || len(recorded) != 2 || !recorded[0].Final || !recorded[0].Staging ||
			recorded[1].Final || !recorded[1].Staging || confirmations[0] || !confirmations[1] {
			t.Fatalf("begin exclusion recorded ownership %v, confirmed %v, %v", recorded, confirmations, err)
		}
		if serverErr != nil {
			t.Fatal(serverErr)
		}
		if settled == nil || settled.Retained || settled.Remaining != (XXMIDLLExclusionOwnership{Staging: true}) ||
			finishErr == nil || finishErr.Error() != "staging cleanup failed" {
			t.Fatalf("finished exclusion reported %+v, %v", settled, finishErr)
		}
	})
}

func TestDefenderUnknownApplyPreservesPlan(t *testing.T) {
	t.Parallel()
	clientPipe, serverPipe := net.Pipe()
	defer func() { _ = clientPipe.Close() }()
	client := &Client{conn: clientPipe, secret: "test"}
	done := make(chan error, 1)
	go func() {
		defer func() { _ = serverPipe.Close() }()
		for _, payload := range []json.RawMessage{
			json.RawMessage(`{"ID":1,"Ownership":{"Final":true}}`),
			json.RawMessage(`{"Ownership":{},"Failure":"process terminated before acknowledgement"}`),
		} {
			request, err := readMessage(serverPipe)
			if err != nil {
				done <- err
				return
			}
			if err = writeMessage(
				serverPipe,
				message{Version: protocolVersion, ID: request.ID, OK: true, Payload: payload},
			); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()

	var last XXMIDLLExclusionOwnership
	var confirmed bool
	_, err := client.BeginXXMIDLLExclusion(
		t.Context(),
		XXMIDLLExclusion{File: "d3d11.dll"},
		func(ownership XXMIDLLExclusionOwnership, applied bool) error {
			last, confirmed = ownership, applied
			return nil
		},
	)
	if serverErr := <-done; serverErr != nil {
		t.Fatal(serverErr)
	}
	if err == nil || errors.Is(err, ErrDefenderUnavailable) || !last.Final || confirmed {
		t.Fatalf("uncertain result: ownership=%+v confirmed=%v err=%v", last, confirmed, err)
	}
}

func TestDefenderFinishCannotUseReplacementHelperSession(t *testing.T) {
	t.Parallel()
	startPipe := func() (net.Conn, <-chan bool) {
		clientPipe, serverPipe := net.Pipe()
		settlements := make(chan bool, 2)
		go func() {
			defer func() { _ = serverPipe.Close() }()
			for {
				request, err := readMessage(serverPipe)
				if err != nil {
					return
				}
				var op xxmiExclusionRequest
				if err := json.Unmarshal(request.Payload, &op); err != nil {
					return
				}
				var payload json.RawMessage
				switch {
				case op.Begin != nil:
					payload = json.RawMessage(`{"ID":1,"Ownership":{"Final":true}}`)
				case op.Apply:
					payload = json.RawMessage(`{"Ownership":{"Final":true}}`)
				default:
					settlements <- op.Keep
					payload = json.RawMessage(`{"Retained":true}`)
				}
				if err := writeMessage(serverPipe, message{
					Version: protocolVersion, ID: request.ID, OK: true, Payload: payload,
				}); err != nil {
					return
				}
			}
		}()
		t.Cleanup(func() { _ = clientPipe.Close() })
		return clientPipe, settlements
	}
	first, _ := startPipe()
	client := &Client{conn: first}
	record := func(XXMIDLLExclusionOwnership, bool) error { return nil }
	finishFirst, err := client.BeginXXMIDLLExclusion(t.Context(), XXMIDLLExclusion{File: "first.dll"}, record)
	if err != nil {
		t.Fatal(err)
	}
	second, settlements := startPipe()
	client.mu.Lock()
	err = client.closeLocked()
	client.conn = second
	client.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	finishSecond, err := client.BeginXXMIDLLExclusion(t.Context(), XXMIDLLExclusion{File: "second.dll"}, record)
	if err != nil {
		t.Fatal(err)
	}
	if settled, err := finishFirst(true); settled != nil || !errors.Is(err, platform.ErrElevatedHelperRequired) {
		t.Fatalf("stale finish resolved the replacement helper transaction: %+v, %v", settled, err)
	}
	if len(settlements) != 0 {
		t.Fatal("stale finish sent a request to the replacement helper")
	}
	if settled, err := finishSecond(true); err != nil || settled == nil || !settled.Retained {
		t.Fatalf("replacement helper could not finish its own transaction: %+v, %v", settled, err)
	}
	select {
	case keep := <-settlements:
		if !keep {
			t.Fatal("replacement transaction was rolled back")
		}
	default:
		t.Fatal("replacement helper did not receive its own finish request")
	}
}

func TestDefenderPreferencePowerShellLoadsModuleAndPreservesErrorText(t *testing.T) {
	t.Parallel()
	const fileName = "제외 확인.dll"
	path := filepath.Join(t.TempDir(), fileName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, err := defenderPreferenceCommand(
		t.Context(),
		path,
		"",
		`throw (Get-Item -LiteralPath $env:NAHIDA_DEFENDER_PATH).Name`,
	)
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(
		filepath.Dir(cmd.Path),
		"Modules",
		"Microsoft.PowerShell.Management",
		"Microsoft.PowerShell.Management.psd1",
	)
	cmd.Env = append(cmd.Env, "NAHIDA_DEFENDER_MODULE="+module)
	output, err := cmd.CombinedOutput()
	if _, exited := errors.AsType[*exec.ExitError](err); !exited || !strings.Contains(string(output), fileName) {
		t.Fatalf("PowerShell error = %v, output = %s, want the loaded module to return %q", err, output, fileName)
	}
}

func TestDefenderPlanWithoutManagementModule(t *testing.T) {
	cmd, err := defenderPreferenceCommand(t.Context(), "", "", planDefenderExclusionsScript)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(cmd.Env, "NAHIDA_DEFENDER_MODULE="+filepath.Join(t.TempDir(), "Defender.psd1"))
	_, err = planDefenderExclusions(t.Context(), cmd, "", "")
	if err == nil || !strings.Contains(err.Error(), "Modules_ModuleNotFound") {
		t.Fatalf("module fixture: %v", err)
	}
	handler, _ := NewXXMIDLLExclusionHandler()
	code, _ := handler.classify(err)
	if code != ErrDefenderUnavailable.Error() {
		t.Fatalf("missing Defender module classified as %q", code)
	}
}

func TestDefenderPreferenceReportsUnavailableBeforeChanges(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		script      string
		phase       string
		errorID     string
		unavailable bool
	}{
		{"plan with disabled service", planDefenderExclusionsScript, "", "HRESULT 0x800106ba", true},
		{"access denied during lookup", planDefenderExclusionsScript, "", "HRESULT 0x80070005", true},
		{"access denied during removal", removeDefenderFileExclusionScript, "", "HRESULT 0x80070005", false},
		{"remove with disabled service", removeDefenderFileExclusionScript, "", "HRESULT 0x800106ba", true},
		{"service disabled after removal", removeDefenderFileExclusionScript, "after-write", "HRESULT 0x800106ba", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const detail = "Defender preference fixture mentioning 0x800106ba"
			cmd, err := defenderPreferenceCommand(t.Context(), test.phase, test.errorID, `
function Get-MpPreference {
    [CmdletBinding()] param()
    if ($env:NAHIDA_DEFENDER_PATH -eq 'after-write' -and -not $script:removed) {
        return [pscustomobject]@{ExclusionPath=@($env:NAHIDA_DEFENDER_ENTRY)}
    }
    Write-Error -Message '`+detail+`' -ErrorId $env:NAHIDA_DEFENDER_ENTRY
}
function Remove-MpPreference {
    param([string]$ExclusionPath)
    $script:removed = $true
}
`+test.script)
			if err != nil {
				t.Fatal(err)
			}
			const utility = "Microsoft.PowerShell.Utility"
			module := filepath.Join(filepath.Dir(cmd.Path), "Modules", utility, utility+".psd1")
			cmd.Env = append(cmd.Env, "NAHIDA_DEFENDER_MODULE="+module)
			if test.script == planDefenderExclusionsScript {
				_, err = planDefenderExclusions(t.Context(), cmd, test.phase, test.errorID)
			} else {
				_, err = defenderPreferenceOutput(cmd)
			}
			if err == nil || !strings.Contains(err.Error(), detail) {
				t.Fatalf("PowerShell error = %v", err)
			}
			handler, _ := NewXXMIDLLExclusionHandler()
			code, messageText := handler.classify(err)
			_, err = callDefender(t.Context(), func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
				return nil, elevatedHelperError(message{ErrorCode: code, Error: messageText})
			}, xxmiExclusionRequest{}, time.Second)
			if err == nil || !strings.Contains(err.Error(), detail) ||
				errors.Is(err, ErrDefenderUnavailable) != test.unavailable {
				t.Fatalf("elevated helper error = %v, want unavailable = %v", err, test.unavailable)
			}
		})
	}
}

func TestDefenderImporterExclusionIsLimitedToOrdinaryDLLFile(t *testing.T) {
	t.Parallel()
	folder, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := XXMIDLLExclusion{
		ImporterFolder: folder, Staging: ".nahida-write-" + strings.Repeat("a", 32), File: "d3d11.dll",
	}
	peer := Peer{process: windows.CurrentProcess()}
	final, staging, err := defenderExclusionPaths(peer, request)
	if err != nil || final != filepath.Join(folder, request.File) || staging != filepath.Join(folder, request.Staging) {
		t.Fatalf("final = %q, staging = %q, error = %v", final, staging, err)
	}
	unrelated := request
	unrelated.File = "other.dll"
	if _, _, err := defenderExclusionPaths(peer, unrelated); err == nil {
		t.Error("accepted a different importer DLL")
	}
	launch := request
	launch.Staging = ""
	if _, _, err := defenderExclusionPaths(peer, launch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("launch exclusion for nonexistent DLL returned %v", err)
	}
	if err := os.WriteFile(final, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if actual, staging, err := defenderExclusionPaths(peer, launch); err != nil || actual != final || staging != "" {
		t.Fatalf("launch exclusion = %q, %q, %v", actual, staging, err)
	}
	if err := os.Remove(final); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := defenderExclusionPaths(peer, request); err == nil {
		t.Fatal("accepted a directory as a file exclusion")
	}
}

func TestXXMIDLLExclusionRejectsPathsOutsideTheVersionCache(t *testing.T) {
	t.Parallel()
	profile, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := XXMIDLLExclusion{
		Package: "xxmi-libs", Version: "1.2.3", Staging: "1.2.3.tmp-123", File: "d3d11.dll",
	}
	cache := filepath.Join(profile, appdata.RootDirName, appdata.XXMIDir, "packages", request.Package)
	if err := os.MkdirAll(filepath.Join(cache, request.Staging), 0o700); err != nil {
		t.Fatal(err)
	}
	final, staging, err := xxmiExclusionPaths(profile, request)
	if err != nil || final != filepath.Join(cache, request.Version, request.File) ||
		staging != filepath.Join(cache, request.Staging, request.File) {
		t.Fatalf("final = %q, staging = %q, error = %v", final, staging, err)
	}
	for _, file := range []string{`..\d3d11.dll`, "*.dll", "%windir%.dll", "d3d11.dll:stream", "cmd.exe"} {
		requestWithFile := request
		requestWithFile.File = file
		if _, _, err := xxmiExclusionPaths(profile, requestWithFile); err == nil {
			t.Errorf("accepted %q as a DLL exclusion", file)
		}
	}
	reuse := request
	reuse.Staging = ""
	if _, _, err := xxmiExclusionPaths(profile, reuse); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cache reuse accepted a missing final file: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(final, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, staging, err := xxmiExclusionPaths(profile, reuse); err != nil || got != final || staging != "" {
		t.Fatalf("cache reuse final = %q, staging = %q, error = %v", got, staging, err)
	}
	if err := os.Remove(final); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := xxmiExclusionPaths(profile, request); err == nil {
		t.Fatal("accepted a directory as a DLL exclusion")
	}
}
