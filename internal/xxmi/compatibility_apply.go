package xxmi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/platform"
)

type approvedUpdate struct {
	Request       updateRequest
	Version       string
	Fingerprint   string
	Archives      map[string]PackageVerification
	Targets       []approvedTarget
	SharedVersion string
}

type approvedTarget struct {
	Importer     string
	Package, DLL releaseIdentity
	SwitchDLL    bool
}

type approvedArchives struct {
	records   map[string]PackageVerification
	stagedDir string
}

// The UI may need the update lock to finish another action. The caller
// rechecks the approved snapshot before publishing any changes.
func (x *XXMI) confirmUpdate(ctx context.Context, plan CompatibilityPlan) (CompatibilityChoice, error) {
	x.updateMu.Unlock()
	defer x.updateMu.Lock()
	return x.compatibilityPrompt(ctx, plan)
}

func (x *XXMI) compatibleUpdate(
	ctx context.Context,
	req updateRequest,
	lease *elevated.FileLease,
) (bool, error) {
	games, err := x.updateSelections(ctx, req)
	if err != nil {
		return true, err
	}
	needed := len(x.desktop.Requires) > 0
	for _, g := range games {
		if !g.requested() {
			needed = needed || g.pkg.required() || g.dll.required()
			continue
		}
		pkg, dll := g.pkg, g.dll
		if g.requestedPackage != "" {
			pkg.Version = g.requestedPackage
		}
		if g.requestedDLL != "" {
			dll.Version = g.requestedDLL
		}
		needed = needed || pkg.required() || dll.required() || g.pkg.required() || g.dll.required()
	}
	if !needed || !slices.ContainsFunc(games, gameSelection.requested) {
		return false, nil
	}
	client, err := x.settingsClient()
	if err != nil {
		return true, err
	}
	search := newReleaseSearch(ctx, x, false)
	var choice CompatibilityChoice
	solve := func() (updateSolution, error) {
		evaluate := func(app compatibility.Manifest) (updateSolution, error) {
			plan, err := search.solve(games, app, choice)
			if err == nil && req.SharedPin != "" {
				plan.sharedVersion = req.SharedPin
				plan.SharedGames = nil
				for i, c := range plan.Changes {
					if c.Component == compatibility.DLL && c.Reason == "pinned" {
						plan.Changes[i].Reason = "requested"
					}
				}
			}
			return plan, err
		}
		plan, conflict := evaluate(x.desktop)
		if conflict == nil {
			return plan, nil
		}
		include, err := includePrereleases(ctx, client)
		if err != nil {
			return plan, err
		}
		next, err := x.desktopUpdates.CompatibleRelease(
			ctx,
			include,
			func(_ context.Context, app compatibility.Manifest) error {
				_, err := evaluate(app)
				return err
			},
		)
		if err != nil {
			return plan, errors.Join(conflict, err)
		}
		if next.Version == "" {
			return plan, conflict
		}
		return evaluate(next)
	}
	plan, err := solve()
	if err != nil {
		return true, err
	}
	if len(plan.games) == 0 {
		return true, errors.New("no matching active importer")
	}
	fingerprint, err := plan.fingerprint(ctx, x)
	if err != nil {
		return true, err
	}
	prompt := len(plan.CustomGames) > 0 || plan.Restart
	for _, change := range plan.Changes {
		if change.Reason != "requested" && (!req.Automatic || change.Reason != "dependency") {
			prompt = true
		}
	}

	if prompt {
		if x.compatibilityPrompt == nil {
			return true, errors.New("update requires approval")
		}
		for {
			selected, err := x.confirmUpdate(ctx, plan.CompatibilityPlan)
			if err != nil {
				return true, err
			}
			if !selected.Approved {
				return true, context.Canceled
			}
			if !selected.Shared && !selected.ReplaceCustom {
				break
			}
			choice.Shared = choice.Shared || selected.Shared
			choice.ReplaceCustom = choice.ReplaceCustom || selected.ReplaceCustom
			plan, err = solve()
			if err != nil {
				return true, err
			}
			fingerprint, err = plan.fingerprint(ctx, x)
			if err != nil {
				return true, err
			}
		}
	}
	current, err := x.updateSelections(ctx, req)
	if err != nil {
		return true, err
	}
	if !reflect.DeepEqual(games, current) {
		return true, errors.New("selection changed during approval")
	}
	if plan.Restart {
		token, err := x.stageRestart(
			ctx,
			plan,
			approvedUpdate{Request: req, Version: plan.desktop.Version, Fingerprint: fingerprint},
		)
		if err != nil {
			return true, err
		}
		if err = x.desktopUpdates.RestartForCompatibility(ctx, plan.desktop.Version, token); err != nil {
			x.clearResume()
			return true, err
		}
		return true, context.Canceled
	}
	return true, x.applySolution(ctx, req, plan, lease, nil)
}

func (p updateSolution) fingerprint(ctx context.Context, x *XXMI) (string, error) {
	type target struct {
		Key, Custom, Pin, FromPackage, FromDLL string
		Original, Config                       ImporterConfig
		SwitchDLL                              bool
		Package, DLL                           compatibility.Manifest
		Digests                                []string
	}
	var targets []target
	for _, u := range p.games {
		g := u.Game
		t := target{
			Key: g.key, Original: g.original, Config: g.cfg, SwitchDLL: u.SwitchDLL,
			Custom:      g.custom,
			Pin:         g.pin,
			FromPackage: g.pkg.Version,
			FromDLL:     g.dll.Version,
			Package:     u.Package,
			DLL:         u.DLL,
		}
		for _, m := range []compatibility.Manifest{u.Package, u.DLL} {
			if m.Schema == 0 {
				continue
			}
			s, err := x.readDeclaration(ctx, releaseIdentity{m.Component, m.Source, m.Version})
			if err != nil {
				return "", err
			}
			t.Digests = append(t.Digests, s.Digest, hashBytes(s.Data))
		}
		targets = append(targets, t)
	}
	data, err := json.Marshal(targets)
	return hashBytes(data), err
}

func (x *XXMI) stageRestart(ctx context.Context, plan updateSolution, approval approvedUpdate) (string, error) {
	root, err := x.cacheRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "compatibility")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if _, err = os.Stat(filepath.Join(dir, "resume.json")); err == nil {
		return "", errors.New("desktop restart already pending")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	inputs := make(map[string]InstallImporterPackageInput)
	if err = x.stageSolution(ctx, approval.Request, plan, dir, inputs, nil); err != nil {
		x.clearResume()
		return "", err
	}
	approval.SharedVersion = plan.sharedVersion
	for _, u := range plan.games {
		approval.Targets = append(
			approval.Targets,
			approvedTarget{
				Importer:  u.Game.key,
				Package:   releaseIdentity{u.Package.Component, u.Package.Source, u.Package.Version},
				DLL:       releaseIdentity{u.DLL.Component, u.DLL.Source, u.DLL.Version},
				SwitchDLL: u.SwitchDLL,
			},
		)
	}
	approval.Archives = make(map[string]PackageVerification, len(inputs))
	for key, input := range inputs {
		approval.Archives[key] = input.archive.verification
	}
	token, err := x.saveResume(approval)
	if err != nil {
		x.clearResume()
	}
	return token, err
}

func (x *XXMI) saveResume(approval approvedUpdate) (string, error) {
	root, err := x.cacheRoot()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(approval)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "compatibility")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	var key [32]byte
	if _, err = rand.Read(key[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(key[:])
	path := filepath.Join(dir, "resume.json")
	record, err := json.Marshal(resumeRecord{Data: data, Digest: resumeMAC(key[:], data)})
	if err != nil {
		return "", err
	}
	if err = platform.WriteFileAtomic(path, record, 0600); err != nil {
		return "", err
	}
	return token, nil
}

func (x *XXMI) clearResume() {
	if root, err := x.cacheRoot(); err == nil {
		for key := range importerPackages {
			if err := os.Remove(
				filepath.Join(root, "compatibility", key+".zip"),
			); err != nil &&
				!errors.Is(err, os.ErrNotExist) {
				x.reportCleanup(err, "remove-staged-archive")
			}
		}
		if err = os.Remove(
			filepath.Join(root, "compatibility", "resume.json"),
		); err != nil &&
			!errors.Is(err, os.ErrNotExist) {
			x.reportCleanup(err, "remove-resume")
		}
	}
}

func resumeMAC(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

type resumeRecord struct {
	Data   []byte
	Digest string
}

func (x *XXMI) HasPendingResume() bool { return x.pendingResume.Load() }

func (x *XXMI) ResumeLaunchOptions() LaunchOptions {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.resumeOptions
}

func (x *XXMI) AbortDesktopCompatibility() {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	x.clearResume()
}

func (x *XXMI) ResumeCompatibility(ctx context.Context) (string, error) {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	token := x.resumeToken
	x.resumeToken = ""
	if token == "" {
		return "", nil
	}
	defer x.pendingResume.Store(false)
	defer x.clearResume()
	key, err := hex.DecodeString(token)
	if err != nil || len(key) != 32 {
		return "", errors.New("invalid update resume token")
	}
	root, err := x.cacheRoot()
	if err != nil {
		return "", err
	}
	path := filepath.Join(root, "compatibility", "resume.json")
	record, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if err = os.Remove(path); err != nil {
		return "", err
	}
	var saved resumeRecord
	if err = json.Unmarshal(record, &saved); err != nil {
		return "", err
	}
	if !hmac.Equal([]byte(resumeMAC(key, saved.Data)), []byte(saved.Digest)) {
		return "", errors.New("update approval changed during restart")
	}
	var approved approvedUpdate
	if err = json.Unmarshal(saved.Data, &approved); err != nil {
		return "", err
	}
	if approved.Version != x.desktop.Version {
		return "", errors.New("unexpected desktop version after restart")
	}
	return x.resumeApproved(ctx, approved, filepath.Dir(path))
}

type BlockedUpdate struct {
	approved approvedUpdate
	err      error
}

func (b *BlockedUpdate) Error() string { return b.err.Error() }

func (b *BlockedUpdate) Unwrap() error { return b.err }

func (x *XXMI) RetryBlockedUpdate(ctx context.Context, b *BlockedUpdate) (string, error) {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	// ResumeCompatibility has already removed the restart archives.
	return x.resumeApproved(ctx, b.approved, "")
}

func (x *XXMI) resumeApproved(ctx context.Context, approved approvedUpdate, stagedDir string) (string, error) {
	plan, err := x.resumeSolution(ctx, approved)
	if err == nil {
		err = x.applySolution(ctx, approved.Request, plan, nil, &approvedArchives{
			records: approved.Archives, stagedDir: stagedDir,
		})
	} else if !IsFileBlock(err) {
		return "", err
	}
	if IsFileBlock(err) {
		return "", &BlockedUpdate{approved: approved, err: err}
	}
	if errors.Is(err, ErrUpdateRollback) {
		return "", err
	}
	if approved.Request.Launch && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		x.mu.Lock()
		x.resumeOptions = approved.Request.Options
		x.resumeOptions.Resumed = true
		x.mu.Unlock()
		return approved.Request.Importer, err
	}
	return "", err
}

// Resume only the approved releases. Re-running the candidate search after
// restart would need the network and could silently choose a newer release.
func (x *XXMI) resumeSolution(ctx context.Context, approved approvedUpdate) (updateSolution, error) {
	plan := updateSolution{desktop: x.desktop, sharedVersion: approved.SharedVersion}
	games, err := x.updateSelections(ctx, approved.Request)
	if err != nil {
		return plan, err
	}
	changed := errors.New("importer selection changed during restart")
	if len(games) == 0 || len(games) != len(approved.Targets) {
		return plan, changed
	}
	byKey := make(map[string]gameSelection, len(games))
	for _, g := range games {
		byKey[g.key] = g
	}
	search := newReleaseSearch(ctx, x, true)
	for _, target := range approved.Targets {
		g, ok := byKey[target.Importer]
		if !ok || g.pkg.Source != target.Package.Source || g.pkg.Component != target.Package.Component {
			return plan, changed
		}
		pkg, err := search.manifest(target.Package, true)
		if err != nil {
			return plan, err
		}
		dll, err := search.manifest(target.DLL, true)
		if err != nil {
			return plan, err
		}
		custom := g.custom != "" && !target.SwitchDLL
		if err = checkCombination(x.desktop, dll, pkg, custom || g.cfg.Mode == RuntimeLegacy); err != nil {
			return plan, err
		}
		u := gameUpdate{Game: g, Package: pkg, DLL: dll, SwitchDLL: target.SwitchDLL}
		if custom {
			u.CustomApproval, err = x.customApproval(g, x.desktop, pkg)
			if err != nil {
				return plan, err
			}
			if u.CustomApproval != "" {
				plan.CustomGames = append(plan.CustomGames, g.key)
			}
		}
		plan.games = append(plan.games, u)
	}
	fingerprint, err := plan.fingerprint(ctx, x)
	if err != nil {
		return plan, err
	}
	if fingerprint != approved.Fingerprint {
		return plan, changed
	}
	return plan, nil
}

func (x *XXMI) applySolution(
	ctx context.Context,
	req updateRequest,
	p updateSolution,
	lease *elevated.FileLease, resume *approvedArchives,
) error {
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "nahida-compat-")
	if err != nil {
		return err
	}
	defer func() { x.reportCleanup(os.RemoveAll(dir), "remove-update-files") }()
	keys := make([]string, 0, len(p.games))
	for _, u := range p.games {
		keys = append(keys, u.Game.key)
	}
	inputs := make(map[string]InstallImporterPackageInput)
	if err = x.stageSolution(ctx, req, p, dir, inputs, resume); err != nil {
		return err
	}
	err = x.withUpdateRollback(ctx, keys, func(ctx context.Context) error {
		for _, u := range p.games {
			g := u.Game
			current, err := x.GetImporterConfig(ctx, g.key)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(current, g.original) {
				return errors.New("importer settings changed during update")
			}
			if u.DLL.Version != "" && u.DLL.Source == g.dll.Source && g.pin == "" &&
				(!g.shared() || p.sharedVersion == "") &&
				(u.DLL.Version != g.dll.Version || g.requestedDLL != "") {
				spec, ok := lookupLibsProvider(u.DLL.Source)
				if ok {
					if err := x.recordSelectedRelease(ctx, spec.packageID(), u.DLL.Version); err != nil {
						return err
					}
				}
			}
		}
		if p.sharedVersion != "" {
			if err := x.setSharedLibsVersion(ctx, client, p.sharedVersion); err != nil {
				return err
			}
		}
		for _, u := range p.games {
			g := u.Game
			cfg := g.cfg
			if u.SwitchDLL {
				cfg.CustomDLL = ""
				cfg.LibsProvider = u.DLL.Source
				if id, err := x.customDLLID(ctx, g.cfg); err != nil {
					return err
				} else if id == "" {
					cfg.Migoto.UnsafeMode = false
				}
			}
			if u.DLL.Source != g.dll.Source {
				cfg.LibsProvider = u.DLL.Source
			}
			if u.DLL.Source != g.dll.Source || u.DLL.Version != g.dll.Version && g.pin != "" &&
				(!g.shared() || p.sharedVersion == "") {
				cfg.XXMIVersion = VersionPin{Pinned: u.DLL.Version, Notify: cfg.XXMIVersion.Notify}
			}
			if cfg.PackageVersion.Pinned != "" && u.Package.Version != g.pkg.Version {
				cfg.PackageVersion.Pinned = u.Package.Version
			}
			changed := g.settings || !reflect.DeepEqual(cfg, g.cfg)
			if input, ok := inputs[g.key]; ok {
				if changed || input.Config != nil {
					input.Config = &cfg
				}
				if err := x.installImporterPackage(ctx, input, lease); err != nil {
					return err
				}
			} else if changed {
				if _, err := x.saveImporterConfig(ctx, g.key, cfg, nil); err != nil {
					return err
				}
			}
		}
		for _, status := range req.Targets {
			if status.Downgrade && !strings.HasPrefix(status.Package, "importer:") {
				if err := x.recordDowngrade(ctx, status.Package, status.LatestVersion); err != nil {
					return err
				}
			}
			if status.Package == "xxmi-libs" || status.Package == "gi-fps-unlocker" {
				if err := x.recordSelectedRelease(ctx, status.Package, status.LatestVersion); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, u := range p.games {
		if u.CustomApproval != "" && slices.Contains(p.CustomGames, u.Game.key) {
			if err := saveCustomApproval(u.CustomApproval); err != nil {
				return err
			}
		}
	}
	if _, installed := inputs[req.Importer]; !installed && len(req.D3DX) > 0 {
		if err := x.SetD3DXOptions(ctx, req.Importer, req.D3DX); err != nil {
			return err
		}
		x.syncSettingsINI(ctx, req.Importer, "XXMI.SaveImporterConfig")
	}
	return nil
}

func saveCustomApproval(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return platform.WriteFileAtomic(path, []byte("approved"), 0600)
}

func (x *XXMI) stageSolution(
	ctx context.Context,
	req updateRequest,
	p updateSolution,
	dir string,
	inputs map[string]InstallImporterPackageInput,
	resume *approvedArchives,
) error {
	var err error

	for _, u := range p.games {
		g := u.Game

		manual := req.Manual != nil && req.Importer == g.key
		if manual || u.Package.Version != g.pkg.Version {
			input := InstallImporterPackageInput{Importer: g.key, Version: u.Package.Version}
			if g.settings {
				input.D3DX = req.D3DX
			}
			if manual {
				input = *req.Manual
			}
			spec, ok := resolveImporterPackage(g.key, g.cfg)
			if !ok {
				return errors.New("unregistered package source")
			}
			if err = ValidateImporterSettings(g.key, g.cfg); err != nil {
				return err
			}
			x.beginUpdatePackage(ctx, ImporterPackageID(g.key, u.Package.Source))
			input.archive = &packageArchive{path: filepath.Join(dir, g.key+".zip")}
			if resume == nil {
				if err = x.preparePackage(ctx, spec, input, input.archive); err != nil {
					return err
				}
			} else {
				record, ok := resume.records[g.key]
				if !ok || record.Version != u.Package.Version || record.Source != u.Package.Source {
					return errors.New("staged package selection changed")
				}
				if resume.stagedDir != "" {
					input.archive.path = filepath.Join(resume.stagedDir, g.key+".zip")
				} else {
					if err = x.preparePackage(ctx, spec, input, input.archive); err != nil {
						return err
					}
					if input.archive.verification.Digest != record.Digest {
						return errors.New("downloaded package differs from the approved archive")
					}
				}
				input.archive.verification = record
			}
			inputs[g.key] = input
		}
	}
	staged := make(map[releaseIdentity]bool)
	for _, u := range p.games {
		g := u.Game
		if u.DLL.Version == "" ||
			u.DLL.Version == g.dll.Version && u.DLL.Source == g.dll.Source && g.requestedDLL == "" && !g.settings &&
				!u.SwitchDLL {
			continue
		}
		spec, ok := lookupLibsProvider(u.DLL.Source)
		if !ok {
			return errors.New("unknown DLL source")
		}
		id := releaseIdentity{u.DLL.Component, u.DLL.Source, u.DLL.Version}
		if staged[id] {
			continue
		}
		staged[id] = true
		x.beginUpdatePackage(ctx, spec.packageID())
		if spec.overlayPackage != "" {
			if err = x.ensureProviderSignedLibs(ctx, spec, u.DLL.Version); err != nil {
				return err
			}
			if _, err = x.ensureProviderDLL(ctx, spec, u.DLL.Version); err != nil {
				return err
			}
		} else if err = x.EnsureLibsVersion(ctx, u.DLL.Version); err != nil {
			return err
		}
	}
	for _, status := range req.Targets {
		if status.Package == "gi-fps-unlocker" {
			x.beginUpdatePackage(ctx, status.Package)
			if err = x.ensureFPSUnlockerVersion(ctx, status.LatestVersion); err != nil {
				return err
			}
		}
	}
	return nil
}
