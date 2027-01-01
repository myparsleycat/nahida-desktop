package mod

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/gamebanana"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/transfer"
	"nahida.live/desktop/internal/xxmi"
)

const (
	manualSubGroupsSettingKey = "manual_subgroups"
	lastGameSettingKey        = "last_game"
	expandedGroupsSettingKey  = "expanded_groups"
)

// ErrModFolderLocked marks a toggle blocked by an open mod folder.
var ErrModFolderLocked = errors.New("MOD_FOLDER_LOCKED")

var (
	ErrDuplicateGameName = errors.New("DUPLICATE_GAME_NAME")
	ErrInvalidGameName   = errors.New("INVALID_GAME_NAME")
	ErrGameNotFound      = errors.New("GAME_NOT_FOUND")
)

type Settings interface {
	GetSearchModPreview(context.Context) (bool, error)
	GetDisabledPrefixStyle(context.Context) (string, error)
	GetArchiveExtractPathMode(context.Context) (string, error)
	GetDeleteArchiveAfterExtract(context.Context) (bool, error)
	GetMoveFolderInsteadOfCopy(context.Context) (bool, error)
	GetCopyShaderFixesOnEnable(context.Context) (bool, error)
	NameSortIgnoresSpacing(context.Context) (bool, error)
}

type compressionSettings interface {
	GetCompressionMethod(context.Context) (string, error)
	GetCompressionThresholdMib(context.Context) (int, error)
	SetCompressionConfig(context.Context, string, int) error
	GetCompressionEnabled(context.Context) (bool, error)
	SetCompressionEnabled(context.Context, bool) error
}

type ImporterSource interface {
	GetEnabledImporters(context.Context) ([]xxmi.EnabledImporter, error)
}

type Options struct {
	AppData  *appdata.Store
	FS       *platform.FS
	Settings Settings
	Archive  *infra.Archive
	HTTP     *infra.Client
	// Download is the shared file downloader; nil downloads through HTTP directly.
	Download *infra.Download
	XXMI     ImporterSource
	// GameProcesses finds the running game of each importer, adding extra image names per importer;
	// nil reports no running game.
	GameProcesses func(ctx context.Context, extra map[string][]string) (map[uint32]string, error)
	GameLink      toggleLockGameLink
	Log           *infra.Log
	Dialog        *platform.Dialog
	EventEmit     func(string, ...any)
	Transfer      *transfer.Transfer
	GameBanana    *gamebanana.GameBanana
	Native        *platform.Native
	// GitHub downloads the pinned NTE bootstrap release files.
	GitHub *github.Client
	Focus  func()
	// Elevated changes files in a game folder this process cannot write to; nil fails those writes.
	Elevated elevated.FileGateway
}

type Mod struct {
	appData        *appdata.Store
	client         *db.Client
	fs             *platform.FS
	settings       Settings
	archive        *infra.Archive
	http           *infra.Client
	download       *infra.Download
	xxmi           ImporterSource
	gameProcesses  func(context.Context, map[string][]string) (map[uint32]string, error)
	gameLink       toggleLockGameLink
	log            *infra.Log
	pathDiagnostic infra.DiagnosticThrottle
	// importerSyncDiagnostic keeps a failing importer folder lookup from logging on every game listing.
	importerSyncDiagnostic infra.DiagnosticThrottle
	dialog                 *platform.Dialog
	shaders                *ShaderFixes
	transfer               *transfer.Transfer
	gamebanana             *gamebanana.GameBanana
	native                 *platform.Native
	elevated               elevated.FileGateway
	paths                  *pathSelector
	downloader             *infra.ParallelDownloader
	extractMu              sync.Mutex
	// gameMu serializes game path changes. Their duplicate checks and NTE folder moves are separate steps that
	// another change to the same folders must not interleave.
	gameMu               sync.Mutex
	groups               groupLocks
	extractPrompts       map[string]chan string
	mu                   sync.Mutex
	watchMu              sync.Mutex
	gameWatcher          *managedWatcher
	characterWatcher     *managedWatcher
	emit                 func(string, ...any)
	inspectAddedMods     func([]string)
	github               *github.Client
	nteBootstrapArchives []nteBootstrapArchive
	compression          *compressionCoordinator
	classifiedMu         sync.Mutex
	classifiedFolders    map[string]*classifiedFolderIndex
	classifiedChanges    uint64
	expandedGroupsMu     sync.Mutex
	libraryMu            sync.Mutex
	libraryIndexes       map[string]libraryIndex
	libraryChanges       uint64
	toggleState          ToggleState
	// togglePresetMu serializes toggle preset changes, including a move to another store.
	togglePresetMu sync.Mutex
	toggleLockMu   sync.Mutex
}

func New() *Mod { return NewWithOptions(Options{}) }

func NewWithOptions(opts Options) *Mod {
	if opts.FS == nil {
		opts.FS = platform.NewFS()
	}
	if opts.Download == nil {
		opts.Download = infra.NewDownload()
		opts.Download.UseClient(opts.HTTP)
	}
	m := &Mod{
		appData: opts.AppData, fs: opts.FS, settings: opts.Settings, archive: opts.Archive, http: opts.HTTP,
		download: opts.Download,
		xxmi:     opts.XXMI, log: opts.Log, dialog: opts.Dialog, emit: opts.EventEmit,
		transfer: opts.Transfer, gamebanana: opts.GameBanana, native: opts.Native, elevated: opts.Elevated,
		shaders: newShaderFixes(), extractPrompts: map[string]chan string{},
		gameProcesses:        opts.GameProcesses,
		gameLink:             opts.GameLink,
		downloader:           infra.NewParallelDownloader(),
		github:               opts.GitHub,
		nteBootstrapArchives: defaultNteBootstrapArchives(),
	}
	m.paths = newPathSelector(opts.Dialog, opts.FS, opts.EventEmit, opts.Focus)
	m.downloader.SetRequestConcurrency(16)
	if m.http != nil {
		m.downloader.Client = m.http.HTTPClient()
		m.downloader.GetHeaders = func(rawURL string) (map[string]string, error) {
			header, err := m.http.GetHeaders(rawURL)
			if err != nil {
				return nil, err
			}
			out := map[string]string{}
			for key := range header {
				out[key] = header.Get(key)
			}
			return out, nil
		}
	}
	m.shaders.getImporters = m.shaderImporters
	m.downloader.UseLog(opts.Log)
	m.shaders.getGames = m.shaderGames
	m.shaders.logError = m.logShaderError
	m.compression = newCompressionCoordinator(m)
	return m
}

// reportMetadataCleanup logs a metadata cleanup failure that did not fail the write.
func (m *Mod) reportMetadataCleanup(err error) {
	if m.log == nil {
		return
	}
	_ = infra.ReportError(m.log, err, "Mod:metadata", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "write-metadata", Stage: "cleanup",
	})
}

func (m *Mod) UseClient(client *db.Client) { m.client = client }

func (m *Mod) UseAppData(data *appdata.Store) { m.appData = data }

func (m *Mod) UseSettings(settings Settings) { m.settings = settings }

func (m *Mod) UseFocus(fn func()) { m.paths.focus = fn }

func (m *Mod) UseWindowReady(fn func(context.Context) (bool, error)) { m.paths.waitReady = fn }

func (m *Mod) UseFixInspection(fn func([]string)) { m.inspectAddedMods = fn }

func (m *Mod) queueFixInspection(paths ...string) {
	if m.inspectAddedMods != nil && len(paths) > 0 {
		m.inspectAddedMods(paths)
	}
}

// SelectDownloadPath is Electron desktop.lib.pathSelector.getSelectedPathWithModeModal
// for Drive downloads. A nil path means the user cancelled.
func (m *Mod) SelectDownloadPath(
	ctx context.Context,
	suggestedName, source string,
	suggestedNames []string,
	selectFile bool,
) (*string, *string, error) {
	result, err := m.paths.getSelectedPathWithModeModal(
		ctx,
		suggestedName,
		nil,
		nil,
		source,
		suggestedNames,
		selectFile,
	)
	if err != nil {
		return nil, nil, err
	}
	return result.Path, result.FileName, nil
}

func (m *Mod) requireClient() (*db.Client, error) {
	if m.client == nil {
		return nil, errors.New("mod service is not bound to a database")
	}
	return m.client, nil
}

type GameConfig struct {
	ID                  string  `json:"id"`
	Game                string  `json:"game"`
	ModFolderPath       string  `json:"modFolderPath"`
	Importer            *string `json:"importer"`
	LinkedModFolderPath *string `json:"linkedModFolderPath"`
	GameInstallPath     *string `json:"gameInstallPath"`
	GameExecutablePath  *string `json:"gameExecutablePath"`
	NteLauncherPath     *string `json:"nteLauncherPath"`
	Order               int64   `json:"order"`
}

type GameUpdates struct {
	// ModFolderPath is ignored for an XXMI importer, whose own Mods folder is used.
	ModFolderPath       string  `json:"modFolderPath"`
	Importer            *string `json:"importer"`
	LinkedModFolderPath *string `json:"linkedModFolderPath"`
	GameInstallPath     *string `json:"gameInstallPath"`
	GameExecutablePath  *string `json:"gameExecutablePath"`
}

type ToggleKey struct {
	SectionName  string   `json:"sectionName"`
	IniFileName  string   `json:"iniFileName"`
	Key          *string  `json:"key,omitempty"`
	Back         *string  `json:"back,omitempty"`
	Type         *string  `json:"type,omitempty"`
	Variable     string   `json:"variable"`
	Values       []string `json:"values"`
	CurrentValue *string  `json:"currentValue,omitempty"`
}

type IniResult struct {
	Name         string      `json:"name"`
	Path         string      `json:"path"`
	ToggleKeys   []ToggleKey `json:"toggleKeys"`
	HasToggleKey bool        `json:"hasToggleKey"`
	// references and declares are the shared libraries this INI refers to and provides.
	references libraryMask
	declares   libraryMask
}

// ModInfo describes one mod folder. Name omits the DISABLED prefix; IsEnabled carries that state.
type ModInfo struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Path             string      `json:"path"`
	IsEnabled        bool        `json:"isEnabled"`
	Preview          *string     `json:"preview,omitempty"`
	PreviewImages    []string    `json:"previewImages,omitempty"`
	Mtime            float64     `json:"mtime"`
	Size             float64     `json:"size"`
	Inis             []IniResult `json:"inis"`
	HasCompressedINI bool        `json:"-"`
	// NteKeys is filled by the full scan of NTE mods, which have no INI.
	NteKeys []NteKey `json:"nteKeys,omitempty"`
	// Dependencies is filled by the full scan only; the light scan reads no INI.
	Dependencies []ModDependency `json:"dependencies,omitempty"`
	// AppliedTools lists the appliedtool IDs of the tools whose output is in the mod.
	AppliedTools []string `json:"appliedTools,omitempty"`
	// Signature changes when any file in the mod is added, removed, renamed, resized, or touched. The full scan
	// fills it so the renderer can cache derived images across listings.
	Signature            string            `json:"signature,omitempty"`
	ViewerTextureChoices map[string]string `json:"-"`
	// PreviewVersion includes the Preview file's identity, size and mtime from either scan. It survives folder
	// renames and changes to other files without conflating separate previews with matching size and mtime.
	PreviewVersion string `json:"previewVersion,omitempty"`
}

type FolderGroup struct {
	// Name is the folder name without the DISABLED prefix; IsEnabled carries that state.
	Name               string    `json:"name"`
	Path               string    `json:"path"`
	IsEnabled          bool      `json:"isEnabled"`
	Mods               []ModInfo `json:"mods"`
	Preview            *string   `json:"preview,omitempty"`
	PreviewVersion     string    `json:"previewVersion,omitempty"`
	ModCount           int       `json:"modCount"`
	EnabledModCount    int       `json:"enabledModCount"`
	IsManualSubGroup   bool      `json:"isManualSubGroup,omitempty"`
	HasSubGroups       bool      `json:"hasSubGroups,omitempty"`
	HasManualSubGroups bool      `json:"hasManualSubGroups,omitempty"`
	// Classifications maps a classification ID to the group ID this folder is assigned to.
	Classifications map[string]string `json:"classifications,omitempty"`
	// ClassifiedSubGroups lists the nested folders that carry an assignment. Only top-level folders fill it.
	ClassifiedSubGroups []FolderGroup `json:"classifiedSubGroups,omitempty"`
}

func gameConfig(row db.GamePathRow) GameConfig {
	return GameConfig{
		ID: row.ID, Game: row.Game, ModFolderPath: row.ModFolderPath, Importer: row.Importer,
		LinkedModFolderPath: row.LinkedModFolderPath, GameInstallPath: row.GameInstallPath,
		GameExecutablePath: row.GameExecutablePath, NteLauncherPath: row.NteLauncherPath,
		Order: row.Order,
	}
}

func enrichedGameConfig(row db.GamePathRow) GameConfig {
	game := gameConfig(row)
	if !isNTEImporter(row.Importer) || row.GameInstallPath != nil {
		return game
	}
	root := row.ModFolderPath
	if row.LinkedModFolderPath != nil {
		root = *row.LinkedModFolderPath
	}
	installPath := deriveNteGameInstallPath(root)
	game.GameInstallPath = &installPath
	return game
}

func deriveNteGameInstallPath(modOrLinkedPath string) string {
	return filepath.Clean(filepath.Join(modOrLinkedPath, "..", "..", "..", "..", ".."))
}

func (m *Mod) GameIDByName(ctx context.Context, name string) (string, error) {
	client, err := m.requireClient()
	if err != nil {
		return "", err
	}
	row, err := client.GamePaths.GetByGame(ctx, strings.TrimSpace(name))
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", ErrGameNotFound
	}
	return row.ID, nil
}

func (m *Mod) GetGamePath(ctx context.Context, gameID string) (*string, error) {
	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	row, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil || row == nil {
		return nil, err
	}
	value := row.ModFolderPath
	return &value, nil
}

// GetGames first follows importer folders that moved since the last call, including edits to an external
// launcher's config made outside this app.
func (m *Mod) GetGames(ctx context.Context) ([]GameConfig, error) {
	err := m.SyncImporterModFolders(ctx)
	m.importerSyncDiagnostic.Report(m.log, err, "Mod:syncImporterModFolders", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "Mod:syncImporterModFolders", Stage: "get-games",
	})
	return m.listGames(ctx)
}

func (m *Mod) listGames(ctx context.Context) ([]GameConfig, error) {
	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	rows, err := client.GamePaths.List(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]GameConfig, len(rows))
	for i := range rows {
		result[i] = enrichedGameConfig(rows[i])
	}
	return result, nil
}

func (m *Mod) SetGamePath(ctx context.Context, game, modFolderPath string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	m.gameMu.Lock()
	defer m.gameMu.Unlock()

	game = strings.TrimSpace(game)
	path, err := validDirectory(modFolderPath)
	if err != nil {
		return err
	}
	existing, err := client.GamePaths.GetByGame(ctx, game)
	if err != nil {
		return err
	}
	order := int64(0)
	if existing != nil {
		order = existing.Order
	}
	err = client.GamePaths.Upsert(ctx, db.GamePathRow{Game: game, ModFolderPath: path, Order: order})
	if err == nil {
		m.wuwaGamesChanged(ctx)
	}
	return err
}

// AddGame ignores modFolderPath for an XXMI importer and uses that importer's Mods folder.
func (m *Mod) AddGame(
	ctx context.Context,
	game, modFolderPath string,
	importer, linkedModFolderPath, gameInstallPath, gameExecutablePath *string,
) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	m.gameMu.Lock()
	defer m.gameMu.Unlock()

	game = strings.TrimSpace(game)
	importerKey, xxmiGame := xxmiImporterKey(importer)
	if game == "" || (!xxmiGame && strings.TrimSpace(modFolderPath) == "") {
		return errors.New("INVALID_PARAMS")
	}
	switch {
	case xxmiGame:
		modFolderPath, err = m.resolveImporterModFolder(ctx, importerKey)
	case isNTEImporter(importer):
		// The NTE setup below creates the mod folder itself.
		modFolderPath, err = configuredDirectory(modFolderPath)
	default:
		modFolderPath, err = validDirectory(modFolderPath)
	}
	if err != nil {
		return err
	}
	linkedModFolderPath, err = optionalDirectory(linkedModFolderPath)
	if err != nil {
		return err
	}
	exists, err := client.GamePaths.FindByGameOrModFolderPath(ctx, game, modFolderPath)
	if err != nil {
		return err
	}
	if exists == nil && linkedModFolderPath != nil {
		exists, err = client.GamePaths.FindByGameOrModFolderPath(ctx, game, *linkedModFolderPath)
		if err != nil {
			return err
		}
	}
	if exists != nil {
		if exists.Game == game {
			return ErrDuplicateGameName
		}
		return errors.New("DUPLICATE_MOD_FOLDER_PATH")
	}
	rollbacks := make([]func() error, 0, 2)
	var bootstrapInstall *nteBootstrapInstall
	if !isNTEImporter(importer) {
		linkedModFolderPath, gameInstallPath, gameExecutablePath = nil, nil, nil
	} else {
		if err := configureNteModFolder(modFolderPath, linkedModFolderPath); err != nil {
			return err
		}
		rollbacks = append(rollbacks, func() error {
			return cleanupNteModFolder(modFolderPath, linkedModFolderPath)
		})
		executablePath, err := m.resolveNteBootstrapExecutablePath(
			ctx,
			modFolderPath,
			linkedModFolderPath,
			cleanOptional(gameInstallPath),
		)
		if err != nil {
			m.rollbackNteDiskChanges(rollbacks)
			return err
		}
		bootstrapInstall, err = m.ensureNteBootstrapFiles(ctx, executablePath)
		if err != nil {
			m.rollbackNteDiskChanges(rollbacks)
			return err
		}
		if bootstrapInstall != nil {
			rollbacks = append(rollbacks, bootstrapInstall.Rollback)
		}
	}
	err = client.GamePaths.Insert(ctx, db.GamePathRow{
		Game: game, ModFolderPath: modFolderPath, Importer: cleanOptional(importer),
		LinkedModFolderPath: linkedModFolderPath, GameInstallPath: cleanOptional(gameInstallPath),
		GameExecutablePath: cleanOptional(gameExecutablePath),
	})
	if err != nil {
		m.rollbackNteDiskChanges(rollbacks)
		if errors.Is(err, db.ErrDuplicateGameName) {
			return ErrDuplicateGameName
		}
		return err
	}
	if bootstrapInstall != nil {
		if err := bootstrapInstall.Commit(); err != nil {
			_ = infra.ReportError(
				m.log,
				err,
				"Mod:commitNteBootstrap",
				infra.Diagnostic{
					Severity:  infra.DiagnosticError,
					Operation: "Mod:commitNteBootstrap",
					Stage:     "background",
				},
			)
		}
	}
	m.wuwaGamesChanged(ctx)
	return nil
}

func (m *Mod) RenameGame(ctx context.Context, gameID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrInvalidGameName
	}
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	m.gameMu.Lock()
	defer m.gameMu.Unlock()

	err = client.GamePaths.Rename(ctx, gameID, name)
	switch {
	case err == nil:
		m.wuwaGamesChanged(ctx)
		return nil
	case errors.Is(err, db.ErrDuplicateGameName):
		return ErrDuplicateGameName
	case errors.Is(err, db.ErrGameNotFound):
		return ErrGameNotFound
	default:
		return infra.ReportError(m.log, err, "Mod", infra.Diagnostic{
			Operation: "rename-game", Stage: "save", Fields: map[string]any{"gameId": gameID, "name": name},
		})
	}
}

func (m *Mod) UpdateGame(ctx context.Context, gameID string, updates GameUpdates) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	m.gameMu.Lock()
	defer m.gameMu.Unlock()

	importerKey, xxmiGame := xxmiImporterKey(updates.Importer)
	if gameID == "" || (!xxmiGame && strings.TrimSpace(updates.ModFolderPath) == "") {
		return fmt.Errorf("%s", "Game and modFolderPath are required")
	}
	if xxmiGame {
		updates.ModFolderPath, err = m.resolveImporterModFolder(ctx, importerKey)
	} else {
		updates.ModFolderPath, err = configuredDirectory(updates.ModFolderPath)
	}
	if err != nil {
		return err
	}
	updates.LinkedModFolderPath, err = optionalDirectory(updates.LinkedModFolderPath)
	if err != nil {
		return err
	}
	existing, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return err
	}
	if existing == nil {
		return ErrGameNotFound
	}
	duplicate, err := client.GamePaths.FindByModFolderPathOtherGame(ctx, gameID, updates.ModFolderPath)
	if err != nil {
		return err
	}
	if duplicate == nil && updates.LinkedModFolderPath != nil {
		duplicate, err = client.GamePaths.FindByModFolderPathOtherGame(ctx, gameID, *updates.LinkedModFolderPath)
		if err != nil {
			return err
		}
	}
	if duplicate != nil {
		return errors.New("DUPLICATE_MOD_FOLDER_PATH")
	}
	updatesNTE := isNTEImporter(updates.Importer)
	existingNTE := isNTEImporter(existing.Importer)
	if !updatesNTE {
		updates.LinkedModFolderPath, updates.GameInstallPath, updates.GameExecutablePath = nil, nil, nil
	}
	shouldCleanupExisting := existingNTE && (!updatesNTE || hasNtePathChanges(*existing, updates))
	rollbacks := make([]func() error, 0, 2)
	if shouldCleanupExisting {
		if err := cleanupNteModFolder(existing.ModFolderPath, existing.LinkedModFolderPath); err != nil {
			return err
		}
		rollbacks = append(rollbacks, func() error {
			return configureNteModFolder(existing.ModFolderPath, existing.LinkedModFolderPath)
		})
	}
	if updatesNTE {
		if err := configureNteModFolder(updates.ModFolderPath, updates.LinkedModFolderPath); err != nil {
			m.rollbackNteDiskChanges(rollbacks)
			return err
		}
		rollbacks = append(rollbacks, func() error {
			return cleanupNteModFolder(updates.ModFolderPath, updates.LinkedModFolderPath)
		})
	}
	err = client.GamePaths.Update(ctx, gameID, db.GamePathUpdates{
		ModFolderPath: updates.ModFolderPath, Importer: cleanOptional(updates.Importer),
		LinkedModFolderPath: updates.LinkedModFolderPath, GameInstallPath: cleanOptional(updates.GameInstallPath),
		GameExecutablePath: cleanOptional(updates.GameExecutablePath),
	})
	if err != nil {
		m.rollbackNteDiskChanges(rollbacks)
	} else {
		m.wuwaGamesChanged(ctx)
	}
	return err
}

func (m *Mod) RemoveGame(ctx context.Context, gameID string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	m.gameMu.Lock()
	defer m.gameMu.Unlock()

	existing, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return err
	}
	if existing != nil && isNTEImporter(existing.Importer) {
		if err := cleanupNteModFolder(existing.ModFolderPath, existing.LinkedModFolderPath); err != nil {
			return err
		}
	}
	if err := client.GamePaths.Delete(ctx, gameID); err != nil {
		return err
	}

	// The game is already removed, so a preference left behind is only logged.
	m.wuwaGamesChanged(ctx)
	if err := m.forgetGamePreferences(ctx, client, gameID); err != nil {
		_ = infra.ReportError(m.log, err, "Mod", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "remove-game", Stage: "forget-preferences",
			Fields: map[string]any{"gameId": gameID},
		})
	}
	return nil
}

func (m *Mod) forgetGamePreferences(ctx context.Context, client *db.Client, gameID string) error {
	last, err := m.settingValue(ctx, lastGameSettingKey)
	if err != nil {
		return err
	}
	if last != nil && *last == gameID {
		if err := client.Settings.Upsert(ctx, lastGameSettingKey, lo.ToPtr("")); err != nil {
			return err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	groups, err := m.loadManualSubGroups(ctx)
	if err != nil {
		return err
	}
	if _, ok := groups[gameID]; !ok {
		return nil
	}
	delete(groups, gameID)
	return m.saveManualSubGroups(ctx, groups)
}

// SyncImporterModFolders points every XXMI game at its importer's current Mods folder. A game whose importer
// is not enabled keeps its last folder, and one whose folder another game already uses is left alone. A game
// without an importer whose folder is an importer's Mods folder takes that importer, unless another game has it.
func (m *Mod) SyncImporterModFolders(ctx context.Context) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	rows, err := client.GamePaths.List(ctx)
	if err != nil {
		return err
	}

	var importers []xxmi.EnabledImporter
	var loadErr error
	loaded := false
	load := func() error {
		if !loaded {
			importers, loadErr = m.enabledImporters(ctx)
			loaded = true
		}
		return loadErr
	}
	used := map[string]struct{}{}
	for _, row := range rows {
		if importer := cleanOptional(row.Importer); importer != nil {
			used[strings.ToUpper(*importer)] = struct{}{}
		}
	}

	changed, conflicts := []db.GamePathRow{}, []string{}
	for _, row := range rows {
		if cleanOptional(row.Importer) == nil {
			// Adoption is a convenience, so importers that cannot be read only fail the sync for XXMI games.
			if m.xxmi == nil || load() != nil {
				continue
			}
			key, ok := importerOwningModFolder(importers, row.ModFolderPath)
			if _, taken := used[strings.ToUpper(key)]; !ok || taken {
				continue
			}
			adopted, err := client.GamePaths.AdoptImporter(ctx, row.ID, row.ModFolderPath, key)
			if err != nil {
				return err
			}
			if adopted {
				used[strings.ToUpper(key)] = struct{}{}
				changed = append(changed, row)
			}
			continue
		}
		key, ok := xxmiImporterKey(row.Importer)
		if !ok {
			continue
		}
		if err := load(); err != nil {
			return err
		}
		folder, ok := importerModFolder(importers, key)
		if !ok || platform.SamePathFold(folder, row.ModFolderPath) {
			continue
		}
		duplicate, err := client.GamePaths.FindByModFolderPathOtherGame(ctx, row.ID, folder)
		if err != nil {
			return err
		}
		if duplicate != nil {
			conflicts = append(conflicts, row.Game)
			continue
		}
		// A game edited since the listing keeps that edit; the next sync follows its new importer if any.
		moved, err := client.GamePaths.MoveModFolderPath(ctx, row.ID, row.Importer, row.ModFolderPath, folder)
		if err != nil {
			return err
		}
		if moved {
			changed = append(changed, row)
		}
	}

	if len(changed) > 0 {
		m.wuwaGamesChanged(ctx)
		names := make([]string, len(changed))
		for i, row := range changed {
			m.invalidateClassifiedFolders(row.ID)
			names[i] = row.Game
		}
		m.InvalidateLibraries()
		m.log.Info(map[string]any{"games": names}, "Mod:syncImporterModFolders")
	}
	if len(conflicts) > 0 {
		return infra.AnnotateError(errors.New("DUPLICATE_MOD_FOLDER_PATH"), infra.Diagnostic{
			Fields: map[string]any{"games": conflicts},
		})
	}
	return nil
}

// InvalidateImporterGames makes the next listing of every XXMI game search its folders again. An importer change,
// such as a relinked Mods folder, can replace what the folder holds while its path stays the same.
func (m *Mod) InvalidateImporterGames(ctx context.Context) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	rows, err := client.GamePaths.List(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if _, ok := xxmiImporterKey(row.Importer); ok {
			m.invalidateClassifiedFolders(row.ID)
		}
	}
	return nil
}

func (m *Mod) enabledImporters(ctx context.Context) ([]xxmi.EnabledImporter, error) {
	if m.xxmi == nil {
		return nil, errors.New("XXMI importer source is not configured")
	}
	return m.xxmi.GetEnabledImporters(ctx)
}

// resolveImporterModFolder returns the Mods folder the importer loads, creating it as a launch would.
func (m *Mod) resolveImporterModFolder(ctx context.Context, key string) (string, error) {
	importers, err := m.enabledImporters(ctx)
	if err != nil {
		return "", err
	}
	folder, ok := importerModFolder(importers, key)
	if !ok {
		return "", errors.New("IMPORTER_NOT_AVAILABLE")
	}
	info, err := os.Stat(filepath.Dir(folder))
	if err != nil || !info.IsDir() {
		return "", infra.WithCause(errors.New("IMPORTER_NOT_AVAILABLE"), err)
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	return folder, nil
}

func importerModFolder(importers []xxmi.EnabledImporter, key string) (string, bool) {
	for _, importer := range importers {
		if strings.EqualFold(importer.Key, key) && strings.TrimSpace(importer.ImporterFolder) != "" {
			return filepath.Join(filepath.Clean(importer.ImporterFolder), "Mods"), true
		}
	}
	return "", false
}

// importerOwningModFolder returns the importer whose Mods folder is folder itself, also when either path is a
// junction to the other. A folder inside a Mods folder is not adopted: the sync would move it to the Mods folder.
func importerOwningModFolder(importers []xxmi.EnabledImporter, folder string) (string, bool) {
	physical := finalPathOr(folder)
	for _, importer := range importers {
		mods, ok := importerModFolder(importers, importer.Key)
		if ok && (platform.SamePathFold(mods, folder) || platform.SamePathFold(finalPathOr(mods), physical)) {
			return importer.Key, true
		}
	}
	return "", false
}

func finalPathOr(path string) string {
	if resolved, err := platform.FinalPath(path); err == nil {
		return resolved
	}
	return path
}

// xxmiImporterKey returns the importer whose Mods folder is the game's mod folder. NTE and games without an
// importer keep the folder they were given.
func xxmiImporterKey(importer *string) (string, bool) {
	if importer == nil || isNTEImporter(importer) {
		return "", false
	}
	key := strings.TrimSpace(*importer)
	return key, key != ""
}

func (m *Mod) rollbackNteDiskChanges(rollbacks []func() error) {
	for index := len(rollbacks) - 1; index >= 0; index-- {
		if err := rollbacks[index](); err != nil {
			_ = infra.ReportError(
				m.log,
				err,
				"Mod:rollbackNteDiskChanges",
				infra.Diagnostic{
					Severity:  infra.DiagnosticError,
					Operation: "Mod:rollbackNteDiskChanges",
					Stage:     "background",
				},
			)
		}
	}
}

func (m *Mod) ReorderGames(ctx context.Context, gameIDs []string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	m.gameMu.Lock()
	defer m.gameMu.Unlock()

	rows, err := client.GamePaths.List(ctx)
	if err != nil {
		return err
	}
	if len(rows) != len(gameIDs) {
		return errors.New("INVALID_GAME_ORDER")
	}
	want := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		want[row.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(gameIDs))
	for _, gameID := range gameIDs {
		if _, ok := want[gameID]; !ok {
			return errors.New("INVALID_GAME_ORDER")
		}
		if _, ok := seen[gameID]; ok {
			return errors.New("INVALID_GAME_ORDER")
		}
		seen[gameID] = struct{}{}
	}
	return client.GamePaths.Reorder(ctx, gameIDs)
}

func (m *Mod) SetNteLauncherPath(ctx context.Context, gameID, launcherPath string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	launcherPath, err = validFile(launcherPath)
	if err != nil {
		return infra.WithCause(errors.New("INVALID_LAUNCHER_PATH"), err)
	}
	row, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return err
	}
	if row == nil {
		return ErrGameNotFound
	}
	return client.GamePaths.SetNteLauncherPath(ctx, gameID, launcherPath)
}

func (m *Mod) StartNteLauncher(ctx context.Context, gameID string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	row, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return err
	}
	if row == nil || row.NteLauncherPath == nil {
		return errors.New("NTE_LAUNCHER_PATH_NOT_SET")
	}
	path, err := validFile(*row.NteLauncherPath)
	if err != nil {
		return infra.WithCause(errors.New("NTE_LAUNCHER_PATH_NOT_FOUND"), err)
	}
	return startDetached(path)
}

func (m *Mod) GetCharacters(
	ctx context.Context,
	gameID string,
	searchModPreview *bool,
) ([]FolderGroup, error) {
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(m.log, "Mod", "GetCharacters")

	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	row, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrGameNotFound
	}
	if row.ModFolderPath == "" {
		return nil, fmt.Errorf("no mod folder path set for %s", row.Game)
	}
	search, err := m.resolvePreviewSetting(ctx, searchModPreview)
	if err != nil {
		return nil, err
	}
	listing := m.newGroupListing(ctx, client, gameConfig(*row), search, diagnostics.Add)
	groups := m.listSubGroups(listing, row.ModFolderPath, nil, diagnostics.Add)
	// An empty listing may be a mod folder that could not be read, which must not forget every indexed folder.
	return m.loadClassifiedSubGroups(listing, groups, len(groups) > 0, diagnostics.Add), nil
}

func (m *Mod) GetSubGroups(
	ctx context.Context,
	folderPath string,
	searchModPreview *bool,
) ([]FolderGroup, error) {
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(m.log, "Mod", "GetSubGroups")

	search, err := m.resolvePreviewSetting(ctx, searchModPreview)
	if err != nil {
		return nil, err
	}
	game, err := m.ownedPath(ctx, folderPath)
	if err != nil {
		return nil, err
	}
	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	listing := m.newGroupListing(ctx, client, *game, search, diagnostics.Add)
	return m.listSubGroups(listing, folderPath, nil, diagnostics.Add), nil
}

// groupListing holds the per-game lookups shared by every folder listed within one request.
type groupListing struct {
	game       GameConfig
	search     bool
	manual     manualSubGroups
	classified bool
}

func (m *Mod) newGroupListing(
	ctx context.Context,
	client *db.Client,
	game GameConfig,
	search bool,
	reports ...func(error),
) groupListing {
	listing := groupListing{game: game, search: search}
	classifications, err := client.ModClassifications.ListByGame(ctx, game.ID)
	if err != nil {
		reportScanFailure(fmt.Errorf("list classifications for %s: %w", game.Game, err), reports)
	}
	listing.classified = len(classifications) > 0

	if !isNTEImporter(game.Importer) {
		manual, err := m.loadManualSubGroups(ctx)
		m.logShaderError(err, "manual-subgroups:read")
		listing.manual = manual
	}
	return listing
}

// listSubGroups lists the folders directly inside folderPath, which may be the game's mod root.
// A non-nil keep limits the listing to the folder names it accepts.
func (m *Mod) listSubGroups(
	listing groupListing,
	folderPath string,
	keep func(name string) bool,
	reports ...func(error),
) []FolderGroup {
	game := listing.game
	var groups []FolderGroup
	if isNTEImporter(game.Importer) {
		groups = nteListGroupsWhere(nteRootsFor(game), folderPath, listing.search, keep, reports...)
	} else {
		relative := gameRelativePath(game.ModFolderPath, folderPath)
		if relative == "." {
			relative = ""
		}
		groups = decorateGroups(
			game, listing.manual, relative, listGroupsWhere(folderPath, listing.search, keep, reports...),
		)
	}
	if !listing.classified {
		return groups
	}

	groups = attachClassifications(groups, reports...)
	for _, group := range groups {
		if len(group.Classifications) > 0 {
			m.rememberClassifiedFolder(game, group.Path)
		}
	}
	return groups
}

func (m *Mod) GetMods(ctx context.Context, groupPath string) (FolderGroup, error) {
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(m.log, "Mod", "GetMods")

	game, err := m.ownedPath(ctx, groupPath)
	if err != nil {
		return FolderGroup{}, err
	}
	if isNTEImporter(game.Importer) {
		search, settingErr := m.resolvePreviewSetting(ctx, nil)
		if settingErr != nil {
			return FolderGroup{}, settingErr
		}
		return nteScanGroup(nteRootsFor(*game), groupPath, search, diagnostics.Add), nil
	}
	group := m.filterManualMods(ctx, *game, groupPath, scanGroup(groupPath, diagnostics.Add))
	m.attachDependencies(ctx, *game, &group, diagnostics.Add)
	return group, nil
}

// GetModsWithPreview is GetMods with the group's own preview, which the renderer reads from the group
// listing instead.
func (m *Mod) GetModsWithPreview(ctx context.Context, groupPath string) (FolderGroup, error) {
	group, err := m.GetMods(ctx, groupPath)
	if err != nil || group.Preview != nil {
		return group, err
	}
	release := holdScanDisk(group.Path)
	defer release()
	report := func(err error) {
		m.logActionError(err, "Mod:GetModsWithPreview:"+group.Path)
	}
	group.Preview = findScannerGroupPreview(group.Path, previewSearchDepth, report)
	group.PreviewVersion = previewFileVersion(group.Preview, report)
	return group, nil
}

func (m *Mod) GetModsLight(ctx context.Context, groupPath string) (FolderGroup, error) {
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(m.log, "Mod", "GetModsLight")

	game, err := m.ownedPath(ctx, groupPath)
	if err != nil {
		return FolderGroup{}, err
	}
	if isNTEImporter(game.Importer) {
		search, settingErr := m.resolvePreviewSetting(ctx, nil)
		if settingErr != nil {
			return FolderGroup{}, settingErr
		}
		return nteScanGroupLight(nteRootsFor(*game), groupPath, search, diagnostics.Add), nil
	}
	group := scanGroupLight(groupPath, diagnostics.Add)
	return m.filterManualMods(ctx, *game, groupPath, group), nil
}

func (m *Mod) GetLastGame(ctx context.Context) (*string, error) {
	return m.settingValue(ctx, lastGameSettingKey)
}

func (m *Mod) SetLastGame(ctx context.Context, gameID string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	if gameID != "" {
		row, err := client.GamePaths.GetByID(ctx, gameID)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrGameNotFound
		}
	}
	return client.Settings.Upsert(ctx, lastGameSettingKey, &gameID)
}

func (m *Mod) storedExpandedGroups(ctx context.Context) ([]string, error) {
	value, err := m.settingValue(ctx, expandedGroupsSettingKey)
	if err != nil || value == nil {
		return []string{}, err
	}
	return decodeStringSlice(*value), nil
}

func (m *Mod) GetExpandedGroups(ctx context.Context) ([]string, error) {
	paths, err := m.storedExpandedGroups(ctx)
	if err != nil || len(paths) == 0 {
		return paths, err
	}
	games, err := m.listGames(ctx)
	if err != nil {
		return nil, err
	}
	return managedExpandedGroups(m.managedRoots(games), paths), nil
}

// managedExpandedGroups rewrites each stored folder into the spelling of the root that holds it, since the
// renderer matches them against listed paths, and drops folders no root holds any longer. A folder can be
// stored under another spelling when a root was later replaced by a junction to the same location.
func managedExpandedGroups(roots []managedRoot, paths []string) []string {
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		if lo.SomeBy(roots, func(root managedRoot) bool { return pathWithin(root.path, path) }) {
			result = append(result, path)
			continue
		}
		resolved, err := resolveForCompare(path, nil)
		if err != nil {
			continue
		}
		if root, relative, ok := owningRoot(roots, resolved); ok {
			result = append(result, filepath.Join(root.path, relative))
		}
	}
	return lo.Uniq(result)
}

const EventExpandedGroupsChanged = "mod:expanded-groups-changed"

func (m *Mod) SetGroupExpanded(ctx context.Context, path string, expanded bool) error {
	return m.updateExpandedGroups(ctx, path, func(paths []string) []string {
		paths = slices.DeleteFunc(paths, func(saved string) bool { return platform.SamePathFold(saved, path) })
		if expanded {
			paths = append(paths, path)
		}
		return paths
	})
}

func (m *Mod) MoveExpandedGroups(ctx context.Context, oldPath, newPath string) error {
	return m.updateExpandedGroups(ctx, newPath, func(paths []string) []string {
		for i, path := range paths {
			if platform.SameOrChildPath(oldPath, path) {
				if rel, err := filepath.Rel(oldPath, path); err == nil {
					paths[i] = filepath.Join(newPath, rel)
				}
			}
		}
		return paths
	})
}

func (m *Mod) updateExpandedGroups(ctx context.Context, path string, change func([]string) []string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}

	err = func() error {
		m.expandedGroupsMu.Lock()
		defer m.expandedGroupsMu.Unlock()

		current, err := m.GetExpandedGroups(ctx)
		if err != nil {
			return err
		}
		next := change(slices.Clone(current))
		if slices.Equal(current, next) {
			return nil
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		saved := string(raw)
		return client.Settings.Upsert(ctx, expandedGroupsSettingKey, &saved)
	}()
	if err == nil {
		m.wuwaFolderChanged(path)
		m.emitEvent(EventExpandedGroupsChanged)
	}
	return err
}

// nameCompare orders names shown to the user under the name sort policy setting, or the default policy when the
// setting cannot be read.
func (m *Mod) nameCompare(ctx context.Context) func(a, b string) int {
	ignoreSpacing := true
	if m.settings != nil {
		if value, err := m.settings.NameSortIgnoresSpacing(ctx); err == nil {
			ignoreSpacing = value
		} else if !infra.IsCancellationError(err) {
			_ = infra.ReportError(
				m.log,
				err,
				"Mod",
				infra.Diagnostic{Operation: "mod.name-sort", Stage: "read-setting"},
			)
		}
	}
	return platform.NewNameCompare(ignoreSpacing)
}

func (m *Mod) settingValue(ctx context.Context, key string) (*string, error) {
	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	row, err := client.Settings.Get(ctx, key)
	if err != nil || row == nil {
		return nil, err
	}
	return row.Value, nil
}

func (m *Mod) resolvePreviewSetting(ctx context.Context, override *bool) (bool, error) {
	if override != nil {
		return *override, nil
	}
	if m.settings == nil {
		return false, nil
	}
	return m.settings.GetSearchModPreview(ctx)
}

func (m *Mod) ownedPath(ctx context.Context, target string) (*GameConfig, error) {
	game, _, err := m.ownedTarget(ctx, target)
	return game, err
}

// GameForModPath resolves the registered game that owns path, including linked mod folders.
func (m *Mod) GameForModPath(ctx context.Context, path string) (*GameConfig, error) {
	game, err := m.ownedPath(ctx, path)
	if errors.Is(err, errOutsideManagedRoot) {
		return nil, nil
	}
	return game, err
}

// ownedTarget is ownedPath that also returns target in the spelling of the root that holds it. A target matched
// only by physical location is rewritten below the configured root, because download reservations, ShaderFixes
// ownership and listings all compare paths in that spelling; any other target is returned as given.
func (m *Mod) ownedTarget(ctx context.Context, target string) (*GameConfig, string, error) {
	owned, err := m.ownedRoot(ctx, target)
	if err != nil {
		return nil, "", err
	}
	if pathWithin(owned.root.resolved, owned.resolved) {
		return owned.game, strings.TrimSpace(target), nil
	}
	return owned.game, filepath.Join(owned.root.path, owned.relative), nil
}

type ownedLocation struct {
	game *GameConfig
	root managedRoot
	// resolved is the target as resolveForCompare returns it.
	resolved string
	relative string
}

var errOutsideManagedRoot = errors.New("MOD_PATH_OUTSIDE_MANAGED_ROOT")

// ownedRoot finds the game and mod folder root that hold target.
func (m *Mod) ownedRoot(ctx context.Context, target string) (ownedLocation, error) {
	input := strings.TrimSpace(target)
	target, err := resolveForCompare(input, m.reportUnresolvedPath)
	if err != nil {
		return ownedLocation{}, err
	}
	games, err := m.listGames(ctx)
	if err != nil {
		return ownedLocation{}, err
	}
	roots := m.managedRoots(games)
	root, relative, ok := owningRoot(roots, target)
	if !ok {
		fields := map[string]any{
			"inputPath": input, "resolvedPath": target,
			"managedRoots": lo.Map(roots, func(root managedRoot, _ int) string { return root.resolved }),
		}
		if physical, physicalErr := platform.PhysicalPath(target); physicalErr == nil {
			fields["physicalPath"] = physical
		}
		return ownedLocation{}, infra.AnnotateError(errOutsideManagedRoot, infra.Diagnostic{
			Operation: "resolve-owned-path", Stage: "match-root", Fields: fields,
		})
	}
	game := games[root.game]
	return ownedLocation{game: &game, root: root, resolved: target, relative: relative}, nil
}

type managedRoot struct {
	game int
	// path is the root as configured, which is the spelling listings return.
	path     string
	resolved string
}

// managedRoots returns every game's mod folders that resolveForCompare can resolve.
func (m *Mod) managedRoots(games []GameConfig) []managedRoot {
	var roots []managedRoot
	for i := range games {
		paths := []string{games[i].ModFolderPath}
		if games[i].LinkedModFolderPath != nil {
			paths = append(paths, *games[i].LinkedModFolderPath)
		}
		for _, path := range paths {
			if resolved, err := resolveForCompare(path, m.reportUnresolvedPath); err == nil {
				roots = append(roots, managedRoot{game: i, path: path, resolved: resolved})
			}
		}
	}
	return roots
}

// owningRoot returns the deepest root holding target, a resolveForCompare result, and target relative
// to it. Resolved paths keep junctions in place, so a target spelled through the physical location of a
// junctioned root, or through another junction to it, matches only by physical location. Symbolic links
// are already followed in target, so the physical match cannot reach through one out of the root.
func owningRoot(roots []managedRoot, target string) (managedRoot, string, bool) {
	best, bestRelative, bestLength := -1, "", 0
	for i, root := range roots {
		if !pathWithin(root.resolved, target) || len(root.resolved) <= bestLength {
			continue
		}
		if relative, err := filepath.Rel(root.resolved, target); err == nil {
			best, bestRelative, bestLength = i, relative, len(root.resolved)
		}
	}
	if best >= 0 {
		return roots[best], bestRelative, true
	}

	for i, root := range roots {
		physicalRoot, err := platform.PhysicalPath(root.resolved)
		if err != nil || len(physicalRoot) <= bestLength {
			continue
		}
		if relative, ok := physicalRelativePath(physicalRoot, target); ok {
			best, bestRelative, bestLength = i, relative, len(physicalRoot)
		}
	}
	if best < 0 {
		return managedRoot{}, "", false
	}
	return roots[best], bestRelative, true
}

// physicalRelativePath returns target relative to physicalRoot when target physically lies below it.
// The topmost ancestor that lies below the root is the one mapped, and every name below it is kept, so a junction
// below the root, whether a mod installed as one or an alias to another folder in the root, keeps its place in the
// root as it does in a lexical comparison.
func physicalRelativePath(physicalRoot, target string) (string, bool) {
	mapped, found := "", false
	var suffix []string
	for current := filepath.Clean(target); ; current = filepath.Dir(current) {
		if physical, err := platform.FinalPath(current); err == nil {
			relative, relErr := filepath.Rel(physicalRoot, physical)
			if relErr == nil && !escapesRoot(filepath.ToSlash(relative)) {
				mapped, found = filepath.Join(append([]string{relative}, suffix...)...), true
			}
		}
		if filepath.Dir(current) == current {
			return mapped, found
		}
		suffix = append([]string{filepath.Base(current)}, suffix...)
	}
}

// escapesRoot reports whether a slash-separated path relative to a root leaves it.
func escapesRoot(relative string) bool {
	return relative == ".." || strings.HasPrefix(relative, "../")
}

// reportUnresolvedPath records why an existing folder fell back to the parent walk.
// The throttle keys on the path field, so it carries the volume: one record per
// drive instead of one per folder the user opens.
func (m *Mod) reportUnresolvedPath(path string, err error) {
	volume := filepath.VolumeName(path) + `\`
	m.pathDiagnostic.Report(m.log, err, "Mod", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "resolve-owned-path", Stage: "eval-symlinks",
		ThrottleSubject: volume,
		Fields:          map[string]any{"path": volume, "inputPath": path},
	})
}

// resolveForCompare calls onUnresolved, when set, for the deepest existing entry
// whose physical path could not be read.
func resolveForCompare(target string, onUnresolved func(path string, err error)) (string, error) {
	// Follow Electron merge/validate resolveForCompare: cycle detection, readlink
	// for dangling links, then parent walk. EvalSymlinks alone rejects in-tree
	// dangling aliases that Electron still treats as owned.
	seen := map[string]struct{}{}
	var resolve func(string) (string, error)
	resolve = func(currentPath string) (string, error) {
		resolved, err := filepath.Abs(currentPath)
		if err != nil {
			return "", err
		}
		seenKey := strings.ToLower(filepath.Clean(resolved))
		if _, exists := seen[seenKey]; exists {
			return "", errors.New("MOD_PATH_OUTSIDE_MANAGED_ROOT")
		}
		seen[seenKey] = struct{}{}

		info, err := os.Lstat(resolved)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				linkTarget, readErr := os.Readlink(resolved)
				if readErr != nil {
					return "", readErr
				}
				next := linkTarget
				if !filepath.IsAbs(next) {
					next = filepath.Join(filepath.Dir(resolved), linkTarget)
				}
				return resolve(next)
			}
			realPath, evalErr := filepath.EvalSymlinks(resolved)
			if evalErr == nil {
				return filepath.Clean(realPath), nil
			}
			if onUnresolved != nil {
				onUnresolved(resolved, evalErr)
				onUnresolved = nil
			}
		} else if !os.IsNotExist(err) {
			return "", err
		}

		// EvalSymlinks normalizes names with FindFirstFile, which some volumes
		// refuse for a folder that exists. The parent walk still follows every
		// symbolic link above this entry, so the entry is not rejected for that
		// alone. Junctions stay in place, as they do when EvalSymlinks succeeds.
		parent := filepath.Dir(resolved)
		if parent == resolved {
			return filepath.Clean(resolved), nil
		}
		parentResolved, parentErr := resolve(parent)
		if parentErr != nil {
			return "", parentErr
		}
		return filepath.Join(parentResolved, filepath.Base(resolved)), nil
	}
	return resolve(target)
}

func validDirectory(input string) (string, error) {
	path, err := filepath.Abs(strings.TrimSpace(input))
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", infra.WithCause(errors.New("INVALID_MOD_FOLDER_PATH"), err)
	}
	return filepath.Clean(path), nil
}

func configuredDirectory(input string) (string, error) {
	path, err := filepath.Abs(strings.TrimSpace(input))
	if err != nil {
		return "", err
	}
	return filepath.Clean(path), nil
}

func optionalDirectory(input *string) (*string, error) {
	input = cleanOptional(input)
	if input == nil {
		return nil, nil
	}
	value, err := configuredDirectory(*input)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func validFile(input string) (string, error) {
	path, err := filepath.Abs(strings.TrimSpace(input))
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", infra.WithCause(errors.New("INVALID_FILE_PATH"), err)
	}
	return filepath.Clean(path), nil
}

func cleanOptional(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func isNTEImporter(importer *string) bool {
	return importer != nil && strings.Contains(strings.ToLower(*importer), "nte")
}

func decodeStringSlice(value string) []string {
	var paths []string
	if err := json.Unmarshal([]byte(value), &paths); err != nil {
		return []string{}
	}
	return paths
}

func pathWithin(root, target string) bool {
	return platform.SameOrChildPath(root, target)
}

func isDisabled(name string) bool { return modname.IsDisabled(name) }

func stripDisabled(name string) string { return modname.StripDisabled(name) }

func stableID(groupPath, modPath string) string {
	rel, err := filepath.Rel(groupPath, modPath)
	if err != nil {
		rel = modPath
	}
	parts := strings.FieldsFunc(filepath.ToSlash(rel), func(r rune) bool { return r == '/' })
	sum := sha256.Sum256([]byte(strings.ToLower(modname.StripDisabledPath(strings.Join(parts, "/")))))
	return hex.EncodeToString(sum[:])
}

func fileMtimeMS(info fs.FileInfo) float64 {
	return float64(info.ModTime().UnixNano()) / float64(time.Millisecond)
}

func (m *Mod) shaderImporters() []shaderImporter {
	if m.xxmi == nil {
		return nil
	}
	importers, err := m.xxmi.GetEnabledImporters(context.Background())
	if err != nil {
		m.logShaderError(err, "Mod:getEnabledImporters")
		return nil
	}
	out := make([]shaderImporter, len(importers))
	for i, importer := range importers {
		out[i] = shaderImporter{Key: importer.Key, ImporterFolder: importer.ImporterFolder}
	}
	return out
}

func (m *Mod) shaderGames() []shaderGame {
	if m.client == nil {
		return nil
	}
	games, err := m.listGames(context.Background())
	if err != nil {
		m.logShaderError(err, "Mod:getShaderFixesManifestSearchRoots:games")
		return nil
	}
	out := make([]shaderGame, len(games))
	for i, game := range games {
		importer := ""
		if game.Importer != nil {
			importer = *game.Importer
		}
		out[i] = shaderGame{Game: game.Game, ModFolderPath: game.ModFolderPath, Importer: importer}
	}
	return out
}

func (m *Mod) logShaderError(err error, where string) {
	_ = infra.ReportError(m.log, err, "Mod", infra.Diagnostic{
		Severity: infra.DiagnosticError, Operation: where, Stage: "shader-fix",
	})
}

func (m *Mod) HasSingleTopLevelDirectory(ctx context.Context, archivePath string) (bool, error) {
	return m.archive.HasSingleTopLevelDirectory(ctx, archivePath)
}

func (m *Mod) SelectFolder(ctx context.Context, game string) (*string, error) {
	path, err := m.pickDirectory("Select "+game+" Mod Folder", "mod-game-folder")
	if err != nil || path == nil {
		return path, err
	}
	if err := m.SetGamePath(ctx, game, *path); err != nil {
		return nil, err
	}
	return path, nil
}

func (m *Mod) PickFolder() (*string, error) {
	return m.pickDirectory("", "mod-game-folder")
}

func (m *Mod) PickExecutable() (*string, error) {
	result, err := m.dialog.ShowOpenDialog(platform.OpenDialogOptions{
		Properties: []string{"openFile"},
		Filters:    []platform.FileFilter{{Name: "Launcher", Extensions: []string{"exe"}}},
		Role:       "mod-launcher",
	})
	if err != nil {
		return nil, err
	}
	if result.Canceled || len(result.FilePaths) == 0 {
		return nil, nil
	}
	path := result.FilePaths[0]
	return &path, nil
}

func (m *Mod) pickDirectory(title, role string) (*string, error) {
	result, err := m.dialog.ShowOpenDialog(platform.OpenDialogOptions{
		Title:      title,
		Properties: []string{"openDirectory"},
		Role:       role,
	})
	if err != nil {
		return nil, err
	}
	if result.Canceled || len(result.FilePaths) == 0 {
		return nil, nil
	}
	path := result.FilePaths[0]
	return &path, nil
}
