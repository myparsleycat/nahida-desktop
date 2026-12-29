package setting

// Public keys are the contract with internal/ui and with values stored by earlier releases.
// Storage keys follow a single convention, {scope}_{snake_case}, derived from the
// public key. Electron keys and storage keys of moved settings are migrated during initialization.

const (
	KeyGeneralRunOnStartup                       = "general.runOnStartup"
	KeyGeneralLanguage                           = "general.language"
	KeyGeneralAutoUpdateMode                     = "general.autoUpdateMode"
	KeyGeneralIncludePrerelease                  = "general.includePrerelease"
	KeyGeneralRunInBackground                    = "general.runInBackground"
	KeyGeneralDefaultStartPage                   = "general.defaultStartPage"
	KeyGeneralLogLevel                           = "general.logLevel"
	KeyGeneralMoveTransferPageWhenStartTransfer  = "general.moveTransferPageWhenStartTransfer"
	KeyGeneralPowerSaveBlockInTransfer           = "general.powerSaveBlockInTransfer"
	KeyGeneralBisectPreserveD3dx                 = "general.bisectPreserveD3dx"
	KeyGeneralTitlebarActivityBadgeClickNavigate = "general.titlebarActivityBadgeClickNavigate"
	KeyGeneralElevatedHelperEnabled              = "general.elevatedHelperEnabled"
	KeyGeneralTheme                              = "general.theme"
	KeyGeneralWindowBackdrop                     = "general.windowBackdrop"
	KeyGeneralBackdropBlur                       = "general.backdropBlur"
	KeyGeneralNameSortPolicy                     = "general.nameSortPolicy"
	KeyGeneralImageCacheSizeMib                  = "general.imageCacheSizeMib"
	KeyGeneralUIScale                            = "general.uiScale"
	KeyGeneralGameOverlayModManager              = "general.gameOverlayModManager"
	KeyGeneralGameOverlayHotkey                  = "general.gameOverlayHotkey"
	KeyGeneralGameOverlayReloadOnClose           = "general.gameOverlayReloadOnClose"
	KeyGeneralGameOverlayNotices                 = "general.gameOverlayNotices"
	KeyGeneralGameOverlayToggleChangeNotices     = "general.gameOverlayToggleChangeNotices"
	KeyGeneralGameOverlayPanelX                  = "general.gameOverlayPanelX"
	KeyGeneralGameOverlayPanelY                  = "general.gameOverlayPanelY"
	KeyGeneralGameOverlayPanelWidth              = "general.gameOverlayPanelWidth"
	KeyGeneralGameOverlayPanelHeight             = "general.gameOverlayPanelHeight"
	KeyGeneralGameOverlayModView                 = "general.gameOverlayModView"

	KeyModArchiveExtractPathMode           = "mod.archiveExtractPathMode"
	KeyModDeleteArchiveAfterExtract        = "mod.deleteArchiveAfterExtract"
	KeyModMoveFolderInsteadOfCopy          = "mod.moveFolderInsteadOfCopy"
	KeyModSearchModPreview                 = "mod.searchModPreview"
	KeyModAutoResolveDownloadTarget        = "mod.autoResolveDownloadTarget"
	KeyModAutoResolveDownloadTargetSources = "mod.autoResolveDownloadTargetSources"
	KeyModCopyShaderFixesOnEnable          = "mod.copyShaderFixesOnEnable"
	KeyModSidebarLayout                    = "mod.sidebarLayout"
	KeyModSidebarSearchParents             = "mod.sidebarSearchParents"
	KeyModSidebarStickyParents             = "mod.sidebarStickyParents"
	KeyModCharacterSidebarWidth            = "mod.characterSidebarWidth"
	KeyModGridLayoutMode                   = "mod.gridLayoutMode"
	KeyModGridModelPreview                 = "mod.gridModelPreview"
	KeyModGridResponsiveBaseWidth          = "mod.gridResponsiveBaseWidth"
	KeyModGridFixedCardWidth               = "mod.gridFixedCardWidth"
	KeyModGridFixedColumnCount             = "mod.gridFixedColumnCount"
	KeyModDisabledPrefixStyle              = "mod.disabledPrefixStyle"
	KeyModReturnToGamebananaAfterDownload  = "mod.returnToGamebananaAfterDownload"
	KeyModAutoInspectFix                   = "mod.autoInspectFix"
	KeyModCompressionMethod                = "mod.compressionMethod"
	KeyModCompressionThresholdMib          = "mod.compressionThresholdMib"
	KeyModCompressionEnabled               = "mod.compressionEnabled"
	KeyModTogglePresetStore                = "mod.togglePresetStore"

	KeyToolsTouchProfileLlmProtocol     = "tools.touchProfileLlmProtocol"
	KeyToolsTouchProfileLlmEndpoint     = "tools.touchProfileLlmEndpoint"
	KeyToolsTouchProfileLlmModel        = "tools.touchProfileLlmModel"
	KeyToolsTouchProfileLlmReasoning    = "tools.touchProfileLlmReasoning"
	KeyToolsWallpaperQuality            = "tools.wallpaperQuality"
	KeyToolsWuwaFixerUpdateNotification = "tools.wuwaFixerUpdateNotification"
	KeyToolsWuwaFixerModNotification    = "tools.wuwaFixerModNotification"
	KeyToolsWuwaFixerDHashNotification  = "tools.wuwaFixerDHashNotification"

	KeyTransferDownloadConcurrency         = "transfer.downloadConcurrency"
	KeyTransferDownloadBandwidthLimitMibps = "transfer.downloadBandwidthLimitMibps"
	KeyTransferUploadConcurrency           = "transfer.uploadConcurrency"

	KeyDriveAutoTryPasswords = "drive.autoTryPasswords"
	KeyDrivePasswordList     = "drive.passwordList"

	KeyBackupEnabled       = "backup.enabled"
	KeyBackupInterval      = "backup.interval"
	KeyBackupOnStartup     = "backup.onStartup"
	KeyBackupWatchChanges  = "backup.watchChanges"
	KeyBackupKeepCount     = "backup.keepCount"
	KeyBackupExcludedGames = "backup.excludedGames"

	KeyDebugOpenConsole = "debug.openConsole"

	KeyModelViewerToneMapping         = "modelViewer.toneMapping"
	KeyModelViewerEnvironment         = "modelViewer.environment"
	KeyModelViewerExposure            = "modelViewer.exposure"
	KeyModelViewerToonShadows         = "modelViewer.toonShadows"
	KeyModelViewerToonStyles          = "modelViewer.toonStyles"
	KeyModelViewerCharacterToonStyles = "modelViewer.characterToonStyles"
	KeyModelViewerOverlayInViewer     = "modelViewer.overlayInViewer"
	KeyModelViewerGamePreview         = "modelViewer.gamePreview"
	KeyModelViewerOriginalData        = "modelViewer.originalData"
	KeyModelViewerCharacterMotion     = "modelViewer.characterMotion"
	KeyModelViewerShowProps           = "modelViewer.showProps"
	KeyModelViewerShowEffects         = "modelViewer.showEffects"
	KeyModelViewerBlenderLink         = "modelViewer.blenderLink"

	KeyXXMIOptiScalerNightly      = "xxmi.optiScalerNightly"
	KeyXXMIOptiScalerVersion      = "xxmi.optiScalerVersion"
	KeyXXMIRoot                   = "xxmi.root"
	KeyXXMIAutoUpdate             = "xxmi.autoUpdate"
	KeyXXMIDefenderAutoExclusions = "xxmi.defenderAutoRecovery"
	KeyXXMIIncludePrereleases     = "xxmi.includePrereleases"
	KeyXXMIPersistToggles         = "xxmi.persistToggles"

	KeyXXMIToggleViewerAutoGenerate = "xxmi.toggleViewerAutoGenerate"
	KeyXXMIToggleViewerHotkey       = "xxmi.toggleViewerHotkey"

	KeyXXMILaunchGuard             = "xxmi.launchGuard"
	KeyXXMILaunchGuardDcr          = "xxmi.launchGuardDcr"
	KeyXXMILaunchGuardSmoothMotion = "xxmi.launchGuardSmoothMotion"
	KeyXXMILaunchGuardLogging      = "xxmi.launchGuardLogging"
	KeyXXMILaunchGuardTextures     = "xxmi.launchGuardTextures"
	KeyXXMILaunchGuardShaderCache  = "xxmi.launchGuardShaderCache"
)

const (
	storageBounds        = "general_bounds"
	storageSettingBounds = "general_setting_bounds"
)

const (
	ScopeGeneral     = "general"
	ScopeMod         = "mod"
	ScopeTools       = "tools"
	ScopeTransfer    = "transfer"
	ScopeDrive       = "drive"
	ScopeBackup      = "backup"
	ScopeDebug       = "debug"
	ScopeModelViewer = "modelViewer"
	ScopeXXMI        = "xxmi"
)

type Definition struct {
	PublicKey  string
	Scope      string
	StorageKey string
}

var allDefinitions = []Definition{
	{KeyGeneralRunOnStartup, ScopeGeneral, "general_run_on_startup"},
	{KeyGeneralLanguage, ScopeGeneral, "general_language"},
	{KeyGeneralAutoUpdateMode, ScopeGeneral, "general_auto_update_mode"},
	{KeyGeneralIncludePrerelease, ScopeGeneral, "general_include_prerelease"},
	{KeyGeneralRunInBackground, ScopeGeneral, "general_run_in_background"},
	{KeyGeneralDefaultStartPage, ScopeGeneral, "general_default_start_page"},
	{KeyGeneralLogLevel, ScopeGeneral, "general_log_level"},
	{KeyGeneralMoveTransferPageWhenStartTransfer, ScopeGeneral, "general_move_transfer_page_when_start_transfer"},
	{KeyGeneralPowerSaveBlockInTransfer, ScopeGeneral, "general_power_save_block_in_transfer"},
	{KeyGeneralBisectPreserveD3dx, ScopeGeneral, "general_bisect_preserve_d3dx"},
	{KeyGeneralTitlebarActivityBadgeClickNavigate, ScopeGeneral, "general_titlebar_activity_badge_click_navigate"},
	{KeyGeneralElevatedHelperEnabled, ScopeGeneral, "general_elevated_helper_enabled"},
	{KeyGeneralTheme, ScopeGeneral, "general_theme"},
	{KeyGeneralWindowBackdrop, ScopeGeneral, "general_window_backdrop"},
	{KeyGeneralBackdropBlur, ScopeGeneral, "general_backdrop_blur"},
	{KeyGeneralNameSortPolicy, ScopeGeneral, "general_name_sort_policy"},
	{KeyGeneralImageCacheSizeMib, ScopeGeneral, "general_image_cache_size_mib"},
	{KeyGeneralUIScale, ScopeGeneral, "general_ui_scale"},
	{KeyGeneralGameOverlayModManager, ScopeGeneral, "general_game_overlay_mod_manager"},
	{KeyGeneralGameOverlayHotkey, ScopeGeneral, "general_game_overlay_hotkey"},
	{KeyGeneralGameOverlayReloadOnClose, ScopeGeneral, "general_game_overlay_reload_on_close"},
	{KeyGeneralGameOverlayNotices, ScopeGeneral, "general_game_overlay_notices"},
	{KeyGeneralGameOverlayToggleChangeNotices, ScopeGeneral, "general_game_overlay_toggle_change_notices"},
	{KeyGeneralGameOverlayPanelX, ScopeGeneral, "general_game_overlay_panel_x"},
	{KeyGeneralGameOverlayPanelY, ScopeGeneral, "general_game_overlay_panel_y"},
	{KeyGeneralGameOverlayPanelWidth, ScopeGeneral, "general_game_overlay_panel_width"},
	{KeyGeneralGameOverlayPanelHeight, ScopeGeneral, "general_game_overlay_panel_height"},
	{KeyGeneralGameOverlayModView, ScopeGeneral, "general_game_overlay_mod_view"},

	{KeyModArchiveExtractPathMode, ScopeMod, "mod_archive_extract_path_mode"},
	{KeyModDeleteArchiveAfterExtract, ScopeMod, "mod_delete_archive_after_extract"},
	{KeyModMoveFolderInsteadOfCopy, ScopeMod, "mod_move_folder_instead_of_copy"},
	{KeyModSearchModPreview, ScopeMod, "mod_search_mod_preview"},
	{KeyModAutoResolveDownloadTarget, ScopeMod, "mod_auto_resolve_download_target"},
	{KeyModAutoResolveDownloadTargetSources, ScopeMod, "mod_auto_resolve_download_target_sources"},
	{KeyModCopyShaderFixesOnEnable, ScopeMod, "mod_copy_shader_fixes_on_enable"},
	{KeyModSidebarLayout, ScopeMod, "mod_sidebar_layout"},
	{KeyModSidebarSearchParents, ScopeMod, "mod_sidebar_search_parents"},
	{KeyModSidebarStickyParents, ScopeMod, "mod_sidebar_sticky_parents"},
	{KeyModCharacterSidebarWidth, ScopeMod, "mod_character_sidebar_width"},
	{KeyModGridLayoutMode, ScopeMod, "mod_grid_layout_mode"},
	{KeyModGridModelPreview, ScopeMod, "mod_grid_model_preview"},
	{KeyModGridResponsiveBaseWidth, ScopeMod, "mod_grid_responsive_base_width"},
	{KeyModGridFixedCardWidth, ScopeMod, "mod_grid_fixed_card_width"},
	{KeyModGridFixedColumnCount, ScopeMod, "mod_grid_fixed_column_count"},
	{KeyModDisabledPrefixStyle, ScopeMod, "mod_disabled_prefix_style"},
	{KeyModReturnToGamebananaAfterDownload, ScopeMod, "mod_return_to_gamebanana_after_download"},
	{KeyModAutoInspectFix, ScopeMod, "mod_auto_inspect_fix"},
	{KeyModCompressionMethod, ScopeMod, "mod_compression_method"},
	{KeyModCompressionThresholdMib, ScopeMod, "mod_compression_threshold_mib"},
	{KeyModCompressionEnabled, ScopeMod, "mod_compression_enabled"},
	{KeyModTogglePresetStore, ScopeMod, "mod_toggle_preset_store"},

	{KeyToolsTouchProfileLlmProtocol, ScopeTools, "tools_touch_profile_llm_protocol"},
	{KeyToolsTouchProfileLlmEndpoint, ScopeTools, "tools_touch_profile_llm_endpoint"},
	{KeyToolsTouchProfileLlmModel, ScopeTools, "tools_touch_profile_llm_model"},
	{KeyToolsTouchProfileLlmReasoning, ScopeTools, "tools_touch_profile_llm_reasoning"},
	{KeyToolsWallpaperQuality, ScopeTools, "tools_wallpaper_quality"},
	{KeyToolsWuwaFixerUpdateNotification, ScopeTools, "tools_wuwa_fixer_update_notification"},
	{KeyToolsWuwaFixerModNotification, ScopeTools, "tools_wuwa_fixer_mod_notification"},
	{KeyToolsWuwaFixerDHashNotification, ScopeTools, "tools_wuwa_fixer_dhash_notification"},

	{KeyTransferDownloadConcurrency, ScopeTransfer, "transfer_download_concurrency"},
	{KeyTransferDownloadBandwidthLimitMibps, ScopeTransfer, "transfer_download_bandwidth_limit_mibps"},
	{KeyTransferUploadConcurrency, ScopeTransfer, "transfer_upload_concurrency"},

	{KeyDriveAutoTryPasswords, ScopeDrive, "drive_auto_try_passwords"},
	{KeyDrivePasswordList, ScopeDrive, "drive_password_list"},

	{KeyBackupEnabled, ScopeBackup, "backup_enabled"},
	{KeyBackupInterval, ScopeBackup, "backup_interval"},
	{KeyBackupOnStartup, ScopeBackup, "backup_on_startup"},
	{KeyBackupWatchChanges, ScopeBackup, "backup_watch_changes"},
	{KeyBackupKeepCount, ScopeBackup, "backup_keep_count"},
	{KeyBackupExcludedGames, ScopeBackup, "backup_excluded_games"},

	{KeyDebugOpenConsole, ScopeDebug, "debug_open_console"},

	{KeyModelViewerToneMapping, ScopeModelViewer, "model_viewer_tone_mapping"},
	{KeyModelViewerEnvironment, ScopeModelViewer, "model_viewer_environment"},
	{KeyModelViewerExposure, ScopeModelViewer, "model_viewer_exposure"},
	{KeyModelViewerToonShadows, ScopeModelViewer, "model_viewer_toon_shadows"},
	{KeyModelViewerToonStyles, ScopeModelViewer, "model_viewer_toon_styles"},
	{KeyModelViewerCharacterToonStyles, ScopeModelViewer, "model_viewer_character_toon_styles"},
	{KeyModelViewerOverlayInViewer, ScopeModelViewer, "model_viewer_overlay_in_viewer"},
	{KeyModelViewerGamePreview, ScopeModelViewer, "model_viewer_game_preview"},
	{KeyModelViewerOriginalData, ScopeModelViewer, "model_viewer_original_data"},
	{KeyModelViewerCharacterMotion, ScopeModelViewer, "model_viewer_character_motion"},
	{KeyModelViewerShowProps, ScopeModelViewer, "model_viewer_show_props"},
	{KeyModelViewerShowEffects, ScopeModelViewer, "model_viewer_show_effects"},
	{KeyModelViewerBlenderLink, ScopeModelViewer, "model_viewer_blender_link"},

	{KeyXXMIPersistToggles, ScopeXXMI, "xxmi_persist_toggles"},
	{KeyXXMIToggleViewerAutoGenerate, ScopeXXMI, "xxmi_toggle_viewer_auto_generate"},
	{KeyXXMIToggleViewerHotkey, ScopeXXMI, "xxmi_toggle_viewer_hotkey"},
	{KeyXXMIOptiScalerNightly, ScopeXXMI, "xxmi_opti_scaler_nightly"},
	{KeyXXMIOptiScalerVersion, ScopeXXMI, "xxmi_opti_scaler_version"},
	{KeyXXMIRoot, ScopeXXMI, "xxmi_root"},
	{KeyXXMIAutoUpdate, ScopeXXMI, "xxmi_auto_update"},
	{KeyXXMIDefenderAutoExclusions, ScopeXXMI, "xxmi_defender_auto_recovery"},
	{KeyXXMIIncludePrereleases, ScopeXXMI, "xxmi_include_prereleases"},

	{KeyXXMILaunchGuard, ScopeXXMI, "xxmi_launch_guard"},
	{KeyXXMILaunchGuardDcr, ScopeXXMI, "xxmi_launch_guard_dcr"},
	{KeyXXMILaunchGuardSmoothMotion, ScopeXXMI, "xxmi_launch_guard_smooth_motion"},
	{KeyXXMILaunchGuardLogging, ScopeXXMI, "xxmi_launch_guard_logging"},
	{KeyXXMILaunchGuardTextures, ScopeXXMI, "xxmi_launch_guard_textures"},
	{KeyXXMILaunchGuardShaderCache, ScopeXXMI, "xxmi_launch_guard_shader_cache"},
}

type storageKeyMigration struct {
	Source      string
	Destination string
}

var legacyStorageKeyMigrations = []storageKeyMigration{
	{"runOnStartup", "general_run_on_startup"},
	{"language", "general_language"},
	{"autoUpdate", "general_auto_update_mode"},
	{"runInBackground", "general_run_in_background"},
	{"defaultStartPage", "general_default_start_page"},
	{"logLevel", "general_log_level"},
	{"moveTransferPageWhenStartTransfer", "general_move_transfer_page_when_start_transfer"},
	{"powerSaveBlockInTransfer", "general_power_save_block_in_transfer"},
	{"bisect_preserve_d3dx", "general_bisect_preserve_d3dx"},
	{"titlebarActivityBadgeClickNavigate", "general_titlebar_activity_badge_click_navigate"},
	{"bounds", storageBounds},
	{"settingBounds", storageSettingBounds},
	{"drive_name_sort_policy", "general_name_sort_policy"},
}

var definitionsByKey map[string]Definition

func init() {
	definitionsByKey = make(map[string]Definition, len(allDefinitions))
	for _, def := range allDefinitions {
		definitionsByKey[def.PublicKey] = def
	}
}

func DefinitionFor(publicKey string) (Definition, bool) {
	def, ok := definitionsByKey[publicKey]
	return def, ok
}

func AllPublicKeys() []string {
	keys := make([]string, len(allDefinitions))
	for i, def := range allDefinitions {
		keys[i] = def.PublicKey
	}
	return keys
}
