package setting

import (
	"context"
	"math"
	"strings"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/appdata"
)

// The overlay panel's stored position is the share of the free space left of and above it, in thousandths, so it
// keeps its place across game resolutions; the UI converts the same scale when it places the panel.
const (
	GameOverlayPanelPlaceMax     = 1000
	GameOverlayPanelPlaceDefault = 500
)

// unavailableDefault is returned by a default that depends on a service not injected yet.
// Get then returns the zero value without seeding it, so the real default is stored later.
type unavailableDefault struct{}

type spec struct {
	def        Definition
	getDefault func(*Setting) any
	fromStored func(*Setting, *string) any
	toStored   func(*Setting, any) string
	normalize  func(*Setting, any) any
	afterSet   func(*Setting, context.Context, any) error
}

func (sp spec) stored(s *Setting, value any) string {
	if sp.toStored != nil {
		return sp.toStored(s, value)
	}
	return storedString(value)
}

func (sp spec) resolved(s *Setting, value any) any {
	if sp.normalize != nil {
		return sp.normalize(s, value)
	}
	return value
}

func includePrereleaseSpec() spec {
	parsed := boolSpec(definitionsByKey[KeyGeneralIncludePrerelease], false)
	parsed.afterSet = func(s *Setting, _ context.Context, value any) error {
		s.opts.Hooks.includePrereleaseChanged(asBool(value))
		return nil
	}
	return parsed
}

func boolSpec(def Definition, fallback bool) spec {
	return spec{
		def: def,
		getDefault: func(*Setting) any {
			return fallback
		},
		fromStored: func(_ *Setting, value *string) any {
			return parseBooleanSetting(value, fallback)
		},
		toStored: func(_ *Setting, value any) string {
			return formatBool(asBool(value))
		},
	}
}

func enumSpec(def Definition, fallback string, allowed []string) spec {
	normalize := func(_ *Setting, value any) any {
		return normalizeEnum(asString(value), allowed, fallback)
	}
	return spec{
		def:        def,
		getDefault: func(*Setting) any { return fallback },
		fromStored: func(_ *Setting, value *string) any {
			return normalizeEnum(lo.FromPtr(value), allowed, fallback)
		},
		normalize: normalize,
	}
}

func clampedIntSpec(def Definition, fallback, min, max int) spec {
	fromNumber := func(value float64, ok bool) int {
		if !ok {
			return fallback
		}
		return clampIntegerSetting(value, min, max, fallback)
	}
	return spec{
		def: def,
		getDefault: func(*Setting) any {
			return fallback
		},
		fromStored: func(_ *Setting, value *string) any {
			n, ok := parseJSInt(lo.FromPtr(value))
			return fromNumber(float64(n), ok)
		},
		normalize: func(_ *Setting, value any) any {
			n, ok := asFloat(value)
			return fromNumber(n, ok)
		},
		toStored: func(_ *Setting, value any) string {
			n, ok := asFloat(value)
			return formatInt(fromNumber(n, ok))
		},
	}
}

func buildSpecs() map[string]spec {
	runOnStartup := boolSpec(definitionsByKey[KeyGeneralRunOnStartup], false)
	runOnStartup.afterSet = func(s *Setting, _ context.Context, value any) error {
		enabled, _ := value.(bool)
		return s.opts.Hooks.runOnStartupChanged(enabled)
	}
	logLevel := enumSpec(definitionsByKey[KeyGeneralLogLevel], defaultLogLevel, logLevels)
	logLevel.afterSet = func(s *Setting, _ context.Context, value any) error {
		s.opts.Hooks.logLevelChanged(asString(value))
		return nil
	}
	uiScale := enumSpec(definitionsByKey[KeyGeneralUIScale], defaultUIScale, uiScales)
	uiScale.afterSet = func(s *Setting, _ context.Context, value any) error {
		s.opts.Hooks.uiScaleChanged(uiScaleFactor(asString(value)))
		return nil
	}
	elevatedHelper := boolSpec(definitionsByKey[KeyGeneralElevatedHelperEnabled], false)
	elevatedHelper.afterSet = func(s *Setting, _ context.Context, value any) error {
		s.opts.Hooks.elevatedHelperChanged(asBool(value))
		return nil
	}
	wuwaDHashNotification := boolSpec(definitionsByKey[KeyToolsWuwaFixerDHashNotification], false)
	wuwaDHashNotification.afterSet = func(s *Setting, _ context.Context, value any) error {
		s.opts.Hooks.wuwaDHashNotificationChanged(asBool(value))
		return nil
	}
	specs := map[string]spec{
		KeyGeneralRunOnStartup: runOnStartup,
		KeyGeneralLanguage: {
			def: definitionsByKey[KeyGeneralLanguage],
			getDefault: func(s *Setting) any {
				return defaultLanguageFromLocale(s.opts.Locale)
			},
			fromStored: func(s *Setting, value *string) any {
				if value == nil || *value == "" {
					return defaultLanguageFromLocale(s.opts.Locale)
				}
				return *value
			},
			afterSet: func(s *Setting, _ context.Context, value any) error {
				s.opts.Hooks.languageChanged(asString(value))
				return nil
			},
		},
		KeyGeneralAutoUpdateMode: {
			def: definitionsByKey[KeyGeneralAutoUpdateMode],
			getDefault: func(*Setting) any {
				return defaultAutoUpdateMode
			},
			fromStored: func(_ *Setting, value *string) any {
				return normalizeAutoUpdateMode(lo.FromPtr(value))
			},
			normalize: func(_ *Setting, value any) any {
				return normalizeAutoUpdateMode(asString(value))
			},
			afterSet: func(s *Setting, _ context.Context, value any) error {
				s.opts.Hooks.autoUpdateModeChanged(asString(value))
				return nil
			},
		},
		KeyGeneralIncludePrerelease: includePrereleaseSpec(),
		KeyGeneralRunInBackground:   boolSpec(definitionsByKey[KeyGeneralRunInBackground], true),
		KeyGeneralDefaultStartPage: {
			def: definitionsByKey[KeyGeneralDefaultStartPage],
			getDefault: func(*Setting) any {
				return defaultStartPage
			},
			fromStored: func(_ *Setting, value *string) any {
				return sanitizeDefaultStartPage(lo.FromPtr(value))
			},
			normalize: func(_ *Setting, value any) any {
				return sanitizeDefaultStartPage(asString(value))
			},
		},
		KeyGeneralLogLevel: logLevel,
		KeyGeneralMoveTransferPageWhenStartTransfer: boolSpec(
			definitionsByKey[KeyGeneralMoveTransferPageWhenStartTransfer],
			false,
		),
		KeyGeneralPowerSaveBlockInTransfer: {
			def:        definitionsByKey[KeyGeneralPowerSaveBlockInTransfer],
			getDefault: func(*Setting) any { return false },
			fromStored: func(_ *Setting, value *string) any {
				return parseBooleanSetting(value, false)
			},
			toStored: func(_ *Setting, value any) string {
				return formatBool(asBool(value))
			},
			afterSet: func(s *Setting, _ context.Context, _ any) error {
				s.opts.Hooks.powerSaveBlockChanged()
				return nil
			},
		},
		KeyGeneralBisectPreserveD3dx: boolSpec(definitionsByKey[KeyGeneralBisectPreserveD3dx], true),
		KeyGeneralTitlebarActivityBadgeClickNavigate: boolSpec(
			definitionsByKey[KeyGeneralTitlebarActivityBadgeClickNavigate],
			true,
		),
		KeyGeneralElevatedHelperEnabled: elevatedHelper,
		KeyGeneralTheme:                 enumSpec(definitionsByKey[KeyGeneralTheme], ThemeSystem, themes),
		KeyGeneralWindowBackdrop: {
			def:        definitionsByKey[KeyGeneralWindowBackdrop],
			getDefault: func(*Setting) any { return true },
			fromStored: func(_ *Setting, value *string) any {
				return parseBooleanSetting(value, true)
			},
			toStored: func(_ *Setting, value any) string {
				return formatBool(asBool(value))
			},
			afterSet: func(s *Setting, _ context.Context, value any) error {
				s.opts.Hooks.windowBackdropChanged(asBool(value))
				return nil
			},
		},
		KeyGeneralBackdropBlur:          boolSpec(definitionsByKey[KeyGeneralBackdropBlur], true),
		KeyGeneralUIScale:               uiScale,
		KeyGeneralGameOverlayModManager: boolSpec(definitionsByKey[KeyGeneralGameOverlayModManager], false),
		// An empty hotkey is a cleared shortcut, so only a value never stored takes the default.
		KeyGeneralGameOverlayHotkey: {
			def:        definitionsByKey[KeyGeneralGameOverlayHotkey],
			getDefault: func(*Setting) any { return defaultGameOverlayHotkey },
			fromStored: func(_ *Setting, value *string) any {
				if value == nil {
					return defaultGameOverlayHotkey
				}
				return strings.TrimSpace(*value)
			},
			normalize: func(_ *Setting, value any) any { return strings.TrimSpace(asString(value)) },
		},
		KeyGeneralGameOverlayReloadOnClose: boolSpec(definitionsByKey[KeyGeneralGameOverlayReloadOnClose], true),
		KeyGeneralGameOverlayNotices:       boolSpec(definitionsByKey[KeyGeneralGameOverlayNotices], true),
		KeyGeneralGameOverlayToggleChangeNotices: boolSpec(
			definitionsByKey[KeyGeneralGameOverlayToggleChangeNotices], false,
		),
		KeyGeneralGameOverlayPanelX: clampedIntSpec(
			definitionsByKey[KeyGeneralGameOverlayPanelX], GameOverlayPanelPlaceDefault, 0, GameOverlayPanelPlaceMax,
		),
		KeyGeneralGameOverlayPanelY: clampedIntSpec(
			definitionsByKey[KeyGeneralGameOverlayPanelY], GameOverlayPanelPlaceDefault, 0, GameOverlayPanelPlaceMax,
		),
		KeyGeneralGameOverlayPanelWidth: clampedIntSpec(
			definitionsByKey[KeyGeneralGameOverlayPanelWidth], 0, 0, gameOverlayPanelSizeMax,
		),
		KeyGeneralGameOverlayPanelHeight: clampedIntSpec(
			definitionsByKey[KeyGeneralGameOverlayPanelHeight], 0, 0, gameOverlayPanelSizeMax,
		),
		KeyGeneralGameOverlayModView: enumSpec(
			definitionsByKey[KeyGeneralGameOverlayModView], defaultGameOverlayModView, gameOverlayModViews,
		),

		KeyModArchiveExtractPathMode: enumSpec(
			definitionsByKey[KeyModArchiveExtractPathMode],
			defaultArchiveExtractPath,
			archiveExtractPathModes,
		),
		KeyModDeleteArchiveAfterExtract: boolSpec(definitionsByKey[KeyModDeleteArchiveAfterExtract], true),
		KeyModMoveFolderInsteadOfCopy:   boolSpec(definitionsByKey[KeyModMoveFolderInsteadOfCopy], true),
		KeyModSearchModPreview:          boolSpec(definitionsByKey[KeyModSearchModPreview], false),
		KeyModAutoResolveDownloadTarget: boolSpec(definitionsByKey[KeyModAutoResolveDownloadTarget], false),
		KeyModAutoResolveDownloadTargetSources: {
			def: definitionsByKey[KeyModAutoResolveDownloadTargetSources],
			getDefault: func(*Setting) any {
				return append([]string(nil), defaultDownloadSources...)
			},
			fromStored: func(_ *Setting, value *string) any {
				return parseDownloadSources(value)
			},
			normalize: func(_ *Setting, value any) any {
				return normalizeDownloadSources(value)
			},
			toStored: func(_ *Setting, value any) string {
				return encodeJSON(normalizeDownloadSources(value))
			},
		},
		KeyModCopyShaderFixesOnEnable: boolSpec(definitionsByKey[KeyModCopyShaderFixesOnEnable], true),
		KeyModSidebarLayout: enumSpec(
			definitionsByKey[KeyModSidebarLayout],
			defaultSidebarLayout,
			sidebarLayoutModes,
		),
		KeyModSidebarSearchParents: boolSpec(definitionsByKey[KeyModSidebarSearchParents], true),
		KeyModSidebarStickyParents: boolSpec(definitionsByKey[KeyModSidebarStickyParents], true),
		KeyModCharacterSidebarWidth: clampedIntSpec(
			definitionsByKey[KeyModCharacterSidebarWidth],
			modCharacterSidebarWidthDefault,
			modCharacterSidebarWidthMin,
			modCharacterSidebarWidthMax,
		),
		KeyModGridLayoutMode: enumSpec(
			definitionsByKey[KeyModGridLayoutMode],
			defaultModGridLayout,
			modGridLayoutModes,
		),
		KeyModGridModelPreview: {
			def:        definitionsByKey[KeyModGridModelPreview],
			getDefault: func(*Setting) any { return true },
			fromStored: func(_ *Setting, value *string) any {
				if value == nil || (*value != "true" && *value != "false") {
					return true
				}
				return *value == "true"
			},
			toStored: func(_ *Setting, value any) string {
				return formatBool(asBool(value))
			},
		},
		KeyModGridResponsiveBaseWidth: clampedIntSpec(
			definitionsByKey[KeyModGridResponsiveBaseWidth],
			modGridResponsiveBaseWidthDefault,
			modGridWidthMin,
			modGridWidthMax,
		),
		KeyModGridFixedCardWidth: clampedIntSpec(
			definitionsByKey[KeyModGridFixedCardWidth],
			modGridFixedCardWidthDefault,
			modGridWidthMin,
			modGridWidthMax,
		),
		KeyModGridFixedColumnCount: clampedIntSpec(
			definitionsByKey[KeyModGridFixedColumnCount],
			modGridFixedColumnCountDefault,
			modGridColumnMin,
			modGridColumnMax,
		),
		KeyModDisabledPrefixStyle: enumSpec(
			definitionsByKey[KeyModDisabledPrefixStyle],
			defaultDisabledPrefix,
			disabledPrefixStyles,
		),
		KeyModReturnToGamebananaAfterDownload: boolSpec(definitionsByKey[KeyModReturnToGamebananaAfterDownload], false),
		KeyModAutoInspectFix:                  boolSpec(definitionsByKey[KeyModAutoInspectFix], true),
		KeyModCompressionMethod: enumSpec(
			definitionsByKey[KeyModCompressionMethod],
			"xpress4k",
			modCompressionMethods,
		),
		KeyModCompressionThresholdMib: clampedIntSpec(
			definitionsByKey[KeyModCompressionThresholdMib],
			1,
			1,
			64,
		),
		KeyModCompressionEnabled: boolSpec(definitionsByKey[KeyModCompressionEnabled], false),
		// An empty store means the user has not chosen where toggle presets live yet.
		KeyModTogglePresetStore: enumSpec(definitionsByKey[KeyModTogglePresetStore], "", togglePresetStores),

		KeyToolsTouchProfileLlmProtocol: {
			def: definitionsByKey[KeyToolsTouchProfileLlmProtocol],
			getDefault: func(*Setting) any {
				return defaultTouchProfileLlmProtocol
			},
			fromStored: func(_ *Setting, value *string) any {
				if isTouchProfileLlmProtocol(lo.FromPtr(value)) {
					return lo.FromPtr(value)
				}
				return defaultTouchProfileLlmProtocol
			},
			normalize: func(_ *Setting, value any) any {
				if isTouchProfileLlmProtocol(asString(value)) {
					return asString(value)
				}
				return defaultTouchProfileLlmProtocol
			},
		},
		KeyToolsTouchProfileLlmEndpoint: {
			def: definitionsByKey[KeyToolsTouchProfileLlmEndpoint],
			getDefault: func(s *Setting) any {
				return defaultLLMEndpoint(s.opts.LLMBaseURL)
			},
			fromStored: func(_ *Setting, value *string) any {
				return normalizeTouchProfileLlmEndpoint(lo.FromPtr(value))
			},
			normalize: func(_ *Setting, value any) any {
				return normalizeTouchProfileLlmEndpoint(asString(value))
			},
		},
		KeyToolsTouchProfileLlmModel: {
			def: definitionsByKey[KeyToolsTouchProfileLlmModel],
			getDefault: func(*Setting) any {
				return defaultTouchProfileLlmModel
			},
			fromStored: func(_ *Setting, value *string) any {
				if value == nil {
					return defaultTouchProfileLlmModel
				}
				if trimmed := strings.TrimSpace(lo.FromPtr(value)); trimmed != "" {
					return trimmed
				}
				return defaultTouchProfileLlmModel
			},
			normalize: func(_ *Setting, value any) any {
				if trimmed := strings.TrimSpace(asString(value)); trimmed != "" {
					return trimmed
				}
				return defaultTouchProfileLlmModel
			},
		},
		KeyToolsTouchProfileLlmReasoning: {
			def: definitionsByKey[KeyToolsTouchProfileLlmReasoning],
			getDefault: func(*Setting) any {
				return defaultTouchProfileLlmReasoning
			},
			fromStored: func(_ *Setting, value *string) any {
				if isTouchProfileLlmReasoning(lo.FromPtr(value)) {
					return lo.FromPtr(value)
				}
				return defaultTouchProfileLlmReasoning
			},
			normalize: func(_ *Setting, value any) any {
				if isTouchProfileLlmReasoning(asString(value)) {
					return asString(value)
				}
				return defaultTouchProfileLlmReasoning
			},
		},
		KeyToolsWallpaperQuality: enumSpec(
			definitionsByKey[KeyToolsWallpaperQuality],
			"high",
			[]string{"high", "balanced", "powerSaver"},
		),
		KeyToolsWuwaFixerUpdateNotification: boolSpec(definitionsByKey[KeyToolsWuwaFixerUpdateNotification], true),
		KeyToolsWuwaFixerModNotification:    boolSpec(definitionsByKey[KeyToolsWuwaFixerModNotification], true),
		KeyToolsWuwaFixerDHashNotification:  wuwaDHashNotification,

		KeyTransferDownloadConcurrency: clampedIntSpec(
			definitionsByKey[KeyTransferDownloadConcurrency],
			transferDownloadConcurrencyDefault,
			transferDownloadConcurrencyMin,
			transferDownloadConcurrencyMax,
		),
		KeyTransferDownloadBandwidthLimitMibps: {
			def: definitionsByKey[KeyTransferDownloadBandwidthLimitMibps],
			getDefault: func(*Setting) any {
				return transferBandwidthDefault
			},
			fromStored: func(_ *Setting, value *string) any {
				n, ok := parseJSInt(lo.FromPtr(value))
				if !ok {
					return transferBandwidthDefault
				}
				return clampIntegerSetting(
					float64(n),
					transferBandwidthMin,
					transferBandwidthMax,
					transferBandwidthDefault,
				)
			},
			normalize: func(_ *Setting, value any) any {
				n, ok := asFloat(value)
				if !ok {
					return transferBandwidthDefault
				}
				return clampIntegerSetting(n, transferBandwidthMin, transferBandwidthMax, transferBandwidthDefault)
			},
			toStored: func(_ *Setting, value any) string {
				n, ok := asFloat(value)
				if !ok {
					return formatInt(transferBandwidthDefault)
				}
				return formatInt(
					clampIntegerSetting(n, transferBandwidthMin, transferBandwidthMax, transferBandwidthDefault),
				)
			},
			afterSet: func(s *Setting, _ context.Context, value any) error {
				n, _ := asFloat(value)
				s.opts.Hooks.bandwidthLimitChanged(int(n))
				return nil
			},
		},
		KeyTransferUploadConcurrency: clampedIntSpec(
			definitionsByKey[KeyTransferUploadConcurrency],
			transferUploadConcurrencyDefault,
			transferUploadConcurrencyMin,
			transferUploadConcurrencyMax,
		),

		KeyGeneralImageCacheSizeMib: clampedIntSpec(
			definitionsByKey[KeyGeneralImageCacheSizeMib],
			imageCacheSizeMibDefault,
			imageCacheSizeMibMin,
			imageCacheSizeMibMax,
		),
		KeyGeneralNameSortPolicy: {
			def: definitionsByKey[KeyGeneralNameSortPolicy],
			getDefault: func(*Setting) any {
				return normalizeNameSortPolicy("")
			},
			fromStored: func(_ *Setting, value *string) any {
				return normalizeNameSortPolicy(lo.FromPtr(value))
			},
			normalize: func(_ *Setting, value any) any {
				return normalizeNameSortPolicy(asString(value))
			},
		},
		KeyDriveAutoTryPasswords: boolSpec(definitionsByKey[KeyDriveAutoTryPasswords], false),
		KeyDrivePasswordList: {
			def: definitionsByKey[KeyDrivePasswordList],
			getDefault: func(*Setting) any {
				return []string{}
			},
			fromStored: func(_ *Setting, value *string) any {
				return parsePasswordList(value)
			},
			normalize: func(_ *Setting, value any) any {
				return normalizePasswordList(value)
			},
			toStored: func(_ *Setting, value any) string {
				return encodeJSON(normalizePasswordList(value))
			},
		},

		KeyBackupEnabled:      boolSpec(definitionsByKey[KeyBackupEnabled], false),
		KeyBackupInterval:     enumSpec(definitionsByKey[KeyBackupInterval], defaultBackupInterval, BackupIntervals),
		KeyBackupOnStartup:    boolSpec(definitionsByKey[KeyBackupOnStartup], true),
		KeyBackupWatchChanges: boolSpec(definitionsByKey[KeyBackupWatchChanges], false),
		KeyBackupKeepCount: clampedIntSpec(
			definitionsByKey[KeyBackupKeepCount],
			backupKeepCountDefault,
			backupKeepCountMin,
			backupKeepCountMax,
		),
		KeyBackupExcludedGames: {
			def: definitionsByKey[KeyBackupExcludedGames],
			getDefault: func(*Setting) any {
				return []string{}
			},
			fromStored: func(_ *Setting, value *string) any {
				return parseExcludedGames(value)
			},
			normalize: func(_ *Setting, value any) any {
				return normalizeExcludedGames(value)
			},
			toStored: func(_ *Setting, value any) string {
				return encodeJSON(normalizeExcludedGames(value))
			},
		},

		KeyDebugOpenConsole: {
			def:        definitionsByKey[KeyDebugOpenConsole],
			getDefault: func(*Setting) any { return false },
			fromStored: func(_ *Setting, value *string) any {
				return parseBooleanSetting(value, false)
			},
			toStored: func(_ *Setting, value any) string {
				return formatBool(asBool(value))
			},
			afterSet: func(s *Setting, _ context.Context, value any) error {
				s.opts.Hooks.openConsoleChanged(asBool(value))
				return nil
			},
		},

		KeyModelViewerToneMapping: enumSpec(
			definitionsByKey[KeyModelViewerToneMapping],
			defaultToneMapping,
			modelViewerToneMappings,
		),
		KeyModelViewerEnvironment: enumSpec(
			definitionsByKey[KeyModelViewerEnvironment],
			defaultEnvironment,
			modelViewerEnvironments,
		),
		KeyModelViewerExposure: {
			def: definitionsByKey[KeyModelViewerExposure],
			getDefault: func(*Setting) any {
				return defaultExposure
			},
			fromStored: func(_ *Setting, value *string) any {
				n, ok := parseJSFloat(lo.FromPtr(value))
				if !ok {
					return clampModelViewerExposure(math.NaN())
				}
				return clampModelViewerExposure(n)
			},
			normalize: func(_ *Setting, value any) any {
				n, ok := asFloat(value)
				if !ok {
					return clampModelViewerExposure(math.NaN())
				}
				return clampModelViewerExposure(n)
			},
			toStored: func(_ *Setting, value any) string {
				n, ok := asFloat(value)
				if !ok {
					return formatFloat(defaultExposure)
				}
				return formatFloat(clampModelViewerExposure(n))
			},
		},
		KeyModelViewerToonShadows:     boolSpec(definitionsByKey[KeyModelViewerToonShadows], true),
		KeyModelViewerOverlayInViewer: boolSpec(definitionsByKey[KeyModelViewerOverlayInViewer], true),
		KeyModelViewerGamePreview:     boolSpec(definitionsByKey[KeyModelViewerGamePreview], true),
		KeyModelViewerOriginalData:    boolSpec(definitionsByKey[KeyModelViewerOriginalData], true),
		KeyModelViewerCharacterMotion: boolSpec(definitionsByKey[KeyModelViewerCharacterMotion], true),
		KeyModelViewerShowProps:       boolSpec(definitionsByKey[KeyModelViewerShowProps], true),
		KeyModelViewerShowEffects:     boolSpec(definitionsByKey[KeyModelViewerShowEffects], true),
		KeyModelViewerBlenderLink:     boolSpec(definitionsByKey[KeyModelViewerBlenderLink], false),
		// JSON object keyed by material profile; the renderer owns each style's fields.
		KeyModelViewerToonStyles: {
			def:        definitionsByKey[KeyModelViewerToonStyles],
			getDefault: func(*Setting) any { return "" },
			fromStored: func(_ *Setting, value *string) any { return lo.FromPtr(value) },
			normalize:  func(_ *Setting, value any) any { return asString(value) },
		},
		// JSON object keyed by "<importer>/<character id>"; each entry overrides fields of the profile's style.
		KeyModelViewerCharacterToonStyles: {
			def:        definitionsByKey[KeyModelViewerCharacterToonStyles],
			getDefault: func(*Setting) any { return "" },
			fromStored: func(_ *Setting, value *string) any { return lo.FromPtr(value) },
			normalize:  func(_ *Setting, value any) any { return asString(value) },
		},
		KeyXXMIPersistToggles: {
			def:        definitionsByKey[KeyXXMIPersistToggles],
			getDefault: func(*Setting) any { return false },
			fromStored: func(_ *Setting, value *string) any {
				return parseBooleanSetting(value, false)
			},
			toStored: func(_ *Setting, value any) string {
				return formatBool(asBool(value))
			},
			afterSet: func(s *Setting, ctx context.Context, value any) error {
				enabled := asBool(value)
				if enabled {
					if err := s.Set(ctx, KeyGeneralRunInBackground, true); err != nil {
						return err
					}
				}
				return s.opts.Hooks.persistTogglesChanged(enabled)
			},
		},
		KeyXXMIToggleViewerAutoGenerate: {
			def:        definitionsByKey[KeyXXMIToggleViewerAutoGenerate],
			getDefault: func(*Setting) any { return false },
			fromStored: func(_ *Setting, value *string) any {
				return parseBooleanSetting(value, false)
			},
			toStored: func(_ *Setting, value any) string {
				return formatBool(asBool(value))
			},
			afterSet: func(s *Setting, ctx context.Context, value any) error {
				enabled := asBool(value)
				if enabled {
					if err := s.Set(ctx, KeyGeneralRunInBackground, true); err != nil {
						return err
					}
				}
				s.opts.Hooks.toggleViewerAutoGenerateChanged(enabled)
				return nil
			},
		},
		KeyXXMIToggleViewerHotkey: {
			def:        definitionsByKey[KeyXXMIToggleViewerHotkey],
			getDefault: func(*Setting) any { return defaultToggleHotkey },
			fromStored: func(_ *Setting, value *string) any {
				if value == nil {
					return defaultToggleHotkey
				}
				if trimmed := strings.TrimSpace(*value); trimmed != "" {
					return trimmed
				}
				return defaultToggleHotkey
			},
			normalize: func(_ *Setting, value any) any {
				if trimmed := strings.TrimSpace(asString(value)); trimmed != "" {
					return trimmed
				}
				return defaultToggleHotkey
			},
			afterSet: func(s *Setting, _ context.Context, value any) error {
				s.opts.Hooks.toggleViewerHotkeyChanged(asString(value))
				return nil
			},
		},
		KeyXXMIOptiScalerVersion: {
			def:        definitionsByKey[KeyXXMIOptiScalerVersion],
			getDefault: func(*Setting) any { return "" },
			fromStored: func(_ *Setting, value *string) any { return lo.FromPtr(value) },
			normalize:  func(_ *Setting, value any) any { return strings.TrimSpace(asString(value)) },
		},
		KeyXXMIOptiScalerNightly: {
			def:        definitionsByKey[KeyXXMIOptiScalerNightly],
			getDefault: func(*Setting) any { return "" },
			fromStored: func(_ *Setting, value *string) any { return lo.FromPtr(value) },
			normalize:  func(_ *Setting, value any) any { return strings.TrimSpace(asString(value)) },
		},
		KeyXXMIRoot: {
			def: definitionsByKey[KeyXXMIRoot],
			getDefault: func(s *Setting) any {
				root, err := s.appData.Resolve(appdata.XXMIDir)
				if err != nil {
					return unavailableDefault{}
				}
				return root
			},
			fromStored: func(_ *Setting, value *string) any { return lo.FromPtr(value) },
			normalize:  func(_ *Setting, value any) any { return asString(value) },
		},
		// The stored value used to be a boolean, which the update mode codec still reads as auto or off.
		KeyXXMIAutoUpdate: {
			def:        definitionsByKey[KeyXXMIAutoUpdate],
			getDefault: func(*Setting) any { return defaultAutoUpdateMode },
			fromStored: func(_ *Setting, value *string) any {
				return normalizeAutoUpdateMode(lo.FromPtr(value))
			},
			normalize: func(_ *Setting, value any) any {
				return normalizeAutoUpdateMode(asString(value))
			},
		},
		KeyXXMIIncludePrereleases:     boolSpec(definitionsByKey[KeyXXMIIncludePrereleases], false),
		KeyXXMIDefenderAutoExclusions: boolSpec(definitionsByKey[KeyXXMIDefenderAutoExclusions], false),

		// The launch reads these stored values itself in internal/xxmi/launch_guard.go.
		KeyXXMILaunchGuard:             boolSpec(definitionsByKey[KeyXXMILaunchGuard], true),
		KeyXXMILaunchGuardDcr:          boolSpec(definitionsByKey[KeyXXMILaunchGuardDcr], true),
		KeyXXMILaunchGuardSmoothMotion: boolSpec(definitionsByKey[KeyXXMILaunchGuardSmoothMotion], true),
		KeyXXMILaunchGuardLogging:      boolSpec(definitionsByKey[KeyXXMILaunchGuardLogging], true),
		KeyXXMILaunchGuardTextures:     boolSpec(definitionsByKey[KeyXXMILaunchGuardTextures], false),
		KeyXXMILaunchGuardShaderCache:  boolSpec(definitionsByKey[KeyXXMILaunchGuardShaderCache], true),
	}
	return specs
}
