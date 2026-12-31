package modelviewer

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"

	"nahida.live/desktop/internal/infra"
)

type ModelViewerBlockingVariable struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
}

type ModelViewerResolutionChange struct {
	VarID     string `json:"varId"`
	VarLabel  string `json:"varLabel"`
	FromValue string `json:"fromValue"`
	ToValue   string `json:"toValue"`
}

type ModelViewerResolutionSuggestion struct {
	Display string                        `json:"display"`
	Changes []ModelViewerResolutionChange `json:"changes"`
}

type ModelViewerIneffectiveValue struct {
	VariableID   string                            `json:"variableId"`
	Value        string                            `json:"value"`
	BlockingVars []ModelViewerBlockingVariable     `json:"blockingVars"`
	Suggestions  []ModelViewerResolutionSuggestion `json:"suggestions"`
}

type modelViewerEvaluator struct {
	payload      ModelViewerTransport
	blocking     map[string][]ModelViewerVariable
	blockingOnce sync.Once
	ctx          context.Context
}

func newModelViewerEvaluator(ctx context.Context, payload ModelViewerTransport) *modelViewerEvaluator {
	return &modelViewerEvaluator{payload: payload, ctx: ctx}
}

// ensureBlocking builds the blocking table on the first request, since grid
// previews register sessions that are never evaluated.
func (e *modelViewerEvaluator) ensureBlocking() {
	e.blockingOnce.Do(func() {
		e.blocking = make(map[string][]ModelViewerVariable)
		// Co-occurrence depends on the manifest, not the selected values.
		all := make(map[string]any, len(e.payload.Variables))
		byID := make(map[string]ModelViewerVariable, len(e.payload.Variables))
		for _, variable := range e.payload.Variables {
			all[variable.ID] = 0
			byID[variable.ID] = variable
		}
		for _, variable := range e.payload.Variables {
			if variable.ControlType == "slider" || len(variable.Values) == 0 || !variable.gatesDirectly() {
				continue
			}
			for _, blocking := range buildViewerBlockingVars(e.payload, variable.ID, all) {
				e.blocking[variable.ID] = append(e.blocking[variable.ID], byID[blocking.ID])
			}
		}
	})
}

func (t *Service) GetModelViewerIneffectiveValues(
	ctx context.Context,
	sessionID, form string,
	state map[string]any,
	sharedTextures map[int][]ModelViewerZZMITextureOverride,
) (result []ModelViewerIneffectiveValue, err error) {
	t.modelViewerMu.Lock()
	session := t.modelViewerSessions[sessionID]
	t.modelViewerMu.Unlock()
	defer func() {
		if err != nil && ctx.Err() == nil {
			fields := map[string]any{"memorySessionId": sessionID, "form": form}
			if session != nil {
				fields["modPath"] = session.modPath
			}
			err = infra.ReportError(
				t.log,
				err,
				"Tools.GetModelViewerIneffectiveValues",
				infra.Diagnostic{Operation: "evaluate-toggle-choices", Stage: "evaluate", Fields: fields},
			)
		}
	}()
	if session == nil {
		return nil, fmt.Errorf("model viewer session is unavailable")
	}
	if form != "" && !slices.ContainsFunc(session.evaluator.payload.Forms, func(entry ModelViewerForm) bool {
		return entry.ID == form
	}) {
		return nil, fmt.Errorf("unknown model viewer form: %s", form)
	}
	for key, value := range state {
		switch v := value.(type) {
		case string:
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid model viewer state value for %s", key)
			}
		case int:
		default:
			return nil, fmt.Errorf("invalid model viewer state value for %s", key)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(session.evaluator.ctx, cancel)
	defer stop()
	return session.evaluator.evaluate(ctx, form, state, sharedTextures)
}

func (e *modelViewerEvaluator) evaluate(
	ctx context.Context,
	form string,
	state map[string]any,
	sharedTextures map[int][]ModelViewerZZMITextureOverride,
) ([]ModelViewerIneffectiveValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.ensureBlocking()
	evaluate := func(state map[string]any) viewerEvalState {
		result := evaluateViewerTransportInForm(e.payload, state, form)
		for index, overrides := range sharedTextures {
			if index < 0 || index >= len(result.Meshes) || !result.Meshes[index].Visible {
				continue
			}
			result.Meshes[index].fillZZMITextures(overrides, result.State)
		}
		for _, clip := range e.payload.Animations {
			if clip.Timer != nil {
				result.clipClocks = append(
					result.clipClocks,
					viewerEvalClipClock{timer: clip.Timer.resolved(result.State)},
				)
			} else if clip.Rate != nil || clip.Selector != "" {
				segment, _ := clip.segment(result.State)
				result.clipClocks = append(result.clipClocks, viewerEvalClipClock{
					enabled: clip.ClockEnabled(result.State), fps: clip.PlaybackFPS(result.State), segment: segment,
				})
			}
		}
		return result
	}
	resolved := e.payload.ResolveState(state)
	baseline := evaluate(resolved)
	// A blocking variable's alternative is identical across tested values.
	// Bound retention to one candidate per variable for this request.
	alternatives := make(map[string]modelViewerAlternative)
	result := make([]ModelViewerIneffectiveValue, 0)
	for _, variable := range e.payload.Variables {
		// A value that changes nothing now may still matter to presets and the game when
		// the variable does not gate a draw itself.
		if variable.ControlType == "slider" || len(variable.Values) == 0 || !variable.gatesDirectly() ||
			!viewerFormVisible(variable.Form, form) {
			continue
		}
		current := modelViewerEvalValue(resolved, variable)
		blocking := make([]ModelViewerBlockingVariable, 0, len(e.blocking[variable.ID]))
		for _, other := range e.blocking[variable.ID] {
			if value, ok := viewerEvalLookup(resolved, other.ID); ok {
				blocking = append(
					blocking,
					ModelViewerBlockingVariable{ID: other.ID, Label: other.Label, Value: modelViewerString(value)},
				)
			}
		}
		for _, entry := range variable.Values {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if modelViewerString(entry.Value) == current {
				continue
			}
			next := evaluate(applyViewerVariableSelection(resolved, variable, entry.Value))
			if viewerEvalStatesDiffer(baseline, next) {
				continue
			}
			suggestions, err := e.suggestions(
				ctx,
				variable,
				modelViewerString(entry.Value),
				resolved,
				baseline,
				alternatives,
				evaluate,
			)
			if err != nil {
				return nil, err
			}
			result = append(
				result,
				ModelViewerIneffectiveValue{
					VariableID:   variable.ID,
					Value:        modelViewerString(entry.Value),
					BlockingVars: blocking,
					Suggestions:  suggestions,
				},
			)
		}
	}
	return result, ctx.Err()
}

type modelViewerAlternative struct {
	index     int
	state     map[string]any
	evaluated viewerEvalState
}

func (e *modelViewerEvaluator) suggestions(
	ctx context.Context,
	tested ModelViewerVariable,
	value string,
	state map[string]any,
	baseline viewerEvalState,
	alternatives map[string]modelViewerAlternative,
	evaluate func(map[string]any) viewerEvalState,
) ([]ModelViewerResolutionSuggestion, error) {
	result := make([]ModelViewerResolutionSuggestion, 0)
	for _, blocking := range e.blocking[tested.ID] {
		current, ok := viewerEvalLookup(state, blocking.ID)
		if !ok {
			continue
		}
		for entryIndex, entry := range blocking.Values {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if modelViewerString(current) == modelViewerString(entry.Value) {
				continue
			}
			candidate, cached := alternatives[blocking.ID]
			if !cached || candidate.index != entryIndex {
				candidate = modelViewerAlternative{
					index: entryIndex,
					state: applyViewerVariableSelection(state, blocking, entry.Value),
				}
				candidate.evaluated = evaluate(candidate.state)
				alternatives[blocking.ID] = candidate
			}
			testState := applyViewerVariableSelection(candidate.state, tested, value)
			testEval := evaluate(testState)
			if !viewerEvalStatesDiffer(candidate.evaluated, testEval) ||
				!viewerEvalStatesDiffer(baseline, testEval) {
				continue
			}
			changes := make([]ModelViewerResolutionChange, 0)
			for _, variable := range e.payload.Variables {
				from, to := modelViewerEvalValue(state, variable), modelViewerEvalValue(testState, variable)
				if from != to {
					changes = append(
						changes,
						ModelViewerResolutionChange{
							VarID:     variable.ID,
							VarLabel:  variable.Label,
							FromValue: from,
							ToValue:   to,
						},
					)
				}
			}
			result = append(
				result,
				ModelViewerResolutionSuggestion{
					Display: fmt.Sprintf(
						"%s: %s → %s",
						blocking.Label,
						modelViewerString(current),
						modelViewerString(entry.Value),
					),
					Changes: changes,
				},
			)
		}
	}
	return result, nil
}

func modelViewerEvalValue(state map[string]any, variable ModelViewerVariable) string {
	value, ok := viewerEvalLookup(state, variable.ID)
	if !ok {
		value = variable.DefaultValue
	}
	return modelViewerString(value)
}
