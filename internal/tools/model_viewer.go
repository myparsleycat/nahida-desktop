package tools

import (
	"context"
	"encoding/json"
	"image"
	"os"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

type (
	ModelViewerDNFClause                = modelviewer.ModelViewerDNFClause
	ModelViewerDNF                      = modelviewer.ModelViewerDNF
	ModelViewerTextureVariant           = modelviewer.ModelViewerTextureVariant
	ModelViewerShapeTarget              = modelviewer.ModelViewerShapeTarget
	ModelViewerPositionVariant          = modelviewer.ModelViewerPositionVariant
	ModelViewerBounds                   = modelviewer.ModelViewerBounds
	ModelViewerMeshTransport            = modelviewer.ModelViewerMeshTransport
	ModelViewerTextureTransport         = modelviewer.ModelViewerTextureTransport
	ModelViewerVariableValue            = modelviewer.ModelViewerVariableValue
	ModelViewerMenuGuard                = modelviewer.ModelViewerMenuGuard
	ModelViewerMenuEffect               = modelviewer.ModelViewerMenuEffect
	ModelViewerVariable                 = modelviewer.ModelViewerVariable
	ModelViewerStateRule                = modelviewer.ModelViewerStateRule
	ModelViewerAnimationFrame           = modelviewer.ModelViewerAnimationFrame
	ModelViewerAnimationClip            = modelviewer.ModelViewerAnimationClip
	ModelViewerComputeBinarySource      = modelviewer.ModelViewerComputeBinarySource
	ModelViewerComputeShapePass         = modelviewer.ModelViewerComputeShapePass
	ModelViewerComputeShapeStage        = modelviewer.ModelViewerComputeShapeStage
	ModelViewerComputePoseSource        = modelviewer.ModelViewerComputePoseSource
	ModelViewerComputeDeformerTransport = modelviewer.ModelViewerComputeDeformerTransport
	ModelViewerTransport                = modelviewer.ModelViewerTransport
	ModelViewerSlider                   = modelviewer.ModelViewerSlider
	ModelViewerUIAssets                 = modelviewer.ModelViewerUIAssets
	ModelViewerBlockingVariable         = modelviewer.ModelViewerBlockingVariable
	ModelViewerResolutionChange         = modelviewer.ModelViewerResolutionChange
	ModelViewerResolutionSuggestion     = modelviewer.ModelViewerResolutionSuggestion
	ModelViewerIneffectiveValue         = modelviewer.ModelViewerIneffectiveValue
	ModelViewerLiveMesh                 = modelviewer.ModelViewerLiveMesh
	ModelViewerLiveUpdate               = modelviewer.ModelViewerLiveUpdate
	ModelViewerLoadStage                = modelviewer.LoadStage
	ModelViewerLoadProgress             = modelviewer.LoadProgress
	ModelViewerLoadProgressFunc         = modelviewer.LoadProgressFunc
	GenshinToonAssetsTransport          = modelviewer.GenshinToonAssetsTransport
	GenshinToonRampTransport            = modelviewer.GenshinToonRampTransport
)

func (t *Tools) LoadModViewer(ctx context.Context, modPath string) (ModelViewerTransport, error) {
	return t.modelViewer.LoadModViewer(ctx, modPath)
}

func (t *Tools) LoadModViewerWithProgress(
	ctx context.Context,
	modPath string,
	progress ModelViewerLoadProgressFunc,
) (ModelViewerTransport, error) {
	return t.modelViewer.LoadModViewerWithProgress(ctx, modPath, progress)
}

func (t *Tools) WriteWallpaperScene(ctx context.Context, file *os.File, source string, view json.RawMessage) error {
	return t.modelViewer.WriteWallpaperScene(ctx, file, source, view)
}

func (t *Tools) LoadWallpaperScene(
	ctx context.Context,
	scene *modelviewer.WallpaperScene,
) (ModelViewerTransport, error) {
	return t.modelViewer.LoadWallpaperScene(ctx, scene)
}

// BlenderLink handles Blender live link clients for the model viewer.
func (t *Tools) BlenderLink() *modelviewer.BlenderLink { return t.modelViewer.BlenderLink() }

// ReadModelViewerResource returns the bytes behind a URL of a transport LoadModViewer returned.
func (t *Tools) ReadModelViewerResource(ctx context.Context, url string) ([]byte, error) {
	return t.modelViewer.ReadResource(ctx, url)
}

func (t *Tools) NewModelViewerComputeDeformer(
	ctx context.Context,
	deformer ModelViewerComputeDeformerTransport,
) (*modelviewer.ComputeDeformer, error) {
	return t.modelViewer.NewComputeDeformer(ctx, deformer)
}

func (t *Tools) LoadModGridPreview(ctx context.Context, modPath string) (ModelViewerTransport, error) {
	return t.modelViewer.LoadModGridPreview(ctx, modPath)
}

func (t *Tools) LoadCardPreview(
	ctx context.Context,
	path string,
	pose modelviewer.CardPose,
) (modelviewer.CardPreview, error) {
	return t.modelViewer.LoadCardPreview(ctx, path, pose)
}

func (t *Tools) ListGenshinToonAssets(ctx context.Context, dir string) (GenshinToonAssetsTransport, error) {
	return t.modelViewer.ListGenshinToonAssets(ctx, dir)
}

func (t *Tools) CleanupModelViewer(ctx context.Context, memorySessionID string) (bool, error) {
	return t.modelViewer.CleanupModelViewer(ctx, memorySessionID)
}

func (t *Tools) GetModelViewerIneffectiveValues(
	ctx context.Context,
	sessionID, form string,
	state map[string]any,
	sharedTextures map[int][]modelviewer.ModelViewerZZMITextureOverride,
) ([]ModelViewerIneffectiveValue, error) {
	return t.modelViewer.GetModelViewerIneffectiveValues(ctx, sessionID, form, state, sharedTextures)
}

// CleanupStaleModelViewerDirs removes directories left by the Electron static
// GLB viewer. The Go viewer no longer creates them, but existing installations
// can retain old directories in the Windows temp root.
func (t *Tools) CleanupStaleModelViewerDirs(ctx context.Context) error {
	return t.modelViewer.CleanupStaleModelViewerDirs(ctx)
}

func (t *Tools) shutdownModelViewer() error {
	return t.modelViewer.Shutdown()
}

type (
	CharacterMotion       = modelviewer.CharacterMotion
	CharacterFileProgress = modelviewer.CharacterFileProgress
)

// LoadCharacterMotion returns the game motions of the character id of game, downloading them when needed.
func (t *Tools) LoadCharacterMotion(
	ctx context.Context,
	game, id string,
	progress CharacterFileProgress,
) (*CharacterMotion, error) {
	return t.modelViewer.LoadCharacterMotion(ctx, game, id, progress)
}

type (
	CharacterOriginal        = modelviewer.CharacterOriginal
	CharacterOriginalTexture = modelviewer.CharacterOriginalTexture
)

// LoadCharacterOriginal returns the original model of the character id of game, downloading it when needed.
func (t *Tools) LoadCharacterOriginal(
	ctx context.Context,
	game, id string,
	progress CharacterFileProgress,
) (*CharacterOriginal, error) {
	return t.modelViewer.LoadCharacterOriginal(ctx, game, id, progress)
}

// LoadCharacterOriginalTexture returns a texture of an original model, downloading it when needed.
func (t *Tools) LoadCharacterOriginalTexture(
	ctx context.Context,
	texture CharacterOriginalTexture,
	progress CharacterFileProgress,
) (*image.NRGBA, error) {
	return t.modelViewer.LoadCharacterOriginalTexture(ctx, texture, progress)
}

func (t *Tools) CollectWallpaperCharacterFiles(
	ctx context.Context, game string, ids []string, motion, original bool,
	record func(context.Context, string, []byte) error,
) (modelviewer.WallpaperCharacterAssets, error) {
	return t.modelViewer.CollectWallpaperCharacterFiles(ctx, game, ids, motion, original, record)
}
