package db

import "context"

type ModToggleLocksStore struct{ c *Client }

type ModToggleLockRow struct {
	PathKey       string
	RelativePath  string
	DirectoryID   string
	AppliedPath   string
	AppliedPID    uint32
	PendingUnlock bool
}

func (s ModToggleLocksStore) List(ctx context.Context, gameID string) ([]ModToggleLockRow, error) {
	rows, err := s.c.query(
		ctx,
		`SELECT path_key, relative_path, directory_id, applied_path, applied_pid, pending_unlock
FROM mod_toggle_locks WHERE game_id = ? ORDER BY path_key`,
		gameID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []ModToggleLockRow
	for rows.Next() {
		var row ModToggleLockRow
		if err := rows.Scan(
			&row.PathKey,
			&row.RelativePath,
			&row.DirectoryID,
			&row.AppliedPath,
			&row.AppliedPID,
			&row.PendingUnlock,
		); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s ModToggleLocksStore) DeletePendingUnlock(ctx context.Context, gameID, pathKey string) error {
	return s.c.exec(ctx, `DELETE FROM mod_toggle_locks
WHERE game_id = ? AND path_key = ? AND pending_unlock = 1`, gameID, pathKey)
}

func (s ModToggleLocksStore) Replace(ctx context.Context, gameID string, rows []ModToggleLockRow) error {
	return s.c.withImmediate(ctx, func(tx queryExec) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM mod_toggle_locks WHERE game_id = ?`, gameID); err != nil {
			return err
		}
		for _, row := range rows {
			if _, err := tx.ExecContext(
				ctx,
				`INSERT INTO mod_toggle_locks (game_id, path_key, relative_path, directory_id, applied_path, applied_pid, pending_unlock)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
				gameID,
				row.PathKey,
				row.RelativePath,
				row.DirectoryID,
				row.AppliedPath,
				row.AppliedPID,
				row.PendingUnlock,
			); err != nil {
				return err
			}
		}
		return nil
	})
}
