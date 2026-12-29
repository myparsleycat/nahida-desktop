package setting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
)

// Options configure locale-sensitive defaults and optional afterSet hooks.
type Options struct {
	Locale     string
	LLMBaseURL string
	Hooks      Hooks
}

// Setting is the Go port of Electron desktop/src/main/setting.ts.
// It reads and writes typed settings through the shipped db.Client.
type Setting struct {
	proxyMu      sync.Mutex
	activeProxy  infra.ProxyConfig
	proxyInvalid bool
	// githubTokenMu keeps the stored token and the applied token in step.
	githubTokenMu sync.Mutex
	client        *db.Client
	appData       *appdata.Store
	opts          Options
	specs         map[string]spec
}

func New(client *db.Client) *Setting {
	return NewWithOptions(client, Options{})
}

func NewWithOptions(client *db.Client, opts Options) *Setting {
	return &Setting{
		client: client,
		opts:   opts,
		specs:  buildSpecs(),
	}
}

// Open opens a caller-supplied SQLite file, reconciles the shipped schema,
// constructs Setting against that client, and seeds language via Get.
func Open(ctx context.Context, path string) (*Setting, error) {
	return OpenWithOptions(ctx, path, Options{})
}

func OpenWithOptions(ctx context.Context, path string, opts Options) (*Setting, error) {
	client, err := db.New(path)
	if err != nil {
		return nil, err
	}
	if err := client.Reconcile(ctx); err != nil {
		_ = client.Close()
		return nil, err
	}
	s := NewWithOptions(client, opts)
	if err := s.MigrateLegacyStorage(ctx); err != nil {
		_ = client.Close()
		return nil, err
	}
	if _, err := s.Get(ctx, KeyGeneralLanguage); err != nil {
		_ = client.Close()
		return nil, err
	}
	return s, nil
}

func (s *Setting) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	err := s.client.Close()
	s.client = nil
	return err
}

func (s *Setting) UseClient(client *db.Client) {
	s.client = client
}

func (s *Setting) UseAppData(data *appdata.Store) {
	s.appData = data
}

// UseHooks replaces afterSet hooks on an already constructed Setting.
func (s *Setting) UseHooks(h Hooks) {
	s.opts.Hooks = h
}

// UseLocale sets the OS locale used for the first-run language default.
func (s *Setting) UseLocale(locale string) {
	s.opts.Locale = locale
}

func (s *Setting) Client() *db.Client {
	return s.client
}

// MigrateLegacyStorage moves values stored under Electron keys and under the former storage keys of moved
// settings to their current storage keys. Existing values under the current keys always win.
func (s *Setting) MigrateLegacyStorage(ctx context.Context) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("setting is not bound to a database")
	}
	for _, migration := range legacyStorageKeyMigrations {
		if err := s.client.Settings.MoveIfMissing(ctx, migration.Source, migration.Destination); err != nil {
			return fmt.Errorf("migrate setting %q to %q: %w", migration.Source, migration.Destination, err)
		}
	}
	return nil
}

func (s *Setting) spec(key string) (spec, error) {
	if s == nil || s.client == nil {
		return spec{}, fmt.Errorf("setting is not bound to a database")
	}
	sp, ok := s.specs[key]
	if !ok {
		return spec{}, fmt.Errorf("unknown setting key %q", key)
	}
	return sp, nil
}

func (s *Setting) Get(ctx context.Context, key string) (any, error) {
	sp, err := s.spec(key)
	if err != nil {
		return nil, settingError(err, "get", "validate-key", key, infra.DiagnosticWarn)
	}
	row, err := s.client.Settings.Get(ctx, sp.def.StorageKey)
	if err != nil {
		return nil, settingError(err, "get", "read", key, infra.DiagnosticError)
	}
	if row == nil || row.Value == nil {
		def := sp.getDefault(s)
		if _, ok := def.(unavailableDefault); ok {
			return sp.resolved(s, nil), nil
		}
		fallback := sp.resolved(s, def)
		stored := sp.stored(s, fallback)
		if err := s.client.Settings.Upsert(ctx, sp.def.StorageKey, &stored); err != nil {
			return nil, settingError(err, "get", "seed-default", key, infra.DiagnosticError)
		}
		return fallback, nil
	}

	resolved := sp.resolved(s, sp.fromStored(s, row.Value))
	stored := sp.stored(s, resolved)
	if stored != *row.Value {
		if err := s.client.Settings.Upsert(ctx, sp.def.StorageKey, &stored); err != nil {
			return nil, settingError(err, "get", "normalize-storage", key, infra.DiagnosticError)
		}
	}
	return resolved, nil
}

func (s *Setting) GetMany(ctx context.Context, keys []string) (map[string]any, error) {
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		value, err := s.Get(ctx, key)
		if err != nil {
			return nil, settingError(err, "get-many", "read", key, infra.DiagnosticError)
		}
		out[key] = value
	}
	return out, nil
}

var ErrPersistActivation = errors.New("persist toggles enabled but initial synchronization did not complete")

func (s *Setting) Set(ctx context.Context, key string, value any) error {
	sp, err := s.spec(key)
	if err != nil {
		return settingError(err, "set", "validate-key", key, infra.DiagnosticWarn)
	}
	normalized := sp.resolved(s, value)
	stored := sp.stored(s, normalized)
	if err := s.client.Settings.Upsert(ctx, sp.def.StorageKey, &stored); err != nil {
		return settingError(err, "set", "write", key, infra.DiagnosticError)
	}
	if sp.afterSet != nil {
		if err := sp.afterSet(s, ctx, normalized); err != nil {
			if key == KeyXXMIPersistToggles && asBool(normalized) {
				s.opts.Hooks.set(key, normalized)
				return settingError(
					fmt.Errorf("%w: %w", ErrPersistActivation, err),
					"set",
					"activate-persist",
					key,
					infra.DiagnosticError,
				)
			}
			return settingError(err, "set", "after-set", key, infra.DiagnosticError)
		}
	}
	s.opts.Hooks.set(key, normalized)
	return nil
}

// Older launchers only understand stable pins. Keep that key readable when switching channels.
func (s *Setting) SetStableOptiScalerVersion(ctx context.Context, version string) error {
	stable, err := s.spec(KeyXXMIOptiScalerVersion)
	if err != nil {
		return err
	}
	nightly := definitionsByKey[KeyXXMIOptiScalerNightly]
	if err := s.client.Settings.UpsertMany(ctx, map[string]*string{
		stable.def.StorageKey: &version, nightly.StorageKey: new(""),
	}); err != nil {
		return err
	}
	s.opts.Hooks.set(KeyXXMIOptiScalerVersion, version)
	s.opts.Hooks.set(KeyXXMIOptiScalerNightly, "")
	return nil
}

type Bounds struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

func (s *Setting) GetBounds(ctx context.Context) (*Bounds, error) {
	return s.getStoredBounds(ctx, storageBounds)
}

func (s *Setting) SetBounds(ctx context.Context, bounds Bounds) error {
	return s.setStoredBounds(ctx, storageBounds, bounds)
}

func (s *Setting) GetSettingBounds(ctx context.Context) (*Bounds, error) {
	return s.getStoredBounds(ctx, storageSettingBounds)
}

func (s *Setting) SetSettingBounds(ctx context.Context, bounds Bounds) error {
	return s.setStoredBounds(ctx, storageSettingBounds, bounds)
}

func (s *Setting) getStoredBounds(ctx context.Context, key string) (*Bounds, error) {
	row, err := s.client.Settings.Get(ctx, key)
	if err != nil || row == nil || row.Value == nil {
		return nil, settingError(err, "bounds-get", "read", key, infra.DiagnosticError)
	}
	var bounds Bounds
	if err := json.Unmarshal([]byte(*row.Value), &bounds); err != nil {
		return nil, settingError(
			fmt.Errorf("decode %s bounds: %w", key, err),
			"bounds-get",
			"decode",
			key,
			infra.DiagnosticError,
		)
	}
	return &bounds, nil
}

func (s *Setting) setStoredBounds(ctx context.Context, key string, bounds Bounds) error {
	raw, err := json.Marshal(bounds)
	if err != nil {
		return settingError(err, "bounds-set", "encode", key, infra.DiagnosticError)
	}
	value := string(raw)
	return settingError(s.client.Settings.Upsert(ctx, key, &value), "bounds-set", "write", key, infra.DiagnosticError)
}

// rendererStatePrefix keeps renderer-owned rows apart from backend state in app_state.
const rendererStatePrefix = "renderer:"

func (s *Setting) GetRendererState(ctx context.Context) (map[string]string, error) {
	return s.RendererStateWithPrefix(ctx, "")
}

// RendererStateWithPrefix returns the renderer-owned values whose key starts with prefix. The prefix is matched
// with LIKE, so it must not contain _ or %.
func (s *Setting) RendererStateWithPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := s.client.AppState.ListByPrefix(ctx, rendererStatePrefix+prefix)
	if err != nil {
		return nil, settingError(err, "renderer-state", "read", "", infra.DiagnosticError)
	}
	state := make(map[string]string, len(rows))
	for _, row := range rows {
		state[strings.TrimPrefix(row.Key, rendererStatePrefix)] = row.Value
	}
	return state, nil
}

// SetRendererState stores one renderer-owned value; a nil value removes it.
func (s *Setting) SetRendererState(ctx context.Context, key string, value *string) error {
	if key == "" {
		return settingError(
			errors.New("renderer state key is empty"),
			"renderer-state",
			"validate-key",
			key,
			infra.DiagnosticWarn,
		)
	}
	stored := rendererStatePrefix + key
	if value == nil {
		return settingError(
			s.client.AppState.Delete(ctx, stored),
			"renderer-state",
			"delete",
			key,
			infra.DiagnosticError,
		)
	}
	updatedAt := time.Now().UTC().Format(time.RFC3339Nano)
	return settingError(
		s.client.AppState.Upsert(ctx, stored, *value, updatedAt),
		"renderer-state",
		"write",
		key,
		infra.DiagnosticError,
	)
}

type AdvancedRow struct {
	Key   string  `json:"key"`
	Value *string `json:"value"`
}

func (s *Setting) AdvancedGetAll(ctx context.Context) ([]AdvancedRow, error) {
	// Touch debug.openConsole so a missing row is seeded, matching Electron.
	if _, err := s.Get(ctx, KeyDebugOpenConsole); err != nil {
		return nil, settingError(err, "advanced-get-all", "seed", KeyDebugOpenConsole, infra.DiagnosticError)
	}
	rows, err := s.client.Settings.List(ctx)
	if err != nil {
		return nil, settingError(err, "advanced-get-all", "list", "", infra.DiagnosticError)
	}
	out := make([]AdvancedRow, 0, len(rows))
	for _, row := range rows {
		if row.Key == proxyStorageKey || row.Key == githubTokenStorageKey {
			continue
		}
		out = append(out, AdvancedRow{
			Key:   row.Key,
			Value: maskSensitiveValue(row.Key, row.Value),
		})
	}
	return out, nil
}

func (s *Setting) AdvancedSet(ctx context.Context, key, value string) error {
	if key == proxyStorageKey || key == githubTokenStorageKey {
		return settingError(
			fmt.Errorf("use network settings to change %s", key),
			"advanced-set",
			"validate-key",
			key,
			infra.DiagnosticWarn,
		)
	}
	existing, err := s.client.Settings.Get(ctx, key)
	if err != nil {
		return settingError(err, "advanced-set", "read", key, infra.DiagnosticError)
	}
	if existing == nil {
		return settingError(
			fmt.Errorf("setting key %q not found", key),
			"advanced-set",
			"validate-key",
			key,
			infra.DiagnosticWarn,
		)
	}
	stored := value
	if key == definitionsByKey[KeyDebugOpenConsole].StorageKey {
		stored = formatBool(parseBooleanSetting(&value, false))
	}
	if err := s.client.Settings.UpdateValue(ctx, key, &stored); err != nil {
		return settingError(err, "advanced-set", "write", key, infra.DiagnosticError)
	}
	if key == definitionsByKey[KeyDebugOpenConsole].StorageKey {
		s.opts.Hooks.openConsoleChanged(stored == "true")
	}
	if key == definitionsByKey[KeyGeneralWindowBackdrop].StorageKey {
		s.opts.Hooks.windowBackdropChanged(parseBooleanSetting(&stored, true))
	}
	if key == definitionsByKey[KeyGeneralUIScale].StorageKey {
		s.opts.Hooks.uiScaleChanged(uiScaleFactor(stored))
	}
	if key == definitionsByKey[KeyToolsWuwaFixerDHashNotification].StorageKey {
		s.opts.Hooks.wuwaDHashNotificationChanged(parseBooleanSetting(&stored, false))
	}
	s.opts.Hooks.set(key, stored)
	s.opts.Hooks.rendererReload()
	return nil
}

func settingError(err error, operation, stage, key string, severity infra.DiagnosticSeverity) error {
	if err == nil {
		return nil
	}
	fields := map[string]any{}
	if key != "" {
		fields["key"] = key
	}
	return infra.AnnotateError(err, infra.Diagnostic{
		Severity: severity, Operation: operation, Stage: stage, Fields: fields,
	})
}

func (s *Setting) GetRunOnStartup(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralRunOnStartup)
}

func (s *Setting) SetRunOnStartup(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyGeneralRunOnStartup, enabled)
}

func (s *Setting) GetLanguage(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyGeneralLanguage)
}

func (s *Setting) SetLanguage(ctx context.Context, language string) error {
	return s.Set(ctx, KeyGeneralLanguage, language)
}

func (s *Setting) GetMoveTransferPageWhenStartTransfer(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralMoveTransferPageWhenStartTransfer)
}

func (s *Setting) SetMoveTransferPageWhenStartTransfer(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyGeneralMoveTransferPageWhenStartTransfer, enabled)
}

func (s *Setting) GetPowerSaveBlockInTransfer(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralPowerSaveBlockInTransfer)
}

func (s *Setting) SetPowerSaveBlockInTransfer(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyGeneralPowerSaveBlockInTransfer, enabled)
}

func (s *Setting) GetDefaultStartPage(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyGeneralDefaultStartPage)
}

func (s *Setting) SetDefaultStartPage(ctx context.Context, page string) error {
	return s.Set(ctx, KeyGeneralDefaultStartPage, page)
}

func (s *Setting) GetAutoUpdateMode(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyGeneralAutoUpdateMode)
}

func (s *Setting) GetIncludePrerelease(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralIncludePrerelease)
}

func (s *Setting) SetAutoUpdateMode(ctx context.Context, mode string) error {
	return s.Set(ctx, KeyGeneralAutoUpdateMode, mode)
}

func (s *Setting) GetRunInBackground(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralRunInBackground)
}

func (s *Setting) SetRunInBackground(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyGeneralRunInBackground, enabled)
}

func (s *Setting) GetTheme(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyGeneralTheme)
}

func (s *Setting) GetWindowBackdrop(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralWindowBackdrop)
}

// GetUIScale returns the UI scale as a factor, such as 1.25 for 125%.
func (s *Setting) GetUIScale(ctx context.Context) (float32, error) {
	value, err := s.getString(ctx, KeyGeneralUIScale)
	if err != nil {
		return 1, err
	}
	return uiScaleFactor(value), nil
}

func (s *Setting) GetElevatedHelperEnabled(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralElevatedHelperEnabled)
}

func (s *Setting) SetElevatedHelperEnabled(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyGeneralElevatedHelperEnabled, enabled)
}

func (s *Setting) GetLogLevel(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyGeneralLogLevel)
}

func (s *Setting) SetLogLevel(ctx context.Context, level string) error {
	return s.Set(ctx, KeyGeneralLogLevel, level)
}

func (s *Setting) GetSidebarLayout(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModSidebarLayout)
}

func (s *Setting) SetSidebarLayout(ctx context.Context, mode string) error {
	return s.Set(ctx, KeyModSidebarLayout, mode)
}

func (s *Setting) GetCharacterSidebarWidth(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyModCharacterSidebarWidth)
}

func (s *Setting) SetCharacterSidebarWidth(ctx context.Context, width int) error {
	return s.Set(ctx, KeyModCharacterSidebarWidth, width)
}

func (s *Setting) GetArchiveExtractPathMode(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModArchiveExtractPathMode)
}

func (s *Setting) SetArchiveExtractPathMode(ctx context.Context, mode string) error {
	return s.Set(ctx, KeyModArchiveExtractPathMode, mode)
}

func (s *Setting) GetDeleteArchiveAfterExtract(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyModDeleteArchiveAfterExtract)
}

func (s *Setting) SetDeleteArchiveAfterExtract(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyModDeleteArchiveAfterExtract, enabled)
}

func (s *Setting) GetMoveFolderInsteadOfCopy(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyModMoveFolderInsteadOfCopy)
}

func (s *Setting) SetMoveFolderInsteadOfCopy(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyModMoveFolderInsteadOfCopy, enabled)
}

func (s *Setting) GetGridLayoutMode(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModGridLayoutMode)
}

func (s *Setting) SetGridLayoutMode(ctx context.Context, mode string) error {
	return s.Set(ctx, KeyModGridLayoutMode, mode)
}

func (s *Setting) GetGridResponsiveBaseWidth(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyModGridResponsiveBaseWidth)
}

func (s *Setting) SetGridResponsiveBaseWidth(ctx context.Context, width int) error {
	return s.Set(ctx, KeyModGridResponsiveBaseWidth, width)
}

func (s *Setting) GetGridFixedCardWidth(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyModGridFixedCardWidth)
}

func (s *Setting) SetGridFixedCardWidth(ctx context.Context, width int) error {
	return s.Set(ctx, KeyModGridFixedCardWidth, width)
}

func (s *Setting) GetGridFixedColumnCount(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyModGridFixedColumnCount)
}

func (s *Setting) SetGridFixedColumnCount(ctx context.Context, count int) error {
	return s.Set(ctx, KeyModGridFixedColumnCount, count)
}

func (s *Setting) GetSearchModPreview(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyModSearchModPreview)
}

func (s *Setting) SetSearchModPreview(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyModSearchModPreview, enabled)
}

func (s *Setting) GetAutoInspectFix(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyModAutoInspectFix)
}

func (s *Setting) SetAutoInspectFix(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyModAutoInspectFix, enabled)
}

func (s *Setting) GetBisectPreserveD3dx(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyGeneralBisectPreserveD3dx)
}

func (s *Setting) SetBisectPreserveD3dx(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyGeneralBisectPreserveD3dx, enabled)
}

func (s *Setting) GetCopyShaderFixesOnEnable(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyModCopyShaderFixesOnEnable)
}

func (s *Setting) SetCopyShaderFixesOnEnable(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyModCopyShaderFixesOnEnable, enabled)
}

func (s *Setting) GetDisabledPrefixStyle(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModDisabledPrefixStyle)
}

func (s *Setting) SetDisabledPrefixStyle(ctx context.Context, style string) error {
	return s.Set(ctx, KeyModDisabledPrefixStyle, style)
}

func (s *Setting) GetCompressionMethod(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModCompressionMethod)
}

func (s *Setting) SetCompressionMethod(ctx context.Context, method string) error {
	return s.Set(ctx, KeyModCompressionMethod, method)
}

func (s *Setting) GetCompressionThresholdMib(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyModCompressionThresholdMib)
}

func (s *Setting) SetCompressionThresholdMib(ctx context.Context, threshold int) error {
	return s.Set(ctx, KeyModCompressionThresholdMib, threshold)
}

// SetCompressionConfig stores the method and threshold as one transition snapshot.
func (s *Setting) SetCompressionConfig(ctx context.Context, method string, threshold int) error {
	methodSpec, err := s.spec(KeyModCompressionMethod)
	if err != nil {
		return err
	}
	thresholdSpec, err := s.spec(KeyModCompressionThresholdMib)
	if err != nil {
		return err
	}
	resolvedMethod := methodSpec.resolved(s, method)
	resolvedThreshold := thresholdSpec.resolved(s, threshold)
	storedMethod := methodSpec.stored(s, resolvedMethod)
	storedThreshold := thresholdSpec.stored(s, resolvedThreshold)
	if err := s.client.Settings.UpsertMany(ctx, map[string]*string{
		methodSpec.def.StorageKey:    &storedMethod,
		thresholdSpec.def.StorageKey: &storedThreshold,
	}); err != nil {
		return err
	}
	s.opts.Hooks.set(KeyModCompressionMethod, resolvedMethod)
	s.opts.Hooks.set(KeyModCompressionThresholdMib, resolvedThreshold)
	return nil
}

func (s *Setting) GetCompressionEnabled(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyModCompressionEnabled)
}

func (s *Setting) SetCompressionEnabled(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyModCompressionEnabled, enabled)
}

const (
	TogglePresetStoreMetadata = "metadata"
	TogglePresetStoreDatabase = "database"
)

// GetTogglePresetStore returns where toggle presets are stored, or "" before the user chooses.
func (s *Setting) GetTogglePresetStore(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModTogglePresetStore)
}

// SetTogglePresetStore records the store only. Moving presets between stores is the caller's job.
func (s *Setting) SetTogglePresetStore(ctx context.Context, store string) error {
	return s.Set(ctx, KeyModTogglePresetStore, store)
}

func (s *Setting) GetDownloadConcurrency(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyTransferDownloadConcurrency)
}

func (s *Setting) SetDownloadConcurrency(ctx context.Context, concurrency int) error {
	return s.Set(ctx, KeyTransferDownloadConcurrency, concurrency)
}

func (s *Setting) GetDownloadBandwidthLimitMibps(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyTransferDownloadBandwidthLimitMibps)
}

func (s *Setting) SetDownloadBandwidthLimitMibps(ctx context.Context, mibps int) error {
	return s.Set(ctx, KeyTransferDownloadBandwidthLimitMibps, mibps)
}

func (s *Setting) GetUploadConcurrency(ctx context.Context) (int, error) {
	return s.getInt(ctx, KeyTransferUploadConcurrency)
}

func (s *Setting) SetUploadConcurrency(ctx context.Context, concurrency int) error {
	return s.Set(ctx, KeyTransferUploadConcurrency, concurrency)
}

func (s *Setting) NameSortIgnoresSpacing(ctx context.Context) (bool, error) {
	policy, err := s.getString(ctx, KeyGeneralNameSortPolicy)
	return policy != NameSortNatural, err
}

func (s *Setting) GetOpenConsole(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyDebugOpenConsole)
}

func (s *Setting) SetOpenConsole(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyDebugOpenConsole, enabled)
}

func (s *Setting) GetToneMapping(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModelViewerToneMapping)
}

func (s *Setting) SetToneMapping(ctx context.Context, toneMapping string) error {
	return s.Set(
		ctx,
		KeyModelViewerToneMapping,
		normalizeEnum(toneMapping, modelViewerToneMappings, defaultToneMapping),
	)
}

func (s *Setting) GetEnvironment(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyModelViewerEnvironment)
}

func (s *Setting) SetEnvironment(ctx context.Context, environment string) error {
	return s.Set(
		ctx,
		KeyModelViewerEnvironment,
		normalizeEnum(environment, modelViewerEnvironments, defaultEnvironment),
	)
}

func (s *Setting) GetExposure(ctx context.Context) (float64, error) {
	return s.getFloat(ctx, KeyModelViewerExposure)
}

func (s *Setting) SetExposure(ctx context.Context, exposure float64) error {
	return s.Set(ctx, KeyModelViewerExposure, exposure)
}

func (s *Setting) GetPersistToggles(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyXXMIPersistToggles)
}

func (s *Setting) SetPersistToggles(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyXXMIPersistToggles, enabled)
}

func (s *Setting) GetToggleViewerAutoGenerate(ctx context.Context) (bool, error) {
	return s.getBool(ctx, KeyXXMIToggleViewerAutoGenerate)
}

func (s *Setting) SetToggleViewerAutoGenerate(ctx context.Context, enabled bool) error {
	return s.Set(ctx, KeyXXMIToggleViewerAutoGenerate, enabled)
}

func (s *Setting) GetToggleViewerHotkey(ctx context.Context) (string, error) {
	return s.getString(ctx, KeyXXMIToggleViewerHotkey)
}

func (s *Setting) SetToggleViewerHotkey(ctx context.Context, hotkey string) error {
	return s.Set(ctx, KeyXXMIToggleViewerHotkey, hotkey)
}

func (s *Setting) getBool(ctx context.Context, key string) (bool, error) {
	value, err := s.Get(ctx, key)
	if err != nil {
		return false, err
	}
	return asBool(value), nil
}

func (s *Setting) getString(ctx context.Context, key string) (string, error) {
	value, err := s.Get(ctx, key)
	if err != nil {
		return "", err
	}
	return asString(value), nil
}

func (s *Setting) getInt(ctx context.Context, key string) (int, error) {
	value, err := s.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	n, ok := asFloat(value)
	if !ok {
		return 0, fmt.Errorf("setting %q is not a number", key)
	}
	return int(n), nil
}

func (s *Setting) getFloat(ctx context.Context, key string) (float64, error) {
	value, err := s.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	n, ok := asFloat(value)
	if !ok {
		return 0, fmt.Errorf("setting %q is not a number", key)
	}
	return n, nil
}
