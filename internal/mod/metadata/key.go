package metadata

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrInvalidDocument marks an nhd.json that is not a valid JSON object, which ReadKey and UpdateKey refuse.
var ErrInvalidDocument = errors.New("mod metadata is not a valid JSON object")

// ReadKey returns one top-level value of a mod directory's nhd.json. A missing file, a missing key and
// a null value all return nil.
func ReadKey(dir, key string) (json.RawMessage, error) {
	raw, err := Read(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	document, err := decodeObject(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, FileName), err)
	}
	return nonNull(document[key]), nil
}

// UpdateKey replaces one top-level value of a mod directory's nhd.json under one queue reservation and
// keeps the other keys. change receives nil when the key is absent and returns nil to remove it. The file
// is created only to hold a value, and a change that returns the current value writes nothing. The
// callback must not call metadata operations on the same directory.
func UpdateKey(
	dir, key string,
	change func(json.RawMessage) (json.RawMessage, error),
	reports ...func(error),
) error {
	release, err := reserve(dir)
	if err != nil {
		return err
	}
	defer release()

	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	document := map[string]json.RawMessage{}
	if !missing {
		if document, err = decodeObject(raw); err != nil {
			return fmt.Errorf("%s: %w", filepath.Join(dir, FileName), err)
		}
	}

	current := nonNull(document[key])
	next, err := change(current)
	if err != nil {
		return err
	}
	next = nonNull(next)
	same, err := sameJSON(current, next)
	if err != nil {
		return fmt.Errorf("invalid %s value for mod metadata: %w", key, err)
	}
	if same {
		return nil
	}

	if next == nil {
		delete(document, key)
	} else {
		document[key] = next
	}
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	return writeBatch([]WriteEntry{{Dir: dir, Data: data}}, reports...)
}

func decodeObject(raw []byte) (map[string]json.RawMessage, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDocument, err)
	}
	if document == nil {
		return nil, ErrInvalidDocument
	}
	return document, nil
}

func nonNull(value json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return value
}

func sameJSON(current, next json.RawMessage) (bool, error) {
	if next == nil {
		return current == nil, nil
	}
	var a, b bytes.Buffer
	if err := json.Compact(&b, next); err != nil {
		return false, err
	}
	if current == nil {
		return false, nil
	}
	// current came out of a decoded document, so it compacts.
	_ = json.Compact(&a, current)
	return bytes.Equal(a.Bytes(), b.Bytes()), nil
}
