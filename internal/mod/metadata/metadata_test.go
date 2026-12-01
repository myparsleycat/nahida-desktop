package metadata

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestInitialize(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"id":"first","feature":{"enabled":true}}`)
	if err := Initialize(dir, original); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(dir, []byte(`{"id":"second"}`)); !errors.Is(err, os.ErrExist) {
		t.Fatalf("initialize existing metadata = %v, want os.ErrExist", err)
	}
	raw, err := Read(dir)
	want := "{\n  \"id\": \"first\",\n  \"feature\": {\n    \"enabled\": true\n  }\n}"
	if err != nil || string(raw) != want {
		t.Fatalf("read initialized metadata = %q, %v", raw, err)
	}
}

func compactJSON(raw []byte) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

func TestReadMissing(t *testing.T) {
	if _, err := Read(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read missing metadata = %v, want os.ErrNotExist", err)
	}
}

func TestWriteReplacesContents(t *testing.T) {
	dir := t.TempDir()
	if err := Initialize(dir, []byte(`{"id":"first","source":"mod"}`)); err != nil {
		t.Fatal(err)
	}
	updated := []byte(`{"id":"first","feature":{"count":1234567890123456789}}` + "\n")
	if err := Write(dir, updated); err != nil {
		t.Fatal(err)
	}
	raw, err := Read(dir)
	if err != nil || compactJSON(raw) != compactJSON(updated) {
		t.Fatalf("read written metadata = %q, %v", raw, err)
	}
	if matches, err := filepath.Glob(filepath.Join(dir, "nhd.json.backup-*")); err != nil || len(matches) != 0 {
		t.Fatalf("metadata backups = %v, %v", matches, err)
	}
}

func TestWriteReplacesReadOnlyFile(t *testing.T) {
	dir := t.TempDir()
	if err := Initialize(dir, []byte(`{"id":"first"}`)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, FileName), 0o444); err != nil {
		t.Fatal(err)
	}
	updated := []byte(`{"id":"second"}`)
	if err := Write(dir, updated); err != nil {
		t.Fatalf("write read-only metadata: %v", err)
	}
	raw, err := Read(dir)
	if err != nil || compactJSON(raw) != compactJSON(updated) {
		t.Fatalf("read written metadata = %q, %v", raw, err)
	}
}

func TestWriteRejectsInvalidJSONWithoutChangingFile(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"id":"first"}`)
	if err := Initialize(dir, original); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, []byte("{")); err == nil {
		t.Fatal("invalid JSON was accepted")
	}
	raw, err := Read(dir)
	if err != nil || compactJSON(raw) != string(original) {
		t.Fatalf("metadata after failed write = %q, %v", raw, err)
	}
}

func TestUpdateSerializesReadModifyWrite(t *testing.T) {
	dir := t.TempDir()
	if err := Initialize(dir, []byte(`{"count":0}`)); err != nil {
		t.Fatal(err)
	}

	var workers sync.WaitGroup
	results := make(chan error, 20)
	for range 20 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			results <- Update(dir, func(raw []byte) ([]byte, error) {
				var value struct {
					Count int `json:"count"`
				}
				if err := json.Unmarshal(raw, &value); err != nil {
					return nil, err
				}
				value.Count++
				return json.Marshal(value)
			})
		}()
	}
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := Read(dir)
	if err != nil || compactJSON(raw) != `{"count":20}` {
		t.Fatalf("updated metadata = %q, %v", raw, err)
	}
}

func TestUpdateLeavesFileUnchangedOnCallbackError(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"id":"first"}`)
	if err := Initialize(dir, original); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("update failed")
	if err := Update(dir, func([]byte) ([]byte, error) { return nil, failure }); !errors.Is(err, failure) {
		t.Fatalf("update error = %v", err)
	}
	if raw, err := Read(dir); err != nil || compactJSON(raw) != string(original) {
		t.Fatalf("metadata after failed update = %q, %v", raw, err)
	}
}

func TestInitializeRemovesFileWhenHideFails(t *testing.T) {
	dir := t.TempDir()
	realHide := hideFile
	t.Cleanup(func() { hideFile = realHide })
	hideFile = func(string) error { return errors.New("hide failed") }

	if err := Initialize(dir, []byte(`{}`)); err == nil {
		t.Fatal("expected hide failure")
	}
	if _, err := Read(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("metadata after failed initialization = %v", err)
	}
}

func TestUpdateBatchKeepsReadAndWriteTogether(t *testing.T) {
	dir := t.TempDir()
	if err := Initialize(dir, []byte(`{"preview":"old"}`)); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	unblock := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	})
	updated := make(chan error, 1)
	go func() {
		updated <- UpdateBatch([]string{dir}, func(string, []byte) ([]byte, bool, error) {
			close(entered)
			<-unblock
			return []byte(`{"preview":"new"}`), true, nil
		})
	}()
	<-entered
	written := make(chan error, 1)
	go func() {
		written <- Upsert(dir, func(raw []byte) ([]byte, error) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			fields["id"] = json.RawMessage(`"other"`)
			return json.Marshal(fields)
		})
	}()
	waitForQueueRefs(t, dir, 2)
	close(unblock)
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	raw, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || string(fields["preview"]) != `"new"` ||
		string(fields["id"]) != `"other"` {
		t.Fatalf("metadata after concurrent updates = %s, %v", raw, err)
	}
}

func TestUpdateBatchSkipsMissingAndUnchangedFiles(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	missing := t.TempDir()
	for _, dir := range []string{first, second} {
		if err := Initialize(dir, []byte(`{"id":"old"}`)); err != nil {
			t.Fatal(err)
		}
	}
	called := 0
	if err := UpdateBatch([]string{first, missing, second}, func(dir string, raw []byte) ([]byte, bool, error) {
		called++
		return []byte(`{"id":"new"}`), dir == second, nil
	}); err != nil {
		t.Fatal(err)
	}
	if called != 2 {
		t.Fatalf("callbacks = %d, want 2", called)
	}
	for dir, want := range map[string]string{first: `{"id":"old"}`, second: `{"id":"new"}`} {
		if raw, err := Read(dir); err != nil || compactJSON(raw) != want {
			t.Fatalf("metadata in %s = %s, %v", dir, raw, err)
		}
	}
	if _, err := Read(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing metadata = %v", err)
	}
}

func TestUpdateBatchCallbackErrorLeavesAllFilesUnchanged(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	for _, dir := range []string{first, second} {
		if err := Initialize(dir, []byte(`{"id":"old"}`)); err != nil {
			t.Fatal(err)
		}
	}
	failure := errors.New("change failed")
	err := UpdateBatch([]string{first, second}, func(dir string, raw []byte) ([]byte, bool, error) {
		if dir == second {
			return nil, false, failure
		}
		return []byte(`{"id":"new"}`), true, nil
	})
	if !errors.Is(err, failure) {
		t.Fatalf("batch update error = %v, want %v", err, failure)
	}
	for _, dir := range []string{first, second} {
		if raw, err := Read(dir); err != nil || compactJSON(raw) != `{"id":"old"}` {
			t.Fatalf("metadata after failed batch in %s = %s, %v", dir, raw, err)
		}
	}
}

func TestWriteBatchCleanupFailureDoesNotReportCommitFailure(t *testing.T) {
	dir := t.TempDir()
	if err := Initialize(dir, []byte(`{"id":"old"}`)); err != nil {
		t.Fatal(err)
	}
	realRemove := removeBackup
	t.Cleanup(func() { removeBackup = realRemove })
	removeBackup = func(string) error { return errors.New("backup cleanup failed") }

	if err := Write(dir, []byte(`{"id":"new"}`)); err != nil {
		t.Fatalf("committed write reported failure: %v", err)
	}
	if raw, err := Read(dir); err != nil || compactJSON(raw) != `{"id":"new"}` {
		t.Fatalf("metadata after cleanup failure = %s, %v", raw, err)
	}
	if matches, err := filepath.Glob(filepath.Join(dir, "nhd.json.backup-*")); err != nil || len(matches) != 1 {
		t.Fatalf("unremoved backup = %v, %v", matches, err)
	}
}

func TestWriteBatchRestoresEveryDirectoryWhenHideFails(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	firstMetadata := filepath.Join(first, FileName)
	if err := os.WriteFile(firstMetadata, []byte("original metadata\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	realHide := hideFile
	t.Cleanup(func() { hideFile = realHide })
	hideFile = func(path string) error {
		if filepath.Dir(path) == second {
			return errors.New("simulated hidden-attribute failure")
		}
		return nil
	}

	err := WriteBatch([]WriteEntry{
		{Dir: first, Data: []byte(`{"source":"mod"}`)},
		{Dir: second, Data: []byte(`{"source":"mod"}`)},
	})
	if err == nil || !strings.Contains(err.Error(), "simulated hidden-attribute failure") {
		t.Fatalf("write error = %v", err)
	}
	if raw, err := os.ReadFile(firstMetadata); err != nil || string(raw) != "original metadata\n" {
		t.Fatalf("restored first metadata = %q, %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(second, FileName)); !os.IsNotExist(err) {
		t.Fatalf("new second metadata should be removed, stat = %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(root, "*", "nhd.json.backup-*")); err != nil || len(matches) != 0 {
		t.Fatalf("metadata backups = %v, %v", matches, err)
	}
}

func TestKeyAccess(t *testing.T) {
	tests := []struct {
		name    string
		initial string // "" means no file
		value   string // "" removes the key
		want    string // "" means no file afterwards
		wantErr bool
	}{
		{name: "creates the file for a value", value: `{"a":1}`, want: `{"tool":{"a":1}}`},
		{name: "removing from a missing file creates nothing", want: ""},
		{
			name:    "keeps the other keys",
			initial: `{"preview":"a.png","big":1234567890123456789}`,
			value:   `{"a":1}`,
			want:    `{"big":1234567890123456789,"preview":"a.png","tool":{"a":1}}`,
		},
		{name: "removes the key", initial: `{"tool":{"a":1},"preview":"a.png"}`, want: `{"preview":"a.png"}`},
		{name: "leaves an empty object", initial: `{"tool":{"a":1}}`, want: `{}`},
		{name: "null counts as absent", initial: `{"tool":null}`, value: `null`, want: `{"tool":null}`},
		{name: "rejects an array", initial: `[1]`, value: `{"a":1}`, want: `[1]`, wantErr: true},
		{name: "rejects null", initial: `null`, value: `{"a":1}`, want: `null`, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			if test.initial != "" {
				if err := os.WriteFile(path, []byte(test.initial), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var value json.RawMessage
			if test.value != "" {
				value = json.RawMessage(test.value)
			}
			err := UpdateKey(dir, "tool", func(json.RawMessage) (json.RawMessage, error) { return value, nil })
			if (err != nil) != test.wantErr {
				t.Fatalf("UpdateKey error = %v, want error %v", err, test.wantErr)
			}
			raw, readErr := os.ReadFile(path)
			if test.want == "" {
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("metadata = %q, %v, want no file", raw, readErr)
				}
				return
			}
			if readErr != nil || compactJSON(raw) != test.want {
				t.Fatalf("metadata = %s, %v, want %s", raw, readErr, test.want)
			}
			got, err := ReadKey(dir, "tool")
			if test.wantErr {
				if err == nil {
					t.Fatalf("ReadKey of %s succeeded", test.initial)
				}
				return
			}
			wantValue := test.value
			if wantValue == "null" {
				wantValue = ""
			}
			if err != nil || compactJSON(got) != wantValue {
				t.Fatalf("ReadKey = %s, %v, want %s", got, err, wantValue)
			}
		})
	}
}

func TestUpdateKeyLeavesUnchangedFileAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	original := "{\"tool\": {\"a\": 1},\n\"other\": true}"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateKey(dir, "tool", func(current json.RawMessage) (json.RawMessage, error) {
		if compactJSON(current) != `{"a":1}` {
			t.Fatalf("current = %s", current)
		}
		return json.RawMessage(`{ "a" : 1 }`), nil
	}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != original {
		t.Fatalf("metadata = %q, %v, want it untouched", raw, err)
	}
}
