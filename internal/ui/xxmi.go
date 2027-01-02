package ui

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"
	"github.com/myparsleycat/fairy/svg"
	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/reshade"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/xxmi"
)

//go:embed assets/xxmi
var xxmiAssets embed.FS

const (
	monoFont = "Consolas"

	xxmiManagePage     = ""
	xxmiReShadePage    = "reshade"
	xxmiOptiScalerPage = "optiscaler"
	xxmiScrollGutter   = 10
)

var importerKeys = []string{"GIMI", "SRMI", "HIMI", "ZZMI", "WWMI", "EFMI", "APMI"}

const xxmiIconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" ` +
	`stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">`

var (
	xxmiLayoutDashboard = svg.Lazy(xxmiIconSVG + `<rect width="7" height="9" x="3" y="3" rx="1"/>` +
		`<rect width="7" height="5" x="14" y="3" rx="1"/><rect width="7" height="9" x="14" y="12" rx="1"/>` +
		`<rect width="7" height="5" x="3" y="16" rx="1"/></svg>`)
	xxmiScanSearch = svg.Lazy(xxmiIconSVG + `<path d="M3 7V5a2 2 0 0 1 2-2h2"/><path d="M17 3h2a2 2 0 0 1 2 2v2"/>` +
		`<path d="M21 17v2a2 2 0 0 1-2 2h-2"/><path d="M7 21H5a2 2 0 0 1-2-2v-2"/>` +
		`<circle cx="12" cy="12" r="3"/><path d="m16 16-1.9-1.9"/></svg>`)
)

// query is one backend read shown by the XXMI screens. Invalidating it reads it again on the next frame and keeps
// the last value on screen meanwhile.
type query[T any] struct {
	value   T
	loaded  bool
	current bool
	loading bool
	err     error
	seq     int
	at      time.Time
}

func (q *query[T]) invalidate() {
	q.current, q.err = false, nil
	q.seq++
}

// set stamps at as well: fetchFresh would otherwise find a value set by an event stale at once and read it again,
// and a read that emits the event that sets it would repeat on every frame.
func (q *query[T]) set(value T) {
	q.value, q.loaded, q.current, q.err, q.at = value, true, true, nil, time.Now()
	q.seq++
}

// fetch starts reading q unless it is current or being read. A failure stays until q is invalidated, as the React
// screens did not retry these reads on their own.
func fetch[T any](
	source interface{ backgroundQuery(func(context.Context)) },
	q *query[T],
	read func(context.Context) (T, error),
) *query[T] {
	if q.current || q.loading || q.err != nil {
		return q
	}
	q.loading = true
	seq := q.seq
	source.backgroundQuery(func(ctx context.Context) {
		value, err := read(ctx)
		fairy.Go(func() {
			if ctx.Err() != nil {
				return
			}
			q.loading = false
			if seq != q.seq {
				return
			}
			if err != nil {
				q.err = err
				return
			}
			q.value, q.loaded, q.current, q.at = value, true, true, time.Now()
		})
	})
	return q
}

// releaseMaxAge matches the React queries' staleTime for GitHub release lists; an older list is read again in the
// background while the previous one stays on screen.
const releaseMaxAge = time.Hour

func fetchFresh[T any](s *Shell, q *query[T], maxAge time.Duration, read func(context.Context) (T, error)) *query[T] {
	if q.current && time.Since(q.at) > maxAge {
		q.current = false
	}
	return fetch(s, q, read)
}

// invalidateImporterFiles reads again what an importer page shows from its folder: d3dx.ini options, the mod
// folder link and the mod runtimes, which a launch, a DLL restore or a package repair rewrite.
func (s *Shell) invalidateImporterFiles(key string) {
	x := &s.xxmi
	if x.importer.key == key {
		x.importer.verification.invalidate()
		x.importer.d3dxOptions.invalidate()
		x.importer.modFolder.invalidate()
		x.importer.dependencies.invalidate()
	}
	if q := x.modRuntimes[key]; q != nil {
		q.invalidate()
	}
}

func keyed[T any](m map[string]*query[T], key string) *query[T] {
	q := m[key]
	if q == nil {
		q = &query[T]{}
		m[key] = q
	}
	return q
}

func invalidateAll[T any](m map[string]*query[T]) {
	for _, q := range m {
		q.invalidate()
	}
}

type xxmiScreen struct {
	*xxmiOperations

	page string

	overview      query[xxmi.Overview]
	updates       query[[]xxmi.UpdateStatus]
	icons         query[[]xxmi.ImporterIcon]
	launcher      query[*xxmi.ExternalLauncher]
	data          query[xxmi.Data]
	legacy        query[[]xxmi.LegacyRuntimeInfo]
	releases      map[string]*query[[]xxmi.ReleaseInfo]
	configs       map[string]*query[xxmi.ImporterConfig]
	verifications map[string]*query[*xxmi.PackageVerification]
	importPreview map[string]*query[[]xxmi.ImportPackageVersion]
	diagnostics   map[string]*query[*xxmi.DiagnosticsSession]
	diagSupport   map[string]*query[xxmi.DiagnosticsSupport]
	modRuntimes   map[string]*query[modruntime.Listing]

	optiStatus      query[optiscaler.Status]
	optiEditor      *optiScalerEditor
	reshadeStatus   query[reshade.Status]
	reshadeVersions query[[]string]
	effects         query[[]reshade.EffectPackage]

	showUninstalled bool
	updateTarget    string
	// libsFailures is, by importer or sharedLibsScope, the release the libraries selection deploys whose last
	// download failed.
	libsFailures map[string]*query[*xxmi.LibsDownloadFailure]
	manage       xxmiManage
	external     xxmiExternal
	importer     importerPage
	reshade      reshadePage
}

type xxmiOperations struct {
	busy           map[string]bool
	guard          launchGuard
	launchWarned   map[string]bool
	launchFailures map[string][]string

	sharedLibsUncached bool
	reshade            reshadeOperations
}

func newXXMIOperations() *xxmiOperations {
	return &xxmiOperations{
		busy:           map[string]bool{},
		guard:          newLaunchGuard(),
		launchWarned:   map[string]bool{},
		launchFailures: map[string][]string{},
		reshade:        reshadeOperations{pending: map[string]bool{}},
	}
}

// sharedLibsScope keys the shared libraries selection in xxmiScreen.libsFailures beside the importer keys.
const sharedLibsScope = "shared"

func newXXMIScreen(operations *xxmiOperations) xxmiScreen {
	return xxmiScreen{
		xxmiOperations: operations,
		releases:       map[string]*query[[]xxmi.ReleaseInfo]{},
		configs:        map[string]*query[xxmi.ImporterConfig]{},
		verifications:  map[string]*query[*xxmi.PackageVerification]{},
		importPreview:  map[string]*query[[]xxmi.ImportPackageVersion]{},
		diagnostics:    map[string]*query[*xxmi.DiagnosticsSession]{},
		diagSupport:    map[string]*query[xxmi.DiagnosticsSupport]{},
		modRuntimes:    map[string]*query[modruntime.Listing]{},
		libsFailures:   map[string]*query[*xxmi.LibsDownloadFailure]{},
		external:       xxmiExternal{versions: map[string]string{}},
		reshade:        reshadePage{reshadeOperations: &operations.reshade},
	}
}

func (s *App) updateInstall() *xxmi.UpdateInstallState {
	if s.deps.XXMI == nil {
		return nil
	}
	return s.deps.XXMI.UpdateInstallState()
}

func (s *App) installingUpdates() bool {
	x := s.xxmiOperations
	return x.guard.resuming || x.busy["install-all-updates"] || x.busy["install-updates"] ||
		x.guard.update != nil && x.guard.update.busy || s.updateInstall() != nil
}

func (s *Shell) updatingImporter(key string) bool {
	run := s.updateInstall()
	return run != nil && slices.Contains(run.Importers, key)
}

// refresh reads every XXMI value again, as the React screens invalidated every "xxmi:" query after a change.
func (s *Shell) refreshXXMI() {
	x := &s.xxmi
	x.overview.invalidate()
	x.importer.dependencies.invalidate()
	x.optiStatus.invalidate()
	if e := x.optiEditor; e != nil && e.draft == nil {
		e.status.invalidate()
		e.settings.invalidate()
	}
	x.reshadeStatus.invalidate()
	x.effects.invalidate()
	x.updates.invalidate()
	x.icons.invalidate()
	x.launcher.invalidate()
	x.data.invalidate()
	x.legacy.invalidate()
	invalidateAll(x.releases)
	invalidateAll(x.configs)
	invalidateAll(x.verifications)
	invalidateAll(x.diagnostics)
	invalidateAll(x.diagSupport)
	invalidateAll(x.importPreview)
	invalidateAll(s.desktopChannels)
	invalidateAll(x.libsFailures)
}

func (s *Shell) registerXXMIEvents(on func(string, func([]any))) {
	x := &s.xxmi
	on("xxmi:updates", func(data []any) {
		if updates, ok := first(data).([]xxmi.UpdateStatus); ok {
			x.updates.set(updates)
		}
	})
	on("xxmi:diagnostics-changed", func(data []any) {
		payload, _ := first(data).(map[string]any)
		if importer, ok := payload["importer"].(string); ok {
			keyed(x.diagnostics, importer).invalidate()
		}
	})
	on("xxmi:defender-auto-exclusions-changed", func([]any) {
		x.overview.invalidate()
	})
	on("xxmi:running-changed", func(data []any) {
		running, _ := first(data).(map[string]bool)
		s.setXXMIRunning(running)
	})
	on("xxmi:package-progress", func(data []any) {
		payload, _ := first(data).(map[string]any)
		pkg, _ := payload["package"].(string)
		stage, _ := payload["stage"].(string)
		if pkg == "" || stage == "" {
			return
		}
		key := "xxmi-package:" + pkg
		// Applying a shared libraries choice downloads "xxmi-libs" and the provider overlay packages, which share
		// its prefix ("xxmi-libs-<provider>").
		applyingShared := (x.busy["set-shared-version"] || x.busy["set-shared-provider"]) &&
			strings.HasPrefix(pkg, "xxmi-libs")
		if stage == "downloaded" || stage == "failed" {
			s.endProgress(key)
			if applyingShared {
				x.manage.sharedProgress = ""
			}
			return
		}
		downloaded, ok := number(payload["downloaded"])
		if stage != "download" || !ok {
			return
		}
		total, _ := number(payload["total"])
		label := pkg
		if version, _ := payload["version"].(string); version != "" {
			label += " " + version
		}
		title := label + " · " + T("page.setting.xxmi.builtin.downloadingPackage") + " " +
			packageProgress(pkg, downloaded, total)
		s.showProgress(key, title)
		if applyingShared {
			x.manage.sharedProgress = title
		}
	})
	on("xxmi:import-progress", func(data []any) {
		payload, _ := first(data).(map[string]any)
		stage, _ := payload["stage"].(string)
		copied, ok := number(payload["copied"])
		if stage != "copy" || !ok {
			s.endProgress("xxmi-import")
			return
		}
		total, _ := number(payload["total"])
		s.showProgress("xxmi-import", fmt.Sprint(payload["importer"], " ", payload["name"], " · ",
			T("page.setting.xxmi.builtin.movingUserData"), " ", downloadProgress(copied, total)))
	})
	on("optiscaler:status", func([]any) {
		x.optiStatus.invalidate()
		if e := x.optiEditor; e != nil {
			e.status.invalidate()
			if e.draft == nil {
				e.settings.invalidate()
			}
		}
	})
	on("optiscaler:progress", func(data []any) {
		p, ok := first(data).(optiscaler.Progress)
		if !ok {
			return
		}
		id := "optiscaler:" + p.Version
		if p.Done {
			s.endProgress(id)
			return
		}
		s.showProgress(id, "OptiScaler "+p.Version+" · "+downloadProgress(float64(p.Downloaded), float64(p.Total)))
	})
	on("reshade:status", func([]any) {
		x.reshadeStatus.invalidate()
		x.reshadeVersions.invalidate()
		x.effects.invalidate()
	})
	on("reshade:progress", func(data []any) {
		payload, _ := first(data).(map[string]any)
		kind, _ := payload["kind"].(string)
		name, _ := payload["name"].(string)
		if kind == "" || name == "" {
			return
		}
		key := "reshade:" + kind + ":" + name
		r := &x.reshade
		applying := kind == "binary" && r.settingVersion && name == r.applyingVersion
		stage, _ := payload["stage"].(string)
		downloaded, ok := number(payload["downloaded"])
		if stage != "download" || !ok {
			s.endProgress(key)
			if applying {
				r.versionProgress = ""
			}
			return
		}
		total, _ := number(payload["total"])
		label := name
		if kind == "binary" {
			label = "ReShade " + name
		}
		title := label + " · " + T("page.setting.xxmi.builtin.downloadingPackage") + " " +
			downloadProgress(downloaded, total)
		s.showProgress(key, title)
		if applying {
			r.versionProgress = title
		}
	})
	on("setting:update", func(data []any) {
		update, _ := first(data).(map[string]any)
		if key, _ := update["key"].(string); key == setting.KeyXXMIIncludePrereleases {
			// The backend filters the cached release lists with the stored setting.
			invalidateAll(x.releases)
			x.updates.invalidate()
			x.overview.invalidate()
		}
	})
}

// setXXMIRunning applies the running flags to the overview. The event carries only the flags, so a different
// importer set or a read in flight needs the whole overview again.
func (s *Shell) setXXMIRunning(running map[string]bool) {
	if e := s.xxmi.optiEditor; e != nil && e.draft == nil && !running[e.key] {
		e.settings.invalidate()
	}
	q := &s.xxmi.overview
	if !q.loaded {
		return
	}
	importers := q.value.Importers
	same := !q.loading && len(importers) == len(running)
	for _, importer := range importers {
		if _, ok := running[importer.Key]; !ok {
			same = false
		}
	}
	if !same {
		q.invalidate()
		return
	}
	next := slices.Clone(importers)
	for i := range next {
		next[i].Running = running[next[i].Key]
	}
	q.value.Importers = next
}

func (a *App) registerXXMIOperationEvents() {
	on := a.deps.Events.On
	on("xxmi:launch-progress", func(data []any) {
		if progress, ok := first(data).(xxmi.LaunchProgress); ok {
			a.xxmiLaunchProgress(progress)
		}
	})
	on("xxmi:texture-compress-progress", func(data []any) {
		payload, _ := first(data).(map[string]any)
		done, okDone := number(payload["done"])
		total, okTotal := number(payload["total"])
		if p := a.xxmiOperations.guard.textures; okDone && okTotal && p != nil && p.progress != nil {
			p.progress = &[2]int{int(done), int(total)}
		}
	})
}

func (a *App) xxmiLaunchProgress(progress xxmi.LaunchProgress) {
	x := a.xxmiOperations
	importer := progress.Importer
	if importer == "" {
		return
	}
	if code := progress.WarningCode; code != "" {
		// A launch retried after a guard dialog reports the same warning again.
		if id := importer + ":" + code; !x.launchWarned[id] {
			x.launchWarned[id] = true
			a.toast(nil, kit.ToastWarning, T("page.setting.xxmi.builtin.launchWarnings."+code), "")
		}
	} else if warning := progress.Warning; warning != "" {
		if progress.Stage == "dependencies" {
			warning = T(dependencyText+"warning", "detail", warning)
			if s := a.main; s != nil && s.xxmi.importer.key == importer {
				s.xxmi.importer.dependencies.invalidate()
			}
		}
		a.toast(nil, kit.ToastWarning, warning, "")
	}

	stage := progress.Stage
	if stage == "" {
		return
	}
	// Every launch reports auto-update first, so a successful one starts the importer's failures afresh.
	switch {
	case progress.StepFailed && (stage == "auto-update" || stage == "mod-runtimes"):
		x.launchFailures[importer] = append(x.launchFailures[importer], stage)
	case stage == "auto-update":
		delete(x.launchFailures, importer)
	}
	switch {
	case stage == "auto-update" && progress.StepFailed:
		a.toast(nil, kit.ToastWarning, T("page.setting.xxmi.builtin.autoUpdateFailed", "importer", importer), "")
	case stage == "mod-runtimes" && progress.StepFailed:
		a.toast(nil, kit.ToastWarning, T("page.setting.xxmi.modRuntimes.autoUpdateFailed", "importer", importer), "")
	case stage == "ini-optimizer":
		if progress.Optimized > 0 {
			a.toast(nil, kit.ToastSuccess, T("page.setting.xxmi.builtin.optimized", "count", progress.Optimized), "")
		}
	}
	key := "xxmi-launch:" + importer
	if stage == "finish" || stage == "failed" || stage == "canceled" {
		for id := range x.launchWarned {
			if strings.HasPrefix(id, importer+":") {
				delete(x.launchWarned, id)
			}
		}
		if s := a.main; s != nil {
			s.endProgress(key)
			s.xxmi.overview.invalidate()
			s.xxmi.updates.invalidate()
			invalidateAll(s.xxmi.libsFailures)
			s.invalidateImporterFiles(importer)
		}
		return
	}
	status := "launchPreparing"
	switch stage {
	case "repair-package":
		status = "launchRepairingPackage"
	case "ensure-runtime":
		status = "launchDownloading"
	case "update-ini", "mod-runtimes", "dependencies", "game-tweaks", "ini-optimizer", "pre-launch":
		status = "launchConfiguring"
	case "elevate", "inject-launch", "post-load":
		status = "launchStarting"
	}
	if s := a.main; s != nil {
		s.showProgress(key, importer+" · "+T("page.setting.xxmi.builtin."+status))
	}
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

func packageProgress(pkg string, done, total float64) string {
	if strings.HasPrefix(pkg, "xxmi-libs") && total > 0 && done < total {
		return itoa(int(min(99, math.Round(done/total*100)))) + "%"
	}
	return downloadProgress(done, total)
}

func downloadProgress(done, total float64) string {
	if total > 0 {
		return itoa(int(min(100, math.Round(done/total*100)))) + "%"
	}
	return itoa(int(math.Round(done/(1024*1024)))) + " MiB"
}

func (s *App) xxmiFail(err error, operation string, fields map[string]any, message string) {
	if infra.IsCancellationError(err) {
		return
	}
	err = infra.ReportError(s.deps.Log, err, "XXMI", infra.Diagnostic{Operation: operation, Fields: fields})
	if message == "" || xxmiSecurityMessageKey(err) != "" || errors.Is(err, xxmi.ErrLibsNotCached) {
		message = xxmiFailureMessage(err)
	}
	detail := ""
	_, repairFailed := errors.AsType[*xxmi.PackageRepairError](err)
	if errors.Is(err, xxmi.ErrPackageRecordInvalid) || errors.Is(err, xxmi.ErrPackageRecordMissing) ||
		errors.Is(err, xxmi.ErrPackageMismatch) || errors.Is(err, xxmi.ErrPackageRepairRequired) ||
		(repairFailed && !errors.Is(err, xxmi.ErrPackageRepairChanged)) {
		detail = T("page.setting.xxmi.builtin.packageRepairHelp")
	}
	var rollback *xxmi.RuntimeRestoreRollbackError
	if errors.As(err, &rollback) {
		detail = T("page.setting.xxmi.builtin.runtimeRestoreRollbackFailed")
		if rollback.BackupFolder != "" {
			detail = T("page.setting.xxmi.builtin.runtimeRestoreBackup", "path", rollback.BackupFolder)
		}
	}
	s.toast(nil, kit.ToastError, message, detail)
}

func xxmiSecurityMessageKey(err error) string {
	switch {
	case errors.Is(err, xxmi.ErrUpdateSelectionChanged):
		return "updateSelectionChanged"
	case errors.Is(err, xxmi.ErrUpdateRollback):
		return "updateRecoveryRequired"
	case errors.Is(err, xxmi.ErrDefenderCleanupPending):
		return "defenderCleanupPending"
	case xxmi.IsFileBlock(err):
		if _, missing := errors.AsType[*xxmi.MissingWrittenFileError](
			err,
		); missing &&
			!platform.IsAntivirusBlockedFile(err) {
			return "fileBlock.suspected"
		}
		return "antivirusFileBlocked"
	case errors.Is(err, xxmi.ErrDefenderOperation):
		return "defenderFailed"
	case errors.Is(err, xxmi.ErrLibsVerification):
		return "libsVerificationFailed"
	}
	return ""
}

func xxmiFailureMessage(err error) string {
	const prefix = "page.setting.xxmi.builtin."
	switch key := xxmiSecurityMessageKey(err); {
	case key != "":
		return T(prefix + key)
	case errors.Is(err, xxmi.ErrPackageRecordMissing):
		return T(prefix + "packageRecordMissing")
	case errors.Is(err, xxmi.ErrPackageRecordInvalid):
		return T(prefix + "packageRecordInvalid")
	case errors.Is(err, xxmi.ErrPackageMismatch):
		return T(prefix + "packageMismatch")
	case errors.Is(err, xxmi.ErrPackageRepairRequired):
		return T(prefix + "packageRepairRequired")
	case errors.Is(err, xxmi.ErrPackageRepairChanged):
		return T(prefix + "packageRepairChanged")
	case errors.Is(err, windows.ERROR_DISK_FULL), errors.Is(err, windows.ERROR_HANDLE_DISK_FULL):
		return T(prefix + "diskFull")
	}
	var request *url.Error
	var status *github.StatusError
	var download *infra.DownloadHTTPError
	var httpErr *infra.HTTPError
	if errors.As(err, &request) || errors.As(err, &status) || errors.As(err, &download) || errors.As(err, &httpErr) {
		return T(prefix + "networkFailed")
	}
	if path, ok := errors.AsType[*os.PathError](err); ok && errors.Is(path, os.ErrPermission) {
		return T(prefix+"fileDenied", "path", path.Path)
	}
	if _, ok := errors.AsType[*xxmi.PackageRepairError](err); ok {
		if message := importerFolderMessage(err); message != "" {
			return message
		}
		return T(prefix + "packageRepairFailed")
	}
	return err.Error()
}

// libsDownloadAlert shows the failed download of a release the libraries selection of scope deploys, or a selection
// that cannot be resolved, as its launch fails the same way. It returns nil when there is neither. The shared
// selection itself is resolved without an importer folder, so failing to resolve its releases shows only after a
// change or download of the selection left releases uncached.
func (s *Shell) libsDownloadAlert(scope string, disabled bool) *fairy.El {
	importer := scope
	if scope == sharedLibsScope {
		importer = ""
	}
	failure := fetch(
		s,
		keyed(s.xxmi.libsFailures, scope),
		func(ctx context.Context) (*xxmi.LibsDownloadFailure, error) {
			return s.deps.XXMI.SelectedLibsDownloadFailure(ctx, importer)
		},
	)
	var detail string
	switch {
	case failure.err != nil:
		if scope == sharedLibsScope && !s.xxmi.sharedLibsUncached {
			return nil
		}
		detail = xxmiFailureMessage(failure.err)
	case failure.value != nil:
		detail = failure.value.Release + ": " + xxmiFailureMessage(failure.value.Err)
	default:
		return nil
	}
	const prefix = "page.setting.xxmi.builtin."
	id := "libs-download:" + scope
	return xxmiAlert(lucide.TriangleAlert, false, T(prefix+"libsNotCached"), detail,
		kit.Button(T(prefix+"retryDownload"), func() {
			s.applyLibsSelection(scope, id, func(ctx context.Context) error {
				return s.deps.XXMI.DownloadSelectedLibs(ctx, importer)
			})
		}, kit.Ghost, kit.Small, kit.Disabled(disabled), kit.Loading(s.xxmi.busy[id])))
}

// applyLibsSelection runs apply, a change or download of the libraries selection of scope, as the action id. The
// alert of scope shows releases that apply leaves uncached, so they do not fail the action.
func (s *Shell) applyLibsSelection(scope, id string, apply func(context.Context) error) {
	x := s.xxmiOperations
	s.runXXMIAction(id, func(ctx context.Context) error {
		err := apply(ctx)
		uncached := errors.Is(err, xxmi.ErrLibsNotCached)
		if scope == sharedLibsScope && (err == nil || uncached) {
			fairy.Go(func() { x.sharedLibsUncached = uncached })
		}
		if uncached && !xxmi.IsFileBlock(err) {
			return nil
		}
		return err
	}, s.refreshXXMI, nil, func(err error) {
		if !errors.Is(err, xxmi.ErrLibsNotCached) {
			s.applyLibsSelection(scope, id, apply)
			return
		}
		importer := scope
		if scope == sharedLibsScope {
			importer = ""
		}
		s.applyLibsSelection(
			scope,
			"libs-download:"+scope,
			func(ctx context.Context) error { return s.deps.XXMI.DownloadSelectedLibs(ctx, importer) },
		)
	})
}

// xxmiAction runs work in the background while the control named id shows as busy. A failure is reported as a
// toast with the text message returns, or the error text when message is nil; done runs on the UI thread after a
// success.
func (s *Shell) xxmiAction(id string, work func(context.Context) error, done func(), message func(error) string) {
	s.runXXMIAction(id, work, done, message, nil)
}

func (s *Shell) xxmiInstall(id string, work func(context.Context) error, done func(), message func(error) string) {
	s.runXXMIAction(id, work, done, message, func(error) { s.xxmiInstall(id, work, done, message) })
}

func (s *Shell) runXXMIAction(
	id string,
	work func(context.Context) error,
	done func(),
	message func(error) string,
	retry func(error),
) {
	x := &s.xxmi
	if x.busy[id] {
		return
	}
	x.busy[id] = true
	s.backgroundXXMI(func(ctx context.Context) {
		err := work(ctx)
		fairy.Go(func() {
			delete(x.busy, id)
			if main := s.main; main != nil && main != s {
				main.refreshXXMI()
				if main.mods.started {
					main.loadGames(false)
				}
			}
			if err != nil {
				action := "install"
				switch id {
				case "install-updates", "install-all-updates", "update-legacy":
					action = "update"
				case "import-external":
					action = "import"
				}
				if retry != nil && s.ctx.Err() == nil && s.showFileBlock(err, id, action, func() { retry(err) }) {
					s.refreshXXMI()
					return
				}
				text := ""
				if message != nil {
					text = message(err)
				}
				s.xxmiFail(err, id, nil, text)
				return
			}
			if done != nil && s.ctx.Err() == nil {
				done()
			}
		})
	})
}

func (a *App) backgroundXXMI(work func(context.Context)) {
	runAfter(a.ctx, a.deps.Ready, work)
}

// pickFile shows the open dialog in the background and runs picked on the UI thread with the chosen paths.
func (s *Shell) pickFile(options platform.OpenDialogOptions, picked func(paths []string)) {
	s.pickFileSettled(options, picked, nil)
}

// pickFileSettled is pickFile that also calls settled on the UI thread when the dialog closes, picked or not,
// before picked runs.
func (s *Shell) pickFileSettled(options platform.OpenDialogOptions, picked func(paths []string), settled func()) {
	go func() {
		result, err := s.deps.Dialog.ShowOpenDialog(options)
		fairy.Go(func() {
			if settled != nil {
				settled()
			}
			if err != nil {
				s.xxmiFail(err, "open-dialog", map[string]any{"role": options.Role}, "")
				return
			}
			if !result.Canceled && len(result.FilePaths) > 0 {
				picked(result.FilePaths)
			}
		})
	}()
}

func (s *Shell) xxmiOverview() *query[xxmi.Overview] {
	return fetch(s, &s.xxmi.overview, s.deps.XXMI.GetOverview)
}

func (s *Shell) xxmiExternal() bool {
	q := &s.xxmi.overview
	return q.loaded && q.value.LauncherMode == xxmi.LauncherExternal
}

func (s *Shell) xxmiUpdates() []xxmi.UpdateStatus {
	q := &s.xxmi.overview
	if !q.loaded || !q.value.Configured || s.xxmiExternal() {
		return s.xxmi.updates.value
	}
	return fetchFresh(s, &s.xxmi.updates, releaseMaxAge, func(ctx context.Context) ([]xxmi.UpdateStatus, error) {
		return s.deps.XXMI.CheckUpdates(ctx, false)
	}).value
}

// installableUpdates lists each available unpinned package once; a shared package appears once per importer.
func installableUpdates(updates []xxmi.UpdateStatus) []xxmi.UpdateStatus {
	var out []xxmi.UpdateStatus
	for _, entry := range updates {
		if !entry.Available || entry.Pinned {
			continue
		}
		index := slices.IndexFunc(out, func(u xxmi.UpdateStatus) bool {
			return u.Package == entry.Package
		})
		if index < 0 {
			out = append(out, entry)
			continue
		}
		if entry.LibsProvider != "" && entry.DeployedVersion != "" &&
			(out[index].DeployedVersion == "" || entry.DeployedAt.After(out[index].DeployedAt) ||
				entry.DeployedAt.Equal(out[index].DeployedAt) && entry.Importer < out[index].Importer) {
			out[index] = entry
		}
	}
	return out
}

// importerUpdates leaves out pinned packages, which installing skips, and shared libraries, which update every
// importer following them and are offered on the manage page.
func importerUpdates(updates []xxmi.UpdateStatus, key string) []xxmi.UpdateStatus {
	var out []xxmi.UpdateStatus
	for _, entry := range updates {
		if entry.Importer == key && entry.Available && !entry.Pinned && !entry.Shared {
			out = append(out, entry)
		}
	}
	return out
}

func (s *Shell) xxmiReleases(
	key string,
	read func(context.Context) ([]xxmi.ReleaseInfo, error),
) *query[[]xxmi.ReleaseInfo] {
	return fetchFresh(s, keyed(s.xxmi.releases, key), releaseMaxAge, read)
}

func (s *Shell) packageReleases(pkg string) *query[[]xxmi.ReleaseInfo] {
	return s.xxmiReleases("package:"+pkg, func(ctx context.Context) ([]xxmi.ReleaseInfo, error) {
		return s.deps.XXMI.ListReleases(ctx, pkg)
	})
}

func (s *Shell) libsProviderReleases(provider string) *query[[]xxmi.ReleaseInfo] {
	return s.xxmiReleases("libs:"+provider, func(ctx context.Context) ([]xxmi.ReleaseInfo, error) {
		return s.deps.XXMI.GetLibsProviderReleases(ctx, provider)
	})
}

func (s *Shell) importerConfig(key string) *query[xxmi.ImporterConfig] {
	return fetch(s, keyed(s.xxmi.configs, key), func(ctx context.Context) (xxmi.ImporterConfig, error) {
		return s.deps.XXMI.GetImporterConfig(ctx, key)
	})
}

func findImporter(ov xxmi.Overview, key string) *xxmi.EnabledImporter {
	for i := range ov.Importers {
		if ov.Importers[i].Key == key {
			return &ov.Importers[i]
		}
	}
	return nil
}

// navigateXXMI opens a page of the XXMI screen from a path below /xxmi.
func (s *Shell) navigateXXMI(path string) {
	page := strings.Trim(strings.TrimPrefix(path, string(RouteXXMI)), "/")
	if page != xxmiReShadePage && page != xxmiOptiScalerPage && !slices.Contains(importerKeys, page) {
		page = xxmiManagePage
	}
	s.openXXMIPage(page)
}

// openXXMIPage switches the XXMI page, asking first when the importer page has unsaved changes.
func (s *Shell) openXXMIPage(page string) {
	x := &s.xxmi
	if page == x.page {
		return
	}
	if s.leaveImporterPage(func() { s.openXXMIPage(page) }) {
		return
	}
	if page == xxmiOptiScalerPage && x.optiEditor != nil {
		x.optiEditor.settings.invalidate()
	}
	x.page = page
}

func (s *Shell) xxmiPage(cx *fairy.Cx) *fairy.El {
	t := kit.T()
	x := &s.xxmi
	overview := s.xxmiOverview()
	external := s.xxmiExternal()
	if external && x.page != xxmiManagePage {
		x.page = xxmiManagePage
	}

	var body *fairy.El
	switch x.page {
	case xxmiManagePage:
		switch {
		case overview.loaded:
			body = s.xxmiManagePage()
		case overview.err != nil:
			body = fairy.Col(
				fairy.Text(overview.err.Error()).Color(t.Destructive).Wrap().TextAlign(fairy.TextCenter),
				kit.Button(T("g.retry"), overview.invalidate, kit.Ghost, kit.Icon(lucide.RefreshCw)),
			).Grow(1).Center().Gap(8).Pad(16)
		default:
			body = fairy.Box(kit.Spinner(20)).Grow(1).Center()
		}
	case xxmiOptiScalerPage:
		body = s.optiScalerPage()
	case xxmiReShadePage:
		body = s.reshadeSettingsPage()
	default:
		body = s.importerSettingsPage(x.page)
	}

	row := fairy.Row().WFull().HFull()
	if overview.loaded && !external {
		row.Child(s.xxmiSidebar())
	}
	s.xxmiDialogs(cx)
	var recovery *fairy.El
	if overview.loaded && overview.value.RecoveryBlock != nil {
		message, _ := fileBlockMessage(overview.value.RecoveryBlock)
		recovery = xxmiAlert(lucide.TriangleAlert, false, T(blockPrefix+"recovery"), message,
			kit.Button(T(blockPrefix+"history"), s.openProtectionHistory, kit.Ghost, kit.Small),
			kit.Button(T("g.retry"), func() {
				s.xxmiAction("recover-update", s.deps.XXMI.RecoverPendingUpdate, s.refreshXXMI, nil)
			}, kit.Default, kit.Small, kit.Loading(x.busy["recover-update"])))
	}
	return row.Child(fairy.Col(s.xxmiHeader(), recovery, body.Key("xxmi.page:"+x.page)).Grow(1).MinW(0).HFull().
		Fill(t.Background.Alpha(0.7)))
}

func (s *Shell) xxmiHeader() *fairy.El {
	t := kit.T()
	x := &s.xxmi
	q := &x.overview
	header := fairy.Row(fairy.Text("XXMI").Font(monoFont).FontSize(12).LineHeight(16).Medium()).H(40).Shrink(0).
		PadXY(16, 0).Gap(12).Align(fairy.Center).BorderEdges(0, 0, 1, 0, t.Border)

	header.Child(fairy.Spacer())

	mode := ""
	if q.loaded {
		mode = string(xxmi.LauncherBuiltin)
		if q.value.LauncherMode == xxmi.LauncherExternal {
			mode = string(xxmi.LauncherExternal)
		}
	}
	const busyPrefix = "set-launcher-mode:"
	switching := ""
	for _, value := range []xxmi.LauncherMode{xxmi.LauncherBuiltin, xxmi.LauncherExternal} {
		if x.busy[busyPrefix+string(value)] {
			switching = string(value)
		}
	}
	busy := switching != ""
	toggle := xxmiButtonGroup(mode, switching, []kit.Item{
		{Value: string(xxmi.LauncherBuiltin), Label: T("page.setting.xxmi.launcherMode.builtin"),
			Disabled: !q.loaded || mode == string(xxmi.LauncherBuiltin) || busy},
		{
			Value:    string(xxmi.LauncherExternal),
			Label:    T("page.setting.xxmi.launcherMode.external"),
			Disabled: !q.loaded || mode == string(xxmi.LauncherExternal) || busy,
		},
	}, func(value string) {
		if !q.loaded || value == mode || busy {
			return
		}
		apply := func() {
			s.xxmiAction(busyPrefix+value, func(ctx context.Context) error {
				return s.deps.XXMI.SetLauncherMode(ctx, xxmi.LauncherMode(value))
			}, s.refreshXXMI, nil)
		}
		if !s.leaveImporterPage(apply) {
			apply()
		}
	}, kit.SizeXS)
	return header.Child(toggle.Label(T("page.setting.xxmi.launcherMode.title")))
}

// xxmiButtonGroup shows items as a segmented choice bar with value checked; the item named by loading shows a spinner.
func xxmiButtonGroup(value, loading string, items []kit.Item, onChange func(string), size kit.Size) *fairy.El {
	t := kit.T()
	group := fairy.Row().Gap(4).Pad(2).Radius(t.RadiusLg()).Fill(t.Muted).Role(fairy.RoleGroup).Shrink(0)
	scale := kit.Option(nil)
	if size == kit.SizeXS {
		scale = kit.XS
	}
	for _, item := range items {
		active := item.Value == value
		variant := kit.Ghost
		if active {
			variant = kit.Default
		}
		button := kit.Button(item.Label, func() { onChange(item.Value) }, variant, scale, kit.Disabled(item.Disabled),
			kit.Loading(loading != "" && item.Value == loading)).
			Key(item.Value).Checked(active)
		group.Child(button)
	}
	return group
}

func xxmiTabs(value string, items []kit.Item, onChange func(string), line bool) *fairy.El {
	t := kit.T()
	list := fairy.Row().MinH(32).Pad(3).Align(fairy.Center).Role(fairy.RoleTabList).FocusGroup()
	if line {
		list.WFull().Gap(4)
	} else {
		list.Radius(t.RadiusLg()).Fill(t.Muted)
	}
	for _, item := range items {
		active := item.Value == value
		ink := t.Foreground.Alpha(0.6)
		if t.Dark {
			ink = t.MutedForeground
		}
		if active {
			ink = t.Foreground
		}
		tab := fairy.Row(fairy.Text(item.Label).FontSize(14).LineHeight(20).Medium().NoWrap()).Key(item.Value).
			H(25).PadXY(8, 2).Align(fairy.Center).Justify(fairy.JustifyCenter).Radius(t.RadiusMd()).
			Border(1, fairy.Transparent).Color(ink).Role(fairy.RoleTab).Selected(active).Animate(motion.Fast)
		if line {
			tab.Grow(1).Basis(0).MinW(0)
			if active {
				tab.Child(fairy.Box().H(2).Left(0).Right(0).Bottom(-5).Fill(t.Foreground))
			}
		} else if active {
			tab.Fill(t.Background).Shadow(0, 1, 3, 0, fairy.RGBA(0, 0, 0, 0.1)).
				Shadow(0, 1, 2, -1, fairy.RGBA(0, 0, 0, 0.1))
			if t.Dark {
				tab.Fill(opacity(t.Input, 0.3)).Border(1, t.Input)
			}
		}
		if item.Disabled {
			tab.Disabled(true).Opacity(0.5)
		} else {
			tab.Focusable().FocusSelected(active).FocusVisibleBorder(t.Ring).FocusRing(3, t.Ring.Alpha(0.5)).
				HoverColor(t.Foreground).Cursor(fairy.CursorPointer).OnClick(func() { onChange(item.Value) })
		}
		list.Child(tab)
	}
	return list
}

func (s *Shell) xxmiSidebar() *fairy.El {
	t := kit.T()
	x := &s.xxmi
	ov := x.overview.value
	updates := s.xxmiUpdates()

	var manageIndicator *fairy.El
	if len(x.busy) > 0 || s.installingUpdates() {
		manageIndicator = fairy.Box(kit.Spinner(14).Color(t.MutedForeground)).Size(24, 20).Shrink(0).Center().
			Role(fairy.RoleProgressBar).Label(T("page.setting.xxmi.builtin.operationInProgress"))
	} else if pending := len(installableUpdates(updates)); pending > 0 {
		manageIndicator = kit.Badge(itoa(pending))
	}

	navRow := func(page string, icon *fairy.El, label string, indicator *fairy.El) *fairy.El {
		active := x.page == page
		row := fairy.Row(icon, fairy.Text(label).FontSize(14).LineHeight(20).Grow(1).MinW(0).Ellipsis()).
			Child(indicator).
			Key("xxmi.nav:"+page).
			PadXY(8, 8).
			Gap(10).
			Align(fairy.Center).
			Radius(6).
			Color(t.SidebarForeground).
			HoverFill(t.SidebarAccent).
			Animate(motion.Fast).
			Cursor(fairy.CursorPointer).
			Focusable().
			FocusRing(3, t.Ring.Alpha(0.5)).
			Label(label).
			Selected(active).
			OnClick(func() { s.openXXMIPage(page) })
		if active {
			row.Fill(t.SidebarAccent).Color(t.SidebarAccentForeground)
		}
		return row
	}
	reshadeIcon := fairy.Box().Size(16, 16).Shrink(0)
	if img := fairy.Images.Sized("xxmi.asset:reshade.webp", 16, 16, fairy.FitContain, func() ([]byte, error) {
		return xxmiAssets.ReadFile("assets/xxmi/reshade.webp")
	}); img != nil {
		reshadeIcon.Child(fairy.ImageEl(img).WFull().HFull().Fit(fairy.FitContain))
	}

	var installed, uninstalled []string
	for _, key := range importerKeys {
		if findImporter(ov, key) != nil {
			installed = append(installed, key)
		} else {
			uninstalled = append(uninstalled, key)
		}
	}
	checkLabel := T("page.setting.xxmi.builtin.checkUpdates")
	importers := fairy.Col(
		fairy.Row(
			fairy.Text(strings.ToUpper(T("page.setting.xxmi.builtin.importers"))).
				FontSize(10).
				LineHeight(15).
				LetterSpacing(1).
				Medium().
				Color(t.MutedForeground).
				Grow(1),
			kit.IconButton(lucide.RefreshCw, s.checkXXMIUpdates, kit.XS,
				kit.Loading(x.busy["check-updates"]), kit.Tooltip(checkLabel)).Label(checkLabel),
		).PadEdges(0, 8, 2, 8).Align(fairy.Center),
	).Gap(2)
	for _, key := range installed {
		importers.Child(s.xxmiImporterRow(key))
	}
	if len(uninstalled) > 0 {
		// The section stays open while its importer page shows, so the active row stays visible.
		open := x.showUninstalled || slices.Contains(uninstalled, x.page)
		turn := float32(0)
		if open {
			turn = math.Pi / 2
		}
		label := T("page.setting.xxmi.builtin.notInstalled")
		importers.Child(fairy.Row(
			fairy.Icon(lucide.ChevronRight).Size(14, 14).Rotate(turn).ScaleMotion(motion.Snappy),
			fairy.Text(label).LineHeight(16).Grow(1),
			fairy.Text(itoa(len(uninstalled))).LineHeight(16),
		).Key("xxmi.uninstalled").PadXY(8, 4).Gap(4).Align(fairy.Center).Radius(6).FontSize(12).Color(t.MutedForeground).
			HoverFill(t.SidebarAccent).Animate(motion.Fast).Cursor(fairy.CursorPointer).Focusable().
			FocusRing(3, t.Ring.Alpha(0.5)).Label(label).Expanded(open).
			OnClick(func() { x.showUninstalled = !open }).MarginEdges(6, 0, 0, 0))
		if open {
			for _, key := range uninstalled {
				importers.Child(s.xxmiImporterRow(key))
			}
		}
	}

	return fairy.Col(
		fairy.Col(
			navRow(xxmiManagePage, fairy.Icon(xxmiLayoutDashboard).Size(16, 16).Color(t.MutedForeground),
				T("page.setting.xxmi.builtin.manage"), manageIndicator),
			navRow(xxmiReShadePage, reshadeIcon, T("page.setting.xxmi.builtin.reshade.title"), nil),
			navRow(
				xxmiOptiScalerPage,
				fairy.Icon(lucide.Scaling).Size(16, 16).Color(t.MutedForeground),
				"OptiScaler",
				nil,
			),
		).Gap(2),
		importers,
	).W(256).HFull().Shrink(0).PadXY(8, 12).Gap(12).ScrollY().
		Fill(t.Background.Alpha(0.5)).BorderEdges(0, 1, 0, 0, t.Border)
}

func (s *Shell) checkXXMIUpdates() {
	x := &s.xxmi
	var result []xxmi.UpdateStatus
	s.xxmiAction("check-updates", func(ctx context.Context) error {
		var err error
		result, err = s.deps.XXMI.CheckUpdates(ctx, true)
		return err
	}, func() {
		s.refreshXXMI()
		x.updates.set(result)
		if len(installableUpdates(result)) == 0 {
			s.toasts.Show(kit.ToastSuccess, T("page.setting.xxmi.builtin.noUpdates"), "")
		}
	}, nil)
}

func (s *Shell) xxmiImporterRow(key string) *fairy.El {
	t := kit.T()
	x := &s.xxmi
	importer := findImporter(x.overview.value, key)
	active := x.page == key

	title := fairy.Row(fairy.Text(key).FontSize(14).LineHeight(20).Medium().Ellipsis().MinW(0)).
		Gap(6).
		Align(fairy.Center)
	var parts []string
	if importer != nil {
		if version := importer.PackageInfo.DeployedVersion; version != "" {
			title.Child(fairy.Text(version).FontSize(12).LineHeight(16).Color(t.MutedForeground).NoWrap().Shrink(0))
		}
		if importer.Running {
			running := T("page.setting.xxmi.builtin.running")
			title.Child(fairy.Box().Size(8, 8).Shrink(0).Radius(4).Fill(t.Success).Label(running))
		}
		if importer.Mode == xxmi.RuntimeLegacy {
			parts = append(parts, "3DMigoto")
		}
	}
	if importer == nil || importer.PackageInfo.DeployedVersion == "" {
		parts = append(parts, T("page.setting.xxmi.builtin.notInstalled"))
	}
	if importer != nil && importer.CustomDLL {
		parts = append(parts, T("page.setting.xxmi.builtin.customDll"))
	}

	content := fairy.Col(title).Gap(2).Grow(1).MinW(0)
	if len(parts) > 0 {
		content.Child(fairy.Text(strings.Join(parts, " · ")).FontSize(12).LineHeight(16).Color(t.MutedForeground).
			Ellipsis())
	}
	open := fairy.Row(
		s.importerIcon(key, 32),
		content,
	).Grow(1).MinW(0).Gap(10).Pad(8).Align(fairy.Center).Cursor(fairy.CursorPointer).Focusable().FocusRing(3, t.Ring.Alpha(0.5)).
		Label(key).Selected(active).
		OnClick(func() { s.openXXMIPage(key) })
	row := fairy.Row(open).Key("xxmi.importer:"+key).Gap(4).Align(fairy.Center).Radius(6).PadEdges(0, 6, 0, 0).
		Color(t.SidebarForeground).HoverFill(t.SidebarAccent).Animate(motion.Fast)
	if active {
		row.Fill(t.SidebarAccent).Color(t.SidebarAccentForeground)
	}
	if importer == nil {
		return row
	}
	if len(importerUpdates(x.updates.value, key)) > 0 {
		label := T("page.setting.xxmi.builtin.updateAvailable")
		row.Child(kit.IconButton(lucide.CircleArrowUp, func() { x.updateTarget = key }, kit.Small,
			kit.Disabled(importer.Running || s.installingUpdates() || x.guard.starting[key]),
			kit.Loading(s.updatingImporter(key)), kit.Tooltip(label)).Label(label).Color(t.Primary).
			HoverColor(t.Primary))
	}
	if wait := x.guard.waits[key]; wait != nil {
		return row.Child(wait.iconButton(kit.Small))
	}
	launch := T("page.setting.xxmi.builtin.launch")
	unsaved := x.importer.key == key && x.importer.dirty(s.importerConfig(key))
	tip := launch
	if unsaved {
		tip = T("page.setting.xxmi.builtin.unsavedChanges")
	}
	return row.Child(kit.IconButton(
		lucide.Play,
		func() { s.startImporter(key) },
		kit.Small,
		kit.Disabled(
			importer.Running || x.guard.resuming || unsaved || (x.importer.key == key && x.importer.saving),
		),
		kit.Loading(x.guard.starting[key]),
		kit.Tooltip(tip),
	).Label(launch))
}

// importerIcon shows the importer's custom icon when one is set and readable, and its bundled icon otherwise.
func (s *Shell) importerIcon(key string, size float32) *fairy.El {
	x := &s.xxmi
	icons := fetch(s, &x.icons, s.deps.XXMI.GetImporterIcons)
	var img *fairy.Image
	for _, icon := range icons.value {
		if icon.Key != key || !icon.Custom || icon.Unavailable || icon.Path == "" {
			continue
		}
		// A custom icon is named by its content hash, so the key carries the read that listed it to try a
		// refreshed list again after a failure.
		cacheKey := fmt.Sprint("xxmi.icon:", icon.Path, ":", icons.seq)
		if fairy.Images.SizedErr(cacheKey, size, size, fairy.FitContain) == nil {
			path := icon.Path
			img = fairy.Images.Sized(cacheKey, size, size, fairy.FitContain, func() ([]byte, error) {
				return os.ReadFile(path)
			})
		}
	}
	if img == nil {
		file := strings.ToLower(key) + ".png"
		if !slices.Contains(importerKeys, key) {
			file = "gimi.png"
		}
		img = fairy.Images.Sized("xxmi.asset:"+file, size, size, fairy.FitContain, func() ([]byte, error) {
			return xxmiAssets.ReadFile("assets/xxmi/" + file)
		})
	}
	box := fairy.Box().Size(size, size).Shrink(0).Role(fairy.RoleHidden)
	if img != nil {
		box.Child(fairy.ImageEl(img).WFull().HFull().Fit(fairy.FitContain).Radius(6))
	}
	return box
}

func (s *Shell) xxmiDialogs(cx *fairy.Cx) {
	x := &s.xxmi
	if x.updateTarget != "" {
		key := x.updateTarget
		updates := importerUpdates(x.updates.value, key)
		s.xxmiUpdateDialog(cx, key, updates, T("page.setting.xxmi.builtin.installUpdates"), x.busy["install-updates"],
			s.installingUpdates(), func() {
				if s.installingUpdates() {
					return
				}
				s.xxmiInstall("install-updates", func(ctx context.Context) error {
					return s.deps.XXMI.InstallSelectedUpdates(ctx, key, updates, nil)
				}, func() {
					x.updateTarget = ""
					s.refreshXXMI()
				}, importerFolderMessage)
			}, func() { x.updateTarget = "" })
	}
	s.manageDialogs(cx)
	s.importerDialogs(cx)
	s.reshadeDialogs(cx)
}

// xxmiUpdateDialog lists an importer's updates with their release notes before installing them. busy is this
// dialog's own install; blocked is any other install, which only disables the confirm button.
func (s *Shell) xxmiUpdateDialog(cx *fairy.Cx, importer string, updates []xxmi.UpdateStatus, confirmLabel string,
	busy, blocked bool, onConfirm, onClose func(),
) {
	t := kit.T()
	list := fairy.Col().Gap(12).MaxH(384).ScrollY()
	for _, entry := range updates {
		item := fairy.Col(fairy.Text(updateLine(entry)).Font(monoFont).FontSize(12).LineHeight(16).Wrap()).
			Gap(8).
			Pad(12).
			Radius(8).
			Fill(t.Muted.Alpha(0.5))
		releases := s.packageReleases(entry.Package)
		for _, release := range releases.value {
			if release.Version == entry.LatestVersion && release.Notes != "" {
				item.Child(
					fairy.Col(fairy.Text(release.Notes).FontSize(12).LineHeight(16).Color(t.MutedForeground).Wrap()).
						MaxH(192).
						ScrollY(),
				)
			}
		}
		list.Child(item)
	}
	description := T("page.setting.xxmi.builtin.updateDialogDescription")
	if slices.ContainsFunc(updates, xxmi.UpdateStatus.DisplayDowngrade) {
		description = T("page.setting.xxmi.builtin.updateDialogDowngradeDescription")
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:       T("page.setting.xxmi.builtin.updateDialogTitle", "importer", importer),
		Description: description,
		Body: fairy.Col(list, xxmiDialogButtons(
			kit.Button(T("g.cancel"), onClose, kit.Ghost, kit.Disabled(busy)),
			kit.Button(confirmLabel, onConfirm, kit.Icon(lucide.Download), kit.Disabled(blocked && !busy),
				kit.Loading(busy)),
		)).Gap(16),
		Width: 448,
		OnClose: func() {
			if !busy {
				onClose()
			}
		},
		Key: "xxmi.update-dialog",
	})
}

func xxmiDialogButtons(actions ...*fairy.El) *fairy.El {
	if len(actions) > 0 {
		actions[0].AutoFocus()
	}
	return fairy.Row(actions...).Wrap().Gap(8).RowGap(8).Justify(fairy.JustifyEnd)
}

func updateLine(entry xxmi.UpdateStatus) string {
	const prefix = "page.setting.xxmi.builtin."
	installed := entry.Installed
	if installed == "" {
		installed = T(prefix + "notInstalled")
	}
	name, source := xxmi.SplitImporterPackageID(entry.Package)
	if source != "" {
		name += " (" + T(prefix+"packageSources."+source) + ")"
	}
	if entry.LibsProvider != "" {
		name = T(prefix+"libs") + " (" + T(prefix+"libsProviders."+entry.LibsProvider) + ")"
		installed = entry.DeployedVersion
		if entry.UpdatesPin && entry.Installed != entry.DeployedVersion {
			if entry.DeployedVersion != "" {
				name += " · " + T(prefix+"updateDeployedVersion", "version", entry.DeployedVersion)
			}
			installed = T(prefix+"updatePinnedVersion", "version", entry.Installed)
		}
	}
	line := name + ": "
	if installed != "" && installed != entry.LatestVersion {
		line += installed + " → "
	}
	line += entry.LatestVersion
	if entry.DisplayDowngrade() {
		line += " (" + T(prefix+"downgrade") + ")"
	}
	return line
}

// xxmiAlert is a bordered notice with an icon, an optional title and trailing controls.
func xxmiAlert(icon *svg.Vector, danger bool, title, body string, actions ...*fairy.El) *fairy.El {
	t := kit.T()
	ink := t.Foreground
	if danger {
		ink = t.Destructive
	}
	text := fairy.Col().Gap(2).Grow(1).MinW(0)
	if title != "" {
		text.Child(fairy.Text(title).FontSize(14).LineHeight(20).Medium().Color(ink).Wrap())
	}
	if body != "" {
		bodyInk := t.MutedForeground
		if danger {
			bodyInk = t.Destructive.Alpha(0.9)
		}
		text.Child(fairy.Text(body).FontSize(14).LineHeight(20).Color(bodyInk).Wrap())
	}
	row := fairy.Row(fairy.Icon(icon).Size(16, 16).Color(ink).Shrink(0).MarginEdges(2, 0, 0, 0), text).
		Gap(8).PadXY(10, 8).Align(fairy.Start).Fill(t.Card).Color(t.CardForeground).Radius(8).Border(1, t.Border)
	if len(actions) > 0 {
		row.Child(fairy.Row(actions...).Gap(8).Shrink(0).AlignSelf(fairy.Center))
	}
	return row
}

// toggleRow is a switch row whose nested rows show only while it is on, so disabled inputs never pile up.
func toggleRow(
	title, description string,
	on bool,
	onChange func(bool),
	disabled bool,
	children ...*fairy.El,
) *fairy.El {
	t := kit.T()
	row := settingRow(title, description, kit.Switch(on, onChange, kit.Disabled(disabled)).Label(title))
	if !on || len(children) == 0 {
		return row
	}
	return fairy.Col(row.Pad(0), fairy.Col(children...).Gap(12).Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5))).
		Gap(12).PadXY(0, 12)
}

func selectRow(id, title, description, value string, items []kit.Item, onChange func(string), opts ...kit.Option,
) *fairy.El {
	return settingRow(title, description, kit.Select(id, value, items, onChange,
		append([]kit.Option{kit.Label(title)}, opts...)...).MinW(176).MaxW(320))
}

func plainItems(values ...string) []kit.Item {
	items := make([]kit.Item, 0, len(values))
	for _, value := range values {
		items = append(items, kit.Item{Value: value, Label: value})
	}
	return items
}

// xxmiSettingsLoaded loads the settings the XXMI pages show; until then their rows show nothing.
func (s *Shell) xxmiSettingsLoaded() bool {
	return s.settingsLoaded(setting.KeyXXMIAutoUpdate, setting.KeyXXMIIncludePrereleases, setting.KeyXXMILaunchGuard,
		setting.KeyXXMILaunchGuardDcr, setting.KeyXXMILaunchGuardSmoothMotion, setting.KeyXXMILaunchGuardLogging,
		setting.KeyXXMILaunchGuardTextures, setting.KeyXXMILaunchGuardShaderCache)
}

func (s *Shell) launchGuardSettings() *fairy.El {
	if !s.xxmiSettingsLoaded() {
		return fairy.Box()
	}
	const prefix = "page.setting.xxmi.launchGuard."
	rows := []struct{ key, name string }{
		{setting.KeyXXMILaunchGuardDcr, "dcr"},
		{setting.KeyXXMILaunchGuardSmoothMotion, "smoothMotion"},
		{setting.KeyXXMILaunchGuardLogging, "logging"},
		{setting.KeyXXMILaunchGuardTextures, "textures"},
	}
	// Launches through XXMI Launcher do not check the shader cache.
	if !s.xxmiExternal() {
		rows = append(rows, struct{ key, name string }{setting.KeyXXMILaunchGuardShaderCache, "shaderCache"})
	}
	var guards []*fairy.El
	for _, guard := range rows {
		guards = append(guards, toggleRow(T(prefix+guard.name), T(prefix+guard.name+"Description"),
			s.boolSetting(guard.key), func(on bool) { s.setSetting(guard.key, on) }, false).Pad(0))
	}
	return settingsGroup(T(prefix+"title"), toggleRow(T(prefix+"enabled"), T(prefix+"enabledDescription"),
		s.boolSetting(setting.KeyXXMILaunchGuard), func(on bool) { s.setSetting(setting.KeyXXMILaunchGuard, on) },
		false, guards...))
}
