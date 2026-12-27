package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

type tableInfoRow struct {
	CID       int
	Name      string
	Type      string
	NotNull   int
	DfltValue sql.NullString
	PK        int
}

type foreignKeyRow struct {
	ID       int
	Seq      int
	Table    string
	From     string
	To       string
	OnUpdate string
	OnDelete string
	Match    string
}

type indexListRow struct {
	Seq     int
	Name    string
	Unique  int
	Origin  string
	Partial int
}

type indexInfoRow struct {
	SeqNo int
	CID   int
	Name  string
}

type existingTableShape struct {
	tableName   string
	columns     []tableInfoRow
	foreignKeys []ForeignKeySpec
	indexes     []IndexSpec
}

type reconcileCandidate struct {
	spec       TableSpec
	actualName string
	shape      *existingTableShape
}

type reconcileAction struct {
	kind    string
	columns []ColumnSpec
}

// Reconcile creates missing tables, ADD COLUMNs when safe, rebuilds on
// name/type/null/PK/FK/extra-column mismatch, ensures indexes, records
// app_schema_version, and applies one-shot migrations.
func (c *Client) Reconcile(ctx context.Context) error {
	if err := c.reconcileTables(ctx); err != nil {
		return err
	}

	if err := c.SchemaState.Upsert(
		ctx,
		SchemaKeyAppVersion,
		fmt.Sprintf("%d", AppSchemaVersion),
		time.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		return err
	}

	if err := c.migrateGamePathsNteLauncherPath(ctx); err != nil {
		return err
	}
	if err := c.seedBlenderMCPDefault(ctx); err != nil {
		return err
	}
	if err := c.migrateXXMILibsSharedDefault(ctx); err != nil {
		return err
	}
	if err := c.migrateXXMICustomDLLFollowProvider(ctx); err != nil {
		return err
	}
	if err := c.migrateXXMILibsProviderPinned(ctx); err != nil {
		return err
	}
	if err := c.migrateOptiScalerSelections(ctx); err != nil {
		return fmt.Errorf("migrate OptiScaler selections: %w", err)
	}
	if err := c.migrateModelViewerToonStyles(ctx); err != nil {
		return err
	}
	if err := c.removeLegacyImageCache(ctx); err != nil {
		return err
	}
	return c.removeXXMIProviderHashes(ctx)
}

func (c *Client) migrateOptiScalerSelections(ctx context.Context) error {
	done, err := c.SchemaState.Get(ctx, SchemaKeyXXMIOptiScalerSelections)
	if err != nil || done != nil && done.Value == "1" {
		return err
	}
	return c.withImmediate(ctx, func(q queryExec) error {
		if _, err := q.ExecContext(ctx, `INSERT INTO "setting" ("key","value")
SELECT 'xxmi_opti_scaler_version_' || lower("key"), json_extract("config",'$.optiscaler.version')
FROM "xxmi_importers"
WHERE json_valid("config") AND json_type("config",'$.optiscaler.version') = 'object'
ON CONFLICT("key") DO NOTHING`); err != nil {
			return err
		}

		if _, err := q.ExecContext(ctx, `INSERT INTO "setting" ("key","value")
SELECT 'xxmi_opti_scaler_nightly', "value" FROM "setting"
WHERE "key" = 'xxmi_opti_scaler_version' AND ("value" = 'nightly' OR "value" GLOB 'nightly-*')
ON CONFLICT("key") DO NOTHING`); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM "setting"
WHERE "key" = 'xxmi_opti_scaler_version' AND ("value" = 'nightly' OR "value" GLOB 'nightly-*')`); err != nil {
			return err
		}

		_, err := q.ExecContext(ctx, `INSERT INTO "_schema_state" ("key","value","updated_at") VALUES (?, '1', ?)
ON CONFLICT("key") DO UPDATE SET "value" = excluded."value", "updated_at" = excluded."updated_at"`,
			SchemaKeyXXMIOptiScalerSelections, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	})
}

func (c *Client) reconcileTables(ctx context.Context) (err error) {
	if err := c.exec(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("disable foreign_keys: %w", err)
	}
	defer func() {
		if restoreErr := c.exec(context.WithoutCancel(ctx), `PRAGMA foreign_keys = ON`); restoreErr != nil {
			restoreErr = fmt.Errorf("restore foreign_keys: %w", restoreErr)
			if err == nil {
				err = restoreErr
			} else {
				err = preserveRecovery(err, restoreErr)
			}
		}
	}()

	if err := c.migrateGameIDs(ctx); err != nil {
		return fmt.Errorf("migrate game IDs: %w", err)
	}

	tableNames, err := c.listUserTables(ctx)
	if err != nil {
		return err
	}
	candidates := make([]reconcileCandidate, 0, len(TableSpecs))
	for _, spec := range TableSpecs {
		candidate, err := c.buildReconcileCandidate(ctx, spec, tableNames)
		if err != nil {
			return err
		}
		candidates = append(candidates, candidate)
	}
	for _, candidate := range candidates {
		if err := c.reconcileTable(ctx, candidate); err != nil {
			return err
		}
	}
	return nil
}

// migrateModelViewerToonStyles merges the per-game toon style settings into one object keyed by material
// profile, and the Genshin texture folder into the GIMI style as assetDir. Unreadable values are dropped, and
// a merged value that already exists is kept.
func (c *Client) migrateModelViewerToonStyles(ctx context.Context) error {
	migrated, err := c.SchemaState.Get(ctx, SchemaKeyModelViewerToonStylesMerged)
	if err != nil {
		return err
	}
	if migrated != nil && migrated.Value == "1" {
		return nil
	}

	const assetDirKey = "model_viewer_genshin_asset_dir"
	styleKeys := map[string]string{"efmi": "model_viewer_toon_style", "gimi": "model_viewer_gimi_toon_style"}
	if err := c.withImmediate(ctx, func(q queryExec) error {
		read := func(key string) (string, error) {
			var value sql.NullString
			err := q.QueryRowContext(ctx, `SELECT "value" FROM "setting" WHERE "key" = ?`, key).Scan(&value)
			if errors.Is(err, sql.ErrNoRows) {
				return "", nil
			}
			return value.String, err
		}

		styles := make(map[string]map[string]any)
		for profile, key := range styleKeys {
			stored, err := read(key)
			if err != nil {
				return err
			}
			var style map[string]any
			if json.Unmarshal([]byte(stored), &style) == nil && style != nil {
				styles[profile] = style
			}
		}
		assetDir, err := read(assetDirKey)
		if err != nil {
			return err
		}
		if assetDir != "" {
			if styles["gimi"] == nil {
				styles["gimi"] = make(map[string]any)
			}
			styles["gimi"]["assetDir"] = assetDir
		}

		if len(styles) > 0 {
			merged, err := json.Marshal(styles)
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(
				ctx,
				`INSERT OR IGNORE INTO "setting" ("key", "value") VALUES (?, ?)`,
				"model_viewer_toon_styles",
				string(merged),
			); err != nil {
				return err
			}
		}
		_, err = q.ExecContext(
			ctx,
			`DELETE FROM "setting" WHERE "key" IN (?, ?, ?)`,
			styleKeys["efmi"],
			styleKeys["gimi"],
			assetDirKey,
		)
		return err
	}); err != nil {
		return fmt.Errorf("migrate model viewer toon styles: %w", err)
	}

	return c.SchemaState.Upsert(
		ctx,
		SchemaKeyModelViewerToonStylesMerged,
		"1",
		time.Now().UTC().Format(time.RFC3339Nano),
	)
}

func (c *Client) removeLegacyImageCache(ctx context.Context) error {
	removed, err := c.SchemaState.Get(ctx, SchemaKeyImageCacheRemoved)
	if err != nil {
		return err
	}
	if removed != nil && removed.Value == "1" {
		return nil
	}
	if err := c.exec(ctx, `DROP TABLE IF EXISTS "image_cache"`); err != nil {
		return fmt.Errorf("remove legacy image cache: %w", err)
	}
	return c.SchemaState.Upsert(ctx, SchemaKeyImageCacheRemoved, "1", time.Now().UTC().Format(time.RFC3339Nano))
}

// removeXXMIProviderHashes deletes the hashes XXMI recorded for provider cache entries, which are now verified
// against the build provenance cached with them.
func (c *Client) removeXXMIProviderHashes(ctx context.Context) error {
	removed, err := c.SchemaState.Get(ctx, SchemaKeyXXMIProviderHashesRemoved)
	if err != nil {
		return err
	}
	if removed != nil && removed.Value == "1" {
		return nil
	}
	if err := c.exec(ctx, `DELETE FROM "setting" WHERE "key" = 'xxmi_libs_provider_hashes'`); err != nil {
		return fmt.Errorf("remove XXMI provider hashes: %w", err)
	}
	return c.SchemaState.Upsert(
		ctx,
		SchemaKeyXXMIProviderHashesRemoved,
		"1",
		time.Now().UTC().Format(time.RFC3339Nano),
	)
}

// seedBlenderMCPDefault publishes the built-in Blender transport as a ready-made MCP server entry.
// It stays disabled: enabling it is the user's signal that they want Nahida to talk to a running
// Blender instance, and tools that run inside Blender reach outside Nahida's file sandbox.
func (c *Client) seedBlenderMCPDefault(ctx context.Context) error {
	seeded, err := c.SchemaState.Get(ctx, SchemaKeyBlenderMCPDefaultSeeded)
	if err != nil {
		return err
	}
	if seeded != nil && seeded.Value == "1" {
		return nil
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	row := AgentMCPServerRow{
		ID:           uuid.NewString(),
		Name:         "Blender (built-in)",
		Transport:    BlenderMCPTransport,
		PublicConfig: `{"endpoint":"localhost:9876"}`,
		Enabled:      false,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := c.AgentMCPServers.Upsert(ctx, row); err != nil {
		return fmt.Errorf("seed built-in Blender MCP server: %w", err)
	}

	return c.SchemaState.Upsert(ctx, SchemaKeyBlenderMCPDefaultSeeded, "1", now)
}

func (c *Client) listUserTables(ctx context.Context) (map[string]struct{}, error) {
	rows, err := c.query(
		ctx,
		`SELECT "name" FROM "sqlite_schema" WHERE "type" = 'table' AND "name" NOT LIKE 'sqlite_%'`,
	)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer func() { _ = rows.Close() }()

	names := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names[name] = struct{}{}
	}
	return names, rows.Err()
}

func (c *Client) buildReconcileCandidate(
	ctx context.Context,
	spec TableSpec,
	tableNames map[string]struct{},
) (reconcileCandidate, error) {
	candidates := append([]string{spec.Name}, spec.Aliases...)
	var actual string
	for _, name := range candidates {
		if _, ok := tableNames[name]; ok {
			actual = name
			break
		}
	}
	if actual == "" {
		return reconcileCandidate{spec: spec}, nil
	}
	shape, err := c.readTableShape(ctx, actual)
	if err != nil {
		return reconcileCandidate{}, err
	}
	return reconcileCandidate{spec: spec, actualName: actual, shape: shape}, nil
}

func (c *Client) readTableShape(ctx context.Context, tableName string) (*existingTableShape, error) {
	columns, err := pragmaTableInfoOn(ctx, c.db, tableName)
	if err != nil {
		return nil, err
	}
	fkRows, err := c.pragmaForeignKeyList(ctx, tableName)
	if err != nil {
		return nil, err
	}
	indexList, err := c.pragmaIndexList(ctx, tableName)
	if err != nil {
		return nil, err
	}

	indexes := make([]IndexSpec, 0, len(indexList))
	for _, index := range indexList {
		if index.Origin == "pk" {
			continue
		}
		info, err := c.pragmaIndexInfo(ctx, index.Name)
		if err != nil {
			return nil, err
		}
		cols := make([]string, len(info))
		for i, row := range info {
			cols[i] = row.Name
		}
		indexes = append(indexes, IndexSpec{
			Name:    index.Name,
			Columns: cols,
			Unique:  index.Unique != 0,
		})
	}

	return &existingTableShape{
		tableName:   tableName,
		columns:     columns,
		foreignKeys: groupForeignKeys(fkRows),
		indexes:     indexes,
	}, nil
}

func pragmaTableInfoOn(ctx context.Context, execer queryExec, tableName string) ([]tableInfoRow, error) {
	rows, err := execer.QueryContext(ctx, `PRAGMA table_info(`+quoteIdent(tableName)+`)`)
	if err != nil {
		return nil, fmt.Errorf("table_info %s: %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()

	var out []tableInfoRow
	for rows.Next() {
		var row tableInfoRow
		if err := rows.Scan(&row.CID, &row.Name, &row.Type, &row.NotNull, &row.DfltValue, &row.PK); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (c *Client) pragmaForeignKeyList(ctx context.Context, tableName string) ([]foreignKeyRow, error) {
	rows, err := c.query(ctx, `PRAGMA foreign_key_list(`+quoteIdent(tableName)+`)`)
	if err != nil {
		return nil, fmt.Errorf("foreign_key_list %s: %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()

	var out []foreignKeyRow
	for rows.Next() {
		var row foreignKeyRow
		if err := rows.Scan(
			&row.ID,
			&row.Seq,
			&row.Table,
			&row.From,
			&row.To,
			&row.OnUpdate,
			&row.OnDelete,
			&row.Match,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (c *Client) pragmaIndexList(ctx context.Context, tableName string) ([]indexListRow, error) {
	rows, err := c.query(ctx, `PRAGMA index_list(`+quoteIdent(tableName)+`)`)
	if err != nil {
		return nil, fmt.Errorf("index_list %s: %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()

	var out []indexListRow
	for rows.Next() {
		var row indexListRow
		if err := rows.Scan(&row.Seq, &row.Name, &row.Unique, &row.Origin, &row.Partial); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (c *Client) pragmaIndexInfo(ctx context.Context, indexName string) ([]indexInfoRow, error) {
	rows, err := c.query(ctx, `PRAGMA index_info(`+quoteIdent(indexName)+`)`)
	if err != nil {
		return nil, fmt.Errorf("index_info %s: %w", indexName, err)
	}
	defer func() { _ = rows.Close() }()

	var out []indexInfoRow
	for rows.Next() {
		var row indexInfoRow
		if err := rows.Scan(&row.SeqNo, &row.CID, &row.Name); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	// seqno order is already sequential; keep it.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].SeqNo < out[j-1].SeqNo; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, rows.Err()
}

func groupForeignKeys(rows []foreignKeyRow) []ForeignKeySpec {
	order := make([]int, 0)
	grouped := make(map[int]*ForeignKeySpec)
	for _, row := range rows {
		current, ok := grouped[row.ID]
		if !ok {
			current = &ForeignKeySpec{
				RefTable: row.Table,
				OnDelete: ForeignKeyAction(strings.ToLower(row.OnDelete)),
				OnUpdate: ForeignKeyAction(strings.ToLower(row.OnUpdate)),
			}
			grouped[row.ID] = current
			order = append(order, row.ID)
		}
		current.Columns = append(current.Columns, row.From)
		current.RefColumns = append(current.RefColumns, row.To)
	}
	out := make([]ForeignKeySpec, 0, len(order))
	for _, id := range order {
		out = append(out, *grouped[id])
	}
	return out
}

func (c *Client) reconcileTable(ctx context.Context, candidate reconcileCandidate) error {
	if candidate.actualName == "" || candidate.shape == nil {
		if err := c.exec(ctx, buildCreateTableSQL(candidate.spec, candidate.spec.Name)); err != nil {
			return fmt.Errorf("create table %s: %w", candidate.spec.Name, err)
		}
		return c.ensureIndexes(ctx, candidate.spec)
	}

	action := getReconcileAction(candidate.spec, candidate.shape)
	switch action.kind {
	case "noop":
		return c.ensureIndexes(ctx, candidate.spec)
	case "add-columns":
		for _, column := range action.columns {
			sql := `ALTER TABLE ` + quoteIdent(
				candidate.shape.tableName,
			) + ` ADD COLUMN ` + buildColumnDefinition(
				column,
				nil,
			)
			if err := c.exec(ctx, sql); err != nil {
				return fmt.Errorf("add column %s.%s: %w", candidate.shape.tableName, column.Name, err)
			}
		}
		return c.ensureIndexes(ctx, candidate.spec)
	default:
		return c.rebuildTable(ctx, candidate.spec, candidate.shape)
	}
}

func getReconcileAction(spec TableSpec, shape *existingTableShape) reconcileAction {
	if shape.tableName != spec.Name {
		return reconcileAction{kind: "rebuild"}
	}

	existingByName := make(map[string]tableInfoRow, len(shape.columns))
	for _, column := range shape.columns {
		existingByName[column.Name] = column
	}

	for _, column := range shape.columns {
		found := false
		for _, target := range spec.Columns {
			if target.Name == column.Name {
				found = true
				break
			}
		}
		if !found {
			return reconcileAction{kind: "rebuild"}
		}
	}

	var missing []ColumnSpec
	for _, target := range spec.Columns {
		existing, ok := existingByName[target.Name]
		if !ok {
			for _, alias := range target.Aliases {
				if _, has := existingByName[alias]; has {
					return reconcileAction{kind: "rebuild"}
				}
			}
			if target.NotNull && target.DefaultSQL == nil {
				return reconcileAction{kind: "rebuild"}
			}
			missing = append(missing, target)
			continue
		}

		if normalizeType(existing.Type) != normalizeType(string(target.Type)) {
			return reconcileAction{kind: "rebuild"}
		}
		if (existing.NotNull != 0) != target.NotNull {
			return reconcileAction{kind: "rebuild"}
		}
		if len(spec.CompositePrimaryKey) == 0 && target.PrimaryKey != (existing.PK > 0) {
			return reconcileAction{kind: "rebuild"}
		}

		var existingDefault *string
		if existing.DfltValue.Valid {
			v := existing.DfltValue.String
			existingDefault = &v
		}
		if !defaultSQLEqual(existingDefault, target.DefaultSQL) {
			return reconcileAction{kind: "rebuild"}
		}
	}

	if len(spec.CompositePrimaryKey) > 0 {
		var existingPK []string
		pkCols := append([]tableInfoRow(nil), shape.columns...)
		for i := 1; i < len(pkCols); i++ {
			for j := i; j > 0 && pkCols[j].PK < pkCols[j-1].PK; j-- {
				pkCols[j], pkCols[j-1] = pkCols[j-1], pkCols[j]
			}
		}
		for _, column := range pkCols {
			if column.PK > 0 {
				existingPK = append(existingPK, column.Name)
			}
		}
		if strings.Join(
			sortStrings(existingPK),
			"\x00",
		) != strings.Join(
			sortStrings(spec.CompositePrimaryKey),
			"\x00",
		) {
			return reconcileAction{kind: "rebuild"}
		}
	}

	existingFKs := make(map[string]struct{}, len(shape.foreignKeys))
	for _, fk := range shape.foreignKeys {
		existingFKs[normalizeForeignKeySignature(fk)] = struct{}{}
	}
	targetFKs := make(map[string]struct{}, len(spec.ForeignKeys))
	for _, fk := range spec.ForeignKeys {
		targetFKs[normalizeForeignKeySignature(fk)] = struct{}{}
	}
	if len(existingFKs) != len(targetFKs) {
		return reconcileAction{kind: "rebuild"}
	}
	for sig := range targetFKs {
		if _, ok := existingFKs[sig]; !ok {
			return reconcileAction{kind: "rebuild"}
		}
	}

	if len(missing) > 0 {
		return reconcileAction{kind: "add-columns", columns: missing}
	}
	return reconcileAction{kind: "noop"}
}

func (c *Client) rebuildTable(ctx context.Context, spec TableSpec, shape *existingTableShape) error {
	return c.withImmediate(ctx, func(tx queryExec) error {
		return rebuildTableOn(ctx, tx, spec, shape, nil)
	})
}

func rebuildTableOn(
	ctx context.Context,
	tx queryExec,
	spec TableSpec,
	shape *existingTableShape,
	copyExpressions map[string]string,
) error {
	tempTableName := "__new_" + spec.Name
	sourceColumns := make(map[string]struct{}, len(shape.columns))
	for _, column := range shape.columns {
		sourceColumns[column.Name] = struct{}{}
	}

	insertColumns := make([]string, 0, len(spec.Columns))
	selectExpressions := make([]string, 0, len(spec.Columns))
	if rowID, ok := copyExpressions["rowid"]; ok {
		insertColumns = append(insertColumns, `"rowid"`)
		selectExpressions = append(selectExpressions, rowID)
	}
	for _, target := range spec.Columns {
		expression, overridden := copyExpressions[target.Name]
		if !overridden {
			sourceName, err := findSourceColumnName(target, sourceColumns)
			if err != nil {
				return err
			}
			expression = buildCopyExpression(target, sourceName)
		}
		insertColumns = append(insertColumns, quoteIdent(target.Name))
		selectExpressions = append(selectExpressions, expression+" AS "+quoteIdent(target.Name))
	}

	if _, err := tx.ExecContext(ctx, buildCreateTableSQL(spec, tempTableName)); err != nil {
		return fmt.Errorf("create temp %s: %w", spec.Name, err)
	}
	copySQL := fmt.Sprintf(
		`INSERT INTO %s (%s) SELECT %s FROM %s`,
		quoteIdent(tempTableName),
		strings.Join(insertColumns, ", "),
		strings.Join(selectExpressions, ", "),
		quoteIdent(shape.tableName),
	)
	if _, err := tx.ExecContext(ctx, copySQL); err != nil {
		return fmt.Errorf("copy %s: %w", spec.Name, err)
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE `+quoteIdent(shape.tableName)); err != nil {
		return fmt.Errorf("drop old %s: %w", shape.tableName, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`ALTER TABLE `+quoteIdent(tempTableName)+` RENAME TO `+quoteIdent(spec.Name),
	); err != nil {
		return fmt.Errorf("rename %s: %w", spec.Name, err)
	}
	return ensureIndexesOn(ctx, tx, spec)
}

func findSourceColumnName(target ColumnSpec, sourceColumns map[string]struct{}) (string, error) {
	if _, ok := sourceColumns[target.Name]; ok {
		return target.Name, nil
	}
	var matches []string
	for _, alias := range target.Aliases {
		if _, ok := sourceColumns[alias]; ok {
			matches = append(matches, alias)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous column aliases for %s", target.Name)
	}
	return "", nil
}

func buildCopyExpression(target ColumnSpec, sourceName string) string {
	if sourceName == "" {
		if target.DefaultSQL != nil {
			return *target.DefaultSQL
		}
		return "NULL"
	}
	sourceSQL := quoteIdent(sourceName)
	if !target.Boolean {
		return sourceSQL
	}
	fallback := "0"
	if target.DefaultSQL != nil {
		fallback = *target.DefaultSQL
	}
	return fmt.Sprintf(`CASE
            WHEN %s IS NULL THEN %s
            WHEN LOWER(CAST(%s AS TEXT)) IN ('1', 'true') THEN 1
            ELSE 0
        END`, sourceSQL, fallback, sourceSQL)
}

func (c *Client) ensureIndexes(ctx context.Context, spec TableSpec) error {
	return ensureIndexesOn(ctx, c.db, spec)
}

func ensureIndexesOn(ctx context.Context, execer queryExec, spec TableSpec) error {
	if len(spec.Indexes) == 0 {
		return nil
	}
	indexList, err := pragmaIndexListOn(ctx, execer, spec.Name)
	if err != nil {
		return err
	}
	existing := make(map[string]struct{}, len(indexList))
	for _, index := range indexList {
		info, err := pragmaIndexInfoOn(ctx, execer, index.Name)
		if err != nil {
			return err
		}
		cols := make([]string, len(info))
		for i, row := range info {
			cols[i] = row.Name
		}
		existing[normalizeIndexSignature(IndexSpec{
			Name:    index.Name,
			Columns: cols,
			Unique:  index.Unique != 0,
		})] = struct{}{}
	}
	for _, index := range spec.Indexes {
		if _, ok := existing[normalizeIndexSignature(index)]; ok {
			continue
		}
		if _, err := execer.ExecContext(ctx, buildIndexSQL(spec.Name, index)); err != nil {
			return fmt.Errorf("create index %s: %w", index.Name, err)
		}
	}
	return nil
}

func pragmaIndexListOn(ctx context.Context, execer queryExec, tableName string) ([]indexListRow, error) {
	rows, err := execer.QueryContext(ctx, `PRAGMA index_list(`+quoteIdent(tableName)+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []indexListRow
	for rows.Next() {
		var row indexListRow
		if err := rows.Scan(&row.Seq, &row.Name, &row.Unique, &row.Origin, &row.Partial); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func pragmaIndexInfoOn(ctx context.Context, execer queryExec, indexName string) ([]indexInfoRow, error) {
	rows, err := execer.QueryContext(ctx, `PRAGMA index_info(`+quoteIdent(indexName)+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []indexInfoRow
	for rows.Next() {
		var row indexInfoRow
		if err := rows.Scan(&row.SeqNo, &row.CID, &row.Name); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].SeqNo < out[j-1].SeqNo; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, rows.Err()
}

func (c *Client) migrateGamePathsNteLauncherPath(ctx context.Context) error {
	migrated, err := c.SchemaState.Get(ctx, SchemaKeyGamePathsNTELauncher)
	if err != nil {
		return err
	}
	if migrated != nil && migrated.Value == "1" {
		return nil
	}

	if err := c.exec(ctx, `
UPDATE "game_paths"
SET "nteLauncherPath" = "gameExecutablePath",
    "gameExecutablePath" = NULL
WHERE "importer" = ?
  AND "gameExecutablePath" IS NOT NULL
  AND lower("gameExecutablePath") NOT LIKE ?`,
		NTEImporter, NTEGameExeKeepSuffix); err != nil {
		return fmt.Errorf("migrate nte launcher path: %w", err)
	}

	return c.SchemaState.Upsert(ctx, SchemaKeyGamePathsNTELauncher, "1", time.Now().UTC().Format(time.RFC3339Nano))
}

// migrateXXMILibsSharedDefault moves importers saved before the shared XXMI libraries version existed onto it.
// "latest" was the only non-pinned choice, so it carried that meaning. A pin that every importer agrees on,
// as an external launcher import wrote, becomes the shared version; differing pins stay per importer so no
// importer changes the libraries it runs.
func (c *Client) migrateXXMILibsSharedDefault(ctx context.Context) error {
	migrated, err := c.SchemaState.Get(ctx, SchemaKeyXXMILibsSharedDefault)
	if err != nil {
		return err
	}
	if migrated != nil && migrated.Value == "1" {
		return nil
	}

	if err := c.withImmediate(ctx, func(q queryExec) error {
		if _, err := q.ExecContext(ctx, `
UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.xxmiVersion.follow', 'shared')
WHERE json_extract("config", '$.xxmiVersion.follow') = 'latest'`); err != nil {
			return err
		}

		var pins int
		var pin sql.NullString
		if err := q.QueryRowContext(ctx, `
SELECT COUNT(DISTINCT COALESCE(json_extract("config", '$.xxmiVersion.pinned'), '')),
       MIN(COALESCE(json_extract("config", '$.xxmiVersion.pinned'), ''))
FROM "xxmi_importers"`).Scan(&pins, &pin); err != nil {
			return err
		}
		if pins != 1 || pin.String == "" {
			return nil
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO "setting" ("key", "value") VALUES (?, ?)
ON CONFLICT("key") DO UPDATE SET "value" = excluded."value"`, "xxmi_libs_version", pin.String); err != nil {
			return err
		}
		_, err := q.ExecContext(
			ctx,
			`UPDATE "xxmi_importers" SET "config" = json_set("config", '$.xxmiVersion', json('{"follow":"shared"}'))`,
		)
		return err
	}); err != nil {
		return fmt.Errorf("migrate xxmi libraries shared default: %w", err)
	}

	return c.SchemaState.Upsert(ctx, SchemaKeyXXMILibsSharedDefault, "1", time.Now().UTC().Format(time.RFC3339Nano))
}

// migrateXXMICustomDLLFollowProvider rewrites importers saved while the shared libraries version decided which
// custom d3d11.dll applied. The importer's own DLL now comes first and the shared one reaches importers that
// follow the shared provider, so each row is restated to keep the DLL it launched with.
func (c *Client) migrateXXMICustomDLLFollowProvider(ctx context.Context) error {
	migrated, err := c.SchemaState.Get(ctx, SchemaKeyXXMICustomDLLFollowProvider)
	if err != nil {
		return err
	}
	if migrated != nil && migrated.Value == "1" {
		return nil
	}

	if err := c.withImmediate(ctx, func(q queryExec) error {
		var sharedDLL, sharedProvider string
		if err := q.QueryRowContext(ctx, `
SELECT COALESCE((SELECT trim("value") FROM "setting" WHERE "key" = 'xxmi_custom_dll'), ''),
       COALESCE(NULLIF((SELECT trim("value") FROM "setting" WHERE "key" = 'xxmi_libs_provider'), ''), 'spectrumqt')`,
		).Scan(&sharedDLL, &sharedProvider); err != nil {
			return err
		}

		// A config without a libraries version decodes to the default, which follows the shared version, and
		// one without a follow value pins its own.
		const followsShared = `(json_type("config", '$.xxmiVersion') IS NULL
    OR COALESCE(json_extract("config", '$.xxmiVersion.follow'), '') = 'shared')`

		// Only the XXMI runtime in unsafe mode launches a custom DLL. Other importers used none, so they keep
		// following the shared provider.
		const launchesCustomDLL = `COALESCE(json_extract("config", '$.mode'), 'xxmi') = 'xxmi'
  AND json_extract("config", '$.migoto.unsafeMode') = 1`

		// A follower of the shared version ignored its own DLL and took the shared one whatever its provider.
		if _, err := q.ExecContext(ctx, `
UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.customDll', '')
WHERE `+followsShared+`
  AND COALESCE(json_extract("config", '$.customDll'), '') <> ''`); err != nil {
			return err
		}
		if sharedDLL == "" {
			return nil
		}
		if _, err := q.ExecContext(ctx, `
UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.customDll', ?)
WHERE `+followsShared+`
  AND `+launchesCustomDLL+`
  AND COALESCE(json_extract("config", '$.libsProvider'), '') <> ''`, sharedDLL); err != nil {
			return err
		}

		// An importer on its own version never took the shared DLL, so it keeps the provider it resolved to.
		_, err := q.ExecContext(ctx, `
UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.libsProvider', ?)
WHERE NOT `+followsShared+`
  AND `+launchesCustomDLL+`
  AND COALESCE(json_extract("config", '$.customDll'), '') = ''
  AND COALESCE(json_extract("config", '$.libsProvider'), '') = ''`, sharedProvider)
		return err
	}); err != nil {
		return fmt.Errorf("migrate xxmi custom dll follow provider: %w", err)
	}

	return c.SchemaState.Upsert(
		ctx,
		SchemaKeyXXMICustomDLLFollowProvider,
		"1",
		time.Now().UTC().Format(time.RFC3339Nano),
	)
}

// migrateXXMILibsProviderPinned keeps the signed provider for libraries pinned while it was the unset default.
// The default became the fork, which may have no release built on such a pin, so following it would fail
// launches that worked. Whatever follows the latest libraries moves to the new default.
func (c *Client) migrateXXMILibsProviderPinned(ctx context.Context) error {
	migrated, err := c.SchemaState.Get(ctx, SchemaKeyXXMILibsProviderPinned)
	if err != nil {
		return err
	}
	if migrated != nil && migrated.Value == "1" {
		return nil
	}

	if err := c.withImmediate(ctx, func(q queryExec) error {
		var sharedProvider, sharedVersion, sharedDLL string
		if err := q.QueryRowContext(ctx, `
SELECT COALESCE((SELECT trim("value") FROM "setting" WHERE "key" = 'xxmi_libs_provider'), ''),
       COALESCE((SELECT trim("value") FROM "setting" WHERE "key" = 'xxmi_libs_version'), ''),
       COALESCE((SELECT trim("value") FROM "setting" WHERE "key" = 'xxmi_custom_dll'), '')`,
		).Scan(&sharedProvider, &sharedVersion, &sharedDLL); err != nil {
			return err
		}
		if sharedProvider != "" {
			return nil
		}
		if sharedVersion != "" {
			_, err := q.ExecContext(
				ctx,
				`INSERT INTO "setting" ("key", "value") VALUES ('xxmi_libs_provider', 'spectrumqt')
ON CONFLICT("key") DO UPDATE SET "value" = excluded."value"`,
			)
			return err
		}

		// An importer pins its own version when it stores one without following the shared version, and only
		// the XXMI runtime without its own provider follows the shared one.
		const ownPin = `COALESCE(json_extract("config", '$.mode'), 'xxmi') = 'xxmi'
  AND COALESCE(json_extract("config", '$.libsProvider'), '') = ''
  AND COALESCE(json_extract("config", '$.xxmiVersion.follow'), '') = ''
  AND COALESCE(json_extract("config", '$.xxmiVersion.pinned'), '') <> ''`

		// A provider of its own stops the shared custom DLL from reaching the importer, so the one it launched
		// in unsafe mode becomes its own.
		if sharedDLL != "" {
			if _, err := q.ExecContext(ctx, `
UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.customDll', ?)
WHERE `+ownPin+`
  AND json_extract("config", '$.migoto.unsafeMode') = 1
  AND COALESCE(json_extract("config", '$.customDll'), '') = ''`, sharedDLL); err != nil {
				return err
			}
		}
		_, err := q.ExecContext(ctx, `
UPDATE "xxmi_importers"
SET "config" = json_set("config", '$.libsProvider', 'spectrumqt')
WHERE `+ownPin)
		return err
	}); err != nil {
		return fmt.Errorf("migrate xxmi libraries provider pins: %w", err)
	}

	return c.SchemaState.Upsert(
		ctx,
		SchemaKeyXXMILibsProviderPinned,
		"1",
		time.Now().UTC().Format(time.RFC3339Nano),
	)
}
