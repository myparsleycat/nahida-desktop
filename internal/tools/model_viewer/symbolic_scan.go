package modelviewer

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/infra"
)

const (
	modelViewerRabbitFXSetTextures = "commandlistrabbitfxsettextures"
	modelViewerCutoutMapRole       = "cutout_map"
	modelViewerHighlightMapRole    = "highlight_map"
	modelViewerRampMapRole         = "ramp_map"
	modelViewerFaceSDFRole         = "face_sdf"
)

// A leading $ would make this a mod variable rather than the bound vertex shader.
var modelViewerShaderFilterGuardRE = regexp.MustCompile(`(?i)(?:^|[^$\w])vs\s*==`)

type modelViewerSymbolicAssignment struct {
	resource    string
	authored    bool
	cleared     bool
	conditions  ModelViewerDNF
	sequence    int
	textureSlot int
}

// modelViewerTextureResolution holds how a role's texture history resolves until the section assigns the role
// again: in scoped by the key of the draw conditions resolved for, and in all for every state once unscoped is set.
// all may be wrong in the states unsure selects.
type modelViewerTextureResolution struct {
	scoped   map[string][]modelViewerSymbolicAssignment
	all      []modelViewerSymbolicAssignment
	unsure   ModelViewerDNF
	unscoped bool
}

type modelViewerSymbolicBranchFrame struct {
	current      ModelViewerDNF
	previous     ModelViewerDNF
	notSeen      modelViewerDNFNegation
	seq          int
	shaderFilter bool
	drawType     bool
}

func newModelViewerSymbolicBranch(branch ModelViewerDNF) modelViewerSymbolicBranchFrame {
	return modelViewerSymbolicBranchFrame{current: branch, previous: branch, notSeen: newModelViewerDNFNegation()}
}

func (f *modelViewerSymbolicBranchFrame) next(branch ModelViewerDNF) {
	f.drawType = false
	// Negating one branch at a time keeps a long chain of frame exclusions in one group.
	// Materializing their union first would hit the alternative limit and discard later frames.
	f.notSeen.negate(f.previous)
	f.current = modelViewerDNFAnd(f.notSeen.result, branch)
	f.previous = branch
}

type modelViewerSymbolicSectionState struct {
	skipAssignments  map[string]float64
	skipConditions   ModelViewerDNF
	buffers          map[string][]modelViewerSymbolicAssignment
	resolvedBuffers  map[string][]modelViewerSymbolicAssignment
	textures         map[string][]modelViewerSymbolicAssignment
	resolvedTextures map[string]modelViewerTextureResolution
	// unsureTextures holds the roles whose history, resolved for every state, was unsure in every state. A history
	// only grows, so their later histories are resolved per draw without trying that again.
	unsureTextures        map[string]bool
	thisHistory           []modelViewerSymbolicAssignment
	face                  *genshinFaceBindings
	resolvedThis          []modelViewerSymbolicAssignment
	nonDiffuse            []string
	draws                 []modelViewerDirectDrawRecord
	explicitDraw          bool
	sharedAuto            bool
	pendingIB             ModelViewerDNF
	pendingOffsets        modelViewerOffsets
	offsets               modelViewerOffsets
	nestedSkip            ModelViewerDNF
	streamOutputChanged   ModelViewerDNF
	originalOverride      *ModelViewerDNF
	zzmiSkinTexture       ModelViewerDNF
	rabbitFXPending       bool
	rabbitFXReleased      bool
	rabbitFXCutoutPending bool
	matCaps               modelViewerMatCapBindings
	walks                 *modelViewerAssignmentWalks
}

type modelViewerSymbolicScanContext struct {
	lookup         map[string]modINISection
	variables      modelViewerConditionVariables
	expansions     int
	draws          int
	seq            int
	sectionName    string
	commandForm    string
	resourcesOnly  bool
	postPhase      bool
	postRuns       []modelViewerSymbolicPostRun
	streamCaptures *modelViewerGameStreamCaptures
	vertexCapture  *modelViewerVertexCaptureScan
	assigned       map[string]modelViewerAssignedValue
	derived        map[string]modelViewerSymbolicNumber
	matCap         bool
	efmi           bool
}

type modelViewerSymbolicPostRun struct {
	line        string
	commandForm string
	stack       []modelViewerSymbolicBranchFrame
	visiting    map[string]bool
}

// modelViewerSymbolicRootScanner scans several root sections of one INI. The section lookup and condition
// variables depend only on the sections and defaults, so they are built on the first scan and shared by the
// later ones, which only read them; defaults must not change between scans.
type modelViewerSymbolicRootScanner struct {
	sections       []modINISection
	faceShaders    map[string]genshinFaceShader
	lookup         map[string]modINISection
	variables      modelViewerConditionVariables
	streamCaptures *modelViewerGameStreamCaptures
	vertexCapture  *modelViewerVertexCaptureScan
}

func newModelViewerSymbolicRootScanner(
	sections []modINISection,
	variables modelViewerConditionVariables,
) *modelViewerSymbolicRootScanner {
	return &modelViewerSymbolicRootScanner{sections: sections, variables: variables}
}

func (s *modelViewerSymbolicRootScanner) scan(
	section modINISection,
	originalOverride *ModelViewerDNF,
) (*modelViewerSymbolicSectionState, modelViewerConditionVariables, error) {
	if s.lookup == nil {
		s.lookup = modelViewerAssignmentSectionLookup(s.sections)
		s.variables = buildModelViewerConditionVariables(s.sections, s.variables)
	}
	variables := s.variables

	// These callers inspect resource histories, so draw snapshots would be discarded.
	ctx := &modelViewerSymbolicScanContext{
		lookup: s.lookup, variables: variables, sectionName: section.Name, resourcesOnly: true,
		streamCaptures: s.streamCaptures, vertexCapture: s.vertexCapture,
	}
	state := &modelViewerSymbolicSectionState{
		buffers:          make(map[string][]modelViewerSymbolicAssignment),
		textures:         make(map[string][]modelViewerSymbolicAssignment),
		originalOverride: originalOverride,
	}
	if len(s.faceShaders) > 0 {
		state.face = &genshinFaceBindings{shaders: s.faceShaders}
	}
	visiting := map[string]bool{modelViewerNormalizeKey(section.Header + section.Name): true}
	if err := ctx.scan(section.Lines, state, nil, visiting); err != nil {
		return nil, modelViewerConditionVariables{}, err
	}
	return state, variables, nil
}

func collectModelViewerSymbolicDrawRecords(
	sections []modINISection,
	variables modelViewerConditionVariables,
	profile ModelViewerMaterialProfile,
) ([]modelViewerDirectDrawRecord, []modelViewerSymbolicAssignment, error) {
	lookup := modelViewerAssignmentSectionLookup(sections)
	ctx := &modelViewerSymbolicScanContext{
		lookup:    lookup,
		variables: buildModelViewerConditionVariables(sections, variables),
		matCap:    hasMatCapCommands(sections),
		efmi:      profile == modelViewerEFMIProfile,
	}
	var output []modelViewerDirectDrawRecord
	var fallback []modelViewerSymbolicAssignment
	seenFallback := map[string]bool{}
	walks := &modelViewerAssignmentWalks{}
	sharedAuto := make(map[string]bool)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") || !sectionHandlingSkip(section) ||
			!strings.EqualFold(modelViewerSectionValue(section, "drawindexed"), "auto") ||
			modelViewerSectionValue(section, "ib") != "" || isModelViewerPreviewSkippedOverride(section.Name) {
			continue
		}
		filtered := slices.ContainsFunc(section.Lines, func(line string) bool {
			line = strings.ToLower(strings.TrimSpace(line))
			return strings.HasPrefix(line, "if ") ||
				strings.HasPrefix(line, "match_") && !strings.HasPrefix(line, "match_priority")
		})
		if hash := sectionMatchMeta(section).hash; !filtered && hash != "" {
			sharedAuto[hash] = true
		}
	}
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		if isModelViewerPreviewSkippedOverride(section.Name) {
			continue
		}
		ctx.sectionName = section.Name
		ctx.assigned = nil
		ctx.derived = nil
		state := &modelViewerSymbolicSectionState{
			sharedAuto: modelViewerSectionValue(section, "match_first_index") != "" &&
				sharedAuto[sectionMatchMeta(section).hash],
			buffers:  make(map[string][]modelViewerSymbolicAssignment),
			textures: make(map[string][]modelViewerSymbolicAssignment),
			walks:    walks,
		}
		if err := ctx.scan(
			section.Lines,
			state,
			nil,
			map[string]bool{modelViewerNormalizeKey(section.Header + section.Name): true},
		); err != nil {
			return nil, nil, err
		}
		// A shared drawindexed=auto uses the IB left by the component after it draws its split parts.
		if !sectionHandlingSkip(section) && (!state.explicitDraw || len(state.pendingIB) > 0) {
			conditions := modelViewerDNFTrue()
			if state.explicitDraw {
				conditions = state.pendingIB
			} else if ctx.efmi {
				// The shared EFMI dispatcher can skip the original draw even without a draw in the callback.
				conditions = modelViewerDNFNot(state.nestedSkip)
			}
			records := ctx.implicitRecords(state, conditions)
			if len(records) > 0 {
				ctx.draws += len(records)
				if ctx.draws > maxModelViewerDraws {
					return nil, nil, infra.ContractError(
						fmt.Sprintf("Mod has too many draws (%d; limit %d).", ctx.draws, maxModelViewerDraws),
					)
				}
				state.draws = append(state.draws, records...)
			}
		}
		if len(state.bufferAssignments("ib")) == 0 {
			fallback = appendModelViewerFallbackVertexBuffers(
				fallback,
				seenFallback,
				state.bufferAssignments("vb0"),
			)
		}
		ctx.postPhase = true
		if len(ctx.postRuns) > 0 {
			for name, value := range state.skipAssignments {
				if _, overwritten := ctx.assigned[name]; overwritten {
					continue
				}
				ctx.assignSymbolicNumber(name, modelViewerSymbolicNumber{
					values: []modelViewerSymbolicNumericValue{{value: value, conditions: modelViewerDNFTrue()}},
				}, state.skipConditions, ctx.variables.defaults)
			}
		}
		for _, run := range ctx.postRuns {
			ctx.commandForm = run.commandForm
			if err := ctx.scan([]string{run.line}, state, run.stack, run.visiting); err != nil {
				return nil, nil, err
			}
		}
		ctx.postPhase = false
		ctx.postRuns = nil
		ctx.commandForm = ""
		state.keepRabbitFXReleasedDrawsOnGameTextures()
		output = append(output, state.draws...)
	}
	output = dropModelViewerCrossIBSourceDraws(keepModelViewerPreviewLODRecords(output))
	return dedupeModelViewerDirectDrawRecords(output), fallback, nil
}

// modelViewerNestedSectionName returns a section to scan as a nested draw
// source. `run` follows any named section. Other assignments are followed
// only when the value is a CommandList* (EFMI ALPHA-10 draw callbacks).
func modelViewerNestedSectionName(key, value string) string {
	target := strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(target), "ref ") {
		target = strings.TrimSpace(target[4:])
	}
	if strings.EqualFold(strings.TrimSpace(key), "run") {
		return target
	}
	if strings.HasPrefix(strings.ToLower(target), "commandlist") {
		return target
	}
	return ""
}

func (c *modelViewerSymbolicScanContext) scan(
	lines []string,
	state *modelViewerSymbolicSectionState,
	stack []modelViewerSymbolicBranchFrame,
	visiting map[string]bool,
) error {
	stack = append([]modelViewerSymbolicBranchFrame(nil), stack...)
	for lineIndex, raw := range lines {
		line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "if "):
			branch := c.parseCondition(strings.TrimSpace(line[3:]))
			c.seq++
			frame := newModelViewerSymbolicBranch(branch)
			frame.seq = c.seq
			frame.shaderFilter = modelViewerShaderFilterGuardRE.MatchString(line[3:])
			frame.drawType = c.efmi && strings.Contains(lower, "draw_type")
			stack = append(stack, frame)
			continue
		case strings.HasPrefix(lower, "elif ") || strings.HasPrefix(lower, "else if "):
			if len(stack) == 0 {
				continue
			}
			expression := strings.TrimSpace(line[5:])
			if strings.HasPrefix(lower, "else if ") {
				expression = strings.TrimSpace(line[8:])
			}
			c.forgetAssignments(len(stack))
			branch := c.parseCondition(expression)

			// Prune unreachable selector values before branch exclusion can exceed
			// the DNF expansion limit and widen the surviving draw conditions.
			branch = modelViewerDNFAnd(modelViewerSymbolicStackConditions(stack[:len(stack)-1]), branch)
			frame := &stack[len(stack)-1]
			frame.next(branch)
			frame.drawType = c.efmi && strings.Contains(lower, "draw_type")
			continue
		case lower == "else":
			if len(stack) > 0 {
				c.forgetAssignments(len(stack))
				stack[len(stack)-1].next(modelViewerDNFTrue())
			}
			continue
		case lower == "endif":
			if len(stack) > 0 {
				c.forgetAssignments(len(stack))
				stack = stack[:len(stack)-1]
			}
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if c.vertexCapture != nil {
			phase, target := splitModelViewerAssignmentTarget(key)
			if phase == "post" {
				continue
			}
			key = target
		} else if !c.resourcesOnly && strings.HasPrefix(lower, "pre") {
			if phase, target := splitModelViewerAssignmentTarget(key); phase == "pre" {
				switch strings.ToLower(target) {
				case "ib", "vb0", "vb1", "vb2", "vb4":
					key = target
				}
			}
		}
		conditions := modelViewerSymbolicStackConditions(stack)
		sequence := modelViewerSymbolicStackSequence(stack)
		if len(conditions) == 0 {
			continue
		}
		if !c.resourcesOnly && strings.HasPrefix(lower, "post") {
			if phase, target := splitModelViewerAssignmentTarget(
				key,
			); phase == "post" &&
				strings.EqualFold(target, "run") {
				if !c.postPhase {
					c.postRuns = append(c.postRuns, modelViewerSymbolicPostRun{
						line: line, commandForm: c.commandForm, stack: slices.Clone(stack), visiting: visiting,
					})
					continue
				}
				key = target
			}
		}
		assignmentKey := key
		if c.matCap {
			if strings.HasPrefix(strings.ToLower(key), "local ") {
				assignmentKey = strings.TrimSpace(key[6:])
			}
			c.assignMatCapParameter(state, assignmentKey, value, conditions)
		}
		c.recordAssignment(assignmentKey, value, len(stack), conditions)
		if state.face != nil && strings.EqualFold(value, "copy this") {
			state.face.copyThis(modelViewerResourceToken(key), conditions)
		}
		if strings.EqualFold(key, `$\global\offset\offset`) {
			if modelViewerDNFIsTrue(conditions) {
				state.pendingOffsets = nil
			}
			resolved, ok := c.numericExpressionValues(value, c.variables.defaults)
			if !ok {
				continue
			}
			for _, item := range resolved.values {
				when := modelViewerDNFAnd(item.conditions, conditions)
				if len(when) != 0 && math.Abs(item.value) <= math.MaxFloat32 {
					state.pendingOffsets = append(state.pendingOffsets, modelViewerOffset{when, float32(item.value)})
				}
			}
			continue
		}
		if capture := c.vertexCapture; capture != nil && capture.target != "" && strings.EqualFold(key, "vb0") {
			capture.changedVB0 = modelViewerDNFMergeExact(capture.changedVB0, conditions)
		}
		if nested := modelViewerNestedSectionName(key, value); nested != "" {
			if strings.EqualFold(nested, `CommandList\global\offset\Offset`) ||
				strings.EqualFold(nested, `CommandList\global\offset\OffsetFace`) {
				if modelViewerDNFIsTrue(conditions) {
					state.offsets = slices.Clone(state.pendingOffsets)
				} else {
					state.offsets = state.pendingOffsets.appendWithin(state.offsets, conditions)
				}
				continue
			}
			if c.matCap && strings.EqualFold(key, "run") {
				if command := matCapCommand.FindStringSubmatch(nested); command != nil {
					state.applyMatCapCommand(command[1], conditions)
					continue
				}
			}
			name := modelViewerNormalizeKey(nested)
			section, exists := c.lookup[name]
			bounded := exists && !visiting[name] && c.expansions < maxModelViewerDirectRunExpansions
			if capture := c.vertexCapture; capture != nil &&
				(!bounded || !strings.EqualFold(section.Header, "CommandList")) {
				capture.changedVB0 = modelViewerDNFMergeExact(capture.changedVB0, conditions)
			}
			if !exists && !c.resourcesOnly && strings.EqualFold(key, "run") &&
				(name == "commandlistskintexture" || name == "commandlistzzmiv1skintexture") {
				state.zzmiSkinTexture = modelViewerDNFMergeExact(state.zzmiSkinTexture, conditions)
			}
			if !exists && name == modelViewerRabbitFXSetTextures && strings.EqualFold(key, "run") {
				state.applyRabbitFXTextures(conditions)
			}
			if !bounded {
				continue
			}
			if state.face != nil && strings.EqualFold(key, "run") {
				state.face.dispatch(name, conditions)
			}
			c.expansions++
			next := cloneModelViewerVisited(visiting)
			next[name] = true
			previousForm := c.commandForm
			if strings.EqualFold(section.Header, "CommandList") {
				if match := modelViewerCommandFormRE.FindStringSubmatch(section.Name); match != nil {
					c.commandForm = match[1]
				}
			}
			if err := c.scan(section.Lines, state, stack, next); err != nil {
				return err
			}
			c.commandForm = previousForm
			c.forgetAssignments(len(stack) + 1)
			continue
		}
		switch strings.ToLower(key) {
		case "handling":
			if strings.EqualFold(value, "skip") {
				if len(visiting) > 1 {
					state.nestedSkip = modelViewerDNFOr(state.nestedSkip, conditions)
				} else if !c.postPhase && len(stack) > 0 && stack[len(stack)-1].drawType {
					// EFMI can defer the replacement draw to a post callback gated by the
					// component selected in the skip branch. Only carry unambiguous values.
					state.skipConditions = modelViewerDNFOr(state.skipConditions, conditions)
					if state.skipAssignments == nil {
						state.skipAssignments = make(map[string]float64)
						for name, assignment := range c.assigned {
							if assignment.depth == len(stack) {
								state.skipAssignments[name] = assignment.value
							}
						}
					} else {
						maps.DeleteFunc(
							state.skipAssignments,
							func(name string, value float64) bool {
								current, ok := c.assigned[name]
								return !ok || current.depth != len(stack) || current.value != value
							},
						)
					}
				}
				if state.originalOverride != nil {
					*state.originalOverride = modelViewerDNFOr(*state.originalOverride, conditions)
				}
			}
		case "vb0":
			c.copyBuffer(state, key, value, conditions, sequence)
		case "so0", "pre so0":
			if c.streamCaptures != nil {
				state.streamOutputChanged = modelViewerDNFMergeExact(state.streamOutputChanged, conditions)
			}
		case "draw":
			if c.streamCaptures != nil {
				c.streamCaptures.collect(lines, lineIndex, value, state, conditions)
			}
		case "ib", "vb1", "vb2", "vb4":
			resource := modelViewerTrimResourcePrefix(value)
			cleared := strings.EqualFold(value, "null")
			if state.originalOverride != nil && strings.EqualFold(key, "ib") && resource != "" {
				*state.originalOverride = modelViewerDNFOr(*state.originalOverride, conditions)
			}
			if resource != "" && (!cleared ||
				(c.vertexCapture != nil || !c.resourcesOnly) && strings.EqualFold(key, "ib")) {
				if state.sharedAuto && strings.EqualFold(key, "ib") && !cleared {
					state.pendingIB = modelViewerDNFMergeExact(state.pendingIB, conditions)
				}
				state.buffers[strings.ToLower(key)] = append(
					state.buffers[strings.ToLower(key)],
					modelViewerSymbolicAssignment{
						resource: resource, cleared: cleared, conditions: cloneModelViewerDNF(conditions),
						sequence: sequence,
					},
				)
				delete(state.resolvedBuffers, strings.ToLower(key))
			}
		case "drawindexed", "drawindexedinstanced":
			draw, ok := parseModelViewerDrawIndexed(key, value, c.variables.defaults, c.assigned)
			if !ok {
				continue
			}
			state.explicitDraw = true
			if len(state.pendingIB) > 0 {
				if remaining, exact := excludeModelViewerConditions(state.pendingIB, conditions); exact {
					state.pendingIB = remaining
				} else {
					state.pendingIB = nil
				}
			}
			state.rabbitFXCutoutPending = false
			c.draws++
			if c.draws > maxModelViewerDraws {
				return infra.ContractError(
					fmt.Sprintf("Mod has too many draws (%d; limit %d).", c.draws, maxModelViewerDraws),
				)
			}
			if !c.resourcesOnly {
				state.draws = append(state.draws, c.snapshotRecords(state, draw, draw.Auto, conditions, stack)...)
			}
		case `resource\rabbitfx\fxmap`:
			state.assignRabbitFXMap(value, conditions, sequence)
		default:
			if capture := c.vertexCapture; capture != nil && capture.target != "" &&
				modelViewerNormalizeKey(modelViewerResourceToken(key)) == capture.target &&
				modelViewerVB0CaptureRE.MatchString(value) {
				if inherited, exact := excludeModelViewerConditions(conditions, capture.changedVB0); exact {
					capture.conditions = inherited
				}
			}
			if strings.HasPrefix(strings.ToLower(key), "resource") || modelViewerUAVSlotRE.MatchString(key) {
				c.copyBuffer(state, key, value, conditions, sequence)
			}
			if modelViewerUndefinedLocalSlotResource(key, value, c.lookup) {
				continue
			}
			resource := modelViewerTrimTextureValue(value)
			if resource == "" {
				continue
			}
			if modelViewerNormalizeKey(key) == "this" {
				if state.face != nil {
					state.face.bind(resource, conditions)
				}
				state.resolvedThis = nil
				state.thisHistory = append(
					state.thisHistory,
					modelViewerSymbolicAssignment{
						resource:   resource,
						conditions: cloneModelViewerDNF(conditions),
						sequence:   sequence,
					},
				)
				state.thisHistory = append(
					state.thisHistory,
					state.resourceAliases(resource, false, conditions, sequence)...)
			}
			if isNonDiffusePsSlot(key, resource) {
				state.nonDiffuse = appendUniqueModelViewer(state.nonDiffuse, resource)
			}
			role, textureResource, authored, texture := modelViewerTextureAssignment(key, value, c.sectionName)
			if slot, ok := modelViewerPsSlotNumber(key); c.matCap && ok {
				if effect := matCapSlotRole(slot, c.efmi); effect != "" {
					role, textureResource, authored, texture = effect, resource, true, true
					if strings.EqualFold(resource, "null") {
						textureResource = ""
					}
				}
			}
			if !texture {
				// An unnamed resource at ps-tN keeps its slot as a role; only
				// attachSlotBoundDiffuse may turn it into a texture role.
				if slot, ok := modelViewerPsSlotNumber(key); ok && slot != 0 {
					role, textureResource, texture = modelViewerSlotTextureRole(slot), resource, true
				}
			}
			if texture {
				slot, psSlot := modelViewerPsSlotNumber(key)
				if !psSlot || c.matCap && matCapSlotRole(slot, c.efmi) != "" {
					slot = -1
				}
				state.rabbitFXPending = state.rabbitFXPending ||
					strings.HasPrefix(modelViewerNormalizeKey(key), "resourcerabbitfx")
				delete(state.resolvedTextures, role)
				state.textures[role] = append(
					state.textures[role],
					modelViewerSymbolicAssignment{
						resource:    textureResource,
						authored:    authored,
						conditions:  cloneModelViewerDNF(conditions),
						sequence:    sequence,
						textureSlot: slot,
					},
				)
				for _, alias := range state.resourceAliases(textureResource, authored, conditions, sequence) {
					alias.textureSlot = slot
					state.textures[role] = append(state.textures[role], alias)
				}
			}
		}
	}
	return nil
}

// resourceAliases follows a resource the flow assigned before binding it, as in
// ResourceD = ResourceBody before ps-t3 = ResourceD. The binding then shows the
// assigned source, which wins over the bound resource and its own file
// wherever the assignment ran, as a copy over a file-backed texture replaces
// its contents.
func (s *modelViewerSymbolicSectionState) resourceAliases(
	resource string,
	authored bool,
	conditions ModelViewerDNF,
	sequence int,
) []modelViewerSymbolicAssignment {
	var output []modelViewerSymbolicAssignment
	for _, alias := range s.bufferAssignments("resource" + strings.ToLower(resource)) {
		aliasConditions := modelViewerDNFAnd(conditions, alias.conditions)
		if alias.resource == "" || alias.cleared || len(aliasConditions) == 0 {
			continue
		}
		output = append(output, modelViewerSymbolicAssignment{
			resource:   alias.resource,
			authored:   authored,
			conditions: aliasConditions,
			sequence:   sequence,
		})
	}
	return output
}

// applyRabbitFXTextures models SetTextures consuming the resources set before it.
// Run with none set, as when a selector value has no branch in the mod's texture
// CommandList, it leaves the next draws on the game's textures, so the atlas of the
// previous draw must not carry over. An assignment without a resource marks that.
// A cutout mask matches one atlas's layout, so SetTextures also ends the mask of
// earlier draws, whichever textures it binds.
func (s *modelViewerSymbolicSectionState) applyRabbitFXTextures(conditions ModelViewerDNF) {
	if !s.rabbitFXCutoutPending && len(s.textures[modelViewerCutoutMapRole]) > 0 {
		s.appendTexture(modelViewerCutoutMapRole, modelViewerSymbolicAssignment{
			conditions: cloneModelViewerDNF(conditions),
		})
	}
	s.rabbitFXCutoutPending = false
	if s.rabbitFXPending {
		s.rabbitFXPending = false
		return
	}
	for role := range s.textures {
		if _, slot := modelViewerSlotTextureNumber(role); slot || role == modelViewerCutoutMapRole {
			continue
		}
		s.appendTexture(role, modelViewerSymbolicAssignment{conditions: cloneModelViewerDNF(conditions)})
		s.rabbitFXReleased = true
	}
}

// assignRabbitFXMap records FXMap only when it names a cutout mask, because other
// mods use it for other effects. Any other value still replaces an earlier mask.
func (s *modelViewerSymbolicSectionState) assignRabbitFXMap(value string, conditions ModelViewerDNF, sequence int) {
	resource := modelViewerTrimTextureValue(value)
	if !strings.Contains(strings.ToLower(resource), "cutout") {
		resource = ""
	}
	s.appendTexture(modelViewerCutoutMapRole, modelViewerSymbolicAssignment{
		resource:   resource,
		conditions: cloneModelViewerDNF(conditions),
		sequence:   sequence,
	})
	s.rabbitFXCutoutPending = true
}

func (s *modelViewerSymbolicSectionState) appendTexture(role string, assignment modelViewerSymbolicAssignment) {
	delete(s.resolvedTextures, role)
	s.textures[role] = append(s.textures[role], assignment)
}

// keepRabbitFXReleasedDrawsOnGameTextures stops dump recovery from giving a released
// draw an atlas the section binds for other draws, which its UVs do not fit.
func (s *modelViewerSymbolicSectionState) keepRabbitFXReleasedDrawsOnGameTextures() {
	if !s.rabbitFXReleased {
		return
	}
	var bound []string
	for _, history := range s.textures {
		for _, assignment := range history {
			if assignment.resource != "" {
				bound = appendUniqueModelViewer(bound, assignment.resource)
			}
		}
	}
	for index := range s.draws {
		draw := &s.draws[index]
		if !slices.ContainsFunc(draw.textureHistory, func(assignment modelViewerDirectTextureAssignment) bool {
			return assignment.role == "diffuse"
		}) {
			draw.otherState = lo.Union(draw.otherState, bound)
		}
	}
}

func (c *modelViewerSymbolicScanContext) parseCondition(expression string) ModelViewerDNF {
	tokens := tokenizeModelViewerDNF(expression)
	if c.streamCaptures != nil {
		foldModelViewerStreamDrawType(tokens)
	}
	parser := &modelViewerDNFParser{
		tokens:   tokens,
		aliases:  c.variables.aliases,
		domains:  c.variables.domains,
		assigned: c.assigned,
		derived:  c.derived,
	}
	return parser.parseOr()
}

func (c *modelViewerSymbolicScanContext) recordAssignment(key, value string, depth int, conditions ModelViewerDNF) {
	match := modelViewerDNFBareRE.FindStringSubmatch(key)
	if match == nil {
		return
	}
	variable := modelViewerNormalizeKey(match[1])
	literal, err := strconv.ParseFloat(value, 64)
	_, derived := c.derived[variable]
	if err != nil || derived {
		c.recordDerivedAssignment(variable, value, conditions)
	}
	if err != nil {
		delete(c.assigned, variable)
		return
	}
	if c.assigned == nil {
		c.assigned = make(map[string]modelViewerAssignedValue)
	}
	c.assigned[variable] = modelViewerAssignedValue{value: literal, depth: depth}
}

func (c *modelViewerSymbolicScanContext) forgetAssignments(depth int) {
	maps.DeleteFunc(c.assigned, func(_ string, assigned modelViewerAssignedValue) bool {
		return assigned.depth >= depth
	})
}

// Copies through a compute UAV keep the input's bind-pose vertex addresses.
// An empty resource represents the inherited vertex buffer, which the draw's
// component overrides resolve after scanning; it must not become a file name.
func (c *modelViewerSymbolicScanContext) copyBuffer(
	s *modelViewerSymbolicSectionState,
	key, value string,
	conditions ModelViewerDNF,
	sequence int,
) {
	key = strings.ToLower(key)
	value = strings.TrimSpace(value)
	for _, prefix := range []string{"copy ", "ref "} {
		if strings.HasPrefix(strings.ToLower(value), prefix) {
			value = strings.TrimSpace(value[len(prefix):])
			break
		}
	}
	source := strings.ToLower(value)
	if source == "" {
		return
	}
	if source == "null" {
		if key == "vb0" && c.streamCaptures == nil && c.vertexCapture == nil && c.resourcesOnly {
			return
		}
		s.buffers[key] = append(s.buffers[key], modelViewerSymbolicAssignment{
			// Geometry bindings distinguish a cleared slot from an inherited slot by the null token.
			resource: "null", cleared: true, conditions: cloneModelViewerDNF(conditions), sequence: sequence,
		})
		delete(s.resolvedBuffers, key)
		return
	}
	assignments := s.bufferAssignments(source)
	if len(assignments) == 0 {
		resource := modelViewerResourceToken(value)
		if key == "vb0" && source != "vb0" {
			resource = modelViewerTrimResourcePrefix(value)
		}
		if source != "vb0" && resource == "" {
			return
		}
		assignments = []modelViewerSymbolicAssignment{{resource: resource, conditions: modelViewerDNFTrue()}}
	}
	for _, assignment := range assignments {
		assignment.conditions = modelViewerDNFAnd(conditions, assignment.conditions)
		assignment.sequence = sequence
		if len(assignment.conditions) > 0 {
			s.buffers[key] = append(s.buffers[key], assignment)
		}
	}
	delete(s.resolvedBuffers, key)
}

type modelViewerOffset struct {
	Conditions ModelViewerDNF `json:"conditions"`
	OffsetY    float32        `json:"offsetY,omitempty"`
}

type modelViewerOffsets []modelViewerOffset

func (offsets modelViewerOffsets) appendWithin(out modelViewerOffsets, scope ModelViewerDNF) modelViewerOffsets {
	for _, item := range offsets {
		item.Conditions = modelViewerDNFAnd(item.Conditions, scope)
		if len(item.Conditions) != 0 {
			out = append(out, item)
		}
	}
	return out
}

func (offsets modelViewerOffsets) forDraw(scope ModelViewerDNF) (float32, modelViewerOffsets) {
	for i, item := range slices.Backward(offsets) {
		if modelViewerDNFGroupsCover(item.Conditions, scope) {
			return item.OffsetY, offsets[i+1:].appendWithin(nil, scope)
		}
	}
	return 0, offsets.appendWithin(nil, scope)
}

func (c *modelViewerSymbolicScanContext) snapshotRecords(
	state *modelViewerSymbolicSectionState,
	draw modelViewerDrawInstruction,
	auto bool,
	drawConditions ModelViewerDNF,
	stack []modelViewerSymbolicBranchFrame,
) []modelViewerDirectDrawRecord {
	states := []modelViewerSymbolicBufferVariant{{conditions: cloneModelViewerDNF(drawConditions)}}
	for _, slot := range []string{"ib", "vb0", "vb1", "vb2"} {
		states = bindModelViewerBufferVariants(states, slot, state.bufferAssignments(slot), modelViewerDNFAnd)
	}
	var textures, slotTextures []modelViewerDirectTextureAssignment
	for _, assignment := range modelViewerSymbolicTextureHistory(state, drawConditions) {
		if _, ok := modelViewerSlotTextureNumber(assignment.role); ok {
			slotTextures = append(slotTextures, assignment)
		} else {
			textures = append(textures, assignment)
		}
	}
	var matCapParameters []modelViewerMatCapParameter
	if c.matCap && slices.ContainsFunc(textures, func(assignment modelViewerDirectTextureAssignment) bool {
		return strings.HasPrefix(assignment.role, "matcap")
	}) {
		matCapParameters = state.matCapParametersAt(drawConditions)
	}
	// Sorted role names put slot 10 before slot 2.
	sort.SliceStable(slotTextures, func(i, j int) bool {
		left, _ := modelViewerSlotTextureNumber(slotTextures[i].role)
		right, _ := modelViewerSlotTextureNumber(slotTextures[j].role)
		return left < right
	})
	if state.resolvedThis == nil && len(state.thisHistory) != 0 {
		state.resolvedThis, _ = state.walks.effective(state.thisHistory, modelViewerDNFTrue())
	}
	thisFiles := modelViewerSymbolicResolvedResourceFiles(state.resolvedThis, drawConditions)
	shaderFiltered := slices.ContainsFunc(stack, func(frame modelViewerSymbolicBranchFrame) bool {
		return frame.shaderFilter
	})
	var blendBuffers []string
	for _, assignment := range state.bufferAssignments("vb4") {
		if len(modelViewerDNFAnd(drawConditions, assignment.conditions)) > 0 {
			blendBuffers = append(blendBuffers, assignment.resource)
		}
	}
	records := make([]modelViewerDirectDrawRecord, 0, len(states))
	for _, variant := range states {
		recordDraw := draw
		recordDraw.IBResourceName = variant.state.ib
		offsetY, offsetVariants := state.offsets.forDraw(variant.conditions)
		records = append(records, modelViewerDirectDrawRecord{
			sectionName:      c.sectionName,
			commandForm:      c.commandForm,
			state:            variant.state,
			blendBuffers:     blendBuffers,
			textureHistory:   append([]modelViewerDirectTextureAssignment(nil), textures...),
			matCapParameters: matCapParameters,
			slotTextures:     append([]modelViewerDirectTextureAssignment(nil), slotTextures...),
			nonDiffuse:       append([]string(nil), state.nonDiffuse...),
			otherState:       modelViewerSymbolicOtherStateTextures(state, drawConditions),
			thisFiles:        thisFiles,
			conditions:       cloneModelViewerDNF(variant.conditions),
			offsetY:          offsetY,
			offsetVariants:   offsetVariants,
			draw:             recordDraw,
			auto:             auto,
			shaderFiltered:   shaderFiltered,
			zzmiSkinTexture:  modelViewerDNFGroupsCover(state.zzmiSkinTexture, variant.conditions),
			foreignIB: len(state.buffers["ib"]) > 0 &&
				modelViewerNormalizeKey(variant.state.ib) !=
					modelViewerNormalizeKey(state.buffers["ib"][0].resource),
		})
	}
	return records
}

// dropModelViewerCrossIBSourceDraws resolves cross-IB mods, which draw one mesh
// from two overrides behind different `vs ==` guards. The section owning the
// buffers only records bones in its pass; the section that rebinds them to a
// foreign IB draws with the textures the mesh is authored for. The viewer ignores
// those guards, so keeping both would let INI order pick the texture.
func dropModelViewerCrossIBSourceDraws(records []modelViewerDirectDrawRecord) []modelViewerDirectDrawRecord {
	drawKey := func(record modelViewerDirectDrawRecord) string {
		return strings.Join([]string{
			modelViewerNormalizeKey(record.state.ib),
			modelViewerNormalizeKey(record.state.vb0),
			modelViewerNormalizeKey(record.state.vb1),
			fmt.Sprint(record.draw.StartIndex, record.draw.IndexCount, record.draw.BaseVertex),
		}, "|")
	}
	targets := make(map[string][]modelViewerDirectDrawRecord)
	for _, record := range records {
		if record.shaderFiltered && record.foreignIB {
			targets[drawKey(record)] = append(targets[drawKey(record)], record)
		}
	}
	if len(targets) == 0 {
		return records
	}
	return slices.DeleteFunc(slices.Clone(records), func(record modelViewerDirectDrawRecord) bool {
		if !record.shaderFiltered || record.foreignIB {
			return false
		}
		return slices.ContainsFunc(targets[drawKey(record)], func(target modelViewerDirectDrawRecord) bool {
			if target.sectionName == record.sectionName {
				return false
			}
			// modelViewerDNFCovers accepts a match on any one group, but a source
			// group the target misses would leave the mesh undrawn in that state.
			for _, group := range record.conditions {
				if !modelViewerDNFCovers(ModelViewerDNF{group}, target.conditions) {
					return false
				}
			}
			return true
		})
	})
}

type modelViewerSymbolicBufferVariant struct {
	state      modelViewerDirectBufferState
	conditions ModelViewerDNF
}

func bindModelViewerBufferVariants(
	variants []modelViewerSymbolicBufferVariant,
	slot string,
	assignments []modelViewerSymbolicAssignment,
	conjoin func(ModelViewerDNF, ModelViewerDNF) ModelViewerDNF,
) []modelViewerSymbolicBufferVariant {
	if len(assignments) == 0 {
		return variants
	}
	var next []modelViewerSymbolicBufferVariant
	for _, variant := range variants {
		for _, assignment := range assignments {
			if assignment.cleared && (slot == "ib" || slot == "vb0") {
				continue
			}
			conditions := conjoin(variant.conditions, assignment.conditions)
			if len(conditions) == 0 {
				continue
			}
			bound := variant
			bound.conditions = conditions
			// An empty resource keeps the slot in states with no applicable override.
			if assignment.resource != "" {
				switch slot {
				case "ib":
					bound.state.ib = assignment.resource
				case "vb0":
					bound.state.vb0 = assignment.resource
				case "vb1":
					bound.state.vb1 = assignment.resource
				case "vb2":
					bound.state.vb2 = assignment.resource
				}
			}
			next = append(next, bound)
		}
	}
	return next
}

func (c *modelViewerSymbolicScanContext) implicitRecords(
	state *modelViewerSymbolicSectionState,
	conditions ModelViewerDNF,
) []modelViewerDirectDrawRecord {
	if len(state.buffers["ib"]) == 0 {
		return nil
	}
	records := c.snapshotRecords(state, modelViewerDrawInstruction{}, true, conditions, nil)
	for index := range records {
		records[index].implicit = true
		if state.explicitDraw {
			records[index].foreignIB = false
		}
	}
	return records
}

func appendModelViewerFallbackVertexBuffers(
	fallback []modelViewerSymbolicAssignment,
	seen map[string]bool,
	assignments []modelViewerSymbolicAssignment,
) []modelViewerSymbolicAssignment {
	for _, assignment := range assignments {
		if assignment.resource == "" || assignment.cleared {
			continue
		}
		key := modelViewerNormalizeKey(assignment.resource) + "|" + modelViewerSymbolicDNFKey(assignment.conditions)
		if seen[key] {
			continue
		}
		seen[key] = true
		fallback = append(fallback, assignment)
	}
	return fallback
}

func applyModelViewerFallbackVertexBuffers(
	state modelViewerDirectBufferState,
	conditions ModelViewerDNF,
	fallback []modelViewerSymbolicAssignment,
	conjoin func(ModelViewerDNF, ModelViewerDNF) ModelViewerDNF,
) []modelViewerSymbolicBufferVariant {
	base := modelViewerSymbolicBufferVariant{state: state, conditions: conditions}
	if state.vb0 != "" || state.ib == "" || len(fallback) == 0 {
		return []modelViewerSymbolicBufferVariant{base}
	}
	var hits []modelViewerSymbolicAssignment
	for _, assignment := range fallback {
		if modelViewerDNFIsTrue(assignment.conditions) || modelViewerDNFIntersects(conditions, assignment.conditions) {
			hits = append(hits, assignment)
		}
	}
	hits = preferModelViewerFallbackVertexBuffers(hits, state.ib)
	if len(hits) == 0 {
		return []modelViewerSymbolicBufferVariant{base}
	}
	if resource := uniqueModelViewerFallbackResource(hits); resource != "" {
		base.state.vb0 = resource
		return []modelViewerSymbolicBufferVariant{base}
	}
	var expanded []modelViewerSymbolicBufferVariant
	for _, hit := range hits {
		nextConditions := conjoin(conditions, hit.conditions)
		if len(nextConditions) == 0 {
			continue
		}
		next := state
		next.vb0 = hit.resource
		expanded = append(expanded, modelViewerSymbolicBufferVariant{state: next, conditions: nextConditions})
	}
	if len(expanded) == 0 {
		return []modelViewerSymbolicBufferVariant{base}
	}
	return expanded
}

func preferModelViewerFallbackVertexBuffers(
	hits []modelViewerSymbolicAssignment,
	ibName string,
) []modelViewerSymbolicAssignment {
	if len(hits) <= 1 {
		return hits
	}
	var matched []modelViewerSymbolicAssignment
	for _, hit := range hits {
		if modelViewerKeyMatches(hit.resource, ibName, false) {
			matched = append(matched, hit)
		}
	}
	if len(matched) > 0 {
		hits = matched
	}
	if len(hits) <= 1 {
		return hits
	}
	suffix, ok := modelViewerNumericSuffix(ibName)
	if !ok {
		return hits
	}
	var sameSuffix []modelViewerSymbolicAssignment
	for _, hit := range hits {
		if value, has := modelViewerNumericSuffix(hit.resource); has && value == suffix {
			sameSuffix = append(sameSuffix, hit)
		}
	}
	if len(sameSuffix) > 0 {
		return sameSuffix
	}
	return hits
}

func uniqueModelViewerFallbackResource(hits []modelViewerSymbolicAssignment) string {
	if len(hits) == 0 {
		return ""
	}
	resource := hits[0].resource
	for _, hit := range hits[1:] {
		if modelViewerNormalizeKey(hit.resource) != modelViewerNormalizeKey(resource) {
			return ""
		}
	}
	return resource
}

func (s *modelViewerSymbolicSectionState) bufferAssignments(slot string) []modelViewerSymbolicAssignment {
	if assignments, cached := s.resolvedBuffers[slot]; cached {
		return assignments
	}
	if len(s.buffers[slot]) == 0 {
		return nil
	}
	if s.resolvedBuffers == nil {
		s.resolvedBuffers = make(map[string][]modelViewerSymbolicAssignment)
	}
	assignments, _ := s.walks.effective(s.buffers[slot], modelViewerDNFTrue())
	s.resolvedBuffers[slot] = assignments
	return assignments
}

func effectiveModelViewerSymbolicAssignments(input []modelViewerSymbolicAssignment) []modelViewerSymbolicAssignment {
	assignments, _ := effectiveModelViewerSymbolicAssignmentsWithin(input, modelViewerDNFTrue())
	return assignments
}

// effectiveModelViewerSymbolicAssignmentsWithin resolves input for the states scope selects; the conditions it
// returns hold only inside scope. Once later assignments cover scope, every earlier one is hidden there, so a draw
// that rebinds its textures right before it does not resolve the whole history of the section. unsure selects the
// states where the result may be wrong because an expression passed maxModelViewerDNFGroups.
func effectiveModelViewerSymbolicAssignmentsWithin(
	input []modelViewerSymbolicAssignment,
	scope ModelViewerDNF,
) (assignments []modelViewerSymbolicAssignment, unsure ModelViewerDNF) {
	var walks *modelViewerAssignmentWalks
	return walks.effective(input, scope)
}

// modelViewerAssignmentWalks keeps the conditions effectiveModelViewerSymbolicAssignmentsWithin resolved, which
// depend only on scope and the conditions of the assignments, not on their resources. The texture roles of one draw,
// such as a diffuse map with its normal and light maps, are usually assigned together, so their histories share
// their conditions and each role would otherwise repeat the same walk. A nil cache resolves without keeping walks.
type modelViewerAssignmentWalks struct {
	entries []modelViewerAssignmentWalk
	next    int
	// negations holds the negated coverage of earlier walks by its key. Draws with different conditions that read
	// the same history meet the same coverage, and its negation dominates a walk.
	negations map[string]modelViewerNegation
}

type modelViewerNegation struct {
	dnf   ModelViewerDNF
	exact bool
}

const (
	maxModelViewerAssignmentWalks = 16
	maxModelViewerNegations       = 4096
)

// modelViewerAssignmentWalk holds, newest assignment first, the conditions of the assignments the walk read and the
// conditions each one resolved to. A walk that stopped because later assignments covered scope applies to every
// history ending in the same conditions; an exhausted one only to histories of its length.
type modelViewerAssignmentWalk struct {
	scope     ModelViewerDNF
	read      []ModelViewerDNF
	resolved  []ModelViewerDNF
	exhausted bool
	unsure    ModelViewerDNF
}

func (w *modelViewerAssignmentWalks) effective(
	input []modelViewerSymbolicAssignment,
	scope ModelViewerDNF,
) (assignments []modelViewerSymbolicAssignment, unsure ModelViewerDNF) {
	if len(input) == 0 {
		return nil, modelViewerDNFFalse()
	}
	walk := w.find(input, scope)
	if walk == nil {
		computed := w.walk(input, scope)
		w.add(computed)
		walk = &computed
	}

	type assignmentKey struct {
		sequence   int
		resource   string
		conditions string
	}
	output := make([]modelViewerSymbolicAssignment, 0, len(input))
	seen := make(map[assignmentKey]bool)
	for offset, conditions := range walk.resolved {
		if len(conditions) == 0 {
			continue
		}
		assignment := input[len(input)-1-offset]
		key := assignmentKey{assignment.sequence, assignment.resource, modelViewerDNFIdentity(conditions)}
		if seen[key] {
			continue
		}
		seen[key] = true
		assignment.conditions = copyModelViewerDNFExact(conditions)
		output = append(output, assignment)
	}
	for left, right := 0, len(output)-1; left < right; left, right = left+1, right-1 {
		output[left], output[right] = output[right], output[left]
	}
	return output, copyModelViewerDNFExact(walk.unsure)
}

func (w *modelViewerAssignmentWalks) find(
	input []modelViewerSymbolicAssignment,
	scope ModelViewerDNF,
) *modelViewerAssignmentWalk {
	if w == nil {
		return nil
	}
	for index := range w.entries {
		walk := &w.entries[index]
		if len(walk.read) > len(input) || walk.exhausted && len(walk.read) != len(input) ||
			!equalModelViewerDNF(walk.scope, scope) {
			continue
		}
		matched := true
		for offset, conditions := range walk.read {
			if !equalModelViewerDNF(conditions, input[len(input)-1-offset].conditions) {
				matched = false
				break
			}
		}
		if matched {
			return walk
		}
	}
	return nil
}

func (w *modelViewerAssignmentWalks) add(walk modelViewerAssignmentWalk) {
	if w == nil {
		return
	}
	if len(w.entries) < maxModelViewerAssignmentWalks {
		w.entries = append(w.entries, walk)
		return
	}
	w.entries[w.next] = walk
	w.next = (w.next + 1) % maxModelViewerAssignmentWalks
}

func (w *modelViewerAssignmentWalks) walk(
	input []modelViewerSymbolicAssignment,
	scope ModelViewerDNF,
) modelViewerAssignmentWalk {
	walk := modelViewerAssignmentWalk{scope: cloneModelViewerDNF(scope)}
	unsure := modelViewerDNFFalse()
	covered := modelViewerDNFFalse()
	index := len(input) - 1
	for ; index >= 0 && !modelViewerDNFGroupsCover(covered, scope); index-- {
		assignment := input[index]
		walk.read = append(walk.read, cloneModelViewerDNF(assignment.conditions))
		// Groups that share no state with scope neither show in the result nor hide anything in it.
		// Dropping them keeps coverage small; conjoining with scope instead would add groups and
		// clauses for the negation below to expand.
		inScope := slices.DeleteFunc(
			cloneModelViewerDNF(assignment.conditions),
			func(group []ModelViewerDNFClause) bool {
				return !modelViewerDNFIntersects(ModelViewerDNF{group}, scope)
			},
		)
		if len(inScope) == 0 {
			walk.resolved = append(walk.resolved, nil)
			continue
		}
		// A covered group that shares no state with the assignment cannot hide it, and negating it
		// would only bring the expansion limit closer.
		hiding := slices.DeleteFunc(slices.Clone(covered), func(group []ModelViewerDNFClause) bool {
			return !modelViewerDNFIntersects(ModelViewerDNF{group}, inScope)
		})
		// A disjoint assignment adds one existing group without expanding an expression.
		// Widening a list of frame bindings to True here would hide all earlier frames.
		if len(inScope) == 1 && len(hiding) == 0 {
			covered = append(covered, inScope[0])
			walk.resolved = append(walk.resolved, inScope)
			continue
		}
		visible, negationExact := w.negate(hiding)
		conditions := modelViewerDNFAnd(inScope, visible)
		merged := modelViewerDNFOr(covered, inScope)
		// And and Or give True when their result would pass the expansion limit.
		andOverflowed := modelViewerDNFIsTrue(conditions) &&
			(!modelViewerDNFIsTrue(inScope) || !modelViewerDNFIsTrue(visible))
		orOverflowed := modelViewerDNFIsTrue(merged) &&
			!modelViewerDNFIsTrue(covered) && !modelViewerDNFIsTrue(inScope)
		switch {
		case andOverflowed || orOverflowed:
			// The assignment then shows in every state, or the coverage hides every earlier assignment.
			unsure = modelViewerDNFTrue()
		case !negationExact:
			// The assignment may show where later ones hide it.
			unsure = modelViewerDNFOr(unsure, hiding)
		}
		// Without absorption the coverage of a long branch chain outgrows what
		// negation can expand, and an overflowing negation keeps every earlier
		// assignment alive.
		covered = absorbModelViewerDNF(merged)
		walk.resolved = append(walk.resolved, conditions)
	}
	walk.exhausted = index < 0 && !modelViewerDNFGroupsCover(covered, scope)
	walk.unsure = unsure
	return walk
}

// negate returns modelViewerDNFNotExact of dnf. The negation it keeps is shared between walks, which only conjoin
// it into new expressions.
func (w *modelViewerAssignmentWalks) negate(dnf ModelViewerDNF) (ModelViewerDNF, bool) {
	if w == nil {
		return modelViewerDNFNotExact(dnf)
	}
	var key strings.Builder
	for _, group := range dnf {
		for _, clause := range group {
			key.WriteString(clause.Var)
			key.WriteByte(0)
			key.WriteString(clause.Value)
			key.WriteByte(0)
			if clause.Negate {
				key.WriteByte('!')
			}
			key.WriteByte(1)
		}
		key.WriteByte(2)
	}
	if negation, ok := w.negations[key.String()]; ok {
		return negation.dnf, negation.exact
	}
	result, exact := modelViewerDNFNotExact(dnf)
	if w.negations == nil {
		w.negations = make(map[string]modelViewerNegation)
	}
	if len(w.negations) < maxModelViewerNegations {
		w.negations[key.String()] = modelViewerNegation{dnf: result, exact: exact}
	}
	return result, exact
}

func equalModelViewerDNF(left, right ModelViewerDNF) bool {
	return slices.EqualFunc(left, right, slices.Equal[[]ModelViewerDNFClause])
}

// copyModelViewerDNFExact copies dnf without turning empty groups into nil ones, which serialize differently.
func copyModelViewerDNFExact(dnf ModelViewerDNF) ModelViewerDNF {
	if dnf == nil {
		return nil
	}
	output := make(ModelViewerDNF, len(dnf))
	for index, group := range dnf {
		if group != nil {
			output[index] = append(make([]ModelViewerDNFClause, 0, len(group)), group...)
		}
	}
	return output
}

func modelViewerSymbolicTextureHistory(
	state *modelViewerSymbolicSectionState,
	drawConditions ModelViewerDNF,
) []modelViewerDirectTextureAssignment {
	var output []modelViewerDirectTextureAssignment
	scope := modelViewerDNFIdentity(drawConditions)
	// Record dedupe compares texture lists in order, so roles must not follow map order.
	for _, role := range slices.Sorted(maps.Keys(state.textures)) {
		for _, assignment := range state.textureResolution(role, state.textures[role], scope, drawConditions) {
			conditions := modelViewerDNFAnd(drawConditions, assignment.conditions)
			if len(conditions) == 0 || assignment.resource == "" {
				continue
			}
			output = append(
				output,
				modelViewerDirectTextureAssignment{
					role:        role,
					resource:    assignment.resource,
					textureSlot: assignment.textureSlot,
					authored:    assignment.authored,
					conditions:  conditions,
				},
			)
		}
	}
	return output
}

// textureResolution resolves the history of role for a draw whose conditions have the key scope. The first draw
// after the role changes resolves only its own states, which stops early when it rebinds its textures right before
// the draw. A draw with other conditions resolves every state once, and later draws reuse that unless they select a
// state where it may be wrong; those draws resolve their own states. Draws with the same conditions always get the
// same resolution, so that identical draws still merge.
func (s *modelViewerSymbolicSectionState) textureResolution(
	role string,
	history []modelViewerSymbolicAssignment,
	scope string,
	drawConditions ModelViewerDNF,
) []modelViewerSymbolicAssignment {
	resolution := s.resolvedTextures[role]
	if assignments, ok := resolution.scoped[scope]; ok {
		return assignments
	}
	if s.resolvedTextures == nil {
		s.resolvedTextures = make(map[string]modelViewerTextureResolution)
	}

	if len(resolution.scoped) > 0 && !resolution.unscoped && !s.unsureTextures[role] {
		resolution.all, resolution.unsure = resolveModelViewerTextureRole(role, history, modelViewerDNFTrue(), s.walks)
		resolution.unscoped = true
		s.resolvedTextures[role] = resolution
		if modelViewerDNFIsTrue(resolution.unsure) {
			if s.unsureTextures == nil {
				s.unsureTextures = make(map[string]bool)
			}
			s.unsureTextures[role] = true
		}
	}
	if resolution.unscoped && !modelViewerDNFIntersects(drawConditions, resolution.unsure) {
		return resolution.all
	}

	assignments, _ := resolveModelViewerTextureRole(role, history, drawConditions, s.walks)
	if resolution.scoped == nil {
		resolution.scoped = make(map[string][]modelViewerSymbolicAssignment)
	}
	resolution.scoped[scope] = assignments
	s.resolvedTextures[role] = resolution
	return assignments
}

func resolveModelViewerTextureRole(
	role string,
	history []modelViewerSymbolicAssignment,
	scope ModelViewerDNF,
	walks *modelViewerAssignmentWalks,
) (assignments []modelViewerSymbolicAssignment, unsure ModelViewerDNF) {
	if role == "diffuse" {
		return effectiveModelViewerDiffuseAssignments(history, scope, walks)
	}
	return walks.effective(history, scope)
}

func effectiveModelViewerDiffuseAssignments(
	history []modelViewerSymbolicAssignment,
	scope ModelViewerDNF,
	walks *modelViewerAssignmentWalks,
) (assignments []modelViewerSymbolicAssignment, unsure ModelViewerDNF) {
	bySlot := make(map[int][]modelViewerSymbolicAssignment)
	for _, assignment := range history {
		if assignment.resource == "" {
			// Releasing a material clears every bound slot under these conditions.
			for slot := range bySlot {
				bySlot[slot] = append(bySlot[slot], assignment)
			}
			continue
		}
		bySlot[assignment.textureSlot] = append(bySlot[assignment.textureSlot], assignment)
	}

	// A slot resolution is wrong only inside its unsure states, so the final resolution below is right outside them.
	var candidates []modelViewerSymbolicAssignment
	unsure = modelViewerDNFFalse()
	// Slot order decides between candidates the sort below keeps equal, so it must not follow map order.
	for _, slot := range slices.Sorted(maps.Keys(bySlot)) {
		effective, slotUnsure := walks.effective(bySlot[slot], scope)
		unsure = modelViewerDNFOr(unsure, slotUnsure)
		for _, assignment := range effective {
			if assignment.resource != "" {
				candidates = append(candidates, assignment)
			}
		}
	}

	// Shader slots coexist: a named diffuse beats inferred ps-t0, then semantic
	// bindings and lower slots take precedence over auxiliary effect textures.
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].authored != candidates[j].authored {
			return !candidates[i].authored
		}
		return candidates[i].textureSlot > candidates[j].textureSlot
	})
	assignments, candidatesUnsure := walks.effective(candidates, scope)
	return assignments, modelViewerDNFOr(unsure, candidatesUnsure)
}

// modelViewerSymbolicOtherStateTextures lists resources the section binds only
// in states where this draw does not run.
func modelViewerSymbolicOtherStateTextures(
	state *modelViewerSymbolicSectionState,
	drawConditions ModelViewerDNF,
) []string {
	var output []string
	// Once appendUniqueModelViewer has seen a resource, it leaves output unchanged for it, so later assignments of
	// the resource skip the intersection.
	listed := make(map[string]bool)
	for _, role := range slices.Sorted(maps.Keys(state.textures)) {
		for _, assignment := range state.textures[role] {
			if assignment.resource == "" || listed[assignment.resource] ||
				modelViewerDNFIntersects(drawConditions, assignment.conditions) {
				continue
			}
			output = appendUniqueModelViewer(output, assignment.resource)
			listed[assignment.resource] = true
		}
	}
	return output
}

func modelViewerSymbolicResolvedResourceFiles(
	history []modelViewerSymbolicAssignment,
	conditions ModelViewerDNF,
) []string {
	var output []string
	for _, assignment := range history {
		if len(modelViewerDNFAnd(conditions, assignment.conditions)) > 0 {
			output = appendUniqueModelViewer(output, assignment.resource)
		}
	}
	return output
}

func modelViewerSymbolicStackConditions(stack []modelViewerSymbolicBranchFrame) ModelViewerDNF {
	conditions := modelViewerDNFTrue()
	for _, frame := range stack {
		conditions = modelViewerDNFAnd(conditions, frame.current)
		if len(conditions) == 0 {
			break
		}
	}
	return conditions
}

func modelViewerSymbolicStackSequence(stack []modelViewerSymbolicBranchFrame) int {
	if len(stack) == 0 {
		return 0
	}
	return stack[len(stack)-1].seq
}

func modelViewerSymbolicDNFKey(dnf ModelViewerDNF) string {
	return fmt.Sprintf("%#v", dnf)
}

// modelViewerDNFIdentity returns a key that two expressions share exactly when modelViewerSymbolicDNFKey gives both
// the same key, which also tells nil groups from empty ones. It is cheaper to build, but unlike that key it is no
// stable name.
func modelViewerDNFIdentity(dnf ModelViewerDNF) string {
	var key modelViewerIdentityKey
	key.dnf(dnf)
	return string(key)
}

// modelViewerIdentityKey builds map keys for values that fmt's %#v would otherwise print: strings carry their
// length, and slices tell nil from empty as %#v does.
type modelViewerIdentityKey []byte

func (k *modelViewerIdentityKey) str(value string) {
	*k = strconv.AppendInt(*k, int64(len(value)), 10)
	*k = append(*k, ':')
	*k = append(*k, value...)
}

func (k *modelViewerIdentityKey) num(value int) {
	*k = strconv.AppendInt(*k, int64(value), 10)
	*k = append(*k, ';')
}

func (k *modelViewerIdentityKey) flag(value bool) {
	if value {
		*k = append(*k, 'T')
	} else {
		*k = append(*k, 'F')
	}
}

// length writes the length of a slice, or N for a nil one.
func (k *modelViewerIdentityKey) length(isNil bool, length int) {
	if isNil {
		*k = append(*k, 'N')
		return
	}
	k.num(length)
}

func (k *modelViewerIdentityKey) dnf(dnf ModelViewerDNF) {
	k.length(dnf == nil, len(dnf))
	for _, group := range dnf {
		k.length(group == nil, len(group))
		for _, clause := range group {
			k.str(clause.Var)
			k.str(clause.Value)
			k.flag(clause.Negate)
		}
	}
}
