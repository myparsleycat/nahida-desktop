package modelviewer

import (
	"encoding/binary"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type modelViewerPreparedAnimationClip struct {
	Timer       *ModelViewerAnimationTimer
	recordGuard []modelViewerConditionClause
	Rate        *ModelViewerAnimationRate
	ID          string
	Label       string
	DeformerID  string
	VariableIDs []string
	FPS         float64
	FrameStart  int
	FrameEnd    int
	Loop        bool
	LoopStart   int
	Selector    string
	Segments    map[string]ModelViewerAnimationSegment
	Frames      []ModelViewerAnimationFrame
}

const maxModelViewerAnimationFrames = 4096

var modelViewerPresentAssignmentRE = regexp.MustCompile(`(?i)^(?:post\s+)?\$([\w.]+)\s*=\s*(.+)$`)

func detectModelViewerPresentAnimations(
	sections []modINISection,
	defaults map[string]any,
	slotBindings []modelViewerSlotBinding,
) []modelViewerPreparedAnimationClip {
	manual := make(map[string]bool)
	for _, binding := range slotBindings {
		manual[modelViewerNormalizeKey(binding.Variable)] = true
	}
	discovered := make(map[string]modelViewerPreparedAnimationClip)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		for _, raw := range section.Lines {
			match := modelViewerPresentAssignmentRE.FindStringSubmatch(strings.TrimSpace(raw))
			if match == nil || !strings.Contains(strings.ToLower(match[2]), "time") {
				continue
			}
			variable := modelViewerNormalizeKey(match[1])
			if manual[variable] {
				continue
			}
			values := collectModelViewerDiscreteBranchValues(sections, variable)
			if len(values) < 2 {
				continue
			}
			fps := normalizeModelViewerAnimationFPS(resolveModelViewerAnimationFPS(defaults, match[2]))
			if fps == 0 {
				continue
			}
			clip := modelViewerPreparedAnimationClip{
				ID:          variable,
				Label:       humanizeModelViewerLabel(variable),
				VariableIDs: []string{variable},
				FPS:         fps,
				FrameStart:  values[0],
				FrameEnd:    values[len(values)-1],
				Loop:        true,
			}
			if !validModelViewerAnimationRange(clip.FrameStart, clip.FrameEnd) {
				continue
			}
			for frame := clip.FrameStart; frame <= clip.FrameEnd; frame++ {
				clip.Frames = append(
					clip.Frames,
					ModelViewerAnimationFrame{
						Index:  frame,
						Time:   float64(frame-clip.FrameStart) / fps,
						Values: map[string]any{variable: float64(frame)},
					},
				)
			}
			discovered[variable] = clip
		}
	}
	for _, clip := range detectModelViewerIncrementalAnimations(sections, defaults, manual) {
		if _, exists := discovered[clip.ID]; !exists {
			discovered[clip.ID] = clip
		}
	}
	for _, clip := range detectModelViewerAccumulatorAnimations(sections, defaults, manual) {
		if _, exists := discovered[clip.ID]; !exists {
			discovered[clip.ID] = clip
		}
	}
	keys := make([]string, 0, len(discovered))
	for key := range discovered {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	output := make([]modelViewerPreparedAnimationClip, 0, len(keys))
	for _, key := range keys {
		output = append(output, discovered[key])
	}
	return output
}

type modelViewerAccumulatorAssignment struct {
	target     string
	expression string
	guards     []modelViewerConditionClause
}

func detectModelViewerAccumulatorAnimations(
	sections []modINISection,
	defaults map[string]any,
	manual map[string]bool,
) []modelViewerPreparedAnimationClip {
	var clips []modelViewerPreparedAnimationClip
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		var assignments []modelViewerAccumulatorAssignment
		walkModelViewerBranchLines(section.Lines, func(line string, guards []modelViewerConditionClause) {
			match := modelViewerPresentAssignmentRE.FindStringSubmatch(line)
			if match == nil {
				return
			}
			target := modelViewerNormalizeKey(match[1])
			if strings.Contains(match[2], "//") && !manual[target] {
				tokens, err := tokenizeModelViewerExpression(match[2])
				if err == nil && len(tokens) == 3 && tokens[0].kind == "identifier" &&
					tokens[1].text == "//" && tokens[2].value == 1.0 {
					aux := modelViewerNormalizeKey(tokens[0].text)
					if clip := modelViewerAccumulatorClip(assignments, target, aux, defaults); clip != nil &&
						len(collectModelViewerDiscreteBranchValues(sections, target)) >= 2 {
						clips = append(clips, *clip)
					}
				}
			}
			assignments = append(assignments, modelViewerAccumulatorAssignment{target, match[2], guards})
		})
	}
	return clips
}

func modelViewerAccumulatorSelector(guards []modelViewerConditionClause) (string, string) {
	for i := len(guards) - 1; i >= 0; i-- {
		if guards[i].Expected {
			match := modelViewerDNFClauseRE.FindStringSubmatch(guards[i].Expression)
			if match != nil && match[2] == "==" {
				return modelViewerNormalizeKey(match[1]), canonicalModelViewerDNFValue(match[3])
			}
		}
	}
	return "", ""
}

// A reset or transition belongs to the opposite arm of the step's comparison.
// An unrelated assignment later in Present must not supply the loop start.
func modelViewerAccumulatorStep(
	step, next modelViewerAccumulatorAssignment, defaults map[string]any,
) (speed string, end int, ok bool) {
	n := len(step.guards)
	if n == 0 || !step.guards[n-1].Expected || len(next.guards) < n || len(next.guards) > n+1 ||
		!slices.Equal(step.guards[:n-1], next.guards[:n-1]) || next.guards[n-1].Expected ||
		step.guards[n-1].Expression != next.guards[n-1].Expression {
		return "", 0, false
	}
	guard, err := tokenizeModelViewerExpression(strings.ToLower(step.guards[n-1].Expression))
	if err != nil || len(guard) < 7 || guard[len(guard)-2].text != "<" {
		return "", 0, false
	}
	if len(next.guards) > n {
		other, err := tokenizeModelViewerExpression(strings.ToLower(next.guards[n].Expression))
		guard[len(guard)-2].text = ">="
		if err != nil || !next.guards[n].Expected || !slices.Equal(guard, other) {
			return "", 0, false
		}
	}
	increment, err := tokenizeModelViewerExpression(strings.ToLower(step.expression))
	sum := guard[:len(guard)-2]
	if sum[0].text == "(" && sum[len(sum)-1].text == ")" {
		sum = sum[1 : len(sum)-1]
	}
	if err != nil || !slices.Equal(sum, increment) || len(sum) < 5 ||
		modelViewerNormalizeKey(sum[0].text) != step.target || sum[1].text != "+" {
		return "", 0, false
	}
	fraction := sum[2:]
	if len(fraction) == 5 && fraction[0].text == "(" && fraction[4].text == ")" {
		fraction = fraction[1:4]
	}
	if len(fraction) != 3 || fraction[0].value != 1.0 || fraction[1].text != "/" {
		return "", 0, false
	}
	limit, valid := resolveModelViewerNumericToken(guard[len(guard)-1].literal(), defaults)
	if !valid || limit != math.Trunc(limit) {
		return "", 0, false
	}
	return fraction[2].literal(), int(limit), true
}

// Some loops timestamp the last step, reset the accumulator and wait on a flag.
// Sample in game ticks so the delay stays in seconds even for a fractional step.
func modelViewerTimedAccumulatorClip(
	writes []modelViewerAccumulatorAssignment, variable string, defaults map[string]any,
) *modelViewerPreparedAnimationClip {
	if len(writes) < 5 {
		return nil
	}
	step, stamp, reset, pause, resume := writes[0], writes[1], writes[2], writes[3], writes[4]
	if len(step.guards) != 2 || !strings.EqualFold(stamp.expression, "time") ||
		!slices.Equal(step.guards, stamp.guards) ||
		reset.target != step.target ||
		!slices.Equal(reset.guards, pause.guards) {
		return nil
	}
	divisor, limit, ok := modelViewerAccumulatorStep(step, reset, defaults)
	if !ok {
		return nil
	}
	flag, running := modelViewerAccumulatorSelector(step.guards[:1])
	paused, ok := resolveModelViewerNumericToken(pause.expression, defaults)
	if !ok || pause.target != flag || resume.target != flag || modelViewerString(paused) == running ||
		canonicalModelViewerDNFValue(resume.expression) != running || len(resume.guards) != 2 ||
		resume.guards[0].Expected || resume.guards[0].Expression != step.guards[0].Expression || !resume.guards[1].Expected {
		return nil
	}
	timer, err := tokenizeModelViewerExpression(strings.ToLower(resume.guards[1].Expression))
	if err != nil || len(timer) != 5 || timer[0].text != "time" || timer[1].text != "-" ||
		modelViewerNormalizeKey(timer[2].text) != stamp.target || (timer[3].text != ">" && timer[3].text != ">=") {
		return nil
	}

	delay, delayOK := resolveModelViewerNumericToken(timer[4].literal(), defaults)
	start, startOK := resolveModelViewerNumericToken(reset.expression, defaults)
	speed, speedOK := resolveModelViewerNumericToken(divisor, defaults)
	span := float64(limit) - start
	if !delayOK || !startOK || !speedOK || start != math.Trunc(start) || span < 2 ||
		span > maxModelViewerAnimationFrames {
		return nil
	}
	loop := ModelViewerAnimationTimer{
		Start: int(start), Limit: limit, Divisor: speed, Delay: delay, Inclusive: timer[3].text == ">=",
	}
	if strings.HasPrefix(divisor, "$") {
		loop.DivisorVar = modelViewerNormalizeKey(divisor)
	}
	if timer[4].kind == "identifier" {
		loop.DelayVar = modelViewerNormalizeKey(timer[4].text)
	}
	return loop.clip(variable)
}

func (timer ModelViewerAnimationTimer) Changed(previous, state map[string]any) bool {
	return timer.resolved(previous) != timer.resolved(state)
}

func (timer ModelViewerAnimationTimer) resolved(state map[string]any) ModelViewerAnimationTimer {
	if value, exists := state[timer.DivisorVar]; exists {
		if divisor, ok := anyToFloat(value); ok {
			timer.Divisor = divisor
		}
	}
	if value, exists := state[timer.DelayVar]; exists {
		if delay, ok := anyToFloat(value); ok {
			timer.Delay = delay
		}
	}
	return timer
}

func (timer ModelViewerAnimationTimer) clip(variable string) *modelViewerPreparedAnimationClip {
	steps := math.Ceil(float64(timer.Limit-timer.Start) * timer.Divisor)

	// The last step timestamps the tick before reset. The resume branch can
	// first run one tick after reset and cannot advance the accumulator itself.
	ticks := timer.Delay * computeGameFramesPerSecond
	hold := math.Floor(ticks)
	if timer.Inclusive {
		hold = math.Ceil(ticks) - 1
	}
	total := steps + max(1, hold)
	if !(steps >= 2 && timer.Delay >= 0 && total <= maxModelViewerAnimationFrames) {
		return nil
	}

	clip := buildModelViewerFrameRange(variable, computeGameFramesPerSecond, 0, int(total)-1)
	clip.Timer = &timer
	for i, frame := range clip.Frames {
		value := float64(timer.Start)
		if i < int(steps) {
			value += math.Floor(float64(i) / timer.Divisor)
		}
		frame.Values[variable] = value
	}
	return clip
}

func modelViewerAccumulatorClip(
	assignments []modelViewerAccumulatorAssignment, variable, aux string, defaults map[string]any,
) *modelViewerPreparedAnimationClip {
	type transition struct {
		selector, from, to, speed string
		end                       int
	}
	var transitions []transition
	var selector, mode, divisor string
	var start, end int
	for i, step := range assignments {
		if step.target != aux || i+1 == len(assignments) {
			continue
		}
		next := assignments[i+1]
		if clip := modelViewerTimedAccumulatorClip(assignments[i:], variable, defaults); clip != nil {
			return clip
		}
		speed, limit, ok := modelViewerAccumulatorStep(step, next, defaults)
		if !ok {
			continue
		}
		key, value := modelViewerAccumulatorSelector(step.guards[:len(step.guards)-1])
		reset, valid := resolveModelViewerNumericToken(next.expression, defaults)
		if !valid || reset != math.Trunc(reset) {
			continue
		}
		switch next.target {
		case aux:
			if divisor == "" && validModelViewerAnimationRange(int(reset), limit-1) {
				selector, mode, divisor = key, value, speed
				start, end = int(reset), limit-1
			}
		case key:
			transitions = append(transitions, transition{key, value, modelViewerString(reset), speed, limit})
		}
	}
	speed, ok := resolveModelViewerNumericToken(divisor, defaults)
	if divisor == "" || !ok || speed <= 0 {
		return nil
	}

	segments := map[string]ModelViewerAnimationSegment{mode: {Start: start, End: end, Loop: true, LoopStart: start}}
	first, last := start, end
	initial, ok := resolveModelViewerNumericToken(aux, defaults)
	if selector != "" && ok && initial == math.Trunc(initial) && int(initial) <= start {
		for _, change := range transitions {
			if change.selector != selector || change.speed != divisor {
				continue
			}
			if change.to == mode && change.end > int(initial) && change.end <= end+1 {
				segments[change.from] = ModelViewerAnimationSegment{
					Start:     int(initial),
					End:       end,
					Loop:      true,
					LoopStart: start,
				}
				first = int(initial)
				continue
			}
			for _, hold := range assignments {
				if hold.target != aux || len(hold.guards) == 0 {
					continue
				}
				key, value := modelViewerAccumulatorSelector(hold.guards[len(hold.guards)-1:])
				frame, valid := resolveModelViewerNumericToken(hold.expression, defaults)
				if key == selector && value == change.to && valid && frame == float64(change.end) && change.end > end {
					segments[value] = ModelViewerAnimationSegment{Start: change.end, End: change.end}
					segments[change.from] = ModelViewerAnimationSegment{Start: int(initial), End: change.end}
					first, last = int(initial), max(last, change.end)
				}
			}
		}
	}
	clip := buildModelViewerPreparedAnimationClip(variable, 60/speed, first, last)
	if clip == nil {
		return nil
	}
	if len(segments) > 1 {
		clip.Selector, clip.Segments = selector, segments
		clip.LoopStart = start - first
	}
	if strings.HasPrefix(divisor, "$") {
		clip.Rate = &ModelViewerAnimationRate{Scale: 60, Divisors: []string{modelViewerNormalizeKey(divisor)}}
	}
	return clip
}

func buildModelViewerPreparedAnimationClip(
	variable string,
	fps float64,
	start, end int,
) *modelViewerPreparedAnimationClip {
	if normalizeModelViewerAnimationFPS(fps) == 0 || !validModelViewerAnimationRange(start, end) {
		return nil
	}
	return buildModelViewerFrameRange(variable, fps, start, end)
}

func buildModelViewerFrameRange(variable string, fps float64, start, end int) *modelViewerPreparedAnimationClip {
	clip := &modelViewerPreparedAnimationClip{
		ID:          variable,
		Label:       humanizeModelViewerLabel(variable),
		VariableIDs: []string{variable},
		FPS:         fps,
		FrameStart:  start,
		FrameEnd:    end,
		Loop:        true,
	}
	timelineFPS := fps
	if timelineFPS == 0 {
		timelineFPS = computeGameFramesPerSecond
	}
	for frame := start; frame <= end; frame++ {
		clip.Frames = append(
			clip.Frames,
			ModelViewerAnimationFrame{
				Index:  frame,
				Time:   float64(frame-start) / timelineFPS,
				Values: map[string]any{variable: float64(frame)},
			},
		)
	}
	return clip
}

func detectModelViewerIncrementalAnimations(
	sections []modINISection,
	defaults map[string]any,
	manual map[string]bool,
) []modelViewerPreparedAnimationClip {
	var clips []modelViewerPreparedAnimationClip
	moduloRE := regexp.MustCompile(`(?i)^if\s+\$([\w.]+)\s*%\s*(\$?[\w.-]+)\s*==\s*0$`)
	compareRE := regexp.MustCompile(`(?i)^(?:if|elif|else if)\s+\$([\w.]+)\s*<\s*(\$?[\w.-]+)$`)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		lines := section.Lines
		for index, raw := range lines {
			modulo := moduloRE.FindStringSubmatch(strings.TrimSpace(raw))
			if modulo == nil {
				continue
			}
			aux, speedToken := modulo[1], modulo[2]
			incrementAux := false
			for _, line := range lines {
				normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(line)), " ", "")
				if normalized == "$"+strings.ToLower(aux)+"=$"+strings.ToLower(aux)+"+1" ||
					normalized == "post$"+strings.ToLower(aux)+"=$"+strings.ToLower(aux)+"+1" {
					incrementAux = true
				}
			}
			if !incrementAux {
				continue
			}
			for probe := index + 1; probe < len(lines); probe++ {
				compare := compareRE.FindStringSubmatch(strings.TrimSpace(lines[probe]))
				if compare == nil {
					continue
				}
				variable := modelViewerNormalizeKey(compare[1])
				if manual[variable] {
					continue
				}
				increment, startToken := false, ""
				for _, candidate := range lines[probe+1:] {
					normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(candidate)), " ", "")
					if normalized == "$"+strings.ToLower(compare[1])+"=$"+strings.ToLower(compare[1])+"+1" {
						increment = true
						continue
					}
					prefix := "$" + strings.ToLower(compare[1]) + "="
					if strings.HasPrefix(normalized, prefix) && !strings.Contains(normalized, "+1") &&
						startToken == "" {
						startToken = normalized[len(prefix):]
					}
				}
				start, startOK := resolveModelViewerNumericToken(startToken, defaults)
				end, endOK := resolveModelViewerNumericToken(compare[2], defaults)
				speed, speedOK := resolveModelViewerNumericToken(speedToken, defaults)
				if !increment || !startOK || !endOK || !speedOK || end <= start || speed <= 0 {
					continue
				}
				fps := normalizeModelViewerAnimationFPS(60 / speed)
				if fps == 0 {
					continue
				}
				clip := modelViewerPreparedAnimationClip{
					ID:          variable,
					Label:       humanizeModelViewerLabel(variable),
					VariableIDs: []string{variable},
					FPS:         fps,
					FrameStart:  int(start),
					FrameEnd:    int(end),
					Loop:        true,
				}
				if start != math.Trunc(start) || end != math.Trunc(end) ||
					!validModelViewerAnimationRange(clip.FrameStart, clip.FrameEnd) {
					continue
				}
				for frame := clip.FrameStart; frame <= clip.FrameEnd; frame++ {
					clip.Frames = append(
						clip.Frames,
						ModelViewerAnimationFrame{
							Index:  frame,
							Time:   float64(frame-clip.FrameStart) / fps,
							Values: map[string]any{variable: float64(frame)},
						},
					)
				}
				clips = append(clips, clip)
				break
			}
		}
	}
	return clips
}

func validModelViewerAnimationRange(start, end int) bool {
	return end > start && end-start+1 <= maxModelViewerAnimationFrames
}

func (clip *ModelViewerAnimationClip) segment(state map[string]any) (ModelViewerAnimationSegment, bool) {
	if clip.Selector == "" {
		return ModelViewerAnimationSegment{}, false
	}
	segment, ok := clip.Segments[canonicalModelViewerDNFValue(modelViewerString(state[clip.Selector]))]
	return segment, ok
}

func (clip *ModelViewerAnimationClip) ForState(state map[string]any) *ModelViewerAnimationClip {
	if clip.Timer != nil {
		timer := clip.Timer.resolved(state)
		if timer == *clip.Timer {
			return clip
		}
		timed := timer.clip(clip.ID)
		if timed == nil {
			return clip
		}
		selected := *clip
		selected.Timer, selected.FrameEnd, selected.Frames = timed.Timer, timed.FrameEnd, timed.Frames
		return &selected
	}
	segment, ok := clip.segment(state)
	if !ok {
		return clip
	}
	start, end := segment.Start-clip.FrameStart, segment.End-clip.FrameStart
	if start < 0 || end < start || end >= len(clip.Frames) {
		return clip
	}
	selected := *clip
	selected.FrameStart, selected.FrameEnd = segment.Start, segment.End
	selected.Frames = clip.Frames[start : end+1]
	selected.Loop, selected.LoopStart = segment.Loop, max(0, segment.LoopStart-segment.Start)
	return &selected
}

func (clip *ModelViewerAnimationClip) ClockEnabled(state map[string]any) bool {
	return clip.Rate == nil || clip.Rate.When == nil || viewerEvalDNFSatisfied(*clip.Rate.When, state)
}

func (clip *ModelViewerAnimationClip) PlaybackFPS(state map[string]any) float64 {
	if !clip.ClockEnabled(state) {
		return 0
	}
	if clip.Rate == nil {
		return clip.FPS
	}
	fps := clip.Rate.Scale
	for _, id := range clip.Rate.Multipliers {
		value, ok := anyToFloat(state[id])
		if !ok {
			return clip.FPS
		}
		fps *= value
	}
	for _, id := range clip.Rate.Divisors {
		value, ok := anyToFloat(state[id])
		if !ok {
			return clip.FPS
		}
		if value == 0 {
			return 0
		}
		fps /= value
	}
	if fps != 0 && normalizeModelViewerAnimationFPS(fps) == 0 {
		return clip.FPS
	}
	return fps
}

func normalizeModelViewerAnimationFPS(fps float64) float64 {
	if fps <= 0 || math.IsNaN(fps) || math.IsInf(fps, 0) {
		return 0
	}
	return fps
}

func collectModelViewerDiscreteBranchValues(sections []modINISection, variable string) []int {
	pattern := regexp.MustCompile(
		`(?i)^(?:if|elif|else if)\s+\$` + regexp.QuoteMeta(variable) + `\s*==\s*(-?\d+(?:\.\d+)?)$`,
	)
	seen := make(map[int]bool)
	var values []int
	for _, section := range sections {
		for _, raw := range section.Lines {
			if match := pattern.FindStringSubmatch(strings.TrimSpace(raw)); match != nil {
				value, err := strconv.ParseFloat(match[1], 64)
				if err == nil && value == math.Trunc(value) && !seen[int(value)] {
					seen[int(value)] = true
					values = append(values, int(value))
				}
			}
		}
	}
	sort.Ints(values)
	return values
}

func resolveModelViewerAnimationFPS(defaults map[string]any, expression string) float64 {
	if value := modelViewerAsFloat(defaults["fps"]); value > 0 {
		return value
	}
	pattern := regexp.MustCompile(`(?i)\$([\w.]*fps[\w.]*)`)
	if match := pattern.FindStringSubmatch(expression); match != nil {
		return modelViewerAsFloat(defaults[modelViewerNormalizeKey(match[1])])
	}
	return math.NaN()
}

func resolveModelViewerNumericToken(token string, defaults map[string]any) (float64, bool) {
	token = strings.TrimSpace(token)
	if value, err := strconv.ParseFloat(token, 64); err == nil {
		return value, true
	}
	value, ok := defaults[modelViewerNormalizeKey(strings.TrimPrefix(token, "$"))]
	if !ok {
		return 0, false
	}
	number, err := modelViewerNumber(value)
	return number, err == nil
}

func modelViewerUint32Bytes(values []uint32) []byte {
	out := make([]byte, len(values)*4)
	for i, value := range values {
		binary.LittleEndian.PutUint32(out[i*4:], value)
	}
	return out
}

func modelViewerFloat32Bytes(values []float32) []byte {
	out := make([]byte, len(values)*4)
	for i, value := range values {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(value))
	}
	return out
}
