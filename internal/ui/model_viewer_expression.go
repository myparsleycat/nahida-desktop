package ui

import (
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/myparsleycat/fairy/kit"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

// viewerExpression is how the viewer sets the shape keys of the original model's face: the preset the user picked,
// which overrides a motion clip's own expression, and whether the eyes blink on their own.
type viewerExpression struct {
	preset  string
	noBlink bool
	blink   viewerBlink
}

// viewerExpressionPreset sets shape keys over the part's defaults. Each key lists the names games give it, and the
// first one a part has is set. A preset that sets the eyes stops blinking.
type viewerExpressionPreset struct {
	id   string
	keys []viewerPresetKey
	eyes bool
	// closeEyes sets the part's blink keys.
	closeEyes bool
}

type viewerPresetKey struct {
	names  []string
	weight float32
}

func presetKey(weight float32, names ...string) viewerPresetKey {
	return viewerPresetKey{names: names, weight: weight}
}

// viewerExpressionPresets use the shape key names of Genshin's faces and of the Zenless faces that name theirs.
var viewerExpressionPresets = []viewerExpressionPreset{
	{id: "smile", keys: []viewerPresetKey{
		presetKey(1, "Mouth_Smile01", "Mouth_Smile1"),
		presetKey(1, "Brow_Smily_L"), presetKey(1, "Brow_Smily_R"),
		presetKey(1, "Eyebrow_Relax"), presetKey(0, "Eyebrow_Angry"), presetKey(0, "Eyebrow_↓"),
	}},
	{id: "angry", keys: []viewerPresetKey{
		presetKey(1, "Mouth_Angry01"),
		presetKey(1, "Brow_Angry_L"), presetKey(1, "Brow_Angry_R"), presetKey(1, "Eyebrow_Angry"),
		presetKey(1, "Eye_Hostility", "Eye_Angry"),
	}},
	{id: "troubled", keys: []viewerPresetKey{
		presetKey(1, "Mouth_Line01"),
		presetKey(1, "Brow_Trouble_L"), presetKey(1, "Brow_Trouble_R"), presetKey(1, "Eyebrow_困扰"),
		presetKey(1, "Eye_困扰"), presetKey(0, "Eyebrow_Angry"),
	}},
	{id: "surprised", keys: []viewerPresetKey{
		presetKey(1, "Mouth_Open01", "Mouth_Oo1"),
		presetKey(1, "Brow_Up_L"), presetKey(1, "Brow_Up_R"), presetKey(1, "Eyebrow_L↑"), presetKey(1, "Eyebrow_R↑"),
		presetKey(0, "Eyebrow_Angry"), presetKey(0, "Eyebrow_↓"),
	}},
	{id: "wink", eyes: true, keys: []viewerPresetKey{
		presetKey(1, "Eye_WinkB_L", "Eye_Wink_L"),
		presetKey(1, "Mouth_Smile01", "Mouth_Smile1"),
		presetKey(1, "Brow_Smily_L"), presetKey(1, "Brow_Smily_R"),
	}},
	{id: "closed", eyes: true, closeEyes: true},
}

func expressionPreset(id string) *viewerExpressionPreset {
	for i := range viewerExpressionPresets {
		if viewerExpressionPresets[i].id == id {
			return &viewerExpressionPresets[i]
		}
	}
	return nil
}

// With nil weights, set only checks whether the part supports the preset.
func (p *viewerExpressionPreset) set(part *viewerOriginalPart, weights []float32) bool {
	supported := false
	set := func(index int, weight float32) {
		supported = supported || weight != 0
		if weights == nil {
			return
		}
		if p.eyes && len(part.restEyelids) > 0 {
			for _, key := range part.eyelids {
				if key.index != index {
					continue
				}
				// Keep the resting lid shape, but compensate even small opening weights.
				if gap := key.remainingClosure(part.restClosure(weights)); gap <= defaultBlinkTolerance {
					remaining := key.remainingClosure(part.eyeClosure(weights))
					weight = min(weight, weights[index]+max(0, remaining-gap))
				}
				break
			}
		}
		weights[index] = weight
	}
	if p.closeEyes {
		for _, k := range part.blinkKeys {
			set(k, 1)
		}
	}
	for _, key := range p.keys {
		for _, name := range key.names {
			if k, ok := part.targetIndex[name]; ok {
				set(k, key.weight)
				break
			}
		}
	}
	return supported
}

const (
	blinkClose = 70 * time.Millisecond
	blinkHold  = 40 * time.Millisecond
	blinkOpen  = 120 * time.Millisecond
	blinkSpan  = blinkClose + blinkHold + blinkOpen
	// blinkAgain separates the two blinks of a double blink.
	blinkAgain = 90 * time.Millisecond
	// A blink follows the last one after blinkMinGap plus up to blinkGapRange, and is a double blink at
	// blinkDoubleChance.
	blinkMinGap       = 1800 * time.Millisecond
	blinkGapRange     = 4200 * time.Millisecond
	blinkDoubleChance = 0.2
	// clipBlinkRange is how far a clip must move an eyelid toward closure to replace the viewer's blinking.
	clipBlinkRange = 0.3
	// An open pose can retain a small positive weight on an eye-closing key.
	clipEyeCloseWeight = 0.2
	// Signed ZZMI eyelid pairs can differ slightly after quantization or seam interpolation.
	eyelidPairTolerance = 0.005
	// A resting eyelid can differ slightly from the blink in both shape and travel.
	defaultBlinkTolerance = 0.15
)

// viewerBlink times the blinks: start is when the next or current one begins, and armed marks a timer that will
// redraw the viewer for it.
type viewerBlink struct {
	start      time.Time
	double     bool
	armed      bool
	suppressed bool
}

// closed is how far the eyes are closed at now, and whether a blink is under way. A blink that is over schedules
// the next.
func (b *viewerBlink) closed(now time.Time) (float32, bool) {
	if b.start.IsZero() || (b.suppressed && !now.Before(b.start)) {
		b.schedule(now)
	}
	b.suppressed = false
	span := blinkSpan
	if b.double {
		span = 2*blinkSpan + blinkAgain
	}
	elapsed := now.Sub(b.start)
	if elapsed < 0 {
		return 0, false
	}
	if elapsed >= span {
		b.schedule(now)
		return 0, false
	}
	if b.double && elapsed >= blinkSpan+blinkAgain {
		elapsed -= blinkSpan + blinkAgain
	}
	switch {
	case elapsed < blinkClose:
		x := float64(elapsed) / float64(blinkClose)
		return float32(x * x), true
	case elapsed < blinkClose+blinkHold:
		return 1, true
	case elapsed < blinkSpan:
		x := 1 - float64(elapsed-blinkClose-blinkHold)/float64(blinkOpen)
		return float32(x * x * (3 - 2*x)), true
	}
	return 0, true
}

func (b *viewerBlink) schedule(after time.Time) {
	//nolint:gosec // Blink timing needs no cryptographic randomness.
	b.start = after.Add(blinkMinGap + time.Duration(rand.Float64()*float64(blinkGapRange)))
	//nolint:gosec // Blink timing needs no cryptographic randomness.
	b.double = rand.Float64() < blinkDoubleChance
}

// viewerOriginalMorph is what an original model keeps to read a motion's shape key weights: the motion it read
// them for and the pose they were evaluated at.
type viewerOriginalMorph struct {
	motion          *viewerMotion
	at              viewerMotionPoseAt
	valid           bool
	weights         [][]float32
	driven          []bool
	blinkClip       int
	blinkFrames     [2][2]int
	blinkTransition [2]int
}

// expressOriginal sets the shape keys of the original model's shown parts for now and reports whether they keep
// changing, which keeps the viewer drawing. Idle, it arms a redraw for the next blink.
func (v *ModelViewer) expressOriginal(now time.Time) bool {
	o := (*viewerOriginal)(nil)
	if v.scene != nil {
		o = v.scene.original
	}
	if o == nil || !o.morphs {
		return false
	}

	preset := v.shownPreset(o)
	m := v.activeMotion()
	if preset != nil || (m != nil && v.trackClip(trackMotion) == nil) {
		m = nil
	}
	o.readMotionMorphs(m)

	for _, part := range o.parts {
		if !part.shown || len(part.weights) == 0 {
			continue
		}
		want := part.want
		for k, target := range o.data.Parts[part.index].Targets {
			want[k] = target.Default
		}
		switch {
		case preset != nil:
			preset.set(part, want)
		case part.morph >= 0 && o.morph.driven[part.morph]:
			for j, k := range part.morphKeys {
				if k >= 0 {
					want[k] = o.morph.weights[part.morph][j]
				}
			}
		}
	}

	blinking := !v.expression.noBlink && (preset == nil || !preset.eyes) && !o.suppressesBlink(m)
	if !blinking {
		v.expression.blink.suppressed = true
	}
	var closed float32
	animating, blinkable := false, false
	for _, part := range o.parts {
		if !part.shown || len(part.weights) == 0 {
			continue
		}
		want := part.want
		if blinking && len(part.blinkKeys) > 0 {
			if !blinkable {
				closed, animating = v.expression.blink.closed(now)
				blinkable = true
			}
			if closed > 0 {
				// A default key can also shape the rest of the face. Only supply
				// the remaining lid travel through the dedicated blink keys.
				rest := part.restClosure(want)
				for _, key := range part.eyelids {
					if key.blink {
						want[key.index] += (key.remainingClosure(rest) - want[key.index]) * closed
					} else {
						want[key.index] *= 1 - closed
					}
				}
			}
		}
		if part.applied && slices.Equal(want, part.weights) {
			continue
		}
		copy(part.weights, want)
		part.applied = true
		part.morphGeometry(o.data.Parts[part.index].Targets)
	}

	if blinkable && !animating && !v.expression.blink.armed {
		b := &v.expression.blink
		b.armed = true
		post := v.animationPoster()
		time.AfterFunc(max(b.start.Sub(now), time.Millisecond), func() {
			post(func() {
				if v.closed {
					return
				}
				b.armed = false
				v.revision++
				if v.isWallpaperPlayback() && !v.wallpaperPaused {
					v.redrawViewports()
				}
			})
		})
	}
	return animating
}

// readMotionMorphs evaluates the shape key weights of the clip m shows unless they were evaluated at that pose, and
// maps the motion's shape keys to the parts' when m changed.
func (o *viewerOriginal) readMotionMorphs(m *viewerMotion) {
	if m != o.morph.motion {
		o.morph = viewerOriginalMorph{motion: m}
		for _, part := range o.parts {
			part.morph, part.morphKeys = -1, nil
		}
		if m != nil {
			o.mapMotionMorphs(m)
		}
	}
	if m == nil || len(o.morph.weights) == 0 {
		return
	}
	// The shape keys follow the clip alone, not the fade of the pose into it.
	at := m.posedAt
	at.hold = 0
	if o.morph.valid && o.morph.at == at {
		return
	}
	o.morph.at, o.morph.valid = at, true
	err := m.motion.MorphWeights(at.clip, at.frame, at.next, at.t, at.seams[:], o.morph.weights, o.morph.driven)
	if err != nil {
		clear(o.morph.driven)
	}
}

func (o *viewerOriginal) mapMotionMorphs(m *viewerMotion) {
	morphs := m.motion.Morphs
	o.morph.weights = make([][]float32, len(morphs))
	o.morph.driven = make([]bool, len(morphs))
	for i, morph := range morphs {
		o.morph.weights[i] = make([]float32, len(morph.Targets))
	}
	for _, part := range o.parts {
		mesh := o.data.Parts[part.index].Mesh
		i := slices.IndexFunc(morphs, func(morph modelviewer.CharacterMotionMorph) bool { return morph.Mesh == mesh })
		if i < 0 || len(part.weights) == 0 {
			continue
		}
		part.morph = i
		part.morphKeys = make([]int, len(morphs[i].Targets))
		for j, name := range morphs[i].Targets {
			k, ok := part.targetIndex[name]
			if !ok {
				k = -1
			}
			part.morphKeys[j] = k
		}
	}
}

type viewerEyelidKey struct {
	index int
	blink bool
	eyes  [2]float32
}

type viewerEyelidChannel struct {
	index int
	eyes  [2]float32
}

func (key viewerEyelidKey) remainingClosure(eyes [2]float32) float32 {
	closed := max(key.eyes[0]*eyes[0], key.eyes[1]*eyes[1])
	return 1 - min(1, max(0, closed))
}

func (part *viewerOriginalPart) restClosure(weights []float32) [2]float32 {
	var eyes [2]float32
	for _, key := range part.restEyelids {
		for side, influence := range key.eyes {
			eyes[side] += weights[key.index] * influence
		}
	}
	return eyes
}

func (part *viewerOriginalPart) eyeClosure(weights []float32) [2]float32 {
	eyes := part.restClosure(weights)
	for _, key := range part.eyelids {
		for side, influence := range key.eyes {
			eyes[side] += weights[key.index] * influence
		}
	}
	return eyes
}

func (o *viewerOriginal) suppressesBlink(m *viewerMotion) bool {
	if m != nil {
		o.measureEyelidMotion(m.motion, m.posedAt)
	}
	for _, part := range o.parts {
		if !part.shown || len(part.eyelids) == 0 {
			continue
		}
		driven := part.morph >= 0 && o.morph.driven[part.morph]
		if driven && part.authoredBlink {
			return true
		}
		eyes := part.eyeClosure(part.want)
		if driven && part.steadyEyelids {
			squint := part.heldSquint()
			eyes[0] -= squint[0]
			eyes[1] -= squint[1]
		}
		if max(eyes[0], eyes[1]) >= clipEyeCloseWeight {
			return true
		}
	}
	return false
}

func (o *viewerOriginal) measureEyelidMotion(motion *modelviewer.CharacterMotion, at viewerMotionPoseAt) {
	clip := &motion.Clips[at.clip]
	frames := clip.PartFrames(at.frame)
	next := frames
	if at.t > 0 {
		next = clip.PartFrames(at.next)
		if at.t >= 1 {
			frames = next
		}
	}
	sections := [2][2]int{frames, next}
	var transition [2]int
	if frames != next {
		transition = [2]int{at.frame, at.next}
	}
	if o.morph.blinkClip == at.clip && o.morph.blinkFrames == sections && o.morph.blinkTransition == transition {
		return
	}
	o.morph.blinkClip, o.morph.blinkFrames, o.morph.blinkTransition = at.clip, sections, transition
	segmentedLoop := clip.Loop && (clip.LoopStart > 0 || clip.LoopEnd > 0)
	steadyLoop := segmentedLoop && frames == next && frames == clip.PartFrames(clip.LoopStart)
	zzmi := motion.Game == "ZZMI"
	for _, part := range o.parts {
		part.authoredBlink = false
		part.steadyEyelids = zzmi && steadyLoop
		var eyelids []viewerEyelidChannel
		for _, key := range part.eyelids {
			channel := slices.Index(part.morphKeys, key.index)
			if channel < 0 {
				continue
			}
			if zzmi {
				eyelids = append(eyelids, viewerEyelidChannel{index: channel, eyes: key.eyes})
				if motion.HasRestoredBlink(at.clip, part.morph, channel, frames) ||
					(frames != next && motion.HasRestoredBlink(at.clip, part.morph, channel, next)) {
					part.authoredBlink = true
				}
			}
			low, high := motion.MorphBounds(at.clip, part.morph, channel, frames)
			span := high - low
			if !key.blink {
				if span > eyelidPairTolerance {
					part.steadyEyelids = false
				}
				continue
			}
			if frames != next && span < clipBlinkRange {
				low, high := motion.MorphBounds(at.clip, part.morph, channel, next)
				from := motion.MorphWeight(at.clip, part.morph, channel, at.frame)
				to := motion.MorphWeight(at.clip, part.morph, channel, at.next)
				span = max(span, high-low, max(from-to, to-from))
			}
			part.authoredBlink = part.authoredBlink || span >= clipBlinkRange
		}
		if len(eyelids) > 0 && !part.authoredBlink {
			part.authoredBlink = hasAuthoredEyelidMotion(motion, at.clip, part.morph, eyelids, sections, transition)
		}
	}
}

func hasAuthoredEyelidMotion(
	motion *modelviewer.CharacterMotion,
	clip, morph int,
	eyelids []viewerEyelidChannel,
	sections [2][2]int,
	transition [2]int,
) bool {
	closure := func(frame int) [2]float32 {
		var eyes [2]float32
		for _, eyelid := range eyelids {
			weight := motion.MorphWeight(clip, morph, eyelid.index, frame)
			for side, influence := range eyelid.eyes {
				eyes[side] += weight * influence
			}
		}
		return [2]float32{max(eyes[0], 0), max(eyes[1], 0)}
	}
	for i, section := range sections {
		if i == 1 && section == sections[0] {
			break
		}
		low := closure(section[0])
		high := low
		for frame := section[0] + 1; frame < section[1]; frame++ {
			for side, weight := range closure(frame) {
				low[side], high[side] = min(low[side], weight), max(high[side], weight)
				if high[side]-low[side] >= clipBlinkRange {
					return true
				}
			}
		}
	}
	if sections[0] == sections[1] {
		return false
	}
	from, to := closure(transition[0]), closure(transition[1])
	return max(from[0]-to[0], to[0]-from[0], from[1]-to[1], to[1]-from[1]) >= clipBlinkRange
}

// ZZMI can hold a partial squint through a loop with equal-and-opposite Wink and Open weights.
func (part *viewerOriginalPart) heldSquint() [2]float32 {
	var wink, open [2]float32
	for _, key := range part.eyelids {
		if key.eyes[0] == key.eyes[1] {
			continue
		}
		weight := part.want[key.index]
		for side, direction := range key.eyes {
			wink[side] += weight * max(direction, 0)
			open[side] -= weight * min(direction, 0)
		}
	}
	left, right := wink[0], wink[1]
	partialWink := min(left, right) > 0 && max(left, right) < 1-eyelidPairTolerance
	if !partialWink || math.Abs(float64(left-right)) > eyelidPairTolerance ||
		math.Abs(float64(left+open[0])) > eyelidPairTolerance ||
		math.Abs(float64(right+open[1])) > eyelidPairTolerance {
		return [2]float32{}
	}
	return [2]float32{left - open[0], right - open[1]}
}

// prepareMorphs gives the parts with shape keys their weight buffers and name lookups.
func (o *viewerOriginal) prepareMorphs() {
	for _, part := range o.parts {
		source := o.data.Parts[part.index]
		if len(source.Targets) == 0 || len(part.mesh.current) != len(source.Positions)*2 {
			continue
		}
		o.morphs = true
		part.weights = make([]float32, len(source.Targets))
		part.want = make([]float32, len(source.Targets))
		part.targetIndex = make(map[string]int, len(source.Targets))
		for k, target := range source.Targets {
			if _, ok := part.targetIndex[target.Name]; !ok {
				part.targetIndex[target.Name] = k
			}
		}
		for _, name := range source.Blink {
			if k, ok := part.targetIndex[name]; ok {
				part.blinkKeys = append(part.blinkKeys, k)
			}
		}

		var defaults []viewerEyelidChannel
		for k, target := range source.Targets {
			blink := slices.Contains(part.blinkKeys, k)
			eyes := modelviewer.DirectionalEyelidInfluence(target.Name)
			if eyes == [2]float32{} && blink {
				eyes = [2]float32{1, 1}
			}
			if eyes != [2]float32{} {
				part.eyelids = append(part.eyelids, viewerEyelidKey{index: k, blink: blink, eyes: eyes})
			} else if target.Default != 0 && len(part.blinkKeys) > 0 {
				defaults = append(defaults, viewerEyelidChannel{index: k})
			}
		}
		if len(defaults) > 0 {
			part.detectDefaultBlink(source.Targets, defaults)
		}
		part.morph = -1
	}
}

// A neutral expression can already close the eyes. Compare it on the vertices
// moved by each blink so that a bilateral default can match two separate winks.
func (part *viewerOriginalPart) detectDefaultBlink(
	targets []modelviewer.CharacterOriginalTarget,
	defaults []viewerEyelidChannel,
) {
	offset := func(p []float32) vec3 { return vec3{float64(p[0]), float64(p[1]), float64(p[2])} }
	projections := make([]float64, len(defaults))
	for _, blink := range part.eyelids {
		if !blink.blink {
			continue
		}
		offsets := targets[blink.index].Positions
		var peakSquared float64
		for i := 0; i < len(offsets); i += 3 {
			d := offset(offsets[i:])
			peakSquared = max(peakSquared, d.dot(d))
		}
		if peakSquared < 1e-12 {
			continue
		}

		const minTravel = 0.01
		clear(projections)
		var energy, residual float64
		for i := 0; i < len(offsets); i += 3 {
			d := offset(offsets[i:])
			if d.dot(d) <= peakSquared*minTravel*minTravel {
				continue
			}
			energy += d.dot(d)
			var rest vec3
			for j, key := range defaults {
				target := targets[key.index]
				delta := offset(target.Positions[i:])
				rest = rest.add(delta.scale(float64(target.Default)))
				projections[j] += delta.dot(d)
			}
			diff := rest.sub(d)
			residual += diff.dot(diff)
		}
		if !(residual <= energy*defaultBlinkTolerance*defaultBlinkTolerance) {
			continue
		}
		for j, projection := range projections {
			influence := float32(projection / energy)
			for side, direction := range blink.eyes {
				if direction > 0 {
					defaults[j].eyes[side] = influence
				}
			}
		}
	}
	for _, key := range defaults {
		if key.eyes != [2]float32{} {
			part.restEyelids = append(part.restEyelids, key)
		}
	}
}

// morphGeometry rebuilds the part's vertex positions under its weights.
func (part *viewerOriginalPart) morphGeometry(targets []modelviewer.CharacterOriginalTarget) {
	mesh := part.mesh
	current, positions := mesh.current, mesh.positions
	for v := 0; v*3+2 < len(positions); v++ {
		copy(current[v*6:v*6+3], positions[v*3:v*3+3])
	}
	for k, w := range part.weights {
		if w == 0 || k >= len(targets) || len(targets[k].Positions) != len(positions) {
			continue
		}
		offsets := targets[k].Positions
		for v := 0; v*3+2 < len(offsets); v++ {
			current[v*6] += w * offsets[v*3]
			current[v*6+1] += w * offsets[v*3+1]
			current[v*6+2] += w * offsets[v*3+2]
		}
	}
	mesh.dirty = true
}

// expressionMenuItems are the Model menu's entries for the original face's expression: its presets that move a
// shown part, and blinking when a shown part can blink.
func (v *ModelViewer) expressionMenuItems(o *viewerOriginal) []kit.MenuItem {
	if o == nil {
		return nil
	}
	blinks := slices.ContainsFunc(o.parts, func(part *viewerOriginalPart) bool {
		return part.shown && len(part.blinkKeys) > 0
	})
	active := ""
	if preset := v.shownPreset(o); preset != nil {
		active = preset.id
	}
	var presets []kit.MenuItem
	for i := range viewerExpressionPresets {
		if preset := &viewerExpressionPresets[i]; o.supportsPreset(preset) {
			presets = append(presets, v.expressionItem(preset.id, active))
		}
	}
	atlas := v.ahaExpressionItems(o)
	if len(presets) == 0 && !blinks && len(atlas) == 0 {
		return nil
	}
	var submenu []kit.MenuItem
	if len(presets) > 0 || blinks {
		submenu = append([]kit.MenuItem{v.expressionItem("", active)}, presets...)
	}
	submenu = append(submenu, atlas...)
	if blinks {
		submenu = append(submenu, kit.MenuItem{Separator: true}, kit.MenuItem{
			Label: T("page.tools.model_viewer.menu.expression_blink"), Checkbox: true,
			Checked: !v.expression.noBlink,
			OnClick: func() {
				v.expression.noBlink = !v.expression.noBlink
				v.revision++
			},
		})
	}
	return []kit.MenuItem{{Label: T("page.tools.model_viewer.menu.expression"), Submenu: submenu}}
}

// The choice stays selected when the current face lacks the preset's keys.
func (v *ModelViewer) shownPreset(o *viewerOriginal) *viewerExpressionPreset {
	preset := expressionPreset(v.expression.preset)
	if preset == nil || !o.supportsPreset(preset) {
		return nil
	}
	return preset
}

func (o *viewerOriginal) supportsPreset(preset *viewerExpressionPreset) bool {
	for _, part := range o.parts {
		if !part.shown || len(part.weights) == 0 {
			continue
		}
		if preset.set(part, nil) {
			return true
		}
	}
	return false
}

// expressionItem is the menu entry of preset id, checked when it is active.
func (v *ModelViewer) expressionItem(id, active string) kit.MenuItem {
	label := "default"
	if id != "" {
		label = id
	}
	return kit.MenuItem{
		Label: T("page.tools.model_viewer.menu.expression_" + label), Radio: true,
		Checked: id == active,
		OnClick: func() {
			v.expression.preset = id
			v.revision++
		},
	}
}
