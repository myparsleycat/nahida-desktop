package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

type XXMIImporterRow struct {
	Key       string
	Config    string
	UpdatedAt string
}

type XXMIImportersStore struct{ c *Client }

func (s XXMIImportersStore) Get(ctx context.Context, key string) (*XXMIImporterRow, error) {
	var row XXMIImporterRow
	err := s.c.db.QueryRowContext(ctx, `SELECT "key", "config", "updated_at" FROM "xxmi_importers" WHERE "key" = ?`, key).
		Scan(&row.Key, &row.Config, &row.UpdatedAt)
	if isNoRows(err) {
		return nil, nil
	}
	return &row, err
}

func (s XXMIImportersStore) List(ctx context.Context) ([]XXMIImporterRow, error) {
	rows, err := s.c.query(ctx, `SELECT "key", "config", "updated_at" FROM "xxmi_importers" ORDER BY "key"`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []XXMIImporterRow
	for rows.Next() {
		var row XXMIImporterRow
		if err := rows.Scan(&row.Key, &row.Config, &row.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s XXMIImportersStore) Upsert(ctx context.Context, key, config string) error {
	return upsertXXMIImporter(ctx, s.c.db, key, config)
}

func upsertXXMIImporter(ctx context.Context, q queryExec, key, config string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO "xxmi_importers" ("key", "config", "updated_at") VALUES (?, ?, ?)
ON CONFLICT("key") DO UPDATE SET "config" = excluded."config", "updated_at" = excluded."updated_at"`,
		key, config, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s XXMIImportersStore) ApplyImport(
	ctx context.Context,
	importers []XXMIImporterRow,
	packages []XXMIPackageRow,
	settings map[string]*string,
) error {
	return s.c.withImmediate(ctx, func(q queryExec) error {
		updatedAt := time.Now().UTC().Format(time.RFC3339Nano)
		for _, row := range importers {
			if err := upsertXXMIImporter(ctx, q, row.Key, row.Config); err != nil {
				return err
			}
		}
		for _, row := range packages {
			if err := upsertXXMIPackage(ctx, q, row, updatedAt); err != nil {
				return err
			}
		}
		for key, value := range settings {
			if _, err := q.ExecContext(ctx, `INSERT INTO "setting" ("key", "value") VALUES (?, ?)
ON CONFLICT("key") DO UPDATE SET "value" = excluded."value"`, key, argString(value)); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetDependencies rejects a selection if the importer changed while its files were being prepared.
func (s XXMIImportersStore) SetDependencies(
	ctx context.Context,
	row XXMIImporterRow,
	choices map[string]map[string]bool,
) error {
	data, err := json.Marshal(choices)
	if err != nil {
		return err
	}
	result, err := s.c.db.ExecContext(ctx, `UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.dependencies', json(?)), "updated_at" = ?
WHERE "key" = ? AND "config" = ?`, string(data), time.Now().UTC().Format(time.RFC3339Nano), row.Key, row.Config)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("%s settings changed during dependency selection", row.Key)
	}
	return nil
}

// IncrementLaunchCount records one launch. A missing or negative count means "not counted yet", so the
// first recorded launch stores 1.
func (s XXMIImportersStore) IncrementLaunchCount(ctx context.Context, key string) error {
	return s.c.exec(ctx, `UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.launchCount', MAX(COALESCE(json_extract("config", '$.launchCount'), 0), 0) + 1),
    "updated_at" = ?
WHERE "key" = ?`, time.Now().UTC().Format(time.RFC3339Nano), key)
}

// SetConfigFlag stores one boolean in an importer's config without rewriting the rest of it.
// path is a JSON path such as "$.wwmi.unlockFPS"; a missing importer is left alone.
func (s XXMIImportersStore) SetConfigFlag(ctx context.Context, key, path string, value bool) error {
	flag := "false"
	if value {
		flag = "true"
	}
	return s.c.exec(ctx, `UPDATE "xxmi_importers"
SET "config" = json_set("config", ?, json(?)), "updated_at" = ?
WHERE "key" = ?`, path, flag, time.Now().UTC().Format(time.RFC3339Nano), key)
}

// RemoveConfigValue deletes one value from an importer's config without rewriting the rest of it.
// path is a JSON path such as "$.d3dxOverrides"; a missing importer or value is left alone.
func (s XXMIImportersStore) RemoveConfigValue(ctx context.Context, key, path string) error {
	return s.c.exec(ctx, `UPDATE "xxmi_importers"
SET "config" = json_remove("config", ?), "updated_at" = ?
WHERE "key" = ? AND json_type("config", ?) IS NOT NULL`, path, time.Now().UTC().Format(time.RFC3339Nano), key, path)
}

func (s XXMIImportersStore) Delete(ctx context.Context, key string) error {
	return s.c.exec(ctx, `DELETE FROM "xxmi_importers" WHERE "key" = ?`, key)
}

// Reset deletes every importer config and package state together with settingKeys in one transaction.
func (s XXMIImportersStore) Reset(ctx context.Context, settingKeys []string) error {
	return s.c.withImmediate(ctx, func(q queryExec) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM "xxmi_importers"`); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM "xxmi_packages"`); err != nil {
			return err
		}
		for _, key := range settingKeys {
			if _, err := q.ExecContext(ctx, `DELETE FROM "setting" WHERE "key" = ?`, key); err != nil {
				return err
			}
		}
		return nil
	})
}

type XXMIPackageRow struct {
	Package            string
	LatestVersion      *string
	LatestReleaseNotes *string
	IncludePrereleases bool
	UpdateCheckTime    int64
	SkippedVersion     *string
	// DowngradeVersion is the latest release, older than the installed one, that the user installed as a
	// downgrade. Upsert does not write it and clears it when the latest version changes; SetDowngradeVersion
	// records it.
	DowngradeVersion *string
	// SelectedVersion is the release last installed through SetSelectedVersion, for a package that is used from
	// the cache rather than deployed. Upsert does not write it, so it outlives changes of the latest version.
	SelectedVersion *string
	UpdatedAt       string
}

type XXMIPackagesStore struct{ c *Client }

func (s XXMIPackagesStore) Get(ctx context.Context, pkg string) (*XXMIPackageRow, error) {
	var row XXMIPackageRow
	var latest, notes, skipped, downgrade, selected sql.NullString
	var included sql.NullBool
	err := s.c.db.QueryRowContext(ctx, `SELECT "package", "latest_version", "latest_release_notes", "include_prereleases",
"update_check_time", "skipped_version", "downgrade_version", "selected_version", "updated_at"
FROM "xxmi_packages" WHERE "package" = ?`, pkg).
		Scan(&row.Package, &latest, &notes, &included, &row.UpdateCheckTime, &skipped, &downgrade, &selected, &row.UpdatedAt)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if included.Valid {
		row.IncludePrereleases = included.Bool
		row.LatestVersion = ptrString(latest)
		row.LatestReleaseNotes = ptrString(notes)
	} else {
		row.UpdateCheckTime = 0
	}
	row.DowngradeVersion = ptrString(downgrade)
	row.SkippedVersion = ptrString(skipped)
	row.SelectedVersion = ptrString(selected)
	return &row, nil
}

func (s XXMIPackagesStore) Upsert(ctx context.Context, row XXMIPackageRow) error {
	return upsertXXMIPackage(ctx, s.c.db, row, time.Now().UTC().Format(time.RFC3339Nano))
}

func upsertXXMIPackage(ctx context.Context, q queryExec, row XXMIPackageRow, updatedAt string) error {
	_, err := q.ExecContext(
		ctx,
		`INSERT INTO "xxmi_packages" ("package", "latest_version", "latest_release_notes", "include_prereleases", "update_check_time", "skipped_version", "updated_at")
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT("package") DO UPDATE SET "latest_version" = excluded."latest_version", "latest_release_notes" = excluded."latest_release_notes",
"include_prereleases" = excluded."include_prereleases", "update_check_time" = excluded."update_check_time", "skipped_version" = excluded."skipped_version",
"downgrade_version" = CASE WHEN "latest_version" IS excluded."latest_version" THEN "downgrade_version" END, "updated_at" = excluded."updated_at"`,
		row.Package,
		argString(row.LatestVersion),
		argString(row.LatestReleaseNotes),
		row.IncludePrereleases,
		row.UpdateCheckTime,
		argString(row.SkippedVersion),
		updatedAt,
	)
	return err
}

// SetDowngradeVersion records version as the package's installed downgrade while it is still the latest release.
func (s XXMIPackagesStore) SetDowngradeVersion(ctx context.Context, pkg, version string) error {
	return setXXMIDowngradeVersion(ctx, s.c.db, pkg, version)
}

func setXXMIDowngradeVersion(ctx context.Context, q queryExec, pkg, version string) error {
	_, err := q.ExecContext(ctx, `UPDATE "xxmi_packages" SET "downgrade_version" = ?, "updated_at" = ?
WHERE "package" = ? AND "latest_version" = ?`, version, time.Now().UTC().Format(time.RFC3339Nano), pkg, version)
	return err
}

func (s XXMIPackagesStore) SetSelectedVersion(ctx context.Context, pkg, version string) error {
	return setXXMISelectedVersion(ctx, s.c.db, pkg, version)
}

func setXXMISelectedVersion(ctx context.Context, q queryExec, pkg, version string) error {
	_, err := q.ExecContext(
		ctx,
		`INSERT INTO "xxmi_packages" ("package", "selected_version", "updated_at") VALUES (?, ?, ?)
ON CONFLICT("package") DO UPDATE SET "selected_version" = excluded."selected_version", "updated_at" = excluded."updated_at"`,
		pkg,
		version,
		time.Now().UTC().Format(time.RFC3339Nano),
	)
	return err
}

type XXMIUpdate struct {
	Previous      map[string]*XXMIImporterRow
	Configs       map[string]string
	SharedVersion *SettingRow
	Selected      map[string]string
	Downgraded    map[string]string
	Journal       *AppStateRow
}

// CommitUpdate publishes the settings and the decision to discard the old package trees together.
func (s XXMIImportersStore) CommitUpdate(ctx context.Context, update XXMIUpdate) error {
	return s.c.withImmediate(ctx, func(q queryExec) error {
		for key, old := range update.Previous {
			var current string
			err := q.QueryRowContext(ctx, `SELECT "config" FROM "xxmi_importers" WHERE "key" = ?`, key).Scan(&current)
			if err != nil && !isNoRows(err) {
				return err
			}
			if (old == nil) != isNoRows(err) || old != nil && old.Config != current {
				return fmt.Errorf("%s settings changed during update", key)
			}
		}
		for key, config := range update.Configs {
			if err := upsertXXMIImporter(ctx, q, key, config); err != nil {
				return err
			}
		}
		if row := update.SharedVersion; row != nil {
			if _, err := q.ExecContext(ctx, `INSERT INTO "setting" ("key", "value") VALUES (?, ?)
ON CONFLICT("key") DO UPDATE SET "value" = excluded."value"`, row.Key, argString(row.Value)); err != nil {
				return err
			}
		}
		for pkg, version := range update.Selected {
			if err := setXXMISelectedVersion(ctx, q, pkg, version); err != nil {
				return err
			}
		}
		for pkg, version := range update.Downgraded {
			if err := setXXMIDowngradeVersion(ctx, q, pkg, version); err != nil {
				return err
			}
		}
		if row := update.Journal; row != nil {
			result, err := q.ExecContext(ctx, `UPDATE "app_state" SET "value" = ?, "updated_at" = ? WHERE "key" = ?`,
				row.Value, row.UpdatedAt, row.Key)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("check XXMI update journal: %w", err)
			}
			if n != 1 {
				return fmt.Errorf("missing XXMI update journal %q", row.Key)
			}
		}
		return nil
	})
}
