package modelviewer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

var (
	ErrArchiveNoINI   = errors.New("no active INI files found in archive")
	ErrArchiveExtract = errors.New("could not extract mod archive")
)

// LoadStage identifies a phase of loading a mod into the model viewer.
type LoadStage string

const (
	LoadStageExtract         LoadStage = "extract"
	LoadStageDiscover        LoadStage = "discover"
	LoadStageParseINI        LoadStage = "parse-ini"
	LoadStageBuildGeometry   LoadStage = "build-geometry"
	LoadStagePrepareTextures LoadStage = "prepare-textures"
	LoadStageWritePayload    LoadStage = "write-payload"
)

// LoadProgress reports the current stage and item counts while loading a mod.
type LoadProgress struct {
	Stage LoadStage
	Done  int
	Total int
}

// LoadProgressFunc receives progress updates during a model viewer load.
// It may be called concurrently from worker goroutines.
type LoadProgressFunc func(LoadProgress)

func reportLoadProgress(fn LoadProgressFunc, stage LoadStage, done, total int) {
	if fn != nil {
		fn(LoadProgress{Stage: stage, Done: done, Total: total})
	}
}

type LoadOptions struct {
	AllowArchive    bool
	ArchivePassword string
	Progress        LoadProgressFunc
	// NeedsCharacter checks the opened directory for assignments while geometry loads.
	// Only an interactive viewer without an assignment requests mesh detection.
	NeedsCharacter func(context.Context, string) bool
}

func (t *Service) LoadModViewer(ctx context.Context, modPath string) (ModelViewerTransport, error) {
	return t.LoadModViewerWithOptions(ctx, modPath, LoadOptions{})
}

func (t *Service) LoadModViewerWithOptions(
	ctx context.Context,
	modPath string,
	options LoadOptions,
) (ModelViewerTransport, error) {
	// The load leaves a heap sized for its peak and the spool now holds the meshes; return the pages now
	// instead of waiting for the background scavenger. Grid previews skip this because they load in batches.
	defer debug.FreeOSMemory()
	return t.loadModViewer(ctx, modPath, true, modelViewerPayloadOptions{LoadOptions: options})
}

func (t *Service) LoadModGridPreview(ctx context.Context, modPath string) (ModelViewerTransport, error) {
	return t.loadModViewer(ctx, modPath, false, modelViewerPayloadOptions{
		ddsPreviewMaxDimension:       modelViewerDDSPreviewMaxDimension,
		ddsPreviewPreferredDimension: modelViewerGridPreviewDDSDimension,
		includeAllStateVariables:     true,
	})
}

func (t *Service) loadModViewer(
	ctx context.Context,
	modPath string,
	fullViewer bool,
	options modelViewerPayloadOptions,
) (transport ModelViewerTransport, err error) {
	startedAt := time.Now()
	stage := "discover"
	sessionID := ""
	folder := ""
	t.log.Info("Starting model viewer load", "StaticGlb.loadForViewer")
	defer func() {
		if err != nil {
			if infra.IsArchivePasswordError(err) || infra.IsCancellationError(err) {
				return
			}
			err = infra.ReportError(
				t.log,
				err,
				"StaticGlb.loadForViewer",
				infra.Diagnostic{
					Operation: "load-model-viewer",
					Fields: map[string]any{
						"message": fmt.Sprintf(
							"Model viewer load failed after %dms",
							time.Since(startedAt).Milliseconds(),
						),
						"elapsedMs":            time.Since(startedAt).Milliseconds(),
						"path":                 modPath,
						"resolvedPath":         folder,
						"stage":                stage,
						"memorySessionId":      sessionID,
						"memorySessionCleaned": sessionID != "",
					},
				},
			)
			return
		}
		t.log.Info(
			fmt.Sprintf(
				"Completed model viewer load in %dms (meshes=%d)",
				time.Since(startedAt).Milliseconds(),
				len(transport.Meshes),
			),
			"StaticGlb.loadForViewer",
		)
	}()
	if err := ctx.Err(); err != nil {
		return ModelViewerTransport{}, err
	}
	ctx, endLoad := t.beginModelViewerLoad(ctx)
	defer endLoad()
	requestedPath := modPath
	var absErr error
	folder, absErr = filepath.Abs(requestedPath)
	if absErr != nil {
		return ModelViewerTransport{}, absErr
	}
	info, err := os.Stat(folder)
	if err != nil {
		return ModelViewerTransport{}, err
	}
	files := &modFiles{ctx: ctx, store: t.appData, decoder: t.nativeKernels().bc7}
	keep := false
	defer func() {
		if !keep {
			t.removeModFiles(files)
		}
	}()

	fromArchive := !info.IsDir()
	if fromArchive {
		if !fullViewer || !options.AllowArchive || !info.Mode().IsRegular() {
			return ModelViewerTransport{}, infra.ContractError("Model viewer path must be a folder.")
		}
		stage = "extract"
		extracted, extractErr := files.extractArchive(t.archive, folder, options.LoadOptions)
		if extractErr != nil {
			if infra.IsCancellationError(extractErr) {
				return ModelViewerTransport{}, extractErr
			}
			return ModelViewerTransport{}, fmt.Errorf("%w: %w", ErrArchiveExtract, extractErr)
		}
		folder = extracted
		stage = "discover"
		options.ArchivePassword = ""
	}

	requestedRoot := folder
	var openedPath, logicalRoot string
	if fullViewer {
		options.spoolGeometry = true
		if resolved, resolveErr := platform.FinalPath(folder); resolveErr == nil {
			if !platform.SamePathFold(folder, resolved) {
				logicalRoot = folder
			}
			openedPath, folder = resolved, resolved
		} else {
			_ = infra.ReportError(t.log, resolveErr, "StaticGlb.loadForViewer", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "load-model-viewer", Stage: "resolve-directory",
				Fields: map[string]any{"modPath": requestedPath},
			})
		}
	}
	var needsCharacter chan bool
	if check := options.NeedsCharacter; check != nil && !fromArchive {
		needsCharacter = make(chan bool, 1)
		go func() { needsCharacter <- check(ctx, openedPath) }()
	}

	files.root, files.requested = folder, requestedRoot

	discoveryStartedAt := time.Now()
	reportLoadProgress(options.Progress, LoadStageDiscover, 0, 0)
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(t.log, "Tools", "model-viewer-discovery")
	iniPaths, discoverErr := discoverModelViewerActiveINIs(folder, files, diagnostics.Add)
	if discoverErr != nil {
		return ModelViewerTransport{}, discoverErr
	}
	t.log.Info(
		fmt.Sprintf(
			"INI discovery completed in %dms (inis=%d)",
			time.Since(discoveryStartedAt).Milliseconds(),
			len(iniPaths),
		),
		"StaticGlb.loadForViewer",
	)
	if len(iniPaths) == 0 {
		if fromArchive {
			return ModelViewerTransport{}, ErrArchiveNoINI
		}
		return ModelViewerTransport{}, infra.ContractError("No active .ini files found in this folder.")
	}
	if err := ctx.Err(); err != nil {
		return ModelViewerTransport{}, err
	}
	budget, budgetErr := newModelViewerLoadBudget(folder)
	if budgetErr != nil {
		return ModelViewerTransport{}, budgetErr
	}
	budget.logicalRoot = logicalRoot
	budget.files = files
	options.files = files
	sessionID = t.protocol.CreateMemorySession()
	if options.spoolGeometry {
		options.spool = t.openSpool(sessionID)
	}
	defer func() {
		if !keep {
			t.releaseModelViewerResources(sessionID, options.spool)
		}
	}()
	transport = ModelViewerTransport{
		MemorySessionID:  sessionID,
		INIPath:          iniPaths[0],
		ModPath:          requestedPath,
		FromArchive:      fromArchive,
		OpenedModPath:    openedPath,
		Name:             modname.DisplayName(requestedPath),
		Meshes:           []ModelViewerMeshTransport{},
		Textures:         make(map[string]ModelViewerTextureTransport),
		Variables:        []ModelViewerVariable{},
		DefaultState:     make(map[string]any),
		StateRules:       []ModelViewerStateRule{},
		UIAssets:         ModelViewerUIAssets{},
		Animations:       []ModelViewerAnimationClip{},
		ComputeDeformers: []ModelViewerComputeDeformerTransport{},
		Forms:            []ModelViewerForm{},
		INIs:             []ModelViewerINI{},
	}
	if requestedPath == "" {
		transport.Name = ""
	}
	if !fromArchive && options.card == nil && t.findModelViewerPreview != nil {
		transport.PreviewPath = t.findModelViewerPreview(folder)
	}
	stage = "prepare-geometry"
	prepared, prepareErr := t.prepareModelViewerGeometry(
		ctx,
		folder,
		iniPaths,
		budget,
		options.spoolGeometry,
		options.Progress,
	)
	if prepareErr != nil {
		return ModelViewerTransport{}, prepareErr
	}
	defer prepared.cache.releaseAll()

	var meshPayloadMs, postProcessMs, payloadWriteMs int64
	var stageStartedAt time.Time
	// Mesh payloads own the extracted attributes from this point onward. Drop
	// interleaved vertex buffers and geometry caches before texture preparation so
	// the two peak-memory phases do not overlap.
	prepared.cache.releaseGeometryScratch()
	if options.card == nil {
		runtime.GC()
	}
	if prepared.profile.isWWMI() {
		stage = "prepare-materials"
		budget := int64(320 << 20)
		for i, work := range prepared.textures {
			if err := ctx.Err(); err != nil {
				return ModelViewerTransport{}, err
			}
			program := prepareMaterialProgram(
				ctx,
				folder,
				prepared.scans[i],
				work.meshes,
				prepared.variableNames,
				&budget,
			)
			if program != nil {
				transport.materials = append(transport.materials, program)
			}
		}
	}
	stage = "prepare-payload"
	stageStartedAt = time.Now()
	transport.MaterialProfile = prepared.profile
	transport.NormalXYReconstruct = prepared.profile.traits().normalXYReconstruct
	transport.UpAxis = prepared.upAxis
	if prepared.profile.isWWMI() {
		transport.DefaultYaw = 180
	}
	if prepared.profile == modelViewerEFMIProfile {
		transport.preferredForm = prepared.efmiPreferredForm()
	}
	textureDiagnostics := &infra.DiagnosticBatch{}
	defer textureDiagnostics.Report(t.log, "StaticGlb.loadForViewer", "model-viewer-textures")
	meshPayloads, texturePayloads, textureStats, payloadErr := prepareModelViewerPayload(
		ctx,
		prepared,
		&transport,
		textureDiagnostics,
		options,
	)
	if payloadErr != nil {
		return ModelViewerTransport{}, payloadErr
	}
	if transport.MaterialProfile == modelViewerGIMIProfile {
		transport.FaceMorphs = prepared.genshinFaceMorphs(folder)
	}
	if len(prepared.forms) > 2 {
		prepared.formDraws = prepared.renderedFormDraws()
	}
	prepared.cache.releaseAll()
	prepared.textures = nil // Extracted payloads now own the mesh attributes.
	if options.card == nil {
		runtime.GC()
	}
	meshPayloadMs = time.Since(stageStartedAt).Milliseconds()
	t.log.Info(
		fmt.Sprintf(
			"INI parse detail: referenced=%dms validate=%dms (total %dms)",
			prepared.referencedMs,
			prepared.validateMs,
			prepared.parseMs,
		),
		"StaticGlb.loadForViewer",
	)
	t.log.Info(
		fmt.Sprintf(
			"Mesh build detail: scan=%dms(%d recs) setup=%dms geometry=%dms(%d) overrides=%dms attach=%dms normalize=%dms legacy=%dms(groups=%dms condScan=%dms prepare=%dms extract=%dms)",
			prepared.timing.ScanMs,
			prepared.timing.Records,
			prepared.timing.SetupMs,
			prepared.timing.GeometryMs,
			prepared.timing.Geometries,
			prepared.timing.OverridesMs,
			prepared.timing.AttachMs,
			prepared.timing.NormalizeMs,
			prepared.timing.LegacyMs,
			prepared.timing.GroupsMs,
			prepared.timing.LegacyScanMs,
			prepared.timing.LegacyPrepareMs,
			prepared.timing.LegacyExtractMs,
		),
		"StaticGlb.loadForViewer",
	)
	if err := validateModelViewerMeshes(len(transport.Meshes), len(iniPaths), prepared); err != nil {
		if _, restoreErr := files.restorationStatus(); restoreErr != nil {
			err = fmt.Errorf("%w: %w", err, restoreErr)
		}
		return ModelViewerTransport{}, err
	}

	if err := ctx.Err(); err != nil {
		return ModelViewerTransport{}, err
	}
	stage = "configure-state"
	reportLoadProgress(options.Progress, LoadStageWritePayload, 0, len(transport.Meshes))
	stageStartedAt = time.Now()
	t.configureLoadedModelViewerState(ctx, &transport, prepared, folder, options.includeAllStateVariables)
	meshCount := len(transport.Meshes)
	meshPayloads, meshAliases, consolidateErr := consolidateModelViewerMeshes(
		ctx,
		&transport,
		meshPayloads,
		prepared.drawSources,
	)
	if consolidateErr != nil {
		return ModelViewerTransport{}, consolidateErr
	}
	if len(meshAliases) > 0 {
		t.log.Info(
			fmt.Sprintf("Mesh consolidation: %d meshes became %d", meshCount, len(transport.Meshes)),
			"StaticGlb.loadForViewer",
		)
	}

	detect := fromArchive && options.NeedsCharacter != nil
	if needsCharacter != nil {
		select {
		case detect = <-needsCharacter:
		case <-ctx.Done():
			return ModelViewerTransport{}, ctx.Err()
		}
	}

	// Match the same base meshes available in the open scene after animation frames are folded.
	if detect {
		detected, detectErr := transport.detectPayloadCharacter(ctx, meshPayloads)
		if detectErr != nil {
			if ctx.Err() != nil {
				return ModelViewerTransport{}, ctx.Err()
			}
			_ = infra.ReportError(t.log, detectErr, "ModelViewer", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "detect-character",
				Fields: map[string]any{"modPath": modPath, "profile": prepared.profile},
			})
		}
		transport.DetectedCharacter = &detected
	}

	postProcessMs = time.Since(stageStartedAt).Milliseconds()
	stageStartedAt = time.Now()
	restored, _ := files.restorationStatus()
	transport.ReadOnly = fromArchive || restored
	if options.spoolGeometry && !transport.ReadOnly {
		if err := prepareSurfaceSnapshots(
			ctx,
			prepared.drawSources,
			transport.Meshes,
			meshPayloads,
			options.spool,
		); err != nil {
			return ModelViewerTransport{}, err
		}
	}
	// A tool that saved the ID of a mesh that was folded or removed still finds its draw.
	for id, target := range meshAliases {
		if source, exists := prepared.drawSources[target]; exists {
			prepared.drawSources[id] = source
		}
	}
	if logicalRoot != "" {
		restoreModelViewerINIPaths(&transport, prepared.drawSources, folder, logicalRoot)
	}
	if options.card != nil {
		stage = "prepare-card"
		for _, resolved := range prepared.cache.resourcePaths {
			if resolved.err == nil && !platform.SameOrChildPath(folder, resolved.path) {
				options.card.transient = true
				break
			}
		}
		meshPayloads, err = options.card.selectMeshes(&transport, meshPayloads)
		if err != nil {
			return ModelViewerTransport{}, err
		}
		prepared.drawSources = nil
		texturePayloads, textureStats, err = options.card.prepareTextures(
			ctx,
			files,
			texturePayloads,
			textureDiagnostics,
		)
		if err != nil {
			return ModelViewerTransport{}, err
		}
		transport.ReadOnly, _ = files.restorationStatus()
	}
	t.log.Info(
		fmt.Sprintf(
			"Texture preparation completed in %dms (textures=%d directDDS=%d preparedImages=%d)",
			textureStats.TotalWallMs,
			textureStats.LogicalTextures,
			textureStats.DirectDDS,
			textureStats.PreparedImages,
		),
		"StaticGlb.loadForViewer",
	)
	if options.card == nil {
		t.log.Info(
			fmt.Sprintf(
				"Texture preparation detail: jobs=%d paths=%d contents=%d decodes=%d encodes=%d hashBytes=%d hash=%dms prepare=%dms",
				textureStats.Jobs,
				textureStats.UniquePaths,
				textureStats.UniqueContents,
				textureStats.Decodes,
				textureStats.Encodes,
				textureStats.HashBytes,
				textureStats.HashWallMs,
				textureStats.PrepareWallMs,
			),
			"StaticGlb.loadForViewer",
		)
	}
	stage = "write-payload"
	if writeErr := writeModelViewerPayload(
		ctx,
		t,
		sessionID,
		&transport,
		meshPayloads,
		texturePayloads,
		options,
	); writeErr != nil {
		return ModelViewerTransport{}, writeErr
	}
	if transport.ReadOnly {
		prepared.drawSources = nil
	}
	if err := t.registerModelViewerSession(ctx, transport, &modelViewerSession{
		modPath:     requestedPath,
		drawSources: prepared.drawSources,
		spool:       options.spool,
		files:       files,
	}); err != nil {
		return ModelViewerTransport{}, err
	}
	keep = true
	payloadWriteMs = time.Since(stageStartedAt).Milliseconds()
	t.log.Info(
		fmt.Sprintf(
			"Load stages: iniParse=%dms meshBuild=%dms meshPayload=%dms post=%dms payloadWrite=%dms",
			prepared.parseMs,
			prepared.buildMs,
			meshPayloadMs,
			postProcessMs,
			payloadWriteMs,
		),
		"StaticGlb.loadForViewer",
	)
	return transport, nil
}

func validateModelViewerMeshes(meshCount, iniCount int, prepared *modelViewerPreparedGeometry) error {
	if meshCount != 0 {
		return nil
	}
	if resource := firstUnresolvedModelViewerPositionResource(prepared.scans); resource != "" {
		return infra.ContractError(
			fmt.Sprintf("Position resource Resource%s has no resolvable file-backed source.", resource),
		)
	}
	hasGeometryGroups := slices.ContainsFunc(prepared.scans, func(scan modelViewerGeometryScan) bool {
		return modelViewerHasGeometryGroup(prepared.cache.ctx, scan.sections, scan.resources, prepared.profile)
	})
	if err := prepared.cache.ctx.Err(); err != nil {
		return err
	}
	if !hasGeometryGroups {
		return infra.ContractError(fmt.Sprintf("No mesh geometry found across %d ini file(s).", iniCount))
	}
	if prepared.timing.SkippedMissingTexcoord {
		return infra.ContractError("Draw sections are missing a texcoord buffer (vb1).")
	}
	return infra.ContractError("No mesh data could be extracted (buffer files missing?).")
}

func (t *Service) registeredModelViewerProfile(
	ctx context.Context,
	requestedRoot, folder string,
) ModelViewerMaterialProfile {
	if t.importerForModPath == nil {
		return ""
	}
	importer, err := t.importerForModPath(ctx, requestedRoot)
	if err != nil {
		if !infra.IsCancellationError(err) {
			_ = infra.ReportError(t.log, err, "StaticGlb.loadForViewer", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "load-model-viewer", Stage: "read-importer",
				Fields: map[string]any{"modPath": requestedRoot, "resolvedPath": folder},
			})
		}
		return ""
	}

	registered := ModelViewerMaterialProfile(strings.ToLower(strings.TrimSpace(importer)))
	if registered.traits().upAxis == "" {
		return ""
	}
	return registered
}

func (t *Service) configureLoadedModelViewerState(
	ctx context.Context,
	transport *ModelViewerTransport,
	prepared *modelViewerPreparedGeometry,
	folder string,
	includeAllStateVariables bool,
) {
	transport.ComputeDeformers = prepared.computeDeformers
	transport.Forms = prepared.forms
	if transport.MaterialProfile == modelViewerZZMIProfile && prepared.hasZZMIAlternateForms(folder) {
		transport.preferredForm = "."
	}
	transport.INIs = prepared.inis
	transport.bangOverrides = prepared.bangOverrides
	configureModelViewerState(transport, prepared, includeAllStateVariables)
	servedTextures := make(map[string]string)
	files := prepared.cache.modFiles()
	transport.OverlayMenus = t.serveModelViewerOverlayTextures(
		ctx,
		transport.MemorySessionID,
		files,
		servedTextures,
		buildModelViewerOverlayMenus(
			ctx,
			folder,
			prepared.scans,
			slices.DeleteFunc(slices.Clone(transport.Variables), func(variable ModelViewerVariable) bool {
				return !variable.gatesDirectly()
			}),
			prepared.variableNames,
			modelViewerOverlayMenuOnlyVariables(transport),
		),
	)
	transport.Variables = withoutModelViewerOverlayStateVariables(transport.Variables, transport.OverlayMenus)
	transport.OverlayMenus = append(
		transport.OverlayMenus,
		t.serveModelViewerOverlayTextures(
			ctx,
			transport.MemorySessionID,
			files,
			servedTextures,
			buildModelViewerOverlayPanels(
				ctx,
				folder,
				prepared.scans,
				transport.ComputeDeformers,
				prepared.variableNames,
			),
		)...,
	)
	// An overlay menu that keeps the variable picking the forms as its own state leaves the forms to the menu.
	detectModelViewerFormSelector(transport, prepared.formDraws)
}

func restoreModelViewerINIPaths(
	transport *ModelViewerTransport,
	drawSources map[string]DrawSource,
	folder, logicalRoot string,
) {
	// Toggle presets and tool requests address INIs through the mod path they opened.
	requestedINIPath := func(path string) string {
		if !platform.SameOrChildPath(folder, path) {
			return path
		}
		if relative, err := filepath.Rel(folder, path); err == nil {
			return filepath.Join(logicalRoot, relative)
		}
		return path
	}
	transport.INIPath = requestedINIPath(transport.INIPath)
	for i := range transport.INIs {
		transport.INIs[i].Path = requestedINIPath(transport.INIs[i].Path)
	}
	for id, source := range drawSources {
		source.INIPath = requestedINIPath(source.INIPath)
		source.UnitINIPaths = lo.Map(source.UnitINIPaths, func(path string, _ int) string {
			return requestedINIPath(path)
		})
		drawSources[id] = source
	}
}

func firstUnresolvedModelViewerPositionResource(scans []modelViewerGeometryScan) string {
	var unresolved []string
	for _, scan := range scans {
		resources := modelViewerResourceMap(scan.resources)
		for _, section := range scan.sections {
			if !strings.EqualFold(section.Header, "TextureOverride") {
				continue
			}
			for _, raw := range section.Lines {
				left, right, ok := modini.AssignmentParts(modini.WithoutInlineComment(raw))
				if !ok || !strings.EqualFold(strings.TrimSpace(left), "vb0") {
					continue
				}
				name := modelViewerResourceToken(right)
				resource, exists := resources[modelViewerNormalizeKey(name)]
				if !exists || resource.Filename != "" {
					continue
				}
				typed := parseModelViewerMihoyoResourceName(resource.Name)
				if typed == nil || typed.Kind != "position" {
					continue
				}
				unresolved = append(unresolved, resource.Name)
			}
		}
	}
	if len(unresolved) == 0 {
		return ""
	}
	return lo.Min(unresolved)
}

type modelViewerGeometryScan struct {
	sections  []modINISection
	resources []modelViewerResource
	paths     *modelViewerBufferCache
	// iniDir is what the shader paths of the sections are relative to.
	iniDir string
}

type modelViewerPreparedGeometry struct {
	profile                                    ModelViewerMaterialProfile
	upAxis                                     UpAxis
	sections                                   []modINISection
	shapeKeys                                  []modelViewerShapeKey
	cache                                      *modelViewerBufferCache
	variableNames                              map[string]modelViewerVariableName
	scans                                      []modelViewerGeometryScan
	textures                                   []modelViewerINITextureWork
	computeDeformers                           []ModelViewerComputeDeformerTransport
	computeAnimations                          []modelViewerPreparedAnimationClip
	bufferRules                                []ModelViewerStateRule
	drawSources                                map[string]DrawSource
	bangOverrides                              []modelViewerBangOverride
	forms                                      []ModelViewerForm
	formDraws                                  map[string][]zzmiDrawMatch
	inis                                       []ModelViewerINI
	parseMs, validateMs, referencedMs, buildMs int64
	timing                                     *modelViewerMeshBuildTiming
}

func (t *Service) prepareModelViewerGeometry(
	ctx context.Context,
	folder string,
	iniPaths []string,
	budget *modelViewerLoadBudget,
	hashSources bool,
	progress LoadProgressFunc,
) (*modelViewerPreparedGeometry, error) {
	prepared := &modelViewerPreparedGeometry{
		cache:             newModelViewerBufferCache(ctx),
		variableNames:     make(map[string]modelViewerVariableName),
		timing:            &modelViewerMeshBuildTiming{},
		computeDeformers:  []ModelViewerComputeDeformerTransport{},
		computeAnimations: []modelViewerPreparedAnimationClip{},
		inis:              make([]ModelViewerINI, 0, len(iniPaths)),
	}
	prepared.cache.hashSources = hashSources
	prepared.cache.logicalRoot = budget.logicalRoot
	prepared.cache.source = budget.files
	defer prepared.cache.diagnostics.Report(t.log, "StaticGlb.loadForViewer", "model-viewer-buffers")
	keep := false
	defer func() {
		if !keep {
			prepared.cache.releaseAll()
		}
	}()
	var stageStartedAt time.Time
	requestedRoot := cmp.Or(budget.logicalRoot, folder)
	registered := t.registeredModelViewerProfile(ctx, requestedRoot, folder)
	rootLabel := modname.DisplayName(requestedRoot)
	scopes := modelViewerINIScopes(iniPaths, folder)
	parsedINIs := make([]modelViewerParsedINI, len(iniPaths))
	reportLoadProgress(progress, LoadStageParseINI, 0, len(iniPaths))
	for iniIndex, iniPath := range iniPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parseStartedAt := time.Now()
		parsed, readErr := readModelViewerINI(iniPath, budget.files)
		if readErr != nil {
			return nil, readErr
		}
		parsedINIs[iniIndex] = parsed
		prepared.inis = append(prepared.inis, ModelViewerINI{Path: iniPath, Prefix: scopes[iniIndex].prefix})
		prepared.parseMs += time.Since(parseStartedAt).Milliseconds()
		reportLoadProgress(progress, LoadStageParseINI, iniIndex+1, len(iniPaths))
	}

	units := groupModelViewerINIUnits(parsedINIs)
	unitByNamespace := make(map[string]int, len(units))
	reportLoadProgress(progress, LoadStageBuildGeometry, 0, len(units))
	for unitIndex, unit := range units {
		if unit.namespace != "" {
			unitByNamespace[strings.ToLower(unit.namespace)] = unitIndex
		}
	}
	type builtUnit struct {
		scoped    modelViewerScopedUnit
		sections  []modINISection
		resources []modelViewerResource
		splitFace []zzmiTextureBinding
		// hashTextures are the referenced resources of a unit that draws
		// nothing, which can only replace textures by hash.
		hashTextures []modelViewerResource
	}
	built := make([]builtUnit, len(units))
	unnamespacedINIs := make([][]modINISection, len(iniPaths))
	reportLoadProgress(progress, LoadStageBuildGeometry, 0, len(units))
	for unitIndex, unit := range units {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parseStartedAt := time.Now()
		scoped := scopeModelViewerUnit(units, unitIndex, parsedINIs, iniPaths, scopes, unitByNamespace, folder)
		for _, resource := range sanitizeModelViewerResourcePaths(scoped.sections, folder, folder, prepared.cache) {
			t.log.Warn(
				"Skipped unsafe Model Viewer resource path: "+sanitizeModelViewerLogValue(resource),
				"StaticGlb.loadForViewer",
			)
		}
		built[unitIndex].scoped = scoped
		if unit.namespace == "" {
			unnamespacedINIs[unit.primary] = scoped.sections
		}
		for key, value := range scoped.names {
			prepared.variableNames[key] = value
		}
		prepared.parseMs += time.Since(parseStartedAt).Milliseconds()
	}

	var declaredResourcePaths []string
	var wwmiBuffers bool
	reportLoadProgress(progress, LoadStageBuildGeometry, 0, len(units))
	for unitIndex, unit := range units {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parseStartedAt := time.Now()
		scoped := built[unitIndex].scoped
		sections := scoped.sections
		var splitFace []zzmiTextureBinding
		if registered == "" || registered == modelViewerZZMIProfile {
			sections, splitFace = applySplitZZMITextures(sections, parsedINIs, unnamespacedINIs, iniPaths, unit.primary)
		}
		resources := resolveModelViewerEffectiveResourcesAt(
			folder,
			folder,
			sections,
			collectModelViewerResources(sections),
			prepared.cache,
		)
		for _, resource := range resources {
			if resource.Filename != "" {
				declaredResourcePaths = append(
					declaredResourcePaths,
					filepath.Join(folder, filepath.FromSlash(slashPath(resource.Filename))),
				)
			}
		}
		if registered == "" && !wwmiBuffers {
			wwmiBuffers = hasModelViewerWWMIBuffers(resources)
		}
		prepared.scans = append(prepared.scans, modelViewerGeometryScan{
			sections:  sections,
			resources: resources,
			paths:     prepared.cache,
			iniDir:    filepath.Dir(iniPaths[unit.primary]),
		})
		stageStartedAt = time.Now()
		referenced := collectModelViewerReferencedResources(sections, resources)
		prepared.referencedMs += time.Since(stageStartedAt).Milliseconds()
		stageStartedAt = time.Now()
		if validationErr := budget.validateReferencedResources(folder, resources, referenced); validationErr != nil {
			return nil, validationErr
		}
		prepared.validateMs += time.Since(stageStartedAt).Milliseconds()
		prepared.sections = append(prepared.sections, sections...)
		prepared.parseMs += time.Since(parseStartedAt).Milliseconds()
		built[unitIndex] = builtUnit{
			scoped: scoped, sections: sections, resources: resources, splitFace: splitFace,
		}
		if !slices.ContainsFunc(sections, sectionHasIBOrDraw) {
			built[unitIndex].hashTextures = lo.Filter(resources, func(resource modelViewerResource, _ int) bool {
				return resource.Filename != "" && referenced[modelViewerNormalizeKey(resource.Name)]
			})
		}
	}

	profile, explicit := matchModelViewerProfile(prepared.sections, registered, wwmiBuffers)
	if !explicit {
		for _, scan := range prepared.scans {
			if hasZZMIFilterDraw(ctx, scan) {
				profile, explicit = modelViewerZZMIProfile, true
				break
			}
		}
	}
	prepared.profile = profile
	if explicit {
		prepared.upAxis = profile.traits().upAxis
	}

	domains := collectModelViewerBindingDomains(prepared.sections)
	variables := modelViewerConditionVariables{domains: domains}
	if profile.isWWMI() && len(units) > 1 {
		variables.defaults = modelViewerOverlayInitialState(prepared.sections)
	}
	recoveries := make(map[*modelViewerGeometry]*modelViewerGeometryRecovery)
	defer func() {
		if ctx.Err() == nil {
			reportModelViewerGeometryRecoveries(t.log, recoveries)
		}
	}()
	reportLoadProgress(progress, LoadStageBuildGeometry, 0, len(units))
	for unitIndex, unit := range units {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		iniPath := iniPaths[unit.primary]
		sections := built[unitIndex].sections
		var siblingTextures []modelViewerResource
		for otherIndex, other := range units {
			if otherIndex != unitIndex &&
				platform.SamePathFold(filepath.Dir(iniPaths[other.primary]), filepath.Dir(iniPath)) {
				siblingTextures = append(siblingTextures, built[otherIndex].hashTextures...)
			}
		}
		stageStartedAt = time.Now()
		meshes, textureBindings, resources, shapeKeys, bufferRules, buildErr := buildModelViewerDirectMeshesPrepared(
			iniPath,
			folder,
			"",
			sections,
			profile,
			built[unitIndex].resources,
			siblingTextures,
			variables,
			prepared.cache,
			prepared.timing,
		)
		if buildErr != nil {
			return nil, buildErr
		}
		prepared.bufferRules = append(prepared.bufferRules, bufferRules...)
		validMeshes := meshes[:0]
		for _, mesh := range meshes {
			recovery := recoveries[mesh.geometry]
			if recovery == nil {
				geometry, stats, err := recoverModelViewerGeometry(ctx, mesh.geometry)
				if err != nil {
					return nil, fmt.Errorf("mesh %s geometry: %w", mesh.id, err)
				}
				recovery = &modelViewerGeometryRecovery{geometry: geometry, stats: stats}
				recoveries[mesh.geometry] = recovery
			}
			if !slices.ContainsFunc(
				recovery.iniPaths,
				func(path string) bool { return platform.SamePathFold(path, iniPath) },
			) {
				recovery.iniPaths = append(recovery.iniPaths, iniPath)
			}
			positionPath := mesh.positionFile
			if positionPath != "" && !filepath.IsAbs(positionPath) {
				positionPath = filepath.Join(folder, filepath.FromSlash(positionPath))
			}
			if !slices.ContainsFunc(
				recovery.positionPaths,
				func(path string) bool { return platform.SamePathFold(path, positionPath) },
			) {
				recovery.positionPaths = append(recovery.positionPaths, positionPath)
			}
			recovery.meshIDs = append(recovery.meshIDs, mesh.id)
			if recovery.geometry != nil {
				mesh.geometry = recovery.geometry
				validMeshes = append(validMeshes, mesh)
			}
		}
		meshes = validMeshes
		if profile.isWWMI() {
			if err := attachSiblingWwmiDumpDiffuse(budget.files, ctx, folder, meshes, siblingTextures); err != nil {
				return nil, err
			}
			if err := recoverWwmiDumpTextures(
				budget.files,
				ctx,
				folder,
				meshes,
				resources,
				declaredResourcePaths,
			); err != nil {
				return nil, err
			}
			if err := refineWwmiDumpAtlases(ctx, folder, meshes, resources, prepared.cache); err != nil {
				return nil, err
			}
			if err := refineWwmiHashAtlases(ctx, folder, meshes, prepared.cache); err != nil {
				return nil, err
			}
		}
		attributeModelViewerDrawSources(meshes, built[unitIndex].scoped, iniPaths)
		prepared.scopeMeshes(meshes, filepath.Base(iniPath), scopes[unit.primary], rootLabel)
		prepared.scopeCommandForms(meshes, iniPath, scopes[unit.primary])
		computeScopeID := ""
		if len(units) > 1 {
			computeScopeID = modelViewerString(unitIndex)
		}
		recordDeformers, recordClips := detectRecordAnimations(budget.files,
			ctx,
			folder,
			filepath.Dir(iniPath),
			sections,
			meshes,
			func(message string) {
				t.log.Warn(fmt.Sprintf("INI=%q %s", iniPath, message), "StaticGlb.loadForViewer")
			},
		)
		prepared.computeDeformers = append(prepared.computeDeformers, recordDeformers...)
		prepared.computeAnimations = append(prepared.computeAnimations, recordClips...)
		if deformer, clips := detectModelViewerComputeAnimation(budget.files,
			folder,
			filepath.Dir(iniPath),
			computeScopeID,
			sections,
			resources,
			meshes,
			built[unitIndex].scoped.names,
			func(message string) {
				t.log.Warn(fmt.Sprintf("INI=%q %s", iniPath, message), "StaticGlb.loadForViewer")
			},
		); deformer != nil {
			prepared.computeDeformers = append(prepared.computeDeformers, *deformer)
			prepared.computeAnimations = append(prepared.computeAnimations, clips...)
		}
		prepared.shapeKeys = append(prepared.shapeKeys, shapeKeys...)
		prepared.buildMs += time.Since(stageStartedAt).Milliseconds()
		overrides, err := collectModelViewerBangOverrides(sections, domains, scopes[unit.primary].form)
		if err != nil {
			return nil, fmt.Errorf("scan original Bang overrides in %s: %w", iniPath, err)
		}
		prepared.bangOverrides = append(prepared.bangOverrides, overrides...)
		face := collectModelViewerFaceTextures(
			budget.files,
			folder,
			sections,
			resources,
			domains,
			meshes,
			textureBindings,
		)
		var fallbackFace []hashImageFile
		for _, binding := range built[unitIndex].splitFace {
			if index := slices.IndexFunc(resources, func(resource modelViewerResource) bool {
				return resource.Name == binding.resource.Name
			}); index >= 0 && resources[index].Filename != "" {
				fallbackFace = append(
					fallbackFace,
					hashImageFile{file: resources[index].Filename, cond: binding.conditions},
				)
			}
		}
		faceAssignments := modelViewerFaceTextureAssignments(slices.Concat(face, fallbackFace))
		prepared.textures = append(prepared.textures, modelViewerINITextureWork{
			meshes:   meshes,
			bindings: textureBindings,
			shapes:   shapeKeys,
			jobs: collectModelViewerTextureJobs(len(prepared.textures), folder, resources, textureBindings, meshes,
				faceAssignments, prepared.cache),
			face:         face,
			fallbackFace: fallbackFace,
			form:         scopes[unit.primary].form,
		})
		reportLoadProgress(progress, LoadStageBuildGeometry, unitIndex+1, len(units))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	forms := prepared.forms
	prepared.forms = lo.Filter(forms, func(form ModelViewerForm, _ int) bool {
		return !slices.ContainsFunc(forms, func(other ModelViewerForm) bool {
			return strings.HasPrefix(other.ID, form.ID+"::")
		})
	})
	if len(prepared.forms) < 2 {
		prepared.dropForms()
	}
	qualifyModelViewerFormGroups(prepared.forms)
	keep = true
	return prepared, nil
}

// scopeMeshes gives the meshes of one INI the IDs and form of its scope. The
// mesh builders start IDs with the INI's file name, which only identifies the
// INI where no other loaded INI shares it.
func (p *modelViewerPreparedGeometry) scopeMeshes(
	meshes []modelViewerDirectMesh,
	fileName string,
	scope modelViewerINIScope,
	rootLabel string,
) {
	if len(meshes) == 0 || scope.form == "" {
		return
	}
	defaultKey := modelViewerNormalizeKey(fileName)
	for index := range meshes {
		mesh := &meshes[index]
		mesh.id = scope.meshKey + strings.TrimPrefix(mesh.id, defaultKey)
		mesh.form = scope.form
	}
	if slices.ContainsFunc(p.forms, func(form ModelViewerForm) bool { return form.ID == scope.form }) {
		return
	}
	label := scope.form
	if label == "." {
		label = rootLabel
	}
	p.forms = append(p.forms, ModelViewerForm{ID: scope.form, Label: label})
}

// dropForms leaves a folder whose meshes all come from one place without
// forms to choose between.
func (p *modelViewerPreparedGeometry) dropForms() {
	p.forms = nil
	for index := range p.bangOverrides {
		p.bangOverrides[index].form = ""
	}
	for workIndex := range p.textures {
		work := &p.textures[workIndex]
		work.form = ""
		for index := range work.meshes {
			work.meshes[index].form = ""
		}
	}
	for key, name := range p.variableNames {
		name.Form = ""
		p.variableNames[key] = name
	}
}
