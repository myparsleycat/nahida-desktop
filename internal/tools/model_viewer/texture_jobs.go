package modelviewer

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nahida.live/desktop/internal/infra"
)

type modelViewerTextureSettings struct {
	decoder         ddsDecoder
	TextureFormat   string
	JPEGQuality     int
	MaterialProfile ModelViewerMaterialProfile
	// diagnostics collects textures dropped from the payload; nil drops them silently.
	diagnostics *infra.DiagnosticBatch
	progress    LoadProgressFunc
}

const modelViewerTextureConcurrency = 8

type modelViewerINITextureWork struct {
	meshes   []modelViewerDirectMesh
	bindings []modelViewerTextureBinding
	shapes   []modelViewerShapeKey
	jobs     []modelViewerTextureJob
	// Face candidates from split ZZMI INIs follow every explicit face override in the payload.
	face         []hashImageFile
	fallbackFace []hashImageFile
	form         string
}

type modelViewerTextureJob struct {
	batchIndex   int
	path         string
	resourceName string
	keys         []string
	role         string
	canonicalKey string
}

type modelViewerTextureRunStats struct {
	Jobs            int
	UniquePaths     int
	UniqueContents  int
	LogicalTextures int
	Decodes         int
	Encodes         int
	HashBytes       int64
	HashWallMs      int64
	PrepareWallMs   int64
	TotalWallMs     int64
	DirectDDS       int
	PreparedImages  int
}

func collectModelViewerTextureJobs(
	batchIndex int,
	modDir string,
	resources []modelViewerResource,
	bindings []modelViewerTextureBinding,
	meshes []modelViewerDirectMesh,
	extra []modelViewerDirectTextureAssignment,
	cache *modelViewerBufferCache,
) []modelViewerTextureJob {
	resourceMap := make(map[string]modelViewerResource)
	for _, resource := range resources {
		key := modelViewerNormalizeKey(resource.Name)
		resourceMap[key] = resource
	}
	// listed holds the normalized names in resourceNames, so adding a name does not compare it with every earlier
	// one as appendUniqueModelViewer would.
	var resourceNames []string
	listed := make(map[string]bool)
	addName := func(name string) {
		key := modelViewerNormalizeKey(name)
		if listed[key] || strings.TrimSpace(name) == "" {
			return
		}
		listed[key] = true
		resourceNames = append(resourceNames, strings.TrimSpace(name))
	}
	bindingRoles := make(map[string]string)
	for _, binding := range bindings {
		for _, name := range appendUniqueModelViewer(binding.TextureResourceNames, binding.DiffuseResourceName) {
			addName(name)
		}
		for key, role := range binding.TextureRoles {
			bindingRoles[key] = role
		}
	}
	// The last role a mesh assigns to a resource wins.
	assignedRoles := make(map[string]string)
	for _, mesh := range meshes {
		for _, assignment := range mesh.textureAssignments {
			addName(assignment.resource)
			if assignment.role != "" {
				assignedRoles[modelViewerNormalizeKey(assignment.resource)] = assignment.role
			}
		}
	}
	jobs := make([]modelViewerTextureJob, 0, len(resourceNames))
	seen := make(map[string]bool)
	for _, name := range resourceNames {
		resourceKey := modelViewerNormalizeKey(name)
		if seen[resourceKey] {
			continue
		}
		seen[resourceKey] = true
		resource, ok := resourceMap[resourceKey]
		if !ok || resource.Filename == "" {
			continue
		}
		role := bindingRoles[resourceKey]
		if role == "" {
			role = classifyModelViewerTextureRole(name)
		}
		if assigned, ok := assignedRoles[resourceKey]; ok {
			role = assigned
		}
		fileKey := modelViewerTextureVariantKey(resource.Filename, role, name)
		texturePath, pathErr := cache.resourcePath(modDir, modDir, resource.Filename)
		if pathErr == nil {
			texturePath, pathErr = cache.modFiles().path(texturePath)
		}
		if pathErr != nil {
			continue
		}
		keys := []string{resourceKey}
		if fileKey != "" {
			keys = append(keys, fileKey)
			seen[fileKey] = true
		}
		jobs = append(jobs, modelViewerTextureJob{
			batchIndex:   batchIndex,
			path:         texturePath,
			resourceName: name,
			keys:         keys,
			role:         role,
			canonicalKey: fileKey,
		})
	}
	var assignments []modelViewerDirectTextureAssignment
	for _, mesh := range meshes {
		assignments = append(assignments, mesh.textureAssignments...)
		for _, choice := range mesh.textureChoices {
			assignments = append(assignments, choice.assignments...)
		}
	}
	for _, assignment := range append(assignments, extra...) {
		key := modelViewerAssignmentTextureKey(assignment)
		if key == "" || seen[key] || assignment.file == "" {
			continue
		}
		texturePath, pathErr := cache.resourcePath(modDir, modDir, assignment.file)
		if pathErr == nil {
			texturePath, pathErr = cache.modFiles().path(texturePath)
		}
		if pathErr != nil {
			continue
		}
		seen[key] = true
		jobs = append(jobs, modelViewerTextureJob{
			batchIndex:   batchIndex,
			path:         texturePath,
			resourceName: assignment.resource,
			keys:         []string{key},
			role:         assignment.role,
			canonicalKey: key,
		})
	}
	return jobs
}

func runModelViewerTextureJobs(
	ctx context.Context,
	settings modelViewerTextureSettings,
	batchCount int,
	jobs []modelViewerTextureJob,
) ([]map[string]modelViewerTexturePayload, modelViewerTextureRunStats, error) {
	outputs := make([]map[string]modelViewerTexturePayload, batchCount)
	for index := range outputs {
		outputs[index] = make(map[string]modelViewerTexturePayload)
	}
	stats := modelViewerTextureRunStats{Jobs: len(jobs)}
	fail := func(err error) {
		if settings.diagnostics != nil {
			settings.diagnostics.Add(err)
		}
	}
	if ctx.Err() != nil || len(jobs) == 0 {
		return outputs, stats, ctx.Err()
	}
	startedAt := time.Now()
	totalTextures := 0
	if settings.progress != nil {
		uniquePaths := make(map[string]struct{}, len(jobs))
		for _, job := range jobs {
			uniquePaths[strings.ToLower(filepath.Clean(job.path))] = struct{}{}
		}
		totalTextures = len(uniquePaths)
		reportLoadProgress(settings.progress, LoadStagePrepareTextures, 0, totalTextures)
	}
	var doneTextures atomic.Int64
	imageJobs := make([]modelViewerTextureJob, 0, len(jobs))
	directPaths := make(map[string]modelViewerDDSMetadata)
	failedDirectPaths := make(map[string]bool)
	for _, job := range jobs {
		if !strings.EqualFold(filepath.Ext(job.path), ".dds") {
			imageJobs = append(imageJobs, job)
			continue
		}
		pathKey := strings.ToLower(filepath.Clean(job.path))
		metadata, exists := directPaths[pathKey]
		if !exists && !failedDirectPaths[pathKey] {
			var err error
			metadata, err = settings.decoder.inspect(ctx, job.path)
			if err != nil {
				fail(fmt.Errorf(
					"inspect DDS texture path=%q resource=%q role=%q: %w",
					job.path,
					job.resourceName,
					job.role,
					err,
				))
				failedDirectPaths[pathKey] = true
				if ctx.Err() == nil {
					reportLoadProgress(
						settings.progress,
						LoadStagePrepareTextures,
						int(doneTextures.Add(1)),
						totalTextures,
					)
				}
				continue
			}
			directPaths[pathKey] = metadata
			reportLoadProgress(settings.progress, LoadStagePrepareTextures, int(doneTextures.Add(1)), totalTextures)
		}
		if failedDirectPaths[pathKey] {
			continue
		}
		item := modelViewerTexturePayload{
			Key:          job.canonicalKey,
			Role:         job.role,
			Path:         job.path,
			ResourceName: job.resourceName,
			DDS:          &metadata,
			InvertAlpha: modelViewerTextureNameRequestsAlphaInvert(job.resourceName) ||
				metadata.AutoInvertAlpha,

			// A dump name marks a game texture; an authored map may be a real
			// black-and-white diffuse.
			CoverageMask: job.role == "diffuse" && metadata.AutoCoverageMask &&
				wwmiDumpTexRE.MatchString(slashPath(job.path)),
			OutlineMask: job.role == efmiLightMapRole && metadata.AutoOutlineMask,
		}
		for _, key := range job.keys {
			outputs[job.batchIndex][key] = item
		}
	}
	for _, metadata := range directPaths {
		if metadata.Format != "" {
			stats.DirectDDS++
		}
	}
	stats.UniquePaths = len(directPaths) + len(failedDirectPaths)
	if len(imageJobs) == 0 {
		stats.UniqueContents = len(directPaths)
		stats.LogicalTextures = countModelViewerLogicalTextures(outputs)
		stats.TotalWallMs = time.Since(startedAt).Milliseconds()
		return outputs, stats, ctx.Err()
	}
	type pathGroup struct {
		key         string
		path        string
		jobs        []modelViewerTextureJob
		contentKey  string
		hashedBytes int64
	}
	pathIndexes := make(map[string]int, len(imageJobs))
	pathGroups := make([]pathGroup, 0, len(imageJobs))
	for _, job := range imageJobs {
		pathKey := strings.ToLower(filepath.Clean(job.path))
		index, ok := pathIndexes[pathKey]
		if !ok {
			index = len(pathGroups)
			pathIndexes[pathKey] = index
			pathGroups = append(pathGroups, pathGroup{key: pathKey, path: job.path})
		}
		pathGroups[index].jobs = append(pathGroups[index].jobs, job)
	}
	stats.UniquePaths += len(pathGroups)
	hashStartedAt := time.Now()
	hashWork := make(chan int)
	hashWorkers := min(modelViewerTextureConcurrency, runtime.GOMAXPROCS(0), len(pathGroups))
	var hashGroup sync.WaitGroup
	for range hashWorkers {
		hashGroup.Add(1)
		go func() {
			defer hashGroup.Done()
			for index := range hashWork {
				group := &pathGroups[index]
				if ctx.Err() != nil {
					group.contentKey = "path:" + group.key
					continue
				}
				hash, size, err := modelViewerTextureFileHash(ctx, group.path)
				if err != nil {
					group.contentKey = "path:" + group.key
					continue
				}
				group.contentKey = hash
				group.hashedBytes = size
			}
		}()
	}
hashDispatch:
	for index := range pathGroups {
		select {
		case hashWork <- index:
		case <-ctx.Done():
			break hashDispatch
		}
	}
	close(hashWork)
	hashGroup.Wait()
	if err := ctx.Err(); err != nil {
		return outputs, stats, err
	}
	stats.HashWallMs = time.Since(hashStartedAt).Milliseconds()
	for _, group := range pathGroups {
		stats.HashBytes += group.hashedBytes
	}
	type preparedJob struct {
		job     modelViewerTextureJob
		texture *modelViewerPreparedTexture
	}
	type contentGroup struct {
		path     string
		jobs     []modelViewerTextureJob
		prepared []preparedJob
		paths    int
		decodes  int
		encodes  int
	}
	contentIndexes := make(map[string]int, len(pathGroups))
	contentGroups := make([]contentGroup, 0, len(pathGroups))
	for _, path := range pathGroups {
		index, ok := contentIndexes[path.contentKey]
		if !ok {
			index = len(contentGroups)
			contentIndexes[path.contentKey] = index
			contentGroups = append(contentGroups, contentGroup{path: path.path})
		}
		contentGroups[index].paths++
		contentGroups[index].jobs = append(contentGroups[index].jobs, path.jobs...)
	}
	stats.UniqueContents = len(directPaths) + len(contentGroups)
	format := normalizeModelViewerFormat(settings.TextureFormat)
	quality := normalizeJPEGQuality(settings.JPEGQuality)
	type encodeVariant struct {
		invert  bool
		format  string
		quality int
		profile ModelViewerMaterialProfile
		role    string
	}
	prepareStartedAt := time.Now()
	prepareWork := make(chan int)
	prepareWorkers := min(modelViewerTextureConcurrency, runtime.GOMAXPROCS(0), len(contentGroups))
	var prepareGroup sync.WaitGroup
	for range prepareWorkers {
		prepareGroup.Add(1)
		go func() {
			defer prepareGroup.Done()
			for index := range prepareWork {
				group := &contentGroups[index]
				if ctx.Err() != nil {
					continue
				}
				group.decodes++
				decoded, err := settings.decoder.decodeTextureSource(ctx, group.path)
				if err != nil {
					fail(fmt.Errorf(
						"decode texture path=%q resource=%q role=%q: %w",
						group.path,
						group.jobs[0].resourceName,
						group.jobs[0].role,
						err,
					))
					if ctx.Err() == nil {
						reportLoadProgress(
							settings.progress,
							LoadStagePrepareTextures,
							int(doneTextures.Add(int64(group.paths))),
							totalTextures,
						)
					}
					continue
				}
				variants := make(map[encodeVariant]*modelViewerPreparedTexture, 2)
				for _, job := range group.jobs {
					if ctx.Err() != nil {
						break
					}
					variant := encodeVariant{
						invert:  modelViewerTextureShouldInvertAlpha(job.resourceName, decoded),
						format:  modelViewerTextureFormatFor(settings.MaterialProfile, job.role, format),
						quality: quality,
						profile: settings.MaterialProfile,
						role:    job.role,
					}
					texture, exists := variants[variant]
					if !exists {
						group.encodes++
						texture, err = encodeModelViewerPreparedTexture(
							ctx,
							decoded,
							job.path,
							job.resourceName,
							variant.format,
							variant.quality,
						)
						if err != nil {
							fail(fmt.Errorf(
								"encode texture path=%q resource=%q role=%q format=%q: %w",
								job.path,
								job.resourceName,
								job.role,
								variant.format,
								err,
							))
							texture = nil
						}
						if ctx.Err() != nil {
							break
						}
						variants[variant] = texture
					}
					if texture != nil {
						group.prepared = append(group.prepared, preparedJob{job: job, texture: texture})
					}
				}
				if ctx.Err() == nil {
					reportLoadProgress(
						settings.progress,
						LoadStagePrepareTextures,
						int(doneTextures.Add(int64(group.paths))),
						totalTextures,
					)
				}
			}
		}()
	}
prepareDispatch:
	for index := range contentGroups {
		select {
		case prepareWork <- index:
		case <-ctx.Done():
			break prepareDispatch
		}
	}
	close(prepareWork)
	prepareGroup.Wait()
	if err := ctx.Err(); err != nil {
		return outputs, stats, err
	}
	stats.PrepareWallMs = time.Since(prepareStartedAt).Milliseconds()
	for _, group := range contentGroups {
		stats.Decodes += group.decodes
		stats.Encodes += group.encodes
		stats.PreparedImages += len(group.prepared)
		for _, prepared := range group.prepared {
			if prepared.job.batchIndex < 0 || prepared.job.batchIndex >= len(outputs) {
				continue
			}
			item := modelViewerTexturePayload{
				Key:      prepared.job.canonicalKey,
				Role:     prepared.job.role,
				Bytes:    prepared.texture.bytes,
				MIMEType: prepared.texture.mimeType,
			}
			for _, key := range prepared.job.keys {
				outputs[prepared.job.batchIndex][key] = item
			}
		}
	}
	stats.LogicalTextures = countModelViewerLogicalTextures(outputs)
	stats.TotalWallMs = time.Since(startedAt).Milliseconds()
	return outputs, stats, ctx.Err()
}

func countModelViewerLogicalTextures(outputs []map[string]modelViewerTexturePayload) int {
	count := 0
	for _, output := range outputs {
		seen := make(map[string]bool, len(output))
		for _, item := range output {
			if item.Key == "" || seen[item.Key] {
				continue
			}
			seen[item.Key] = true
			count++
		}
	}
	return count
}

func modelViewerAssignmentTextureKey(assignment modelViewerDirectTextureAssignment) string {
	if assignment.file != "" && assignment.role != "" {
		return modelViewerTextureVariantKey(assignment.file, assignment.role, assignment.resource)
	}
	return modelViewerNormalizeKey(assignment.resource)
}

func modelViewerTextureVariantKey(relative, role, resourceName string) string {
	key := modelViewerTextureKey(relative, role)
	if key != "" && modelViewerTextureNameRequestsAlphaInvert(resourceName) {
		return key + "::invert-alpha"
	}
	return key
}

func classifyModelViewerTextureRole(name string) string {
	key := modelViewerNormalizeKey(name)
	switch {
	case strings.Contains(key, "highlight"):
		return "diffuse"
	case strings.Contains(key, "normal") || strings.Contains(key, "bump"):
		return "normal_map"
	case strings.Contains(key, "light"):
		return "light_map"
	case strings.Contains(key, "material") || strings.Contains(key, "metal") || strings.Contains(key, "rough"):
		return "material_map"
	default:
		return "diffuse"
	}
}
