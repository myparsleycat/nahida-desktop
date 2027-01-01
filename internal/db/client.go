package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
)

// Client is the Go port of the Electron DatabaseClient.
type Client struct {
	db *sql.DB

	Settings                SettingsStore
	AppState                AppStateStore
	GamePaths               GamePathsStore
	XXMIImporters           XXMIImportersStore
	XXMIPackages            XXMIPackagesStore
	BackupCustomPaths       BackupCustomPathsStore
	BackupFileCache         BackupFileCacheStore
	BackupCommitted         BackupCommittedStore
	BackupRejected          BackupRejectedStore
	ModPresets              ModPresetsStore
	ModPresetItems          ModPresetItemsStore
	ModToggleLocks          ModToggleLocksStore
	ModTogglePresets        ModTogglePresetsStore
	ModClassifications      ModClassificationsStore
	TouchProfileVisionCache TouchProfileVisionCacheStore
	ModScanCache            ModScanCacheStore
	AgentSessions           AgentSessionsStore
	AgentEvents             AgentEventsStore
	AgentApprovals          AgentApprovalsStore
	AgentMCPServers         AgentMCPServersStore
	Scripts                 ScriptsStore
	ScriptPresets           ScriptPresetsStore
	ScriptPresetItems       ScriptPresetItemsStore
	ToggleViewerArtifacts   ToggleViewerArtifactsStore
	SchemaState             SchemaStateStore
}

// New opens a file-backed database with the shipped opener.
func New(path string) (*Client, error) {
	sqlDB, err := Open(path)
	if err != nil {
		return nil, err
	}
	return newClient(sqlDB), nil
}

func newClient(sqlDB *sql.DB) *Client {
	c := &Client{db: sqlDB}
	c.Settings = SettingsStore{c: c}
	c.AppState = AppStateStore{c: c}
	c.GamePaths = GamePathsStore{c: c}
	c.XXMIImporters = XXMIImportersStore{c: c}
	c.XXMIPackages = XXMIPackagesStore{c: c}
	c.BackupCustomPaths = BackupCustomPathsStore{c: c}
	c.BackupFileCache = BackupFileCacheStore{c: c}
	c.BackupCommitted = BackupCommittedStore{c: c}
	c.BackupRejected = BackupRejectedStore{c: c}
	c.ModPresets = ModPresetsStore{c: c}
	c.ModPresetItems = ModPresetItemsStore{c: c}
	c.ModToggleLocks = ModToggleLocksStore{c: c}
	c.ModTogglePresets = ModTogglePresetsStore{c: c}
	c.ModClassifications = ModClassificationsStore{c: c}
	c.TouchProfileVisionCache = TouchProfileVisionCacheStore{c: c}
	c.ModScanCache = ModScanCacheStore{c: c}
	c.AgentSessions = AgentSessionsStore{c: c}
	c.AgentEvents = AgentEventsStore{c: c}
	c.AgentApprovals = AgentApprovalsStore{c: c}
	c.AgentMCPServers = AgentMCPServersStore{c: c}
	c.Scripts = ScriptsStore{c: c}
	c.ScriptPresets = ScriptPresetsStore{c: c}
	c.ScriptPresetItems = ScriptPresetItemsStore{c: c}
	c.ToggleViewerArtifacts = ToggleViewerArtifactsStore{c: c}
	c.SchemaState = SchemaStateStore{c: c}
	return c
}

func (c *Client) Close() error {
	if c == nil || c.db == nil {
		return nil
	}
	return c.db.Close()
}

func (c *Client) SQL() *sql.DB {
	return c.db
}

func (c *Client) exec(ctx context.Context, query string, args ...any) error {
	_, err := c.db.ExecContext(ctx, query, args...)
	return err
}

func (c *Client) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return c.db.QueryContext(ctx, query, args...)
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

type queryExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (c *Client) withImmediate(ctx context.Context, fn func(queryExec) error) (returnErr error) {
	conn, err := c.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("db conn: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate: %w", err)
	}

	// A failed SQLite COMMIT can leave the transaction active on the shared connection.
	committed := false
	defer func() {
		if committed {
			return
		}
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if returnErr != nil {
				returnErr = preserveRecovery(returnErr, fmt.Errorf("rollback immediate transaction: %w", err))
			}
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true
	return nil
}
