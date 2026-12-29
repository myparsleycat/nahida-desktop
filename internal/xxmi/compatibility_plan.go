package xxmi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

type DesktopUpdates interface {
	CheckRelease(context.Context, bool, func(context.Context, compatibility.Manifest) error) error
	CompatibleRelease(
		context.Context,
		bool,
		func(context.Context, compatibility.Manifest) error,
	) (compatibility.Manifest, error)
	RestartForCompatibility(context.Context, string, string) error
}

func (x *XXMI) UseDesktopUpdates(data []byte, engine DesktopUpdates) error {
	app, err := compatibility.ParseDesktop(data, strings.TrimPrefix(platform.AppVersion, "v"))
	if err != nil {
		return err
	}
	x.desktop = app
	x.desktopUpdates = engine
	x.resumeToken = os.Getenv("NHD_UPDATE_RESUME")
	x.pendingResume.Store(x.resumeToken != "")
	if x.resumeToken == "" {
		x.clearResume()
	}
	if err := os.Unsetenv("NHD_UPDATE_RESUME"); err != nil {
		return err
	}
	return nil
}

type updateRequest struct {
	Importer  string
	Targets   []UpdateStatus
	Manual    *InstallImporterPackageInput
	Launch    bool
	Options   LaunchOptions
	D3DX      map[string]string
	Automatic bool
	Settings  *ImporterConfig
	SharedPin string
}

type gameSelection struct {
	key                            string
	original                       ImporterConfig
	settings                       bool
	cfg                            ImporterConfig
	pkg, dll                       releaseIdentity
	pin, custom                    string
	requestedPackage, requestedDLL string
}

func (x *XXMI) selection(ctx context.Context, key string, cfg ImporterConfig) (gameSelection, error) {
	g := gameSelection{key: key, cfg: cfg}
	source, _ := PackageSource(key, cfg)
	g.pkg = releaseIdentity{"importer:" + key, source, ""}
	if installed := selectedInstalledPackage(key, cfg); installed != nil {
		g.pkg.Version = normalizeVersion(*installed)
	}
	provider, err := x.libsProvider(ctx, cfg)
	if err != nil {
		return g, err
	}
	g.dll = releaseIdentity{compatibility.DLL, provider.id, ""}
	if cfg.Mode != RuntimeXXMI {
		return g, nil
	}
	g.pin, _, err = x.libsPin(ctx, cfg)
	if err != nil {
		return g, err
	}
	g.custom, err = x.customDLLID(ctx, cfg)
	if err != nil {
		return g, err
	}
	if g.custom != "" {
		root, err := x.cacheRoot()
		if err != nil {
			return g, err
		}
		_, data, err := readCustomDLL(root, g.custom)
		if err != nil {
			return g, err
		}
		g.custom = hashBytes(data)
	}
	if g.custom == "" && cfg.Migoto.UnsafeMode {
		kept, err := x.launchesCustomDLL(ctx, cfg)
		if err != nil {
			return g, err
		}
		if kept {
			data, err := os.ReadFile(filepath.Join(cfg.ImporterFolder, customDLLName))
			if err != nil {
				return g, err
			}
			g.custom = hashBytes(data)
		}
	}
	client, err := x.settingsClient()
	if err != nil {
		return g, err
	}
	row, err := client.XXMIPackages.Get(ctx, provider.packageID())
	if err != nil {
		return g, err
	}
	if provider.overlayPackage != "" {
		if g.pin != "" {
			g.dll.Version, err = x.resolveProviderDLLVersion(ctx, provider, g.pin, cfg.ImporterFolder)
			if err != nil {
				return g, err
			}
		} else {
			g.dll.Version = x.selectedProviderVersion(
				provider,
				row,
				deployedProviderVersion(cfg.ImporterFolder, provider),
			)
		}
	} else {
		g.dll.Version = g.pin
		if g.pin == "" {
			deployed, _ := deployedLibsVersion(cfg.ImporterFolder)
			if deployed != "" || row != nil && row.SelectedVersion != nil {
				g.dll.Version = x.selectedSignedVersion(row, deployed, x.verifiedCachedLibsVersion)
			}
		} else if g.shared() {
			g.dll.Version, err = x.resolveLibsVersion(ctx, cfg)
			if err != nil {
				return g, err
			}
		}
	}
	return g, nil
}

func (x *XXMI) updateSelections(ctx context.Context, req updateRequest) ([]gameSelection, error) {
	if external, err := x.usesExternalLauncher(ctx); external || err != nil {
		return nil, err
	}
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(rows)+1)
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	if req.Importer != "" && !slices.Contains(keys, req.Importer) {
		keys = append(keys, req.Importer)
	}
	slices.Sort(keys)
	var games []gameSelection
	for _, key := range keys {
		cfg, err := x.GetImporterConfig(ctx, key)
		if err != nil {
			return nil, err
		}
		original := cfg
		settings := req.Settings != nil && req.Importer == key
		if settings {
			cfg = *req.Settings
		}
		manual := req.Manual != nil && key == req.Importer
		if manual && req.Manual.Config != nil {
			cfg = *req.Manual.Config
		}
		if !cfg.Enabled && !manual {
			continue
		}
		if !manual &&
			!slices.ContainsFunc(req.Targets, func(target UpdateStatus) bool { return target.Importer == key }) &&
			selectedInstalledPackage(key, cfg) == nil {
			continue
		}
		g, err := x.selection(ctx, key, cfg)
		if err != nil {
			return nil, err
		}
		g.original = original
		g.settings = settings
		if (settings || manual) && cfg.XXMIVersion.Pinned != "" && cfg.XXMIVersion != original.XXMIVersion {
			g.requestedDLL = g.dll.Version
		}
		if req.SharedPin != "" && g.shared() && g.pkg.Version != "" {
			spec, ok := lookupLibsProvider(g.dll.Source)
			if !ok {
				return nil, errors.New("unknown shared DLL provider")
			}
			if spec.overlayPackage != "" {
				g.requestedDLL, err = x.resolveProviderDLLVersion(ctx, spec, req.SharedPin, cfg.ImporterFolder)
			} else {
				shared, providerErr := x.sharedLibsProvider(ctx)
				if providerErr != nil {
					return nil, providerErr
				}
				g.requestedDLL, err = x.signedLibsOf(ctx, shared, req.SharedPin, cfg.ImporterFolder)
			}
			if err != nil {
				return nil, err
			}
		}
		if manual {
			g.requestedPackage = normalizeVersion(req.Manual.Version)
		}
		for _, target := range req.Targets {
			if target.Importer != key {
				continue
			}
			if target.LibsProvider != "" {
				if target.LibsProvider != g.dll.Source {
					return nil, errors.New("DLL provider changed")
				}
				g.requestedDLL = target.LatestVersion
			} else if strings.HasPrefix(target.Package, "importer:") {
				if target.Package != ImporterPackageID(key, g.pkg.Source) {
					return nil, errors.New("package source changed")
				}
				g.requestedPackage = target.LatestVersion
			}
		}
		if g.pkg.Version != "" || g.requestedPackage != "" || g.requestedDLL != "" {
			games = append(games, g)
		}
	}
	return games, nil
}

type gameUpdate struct {
	Game           gameSelection
	Package, DLL   compatibility.Manifest
	SwitchDLL      bool
	CustomApproval string
}

type updateSolution struct {
	CompatibilityPlan
	games         []gameUpdate
	desktop       compatibility.Manifest
	sharedVersion string
}

func (g gameSelection) requested() bool {
	return g.settings || g.requestedDLL != "" || g.requestedPackage != ""
}

func (g gameSelection) shared() bool {
	return g.cfg.XXMIVersion.Follow == followShared && g.cfg.Mode == RuntimeXXMI
}

func (x *XXMI) customApproval(g gameSelection, app, pkg compatibility.Manifest) (string, error) {
	if g.custom == "" {
		return "", nil
	}
	var conditions []compatibility.Requirement
	for _, m := range []compatibility.Manifest{app, pkg} {
		for _, r := range m.Requires {
			if r.Target == compatibility.DLL && (r.WhenSource == "" || r.WhenSource == g.dll.Source) {
				conditions = append(conditions, r)
			}
		}
	}
	if len(conditions) == 0 {
		return "", nil
	}
	data, err := json.Marshal(conditions)
	if err != nil {
		return "", err
	}
	root, err := x.cacheRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "compatibility", "custom", hashBytes(append([]byte(g.custom), data...))), nil
}

func checkCombination(app, dll, pkg compatibility.Manifest, custom bool) error {
	if pkg.Version == "" {
		if custom {
			return nil
		}
		return compatibility.Pair(app, dll)
	}
	if err := compatibility.Pair(app, pkg); err != nil {
		return err
	}
	if custom {
		return nil
	}
	if err := compatibility.Pair(app, dll); err != nil {
		return err
	}
	return compatibility.Pair(pkg, dll)
}

func (x *XXMI) checkImporterSelection(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	d3dx map[string]string,
) (bool, error) {
	if x.desktopUpdates == nil || !cfg.Enabled || cfg.Mode != RuntimeXXMI || selectedInstalledPackage(key, cfg) == nil {
		return false, nil
	}
	return x.compatibleUpdate(
		ctx,
		updateRequest{Importer: strings.ToUpper(strings.TrimSpace(key)), Settings: &cfg, D3DX: d3dx},
		nil,
	)
}

func (x *XXMI) CheckDesktopCompatibility(ctx context.Context, app compatibility.Manifest) error {
	if x.desktopUpdates == nil {
		return nil
	}
	games, err := x.updateSelections(ctx, updateRequest{})
	if err != nil {
		return err
	}
	search := newReleaseSearch(ctx, x, true)
	_, err = search.solve(games, app, CompatibilityChoice{})
	return err
}

func (x *XXMI) PrepareDesktopCompatibility(ctx context.Context, app compatibility.Manifest) (string, error) {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	games, err := x.updateSelections(ctx, updateRequest{})
	if err != nil {
		return "", err
	}
	search := newReleaseSearch(ctx, x, true)
	var choice CompatibilityChoice
	for {
		plan, err := search.solve(games, app, choice)
		if err != nil {
			return "", err
		}
		if len(plan.Changes) <= 1 && len(plan.CustomGames) == 0 {
			return "", nil
		}
		if x.compatibilityPrompt == nil {
			return "", errors.New("update requires approval")
		}
		selected, err := x.confirmUpdate(ctx, plan.CompatibilityPlan)
		if err != nil {
			return "", err
		}
		if !selected.Approved {
			return "", context.Canceled
		}
		if selected.Shared || selected.ReplaceCustom {
			choice.Shared = choice.Shared || selected.Shared
			choice.ReplaceCustom = choice.ReplaceCustom || selected.ReplaceCustom
			continue
		}
		current, err := x.updateSelections(ctx, updateRequest{})
		if err != nil {
			return "", err
		}
		if !reflect.DeepEqual(games, current) {
			return "", errors.New("selection changed during approval")
		}
		fingerprint, err := plan.fingerprint(ctx, x)
		if err != nil {
			return "", err
		}
		return x.stageRestart(
			ctx,
			plan,
			approvedUpdate{
				Version:     app.Version,
				Fingerprint: fingerprint,
			},
		)
	}
}

func newReleaseSearch(ctx context.Context, x *XXMI, all bool) *releaseSearch {
	return &releaseSearch{
		x:        x,
		ctx:      ctx,
		all:      all,
		known:    make(map[releaseIdentity]compatibility.Manifest),
		versions: make(map[string][]ReleaseInfo),
	}
}

// The package choices of two games are independent once the desktop and each
// shared DLL are fixed. Test the two directions against the same candidate.
type releaseSearch struct {
	x        *XXMI
	ctx      context.Context
	all      bool
	known    map[releaseIdentity]compatibility.Manifest
	versions map[string][]ReleaseInfo
}

// Keep the installed release when no allowed candidate is usable. The install
// path checks the combined user selection again before downloading binaries.
func (x *XXMI) compatibleStatuses(ctx context.Context, statuses []UpdateStatus, include bool) error {
	search := newReleaseSearch(ctx, x, false)
	identity := func(status UpdateStatus) releaseIdentity {
		if status.LibsProvider != "" {
			return releaseIdentity{compatibility.DLL, status.LibsProvider, status.Installed}
		}
		component, source := SplitImporterPackageID(status.Package)
		if source == "" {
			if spec, ok := parseImporterPackageID(status.Package); ok {
				source = spec.id
			}
		}
		return releaseIdentity{component, source, status.Installed}
	}
	installedRequirements := len(x.desktop.Requires) > 0 ||
		slices.ContainsFunc(statuses, func(status UpdateStatus) bool { return identity(status).required() })
	for i, status := range statuses {
		if !status.Available || status.Pinned || status.Package == "gi-fps-unlocker" {
			continue
		}
		candidate := identity(status)
		candidate.Version = status.LatestVersion
		if !installedRequirements && !candidate.required() {
			continue
		}
		games, err := x.updateSelections(ctx, updateRequest{Targets: []UpdateStatus{status}})
		if err != nil {
			return err
		}
		index := slices.IndexFunc(games, gameSelection.requested)
		if index < 0 {
			continue
		}
		g := &games[index]
		id := g.pkg
		if status.LibsProvider != "" {
			id = g.dll
		}
		candidates := []string{status.LatestVersion}
		var conflict error
		for n := 0; n < len(candidates); n++ {
			version := candidates[n]
			if status.LibsProvider != "" {
				g.requestedDLL = version
			} else {
				g.requestedPackage = version
			}
			_, conflict = search.solve(games, x.desktop, CompatibilityChoice{})
			if conflict != nil {
				conflict = x.desktopUpdates.CheckRelease(
					ctx,
					include,
					func(_ context.Context, app compatibility.Manifest) error {
						_, err := search.solve(games, app, CompatibilityChoice{})
						return err
					},
				)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if conflict == nil {
				statuses[i].LatestVersion = version
				break
			}
			if n == 0 && !status.Downgrade {
				newer, err := search.newer(id)
				if err != nil {
					conflict = errors.Join(conflict, err)
					break
				}
				for _, v := range newer {
					if order, ok := compatibility.Compare(v, status.LatestVersion); ok && order < 0 {
						candidates = append(candidates, v)
					}
				}
			}
		}
		if conflict != nil {
			statuses[i].Available = false
			_ = infra.ReportError(
				x.log,
				conflict,
				"XXMI.CheckUpdates",
				infra.Diagnostic{
					Severity:  infra.DiagnosticWarn,
					Operation: "check-updates",
					Stage:     "compatibility",
					Fields:    map[string]any{"package": status.Package},
				},
			)
		}
	}
	return nil
}

func (s *releaseSearch) manifest(id releaseIdentity, installed bool) (compatibility.Manifest, error) {
	if m, ok := s.known[id]; ok {
		return m, nil
	}
	m, err := s.x.declaration(s.ctx, id, installed)
	if err == nil {
		s.known[id] = m
	}
	return m, err
}

func (s *releaseSearch) newer(id releaseIdentity) ([]string, error) {
	var pkg string
	if id.Component == compatibility.DLL {
		provider, ok := lookupLibsProvider(id.Source)
		if !ok {
			return nil, errors.New("unregistered DLL provider")
		}
		pkg = provider.packageID()
	} else {
		pkg = ImporterPackageID(strings.TrimPrefix(id.Component, "importer:"), id.Source)
	}
	releases, ok := s.versions[pkg]
	if !ok {
		var err error
		releases, err = s.x.ListReleases(s.ctx, pkg)
		if err != nil {
			return nil, err
		}
		s.versions[pkg] = releases
	}
	client, err := s.x.settingsClient()
	if err != nil {
		return nil, err
	}
	record, err := client.XXMIPackages.Get(s.ctx, pkg)
	if err != nil {
		return nil, err
	}
	var versions []string
	for _, r := range releases {
		if record != nil && record.SkippedVersion != nil && *record.SkippedVersion == r.Version {
			continue
		}
		if order, valid := compatibility.Compare(r.Version, id.Version); id.Version != "" && (!valid || order <= 0) {
			continue
		}
		versions = append(versions, r.Version)
	}
	return versions, nil
}

func (s *releaseSearch) packageFor(g gameSelection, app, dll compatibility.Manifest, replace bool) (gameUpdate, error) {
	id := g.pkg
	id.Version = cmp.Or(g.requestedPackage, id.Version)
	pkg, err := s.manifest(id, g.requestedPackage == "")
	if err != nil {
		return gameUpdate{}, err
	}
	evaluate := func(m compatibility.Manifest) (gameUpdate, error) {
		u := gameUpdate{Game: g, Package: m, DLL: dll}
		if g.cfg.Mode == RuntimeLegacy {
			return u, compatibility.Pair(app, m)
		}
		if g.custom != "" {
			path, err := s.x.customApproval(g, app, m)
			if err != nil {
				return u, err
			}
			if path != "" {
				if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) {
					if replace {
						u.SwitchDLL = true
					} else {
						u.CustomApproval = path
					}
				} else if err != nil {
					return u, err
				}
			}
		}
		return u, checkCombination(app, dll, m, g.custom != "" && !u.SwitchDLL)
	}
	u, conflict := evaluate(pkg)
	if conflict == nil || g.requestedPackage != "" || id.Version == "" {
		return u, conflict
	}
	if g.custom == "" && g.cfg.Mode != RuntimeLegacy {
		if err := compatibility.Pair(app, dll); err != nil {
			return gameUpdate{}, err
		}
	}
	versions, err := s.newer(id)
	if err != nil {
		return gameUpdate{}, errors.Join(conflict, err)
	}
	for _, v := range versions {
		id.Version = v
		candidate, err := s.manifest(id, false)
		if err != nil {
			if s.ctx.Err() != nil {
				return gameUpdate{}, s.ctx.Err()
			}
			conflict = errors.Join(conflict, err)
			continue
		}
		if update, err := evaluate(candidate); err == nil {
			return update, nil
		}
	}
	return gameUpdate{}, conflict
}

func (s *releaseSearch) currentDLLs(
	games []gameSelection,
	app compatibility.Manifest,
	replace bool,
) ([]gameUpdate, bool) {
	updates := make([]gameUpdate, 0, len(games))
	for _, g := range games {
		if g.dll.Version == "" && g.dll.Source == compatibility.Fork && g.cfg.Mode == RuntimeXXMI &&
			(g.custom == "" || replace) {
			return nil, false
		}
		dll, err := s.manifest(g.dll, true)
		if err != nil {
			return nil, false
		}
		u, err := s.packageFor(g, app, dll, replace)
		if err != nil {
			return nil, false
		}
		updates = append(updates, u)
	}
	return updates, true
}

func (s *releaseSearch) group(games []gameSelection, app compatibility.Manifest, replace bool) ([]gameUpdate, error) {
	id := games[0].dll
	var wanted string
	for _, g := range games {
		if g.requestedPackage != "" {
			pkg := g.pkg
			pkg.Version = g.requestedPackage
			m, err := s.manifest(pkg, false)
			if err != nil {
				return nil, err
			}
			if err := compatibility.Pair(app, m); err != nil {
				return nil, err
			}
		}
		if g.requestedDLL != "" {
			if wanted != "" && wanted != g.requestedDLL {
				return nil, errors.New("conflicting DLL versions")
			}
			wanted = g.requestedDLL
		}
		if order, ok := compatibility.Compare(g.dll.Version, id.Version); id.Version == "" || ok && order > 0 {
			id.Version = g.dll.Version
		}
	}
	if wanted == "" && len(games) > 1 && games[0].pin == "" {
		if current, ok := s.currentDLLs(games, app, replace); ok {
			return current, nil
		}
	}
	id.Version = cmp.Or(wanted, id.Version)
	try := func(id releaseIdentity) ([]gameUpdate, error) {
		dll, err := s.manifest(id, wanted == "")
		if err != nil {
			return nil, err
		}
		updates := make([]gameUpdate, 0, len(games))
		for _, g := range games {
			u, err := s.packageFor(g, app, dll, replace)
			if err != nil {
				return nil, err
			}
			updates = append(updates, u)
		}
		return updates, nil
	}
	var conflict error
	if id.Version != "" || games[0].cfg.Mode == RuntimeLegacy || id.Source != compatibility.Fork ||
		!replace && !slices.ContainsFunc(games, func(g gameSelection) bool { return g.custom == "" }) {
		updates, err := try(id)
		if err == nil || wanted != "" || games[0].cfg.Mode == RuntimeLegacy {
			return updates, err
		}
		conflict = err
	}
	versions, err := s.newer(id)
	if err != nil {
		conflict = errors.Join(conflict, err)
	}
	for _, v := range versions {
		id.Version = v
		updates, err := try(id)
		if err == nil {
			return updates, nil
		}
		if conflict == nil {
			conflict = err
		}
	}
	if conflict == nil {
		conflict = errors.New("no available DLL release")
	}

	// A source change is local to the importer. Keep every compatible game
	// on its own release even if it previously followed the same provider.
	updates := make([]gameUpdate, 0, len(games))
	for _, g := range games {
		if current, ok := s.currentDLLs([]gameSelection{g}, app, replace); ok {
			updates = append(updates, current[0])
			continue
		}
		alternative := defaultLibsProvider
		if g.dll.Source == defaultLibsProvider {
			pkg := g.pkg
			pkg.Version = cmp.Or(g.requestedPackage, pkg.Version)
			m, err := s.manifest(pkg, g.requestedPackage == "")
			if err != nil {
				return nil, errors.Join(conflict, err)
			}
			if !requiresSignedDLL(app) && !requiresSignedDLL(m) {
				return nil, conflict
			}
			alternative = signedLibsProvider
		}
		other := releaseIdentity{Component: compatibility.DLL, Source: alternative}
		releases, err := s.newer(other)
		if err != nil {
			return nil, errors.Join(conflict, err)
		}
		found := false
		for _, version := range releases {
			other.Version = version
			dll, err := s.manifest(other, false)
			if err != nil {
				continue
			}
			if u, err := s.packageFor(g, app, dll, replace); err == nil {
				updates = append(updates, u)
				found = true
				break
			}
		}
		if !found {
			return nil, conflict
		}
	}
	return updates, nil
}

func requiresSignedDLL(m compatibility.Manifest) bool {
	return slices.ContainsFunc(m.Requires, func(r compatibility.Requirement) bool {
		return r.Target == compatibility.DLL && r.Source == signedLibsProvider &&
			(r.WhenSource == "" || r.WhenSource == defaultLibsProvider)
	})
}

func (s *releaseSearch) solve(
	games []gameSelection,
	app compatibility.Manifest,
	choice CompatibilityChoice,
) (updateSolution, error) {
	result := updateSolution{desktop: app}
	result.Restart = app.Version != s.x.desktop.Version
	if result.Restart {
		result.Changes = append(
			result.Changes,
			CompatibilityChange{
				Component: compatibility.Desktop,
				From:      s.x.desktop.Version,
				To:        app.Version,
				Source:    app.Source,
				Reason:    "restart",
			},
		)
	}
	groups := map[string][]gameSelection{}
	for _, g := range games {
		name := g.key
		if g.shared() && choice.Shared {
			name = "pin:" + g.dll.Source
		} else if g.cfg.Mode == RuntimeXXMI && g.pin == "" {
			name = "shared:" + g.dll.Source
		}
		groups[name] = append(groups[name], g)
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		group := groups[name]
		if !s.all && !result.Restart && !slices.ContainsFunc(group, gameSelection.requested) {
			continue
		}
		updates, err := s.group(group, app, choice.ReplaceCustom)
		if err != nil {
			return result, err
		}
		for _, u := range updates {
			g := u.Game
			if u.Package.Version != g.pkg.Version {
				reason := "dependency"
				if g.requestedPackage != "" {
					reason = "requested"
				} else if g.cfg.PackageVersion.Pinned != "" {
					reason = "pinned"
				}
				result.Changes = append(
					result.Changes,
					CompatibilityChange{g.key, g.pkg.Component, g.pkg.Source, g.pkg.Version, u.Package.Version, reason},
				)
			}
			if u.DLL.Version != g.dll.Version || u.SwitchDLL || u.DLL.Source != g.dll.Source {
				reason := "dependency"
				if g.requestedDLL != "" {
					reason = "requested"
				}
				if g.pin != "" {
					reason = "pinned"
				}
				if u.DLL.Source != g.dll.Source {
					reason = "source"
				}
				if g.shared() && g.pin != "" && u.DLL.Source == g.dll.Source && u.DLL.Version != g.dll.Version {
					if choice.Shared {
						reason = "shared"
						result.sharedVersion = u.DLL.Version
					} else {
						for _, other := range games {
							if other.shared() {
								result.SharedGames = append(result.SharedGames, other.key)
							}
						}
					}
				}
				if u.SwitchDLL {
					reason = "replaceCustom"
				}
				result.Changes = append(
					result.Changes,
					CompatibilityChange{g.key, compatibility.DLL, u.DLL.Source, g.dll.Version, u.DLL.Version, reason},
				)
			}
			if u.CustomApproval != "" {
				result.CustomGames = append(result.CustomGames, g.key)
			}
			result.games = append(result.games, u)
		}
	}
	if result.sharedVersion != "" {
		for _, g := range games {
			if g.shared() &&
				!slices.ContainsFunc(
					result.games,
					func(u gameUpdate) bool { return u.Game.key == g.key && u.DLL.Version == result.sharedVersion },
				) {
				return result, errors.New("shared DLL selection conflicts with another provider")
			}
		}
	}
	slices.Sort(result.SharedGames)
	result.SharedGames = slices.Compact(result.SharedGames)
	return result, nil
}
