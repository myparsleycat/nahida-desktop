package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

const (
	modelPreviewSize         = 320
	modelPreviewVersion      = 3
	modelPreviewCacheEntries = (64 << 20) / (modelPreviewSize * modelPreviewSize * 4)
	modelPreviewTimeout      = 30 * time.Second
	// Failures can be transient, such as a timeout or a lost device, so a failed preview is retried once after
	// this delay; a second failure is kept until the mod or its state changes.
	modelPreviewRetryAfter = time.Minute
	modelPreviewRetries    = 1
)

// Only the GPU stage uses renderer. The UI thread owns scheduling and the image cache.
type modelPreviews struct {
	images                           map[string]*modelPreviewImage
	queue                            map[string]*modelPreviewJob
	running                          map[*modelPreviewJob]struct{}
	failures                         map[string][]modelPreviewFailure
	pumpPosted                       bool
	build, used                      uint64
	width, height, scroll, cellWidth float32
	columns                          int
	up                               bool
	gpu                              chan struct{}
	renderer                         viewerRenderer
}

type modelPreviewImage struct {
	image      *fairy.Image
	generation uint64
	used       uint64
	listingSeq *int
}

type modelPreviewJob struct {
	key        string
	info       mod.ModInfo
	preset     *mod.TogglePreset
	queued     time.Time
	build      uint64
	index      int
	listingSeq int
	lookup     bool
	cancel     context.CancelFunc
	stopped    bool
}

// modelPreviewFailure counts the failed renders of one folder. The key outlives a toggle, so each name of the
// folder keeps its own count: a render of the old name fails without saying anything about the renamed one.
type modelPreviewFailure struct {
	path  string
	at    time.Time
	count int
}

// modelPreviewKey names a preview by everything it shows: the folder, its content signature, the INI toggle
// values the image is posed in and the preview version, so a changed mod is rendered again.
func modelPreviewKey(info mod.ModInfo, importer string) string {
	version, path := any(info.Signature), info.Path
	if info.Signature == "" {
		version = info.Mtime
	} else {
		// The signature tells the folder apart from a disabled copy beside it, so toggling keeps the render.
		path = modname.StripDisabledPath(filepath.ToSlash(path))
	}
	var toggles [][3]any
	for _, ini := range info.Inis {
		for _, toggle := range ini.ToggleKeys {
			var current any
			if toggle.CurrentValue != nil {
				current = *toggle.CurrentValue
			}
			toggles = append(toggles, [3]any{
				strings.ToLower(toggle.IniFileName), strings.ToLower(toggle.Variable), current,
			})
		}
	}
	key, _ := json.Marshal(
		[]any{
			modelPreviewVersion,
			strings.ToLower(path),
			version,
			toggles,
			info.ViewerTextureChoices,
			importer,
			modelPreviewSize,
		},
	)
	return string(key)
}

// modelPreviewState poses the model in the toggle values the mod's INIs hold now. A variable is matched in its
// own INI first, as "<ini stem>::<name>", so same-named variables of other INIs keep their values.
func modelPreviewState(transport modelviewer.ModelViewerTransport, info mod.ModInfo) map[string]any {
	variables := map[string]modelviewer.ModelViewerVariable{}
	for _, variable := range transport.Variables {
		variables[strings.ToLower(variable.ID)] = variable
	}
	state := maps.Clone(transport.DefaultState)
	if state == nil {
		state = map[string]any{}
	}
	for _, ini := range info.Inis {
		for _, toggle := range ini.ToggleKeys {
			if toggle.CurrentValue == nil {
				continue
			}
			name := strings.TrimLeft(toggle.Variable, "$")
			base := filepath.Base(strings.ReplaceAll(toggle.IniFileName, "\\", "/"))
			stem := strings.TrimSuffix(base, filepath.Ext(base))
			variable, ok := variables[strings.ToLower(stem+"::"+name)]
			if !ok {
				if variable, ok = variables[strings.ToLower(name)]; !ok {
					continue
				}
			}
			state = modelviewer.ApplyViewerVariableSelection(state, variable, *toggle.CurrentValue)
		}
	}
	return state
}

// presetINIValues keys a toggle preset's values, which name each INI by its path in the mod, by absolute path, as
// viewerStateWithValues takes them.
func presetINIValues(modPath string, inis map[string]map[string]string) map[string]map[string]string {
	values := make(map[string]map[string]string, len(inis))
	for relative, vars := range inis {
		values[filepath.Join(modPath, filepath.FromSlash(relative))] = vars
	}
	return values
}

// modelPreviewEnabled reports whether the mod's card shows a model preview: the setting is on and the mod has
// INIs, no media preview, and no download writing to it.
func (s *Shell) modelPreviewEnabled(info mod.ModInfo) bool {
	if s.deps.Tools == nil || !s.settingsLoaded(setting.KeyModGridModelPreview) ||
		!s.boolSetting(setting.KeyModGridModelPreview) {
		return false
	}
	if info.Preview != nil && isPreviewMedia(*info.Preview) {
		return false
	}
	return !s.isNteGame() && !s.isModDownloading(info.Path) && !s.isDownloadPlaceholder(info.Path) &&
		(len(info.Inis) > 0 || info.HasCompressedINI)
}

// cardModelPreview is the preview area of a card that shows a model preview, and false for any other card:
// the rendered image, a placeholder while it is made, or fallback when it could not be made.
func (s *Shell) cardModelPreview(info mod.ModInfo, fallback *fairy.El, index int) (*fairy.El, bool) {
	if !s.modelPreviewEnabled(info) {
		return nil, false
	}
	img, loading := s.requestModelPreview(info, nil, index)
	switch {
	case img != nil:
		return fairy.ImageEl(img).WFull().HFull().Fit(fairy.FitContain).PassThrough(), true
	case loading:
		return kit.Skeleton().WFull().HFull().Radius(0), true
	}
	return fallback, true
}

func (s *Shell) modelPreviewMenuItems(info mod.ModInfo) []kit.MenuItem {
	return []kit.MenuItem{
		{
			Label: T("page.mod.context-menu.open-model-viewer"), Icon: lucide.Box,
			OnClick: func() { s.openModelViewer(info.Path) },
		},
		{Separator: true},
		{
			Label: T("page.mod.context-menu.paste-preview"), Icon: lucide.Clipboard,
			OnClick: func() { s.pastePreview(info) },
		},
	}
}

// togglePresetPreview returns the mod's model posed in preset's values, or whether it is still being made. Call
// it on the UI thread each time the preview is built, as modelPreview.
func (s *Shell) togglePresetPreview(info mod.ModInfo, preset mod.TogglePreset) (*fairy.Image, bool) {
	if s.deps.Tools == nil || s.isNteGame() || s.isModDownloading(info.Path) || s.isDownloadPlaceholder(info.Path) ||
		len(info.Inis) == 0 && !info.HasCompressedINI {
		return nil, false
	}
	return s.requestModelPreview(info, &preset, -1)
}

func (s *Shell) requestModelPreview(info mod.ModInfo, preset *mod.TogglePreset, index int) (*fairy.Image, bool) {
	p := &s.mods.modelPreviews
	key := modelPreviewKey(info, s.currentImporter())
	if preset != nil {
		values, _ := json.Marshal(preset.INIs)
		key += string(values)
	}
	entry := p.images[key]
	if entry != nil && (entry.listingSeq == nil || *entry.listingSeq == s.mods.listingSeq) &&
		(entry.generation == 0 || entry.generation == fairy.DeviceGeneration()) {
		p.used++
		entry.used = p.used
		return entry.image, false
	}
	if failure := p.failure(key, info.Path); failure != nil &&
		(failure.count > modelPreviewRetries || time.Since(failure.at) < modelPreviewRetryAfter) {
		return nil, false
	}
	for job := range p.running {
		if job.key == key && !job.stopped {
			job.build, job.index = p.build, index
			return nil, true
		}
	}

	if p.queue == nil {
		p.queue = map[string]*modelPreviewJob{}
	}
	job := p.queue[key]
	if job == nil {
		job = &modelPreviewJob{
			key: key, preset: preset, queued: time.Now(),
			lookup: info.Signature != "" && (entry == nil || entry.listingSeq == nil),
		}
		p.queue[key] = job
	}
	job.info, job.build, job.index = info, p.build, index
	s.postModelPreviewPump()
	return nil, true
}

func (s *Shell) finishModelPreview(job *modelPreviewJob, entry *modelPreviewImage, err error) {
	p := &s.mods.modelPreviews
	delete(p.running, job)
	switch {
	case job.stopped:
		if entry != nil {
			entry.image.Release()
		}
	case err != nil:
		if p.failures == nil {
			p.failures = map[string][]modelPreviewFailure{}
		}
		failure := p.failure(job.key, job.info.Path)
		if failure == nil {
			p.failures[job.key] = append(p.failures[job.key], modelPreviewFailure{path: job.info.Path})
			failure = &p.failures[job.key][len(p.failures[job.key])-1]
		}
		failure.at, failure.count = time.Now(), failure.count+1
		if failure.count <= modelPreviewRetries {
			// A card that stays in view is built again only when something changes, so it is asked to be.
			time.AfterFunc(modelPreviewRetryAfter, func() { fairy.Go(func() {}) })
		}
	default:
		delete(p.failures, job.key)
		p.store(job.key, entry)
		if entry.generation != 0 && entry.listingSeq == nil && job.info.Signature != "" {
			go func() {
				err := s.deps.Tools.SaveModelPreview(s.ctx, job.key, entry.image.NRGBA)
				if err != nil && !infra.IsCancellationError(err) {
					_ = infra.ReportError(s.deps.Log, err, "Mod.gridModelPreview", infra.Diagnostic{
						Operation: "cache-preview",
						Severity:  infra.DiagnosticWarn,
						Fields:    map[string]any{"modPath": job.info.Path},
					})
				}
			}()
		}
	}
	if len(p.queue) > 0 {
		s.postModelPreviewPump()
	}
}

func (p *modelPreviews) failure(key, path string) *modelPreviewFailure {
	failures := p.failures[key]
	if len(failures) == 0 {
		return nil
	}
	// Each card asks on every build. The paths come from the same scanner, so an exact match spares the UI thread
	// the system calls SamePathFold makes.
	i := slices.IndexFunc(failures, func(failure modelPreviewFailure) bool { return failure.path == path })
	if i < 0 {
		i = slices.IndexFunc(failures, func(failure modelPreviewFailure) bool {
			return platform.SamePathFold(failure.path, path)
		})
	}
	if i < 0 {
		return nil
	}
	return &failures[i]
}

// store drops the least recently shown previews past the limit. A dropped image is freed when
// it is collected, since a card built this frame may still show it.
func (p *modelPreviews) store(key string, entry *modelPreviewImage) {
	if p.images == nil {
		p.images = map[string]*modelPreviewImage{}
	}
	p.used++
	entry.used = p.used
	p.images[key] = entry
	for len(p.images) > modelPreviewCacheEntries {
		oldest := ""
		for key, entry := range p.images {
			if oldest == "" || entry.used < p.images[oldest].used {
				oldest = key
			}
		}
		delete(p.images, oldest)
	}
}

// renderModelPreview loads the mod's grid preview model, posed as its INIs are, and renders it into a square
// image with a transparent background. It runs off the UI thread.
func (s *Shell) renderModelPreview(
	ctx context.Context,
	p *modelPreviews,
	job *modelPreviewJob,
) (entry *modelPreviewImage, err error) {
	rendererReady := prepareViewerRenderer()
	tools := s.deps.Tools
	started := time.Now()
	stage := "load"
	defer func() {
		if err != nil {
			err = infra.AnnotateError(err, infra.Diagnostic{Stage: stage})
		}
	}()
	preview, err := tools.LoadCardPreview(
		ctx,
		job.info.Path,
		func(transport *modelviewer.ModelViewerTransport) map[string]any {
			applySavedTextureChoices(transport, job.info.ViewerTextureChoices)
			state := modelPreviewState(*transport, job.info)
			if job.preset != nil {
				state = viewerStateWithValues(state, transport.INIs, presetINIValues(job.info.Path, job.preset.INIs))
			}
			return state
		},
	)
	if err != nil {
		return nil, err
	}
	transport := preview.ModelViewerTransport
	defer func() { _, _ = tools.CleanupModelViewer(context.Background(), transport.MemorySessionID) }()
	loaded := time.Now()

	stage = "read-meshes"
	scene, err := buildViewerScene(ctx, tools.ReadModelViewerResource, transport, preview.States, nil)
	if err != nil {
		return nil, err
	}
	markViewerMeshes(scene)
	built := time.Now()

	stage = "upload"
	select {
	case p.gpu <- struct{}{}:
		defer func() { <-p.gpu }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	scene.gpu, err = uploadViewerScene(
		ctx,
		rendererReady,
		tools.ReadModelViewerResource,
		nil,
		s.deps.Log,
		transport,
		viewerMeshUploads(scene),
		nil,
		nil,
	)
	if err != nil {
		return nil, err
	}
	defer scene.gpu.release()
	uploaded := time.Now()

	stage = "render"
	opts := modelPreviewDrawOptions(scene)
	var drawErr error
	var generation uint64
	img, err := fairy.SurfaceImage(modelPreviewSize, modelPreviewSize, 1, func(f fairy.SurfaceFrame) {
		if scene.gpu.generation != f.Generation {
			drawErr = errors.New("the graphics device was reset while the preview loaded")
			return
		}
		generation = f.Generation
		drawErr = p.renderer.draw(f, scene, opts, nil)
	})
	if err == nil && drawErr != nil {
		img.Release()
		img, err = nil, drawErr
	}
	if err != nil {
		return nil, fmt.Errorf("render %dpx model preview: %w", modelPreviewSize, err)
	}

	done := time.Now()
	title, service, _ := job.diagnostics()
	s.deps.Log.Info(
		fmt.Sprintf(
			"%s rendered in %dms "+
				"(wait=%dms load=%dms scene=%dms upload=%dms render=%dms meshes=%d textures=%d)",
			title,
			done.Sub(started).Milliseconds(),
			started.Sub(job.queued).Milliseconds(),
			loaded.Sub(started).Milliseconds(),
			built.Sub(loaded).Milliseconds(),
			uploaded.Sub(built).Milliseconds(),
			done.Sub(uploaded).Milliseconds(),
			len(transport.Meshes),
			len(transport.Textures),
		),
		service,
	)
	entry = &modelPreviewImage{image: img, generation: generation}
	if !preview.Cacheable || len(scene.gpu.textures) != len(transport.Textures) {
		entry.listingSeq = new(job.listingSeq)
	}
	return entry, nil
}

// diagnostics names the job's kind in the log.
func (job *modelPreviewJob) diagnostics() (title, service, operation string) {
	if job.preset != nil {
		return "Toggle preset preview", "Mod.togglePresetPreview", "toggle-preset-preview"
	}
	return "Grid model preview", "Mod.gridModelPreview", "grid-model-preview"
}

func modelPreviewDrawOptions(scene *viewerScene) viewerDrawOptions {
	profile := string(scene.transport.MaterialProfile)
	camera := frameOrbit(scene.minimum, scene.maximum)
	if viewerToonProfiles[profile].mode != 0 {
		camera.distance *= math.Tan(camera.lens()/2) / math.Tan(toonFieldOfView/2)
		camera.fov = toonFieldOfView
	}
	return viewerDrawOptions{
		world: scene.world, camera: camera, profile: profile,
		preview: true, doubleSided: true, singleSample: true,
	}
}
