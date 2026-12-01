package derivedmod

import (
	"encoding/json"
	"errors"
	"path/filepath"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/metadata"
)

// ReadRecord decodes the kind's record in the nhd.json of the folder at root
// into record and reports whether the folder has one. A record with fields of
// the wrong type still marks the folder as the converter's, as it does for
// the mod list; those fields stay unset. An nhd.json that is not a JSON object
// is an INVALID_METADATA contract error: the converter could not record its
// output there either.
func (k Kind) ReadRecord(root string, record any) (bool, error) {
	raw, err := metadata.ReadKey(root, k.MetadataKey)
	if err != nil || raw == nil {
		return false, k.metadataError(root, err)
	}
	_ = json.Unmarshal(raw, record)
	return true, nil
}

// WriteRecord stores record under the kind's key in the nhd.json of the folder
// at root and keeps the other keys. With create, a folder that already has a
// record is an output conflict.
func (k Kind) WriteRecord(root string, record any, create bool) error {
	value, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return k.metadataError(root, metadata.UpdateKey(root, k.MetadataKey,
		func(current json.RawMessage) (json.RawMessage, error) {
			if create && current != nil {
				return nil, infra.ContractError(
					k.Code("OUTPUT_CONFLICT") + ":" + filepath.Join(root, metadata.FileName),
				)
			}
			return value, nil
		}))
}

func (k Kind) metadataError(root string, err error) error {
	if !errors.Is(err, metadata.ErrInvalidDocument) {
		return err
	}
	return infra.WithCause(
		infra.ContractError(k.Code("INVALID_METADATA")+":"+filepath.Join(root, metadata.FileName)),
		err,
	)
}
