package modelviewer

import "context"

type ModelViewerDNFClause struct {
	Var    string `json:"var"`
	Value  string `json:"value"`
	Negate bool   `json:"negate"`
}

type ModelViewerDNF [][]ModelViewerDNFClause

type ModelViewerTextureVariant struct {
	Conditions ModelViewerDNF `json:"conditions"`
	TexKey     string         `json:"texKey"`
}

// ModelViewerTextureChoice is the texture set of Source, another part of a mesh's draw family. A mesh lists choices
// when its INI replaces the textures of several such parts and none of its own: the INI does not say which the game
// binds, so the mesh's slots stay empty until ApplyTextureChoice puts one in.
type ModelViewerTextureChoice struct {
	Source              string                      `json:"source"`
	TexKey              *string                     `json:"texKey"`
	TextureVariants     []ModelViewerTextureVariant `json:"textureVariants"`
	NormalMapKey        *string                     `json:"normalMapKey"`
	NormalMapVariants   []ModelViewerTextureVariant `json:"normalMapVariants"`
	LightMapKey         *string                     `json:"lightMapKey"`
	LightMapVariants    []ModelViewerTextureVariant `json:"lightMapVariants"`
	MaterialMapKey      *string                     `json:"materialMapKey"`
	MaterialMapVariants []ModelViewerTextureVariant `json:"materialMapVariants"`
}

// TextureChoiceOf returns the textures in mesh's diffuse, normal, light and material map slots.
func TextureChoiceOf(mesh *ModelViewerMeshTransport) ModelViewerTextureChoice {
	return ModelViewerTextureChoice{
		TexKey: mesh.TexKey, TextureVariants: mesh.TextureVariants,
		NormalMapKey: mesh.NormalMapKey, NormalMapVariants: mesh.NormalMapVariants,
		LightMapKey: mesh.LightMapKey, LightMapVariants: mesh.LightMapVariants,
		MaterialMapKey: mesh.MaterialMapKey, MaterialMapVariants: mesh.MaterialMapVariants,
	}
}

// ApplyTextureChoice puts base's textures in mesh's diffuse, normal, light and material map slots, then choice's in
// the slots choice fills. base is the mesh's own textures, as TextureChoiceOf took them before any choice; a nil
// choice restores them.
func ApplyTextureChoice(
	mesh *ModelViewerMeshTransport,
	base ModelViewerTextureChoice,
	choice *ModelViewerTextureChoice,
) {
	slots := textureChoiceSlots(mesh)
	for i, from := range base.slots() {
		*slots[i].key, *slots[i].variants = *from.key, *from.variants
	}
	if choice == nil {
		return
	}
	for i, from := range choice.slots() {
		if *from.key != nil || len(*from.variants) > 0 {
			*slots[i].key, *slots[i].variants = *from.key, *from.variants
		}
	}
}

func (c *ModelViewerTextureChoice) slots() [4]modelViewerTextureSlot {
	return [4]modelViewerTextureSlot{
		{&c.TexKey, &c.TextureVariants},
		{&c.NormalMapKey, &c.NormalMapVariants},
		{&c.LightMapKey, &c.LightMapVariants},
		{&c.MaterialMapKey, &c.MaterialMapVariants},
	}
}

// textureChoiceSlots returns the slots of mesh a texture choice fills, in the order of ModelViewerTextureChoice.slots.
func textureChoiceSlots(mesh *ModelViewerMeshTransport) [4]modelViewerTextureSlot {
	all := modelViewerMeshTextureSlots(mesh)
	return [4]modelViewerTextureSlot(all[:4])
}

// textureVariantLists returns the mesh's conditional texture lists, its texture choices' included.
func (m *ModelViewerMeshTransport) textureVariantLists() [][]ModelViewerTextureVariant {
	lists := [][]ModelViewerTextureVariant{
		m.TextureVariants,
		m.NormalMapVariants,
		m.LightMapVariants,
		m.MaterialMapVariants,
		m.CutoutMapVariants,
	}
	for _, choice := range m.TextureChoices {
		lists = append(lists,
			choice.TextureVariants, choice.NormalMapVariants, choice.LightMapVariants, choice.MaterialMapVariants)
	}
	for _, layer := range m.MatCaps {
		if len(layer.TextureVariants) > 0 || len(layer.MaskVariants) > 0 {
			lists = append(lists, layer.TextureVariants, layer.MaskVariants)
		}
	}
	if m.ZZMISkinTextures != nil {
		for _, override := range m.ZZMISkinTextures.Overrides {
			lists = append(lists, override.Variants)
		}
	}
	return lists
}

// ModelViewerShapeTargetMode selects how the renderer blends a shape target.
// The empty mode adds the target scaled by its weight.
type ModelViewerShapeTargetMode string

type ModelViewerShapeTarget struct {
	Var             string                     `json:"var"`
	PositionsURL    string                     `json:"positionsUrl"`
	Mode            ModelViewerShapeTargetMode `json:"mode,omitempty"`
	LowPositionsURL string                     `json:"lowPositionsUrl,omitempty"`
	// Divisor is what the INI divides Var by to get the weight; zero means none.
	Divisor float64 `json:"divisor,omitempty"`
	// Wave replaces the weight with Amplitude*sin(Var*AngularScale)+Bias, where the
	// renderer advances the phase in Var itself.
	Wave *ModelViewerShapeWave `json:"wave,omitempty"`
}

// ModelViewerShapeWave advances its phase by Rate times SpeedVar per second, or by
// Rate alone without SpeedVar, while When holds; otherwise the weight is zero.
type ModelViewerShapeWave struct {
	SpeedVar     string         `json:"speedVar,omitempty"`
	Rate         float64        `json:"rate"`
	AngularScale float64        `json:"angularScale"`
	Amplitude    float64        `json:"amplitude"`
	Bias         float64        `json:"bias"`
	When         ModelViewerDNF `json:"when"`
}

type ModelViewerPositionVariant struct {
	Conditions  ModelViewerDNF `json:"conditions"`
	GeometryURL string         `json:"geometryUrl"`
}

type ModelViewerBounds struct {
	Min    [3]float64 `json:"min"`
	Max    [3]float64 `json:"max"`
	Center [3]float64 `json:"center"`
	Radius float64    `json:"radius"`
}

type ModelViewerMeshTransport struct {
	AhaHead          AhaHeadPart        `json:"ahaHead,omitempty"`
	ID               string             `json:"id"`
	Component        string             `json:"component"`
	Form             string             `json:"form,omitempty"`
	OffsetY          float32            `json:"offsetY,omitempty"`
	OffsetVariants   modelViewerOffsets `json:"offsetVariants,omitempty"`
	GeometryURL      string             `json:"geometryUrl"`
	SourceIndicesURL string             `json:"sourceIndicesUrl,omitempty"`
	// BlendURL holds four bone groups then four UNORM16 weights per vertex, as uint16; BlendPalette names the
	// bone palette the groups index, shared by meshes reading the same blend buffer.
	BlendURL     string       `json:"blendUrl,omitempty"`
	BlendPalette string       `json:"blendPalette,omitempty"`
	MotionDraws  []MotionDraw `json:"motionDraws,omitempty"`
	// VertexCount and IndexCount size the geometry, so a viewer can plan a mesh before it reads it.
	VertexCount         int                             `json:"vertexCount"`
	IndexCount          int                             `json:"indexCount"`
	Bounds              *ModelViewerBounds              `json:"bounds,omitempty"`
	Conditions          ModelViewerDNF                  `json:"conditions"`
	TexKey              *string                         `json:"texKey"`
	TextureVariants     []ModelViewerTextureVariant     `json:"textureVariants"`
	NormalMapKey        *string                         `json:"normalMapKey"`
	NormalMapVariants   []ModelViewerTextureVariant     `json:"normalMapVariants"`
	LightMapKey         *string                         `json:"lightMapKey"`
	LightMapVariants    []ModelViewerTextureVariant     `json:"lightMapVariants"`
	MaterialMapKey      *string                         `json:"materialMapKey"`
	MaterialMapVariants []ModelViewerTextureVariant     `json:"materialMapVariants"`
	CutoutMapKey        *string                         `json:"cutoutMapKey"`
	CutoutMapVariants   []ModelViewerTextureVariant     `json:"cutoutMapVariants"`
	MatCaps             [MatCapLayers]ModelViewerMatCap `json:"matCaps,omitzero"`
	MatCapParameters    []modelViewerMatCapParameter    `json:"matCapParameters,omitempty"`
	TextureChoices      []ModelViewerTextureChoice      `json:"textureChoices,omitempty"`
	ZZMISkinTextures    *ModelViewerZZMISkinTextures    `json:"zzmiSkinTextures,omitempty"`
	HighlightMapKey     *string                         `json:"highlightMapKey,omitempty"`
	FaceSDFMapKey       *string                         `json:"faceSdfMapKey,omitempty"`
	RampMapKey          *string                         `json:"rampMapKey,omitempty"`
	ShapeTargets        []ModelViewerShapeTarget        `json:"shapeTargets"`
	PositionVariants    []ModelViewerPositionVariant    `json:"positionVariants"`
	// OriginalHairOverride describes when the source INI suppresses the stock hair draw.
	OriginalHairOverride ModelViewerDNF `json:"originalHairOverride,omitempty"`
	// DrawKey groups meshes of one INI draw with matching viewer-to-source face
	// indices for surface tracking; empty when that draw is unknown.
	DrawKey string `json:"drawKey,omitempty"`
	// MergedIDs are the IDs of the meshes this one draws for: copies of its draw under another override hash, and
	// the other frames of a frame animation that became its position variants.
	MergedIDs []string `json:"mergedIds,omitempty"`
}

type ModelViewerTextureTransport struct {
	WallpaperSource *WallpaperTextureSource `json:"-"`
	URL             string                  `json:"url"`
	FallbackURL     string                  `json:"fallbackUrl,omitempty"`
	FallbackWidth   uint32                  `json:"fallbackWidth,omitempty"`
	FallbackHeight  uint32                  `json:"fallbackHeight,omitempty"`
	Role            string                  `json:"role"`
	Encoding        string                  `json:"encoding"`
	Format          string                  `json:"format,omitempty"`
	Width           uint32                  `json:"width,omitempty"`
	Height          uint32                  `json:"height,omitempty"`
	MipCount        uint32                  `json:"mipCount,omitempty"`
	InvertAlpha     bool                    `json:"invertAlpha,omitempty"`
	CoverageMask    bool                    `json:"coverageMask,omitempty"`
	OutlineMask     bool                    `json:"outlineMask,omitempty"`
	WWMIFTM         bool                    `json:"wwmiFTM,omitempty"`
}

// ViewerColorTextureKeys returns diffuse textures that are never bound to a data slot.
func (t *ModelViewerTransport) ViewerColorTextureKeys() map[string]bool {
	color := make(map[string]bool)
	for key, texture := range t.Textures {
		if texture.Role == "diffuse" && !texture.InvertAlpha && !texture.CoverageMask && !texture.OutlineMask {
			color[key] = true
		}
	}
	if len(color) == 0 {
		return color
	}
	exclude := func(key *string, variants []ModelViewerTextureVariant) {
		if key != nil {
			delete(color, *key)
		}
		for _, variant := range variants {
			delete(color, variant.TexKey)
		}
	}
	for i := range t.Meshes {
		mesh := &t.Meshes[i]
		slots := modelViewerMeshTextureSlots(mesh)
		for _, slot := range slots[1:] {
			exclude(*slot.key, *slot.variants)
		}
		exclude(mesh.FaceSDFMapKey, nil)
		exclude(mesh.HighlightMapKey, nil)
		exclude(mesh.RampMapKey, nil)
		for _, choice := range mesh.TextureChoices {
			slots := choice.slots()
			for _, slot := range slots[1:] {
				exclude(*slot.key, *slot.variants)
			}
		}
		for _, layer := range mesh.MatCaps {
			exclude(layer.MaskKey, layer.MaskVariants)
		}
		if binding := mesh.ZZMISkinTextures; binding != nil {
			for _, override := range binding.Overrides {
				if override.Role != OriginalTextureDiffuse {
					exclude(nil, override.Variants)
				}
			}
		}
	}
	return color
}

type ModelViewerVariableValue struct {
	Value any    `json:"value"`
	Label string `json:"label"`
}

type ModelViewerMenuGuard struct {
	Var   string `json:"var"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

type ModelViewerMenuEffect struct {
	When *ModelViewerMenuGuard `json:"when,omitempty"`
	// Also holds the guards of the conditionals enclosing When, which must pass too.
	Also  []ModelViewerMenuGuard `json:"also,omitempty"`
	Var   string                 `json:"var"`
	Value string                 `json:"value"`
}

type ModelViewerVariable struct {
	ID            string                     `json:"id"`
	Label         string                     `json:"label"`
	DefaultValue  any                        `json:"defaultValue"`
	Values        []ModelViewerVariableValue `json:"values"`
	Order         int                        `json:"order"`
	Slot          int                        `json:"slot,omitempty"`
	IconPath      string                     `json:"iconPath,omitempty"`
	ControlType   string                     `json:"controlType,omitempty"`
	Slider        *ModelViewerSlider         `json:"slider,omitempty"`
	Effects       []ModelViewerMenuEffect    `json:"effects,omitempty"`
	Form          string                     `json:"form,omitempty"`
	NoPreview     bool                       `json:"noPreview,omitempty"`
	alwaysVisible bool
	stepCounter   bool
	indirect      bool
}

// gatesDirectly reports whether the variable is listed for gating what the viewer
// draws or for its menu, rather than only for an effect, a rule, or no visible change.
func (v ModelViewerVariable) gatesDirectly() bool { return !v.NoPreview && !v.indirect }

type ModelViewerStateRule struct {
	Var        string         `json:"var"`
	Value      string         `json:"value"`
	Conditions ModelViewerDNF `json:"conditions"`
}

type ModelViewerAnimationFrame struct {
	Index  int            `json:"index"`
	Time   float64        `json:"time"`
	Values map[string]any `json:"values"`
}

type ModelViewerAnimationRate struct {
	When        *ModelViewerDNF `json:"when,omitempty"`
	Scale       float64         `json:"scale"`
	Multipliers []string        `json:"multipliers,omitempty"`
	Divisors    []string        `json:"divisors,omitempty"`
}

type ModelViewerAnimationSegment struct {
	Start     int  `json:"start"`
	End       int  `json:"end"`
	Loop      bool `json:"loop"`
	LoopStart int  `json:"loopStart"`
}

type ModelViewerAnimationTimer struct {
	Start      int     `json:"start"`
	Limit      int     `json:"limit"`
	Divisor    float64 `json:"divisor"`
	Delay      float64 `json:"delay"`
	DivisorVar string  `json:"divisorVar,omitempty"`
	DelayVar   string  `json:"delayVar,omitempty"`
	Inclusive  bool    `json:"inclusive,omitempty"`
}

type ModelViewerAnimationClip struct {
	Timer       *ModelViewerAnimationTimer             `json:"timer,omitempty"`
	Selector    string                                 `json:"selector,omitempty"`
	Segments    map[string]ModelViewerAnimationSegment `json:"segments,omitempty"`
	Rate        *ModelViewerAnimationRate              `json:"rate,omitempty"`
	ID          string                                 `json:"id"`
	Label       string                                 `json:"label"`
	DeformerID  string                                 `json:"deformerId,omitempty"`
	VariableIDs []string                               `json:"variableIds"`
	FPS         float64                                `json:"fps"`
	FrameStart  int                                    `json:"frameStart"`
	FrameEnd    int                                    `json:"frameEnd"`
	Loop        bool                                   `json:"loop"`
	// LoopStart is the frame a looping clip continues from at the end of its loop section: its last frame, or LoopEnd.
	LoopStart int `json:"loopStart,omitempty"`
	// LoopEnd, when above LoopStart, ends the loop section: playback that reaches it returns to LoopStart.
	LoopEnd int `json:"loopEnd,omitempty"`
	// LoopEntry, when inside the loop section past LoopStart, is the frame playback goes on to from the frame before
	// LoopStart.
	LoopEntry int                         `json:"loopEntry,omitempty"`
	Frames    []ModelViewerAnimationFrame `json:"frames"`
}

// ModelViewerComputeSourceEncoding names the record layout the backend decoded
// a compute source into; the empty encoding serves the source records as stored.
type ModelViewerComputeSourceEncoding string

type ModelViewerComputeBinarySource struct {
	URL        string                           `json:"url"`
	ByteLength int64                            `json:"byteLength"`
	Stride     int                              `json:"stride"`
	Encoding   ModelViewerComputeSourceEncoding `json:"encoding,omitempty"`
	sourcePath string
	// load builds records that no single file holds; sourcePath then only names them.
	load func(context.Context) ([]byte, error)
}

type ModelViewerComputeShapePass struct {
	Target       ModelViewerComputeBinarySource `json:"target"`
	PhaseRate    float64                        `json:"phaseRate"`
	WrapAt       float64                        `json:"wrapAt,omitempty"`
	PhaseStart   float64                        `json:"phaseStart,omitempty"`
	PhaseOffset  float64                        `json:"phaseOffset"`
	AngularScale float64                        `json:"angularScale"`
	Amplitude    float64                        `json:"amplitude"`
	Bias         float64                        `json:"bias"`
}

type ModelViewerComputeShapeStage struct {
	Base         ModelViewerComputeBinarySource `json:"base"`
	Target       ModelViewerComputeBinarySource `json:"target"`
	PhaseRate    float64                        `json:"phaseRate"`
	WrapAt       float64                        `json:"wrapAt,omitempty"`
	PhaseStart   float64                        `json:"phaseStart"`
	PhaseOffset  float64                        `json:"phaseOffset"`
	AngularScale float64                        `json:"angularScale"`
	Amplitude    float64                        `json:"amplitude"`
	Bias         float64                        `json:"bias"`
	Duration     float64                        `json:"duration"`
}

// ModelViewerDualQuaternionVariant names the pose math a packed dual-quaternion
// export uses. The renderer implements each one, so a new value needs a kernel.
type ModelViewerDualQuaternionVariant string

const (
	modelViewerObjectPoseVariant       ModelViewerDualQuaternionVariant = "object"
	modelViewerObjectDirectPoseVariant ModelViewerDualQuaternionVariant = "object_direct"
)

type ModelViewerComputePoseSource struct {
	// Empty keeps the legacy packed dual-quaternion interpolation behavior.
	DualQuaternionVariant ModelViewerDualQuaternionVariant `json:"dualQuaternionVariant,omitempty"`
	Blend                 ModelViewerComputeBinarySource   `json:"blend"`
	Frames                ModelViewerComputeBinarySource   `json:"frames"`
	BoneCount             int                              `json:"boneCount"`
	FrameCount            int                              `json:"frameCount"`
}

// ModelViewerComputeDeformerKind names the compute kernel a deformer needs. The
// renderer implements each one, so a new value needs a kernel.
type ModelViewerComputeDeformerKind string

type ModelViewerComputeDeformerTransport struct {
	RecordTracks      []ModelViewerRecordTrack        `json:"recordTracks,omitempty"`
	MeshSourceIndices map[string]string               `json:"meshSourceIndices,omitempty"`
	Kind              ModelViewerComputeDeformerKind  `json:"kind"`
	ID                string                          `json:"id"`
	MeshIDs           []string                        `json:"meshIds"`
	VertexCount       int                             `json:"vertexCount"`
	Base              ModelViewerComputeBinarySource  `json:"base"`
	ShapePasses       []ModelViewerComputeShapePass   `json:"shapePasses"`
	ShapeStages       []ModelViewerComputeShapeStage  `json:"shapeStages,omitempty"`
	Pose              *ModelViewerComputePoseSource   `json:"pose,omitempty"`
	MergedDeltas      *ModelViewerComputeMergedDeltas `json:"mergedDeltas,omitempty"`
	// meshSourceOffsets places a mesh's vertices inside records merged from several buffers.
	meshSourceOffsets map[string]uint32
}

// ModelViewerMaterialProfile selects the game-specific material model the
// renderer emulates; the empty profile uses a generic one.
type ModelViewerMaterialProfile string

const (
	modelViewerZZMIProfile     ModelViewerMaterialProfile = "zzmi"
	modelViewerRabbitFXProfile ModelViewerMaterialProfile = "wuwa:rabbitfx"
	modelViewerWWMIProfile     ModelViewerMaterialProfile = "wwmi"
	modelViewerEFMIProfile     ModelViewerMaterialProfile = "efmi"
	modelViewerGIMIProfile     ModelViewerMaterialProfile = "gimi"
	modelViewerSRMIProfile     ModelViewerMaterialProfile = "srmi"
)

func (p ModelViewerMaterialProfile) isWWMI() bool {
	return p == modelViewerWWMIProfile || p == modelViewerRabbitFXProfile
}

type modelViewerProfileTraits struct {
	upAxis UpAxis
	// Normal maps store X and Y only; the shader reconstructs Z.
	normalXYReconstruct bool
	// Normal, light, material, and cutout maps are encoded losslessly as PNG.
	losslessMaterialMaps bool
	// Mipless DDS textures take the decoded fallback, which gets mipmaps.
	resampleMiplessDDS bool
	// Light maps may be outline width masks.
	outlineMasks bool
	// Vertex buffers carry toon vertex colors.
	vertexColors bool
}

func (p ModelViewerMaterialProfile) traits() modelViewerProfileTraits {
	switch p {
	case modelViewerZZMIProfile, modelViewerRabbitFXProfile, modelViewerWWMIProfile:
		return modelViewerProfileTraits{
			upAxis:               ZUp,
			normalXYReconstruct:  true,
			losslessMaterialMaps: true,
			vertexColors:         true,
		}
	case modelViewerEFMIProfile:
		return modelViewerProfileTraits{
			upAxis:              ZUp,
			normalXYReconstruct: true,
			resampleMiplessDDS:  true,
			outlineMasks:        true,
		}
	case modelViewerGIMIProfile, modelViewerSRMIProfile:
		return modelViewerProfileTraits{upAxis: YUp, vertexColors: true}
	default:
		return modelViewerProfileTraits{}
	}
}

type UpAxis string

const (
	YUp UpAxis = "Y"
	ZUp UpAxis = "Z"
)

type ModelViewerTransport struct {
	materials       []*materialProgram
	MemorySessionID string `json:"memorySessionId"`
	INIPath         string `json:"iniPath"`
	ModPath         string `json:"modPath"`
	FromArchive     bool   `json:"-"`
	ReadOnly        bool   `json:"-"`
	// OpenedModPath is the physical directory used to read a mod viewer scene.
	OpenedModPath string `json:"-"`
	// A nil result means detection was skipped and can run if an assignment is cleared.
	DetectedCharacter *string `json:"-"`
	Name              string  `json:"name"`
	PreviewPath       *string `json:"previewPath,omitempty"`
	// An absent axis preserves bounds-based orientation for older wallpaper scenes.
	UpAxis UpAxis `json:"upAxis,omitempty"`
	// DefaultYaw is the rotation in degrees about viewer Y after upright correction.
	DefaultYaw      float64                    `json:"defaultYaw,omitempty"`
	MaterialProfile ModelViewerMaterialProfile `json:"materialProfile,omitempty"`
	// NormalXYReconstruct tells the renderer that normal maps keep X and Y only, so it
	// rebuilds Z from them.
	NormalXYReconstruct bool                                   `json:"normalXYReconstruct,omitempty"`
	Meshes              []ModelViewerMeshTransport             `json:"meshes"`
	Textures            map[string]ModelViewerTextureTransport `json:"textures"`
	Variables           []ModelViewerVariable                  `json:"variables"`
	DefaultState        map[string]any                         `json:"defaultState"`
	StateRules          []ModelViewerStateRule                 `json:"stateRules"`
	UIAssets            ModelViewerUIAssets                    `json:"uiAssets"`
	OverlayMenus        []ModelViewerOverlayMenu               `json:"overlayMenus,omitempty"`
	Animations          []ModelViewerAnimationClip             `json:"animations"`
	ComputeDeformers    []ModelViewerComputeDeformerTransport  `json:"computeDeformers"`
	// Forms includes folder groups and named draw groups within one INI.
	Forms []ModelViewerForm `json:"forms"`
	// FormVariable is the variable whose values each draw one form, as the master INI of a namespace merge
	// declares. When set, every form holds its Value and the forms follow the variable's values in order.
	FormVariable string           `json:"formVariable,omitempty"`
	INIs         []ModelViewerINI `json:"inis"`
	// FaceTextures are the diffuse textures mods put by hash on the face the game draws, which no mesh of the mod
	// draws with.
	FaceTextures  []ModelViewerFaceTexture `json:"faceTextures,omitempty"`
	FaceMorphs    []GenshinFaceMorph       `json:"faceMorphs,omitempty"`
	bangOverrides []modelViewerBangOverride
	preferredForm string
}

// ModelViewerFaceTexture is the face diffuse one INI replaces: TexKey by default, and Variants under their
// conditions. Form is the form of the INI's meshes.
type ModelViewerFaceTexture struct {
	Form     string                      `json:"form,omitempty"`
	TexKey   *string                     `json:"texKey"`
	Variants []ModelViewerTextureVariant `json:"variants"`
}

// ModelViewerINI is one loaded INI. Prefix starts the public ID of every
// variable it declares, ahead of the name the INI gives it; it is empty when
// the mod has a single INI.
type ModelViewerINI struct {
	Path   string `json:"path"`
	Prefix string `json:"prefix"`
}

// ModelViewerForm identifies a folder or a named draw group. Named groups
// extend their folder ID with ::INI::label; meshes and variables belonging
// to that folder remain shared by its named groups. Group is the heading a
// named group is listed under: its folder's name, or its INI path where that
// name alone would also cover another INI's groups.
type ModelViewerForm struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Group string `json:"group,omitempty"`
	// Value is the value of the transport's FormVariable that draws this form.
	Value any `json:"value,omitempty"`
}

func normalizeModelViewerTransportConditions(transport *ModelViewerTransport, tracked map[string]bool) {
	for meshIndex := range transport.Meshes {
		mesh := &transport.Meshes[meshIndex]
		mesh.Conditions = normalizeModelViewerDNFWithTracked(mesh.Conditions, tracked)
		mesh.OriginalHairOverride = normalizeModelViewerDNFWithTracked(mesh.OriginalHairOverride, tracked)
		for i := range mesh.OffsetVariants {
			offset := &mesh.OffsetVariants[i]
			offset.Conditions = normalizeModelViewerDNFWithTracked(offset.Conditions, tracked)
		}
		for _, variants := range mesh.textureVariantLists() {
			for variantIndex := range variants {
				variants[variantIndex].Conditions = normalizeModelViewerDNFWithTracked(
					variants[variantIndex].Conditions,
					tracked,
				)
			}
		}
		for index := range mesh.MatCapParameters {
			parameter := &mesh.MatCapParameters[index]
			parameter.Conditions = normalizeModelViewerDNFWithTracked(parameter.Conditions, tracked)
		}
		for variantIndex := range mesh.PositionVariants {
			mesh.PositionVariants[variantIndex].Conditions = normalizeModelViewerDNFWithTracked(
				mesh.PositionVariants[variantIndex].Conditions,
				tracked,
			)
		}
		for _, target := range mesh.ShapeTargets {
			if target.Wave != nil {
				target.Wave.When = normalizeModelViewerDNFWithTracked(target.Wave.When, tracked)
			}
		}
	}
	for _, face := range transport.FaceTextures {
		for variantIndex := range face.Variants {
			face.Variants[variantIndex].Conditions = normalizeModelViewerDNFWithTracked(
				face.Variants[variantIndex].Conditions,
				tracked,
			)
		}
	}
	for _, morph := range transport.FaceMorphs {
		for i := range morph.Variants {
			variant := &morph.Variants[i]
			variant.Conditions = normalizeModelViewerDNFWithTracked(variant.Conditions, tracked)
		}
	}
	for i := range transport.bangOverrides {
		override := &transport.bangOverrides[i]
		override.conditions = normalizeModelViewerDNFWithTracked(override.conditions, tracked)
	}
}
