package modelviewer

import (
	"math"
	"slices"
	"strings"
)

const (
	blinkHalfWindow = 0.13 // Seconds on either side of the deepest part of a blink.
	blinkMaxHold    = 0.08 // Seconds near the deepest eye rotation.
	blinkOpenPitch  = 0.4
	steadyEyeWeight = 0.005
)

func (m *CharacterMotion) restoreLoopBlinks() {
	if m.Game != "ZZMI" {
		return
	}
	span := max(1, int(math.Round(blinkHalfWindow*m.FPS)))
	maxHold := max(1, int(math.Round(blinkMaxHold*m.FPS)))
	for i := range m.Clips {
		clip := &m.Clips[i]
		if !clip.Loop || (clip.LoopStart == 0 && clip.LoopEnd == 0) {
			continue
		}
		section := clip.PartFrames(clip.LoopStart)
		start, end := section[0], section[1]
		if end-start <= 2*span {
			continue
		}
		channel, keys := m.loopBlinkMorph(clip, start, end)
		if channel == nil {
			continue
		}
		eyes, eyeChannels := m.loopEyeRotations(clip, start, end)
		dips := findEyeDips(eyes, span, maxHold)
		if len(dips) == 0 {
			continue
		}

		samples := make([]blinkSample, len(eyes))
		for _, dip := range dips {
			for _, direction := range [...]int{-1, 1} {
				reference := eyes[eyes.index(dip.frame+direction*span)]
				pitchRange := eyes[dip.frame].deltaFrom(reference).pitch() - blinkOpenPitch
				for offset := range span {
					frame := eyes.index(dip.frame + direction*offset)
					delta := eyes[frame].deltaFrom(reference)
					if delta.pitch() <= blinkOpenPitch {
						break
					}
					sample := blinkSample{
						leftClosure:  (delta.left - blinkOpenPitch) / pitchRange,
						rightClosure: (delta.right - blinkOpenPitch) / pitchRange,
						pitchRange:   pitchRange,
					}
					if min(sample.leftClosure, sample.rightClosure) >
						min(samples[frame].leftClosure, samples[frame].rightClosure) {
						samples[frame] = sample
					}
				}
			}
		}

		channel.blink = &motionLoopBlink{keys: keys, start: start, samples: samples, eyeChannels: eyeChannels}
	}
}

// motionLoopBlink is evaluated separately so its movement cannot change seam detection for the source face.
type motionLoopBlink struct {
	keys        blinkKeys
	start       int
	samples     []blinkSample
	eyeChannels [2]int
}

type blinkSample struct {
	leftClosure, rightClosure float64
	pitchRange                float64
}

func (b motionLoopBlink) contains(frame int) bool {
	return frame >= b.start && frame-b.start < len(b.samples)
}

func (b motionLoopBlink) sample(frame int) blinkSample {
	if !b.contains(frame) {
		return blinkSample{}
	}
	return b.samples[frame-b.start]
}

func (m *CharacterMotion) applyLoopBlink(
	clip *CharacterMotionClip,
	channel *motionMorphChannel,
	frame, next int,
	t float64,
	seams []CharacterMotionSeam,
	weights [][]float32,
) {
	b := channel.blink
	if !b.contains(frame) && !b.contains(next) {
		return
	}
	from, to := b.sample(frame), b.sample(next)
	left := from.leftClosure + (to.leftClosure-from.leftClosure)*t
	right := from.rightClosure + (to.rightClosure-from.rightClosure)*t
	if min(left, right) <= 0 {
		return
	}
	carried := slices.ContainsFunc(seams, func(seam CharacterMotionSeam) bool { return seam.Weight > 0 })
	if carried {
		delta := m.blinkSeamRotation(clip, b, frame, next, t, seams)
		pitchRange := from.pitchRange + (to.pitchRange-from.pitchRange)*t
		if from.pitchRange == 0 || to.pitchRange == 0 {
			pitchRange = max(from.pitchRange, to.pitchRange)
		}
		left += delta.left / pitchRange
		right += delta.right / pitchRange
	}
	amount := float32(min(max(min(left, right), 0), 1))
	transition := carried || !b.contains(frame) || !b.contains(next)
	if amount == 0 || (transition && m.carriesAuthoredEyelidClosure(clip, b, frame, next, float32(t), weights)) {
		return
	}
	out := weights[channel.morph]
	out[b.keys.close] += (1 - out[b.keys.close]) * amount
	for _, key := range b.keys.modifiers {
		out[key] *= 1 - amount
	}
}

func (m *CharacterMotion) blinkSeamRotation(
	clip *CharacterMotionClip,
	blink *motionLoopBlink,
	frame, next int,
	t float64,
	seams []CharacterMotionSeam,
) eyeRotationDelta {
	var uncarried, posed eyeRotations
	for side, index := range blink.eyeChannels {
		eye := clip.channels[index]
		rotation, ok := slerpMotionRotation(eye.key(frame), eye.key(next), t)
		if !ok {
			return eyeRotationDelta{}
		}
		uncarried[side] = rotation
		local := motionTRS{r: rotation}
		limit := eye.limit
		if clip.carry != nil {
			limit = clip.carry.forChannels(clip.channels)[index]
		}
		for _, seam := range seams {
			carry := min(max(seam.Weight, 0), 1)
			if carry > 0 && !slices.ContainsFunc(clip.channels, func(channel motionChannel) bool {
				return channel.node == eye.node && m.seamPops(channel, seam)
			}) {
				carrySeam(&local, eye, limit, seam, carry)
			}
		}
		posed[side] = local.r
	}
	return posed.deltaFrom(uncarried)
}

func (m *CharacterMotion) carriesAuthoredEyelidClosure(
	clip *CharacterMotionClip,
	blink *motionLoopBlink,
	frame, next int,
	t float32,
	weights [][]float32,
) bool {
	// A sample on the other side of the loop boundary can contain the authored wink itself.
	last := blink.start + len(blink.samples) - 1
	frame, next = min(max(frame, blink.start), last), min(max(next, blink.start), last)
	for _, channel := range clip.morphs {
		targets := m.Morphs[channel.morph].Targets
		from, to := channel.weights(frame, len(targets)), channel.weights(next, len(targets))
		current := weights[channel.morph]
		var closure [2]float32
		for i, name := range targets {
			influence := DirectionalEyelidInfluence(name)
			switch name {
			case "Fac_Eye_Close":
				influence = [2]float32{1, 1}
			case "Fac_Eye_HalfClose":
				influence = [2]float32{0.5, 0.5}
			}
			if influence == [2]float32{} {
				continue
			}
			baseline := from[i] + (to[i]-from[i])*t
			for side, direction := range influence {
				closure[side] += (current[i] - baseline) * direction
			}
		}
		if max(closure[0], closure[1]) > steadyEyeWeight {
			return true
		}
	}
	return false
}

func (m *CharacterMotion) loopBlinkMorph(clip *CharacterMotionClip, start, end int) (*motionMorphChannel, blinkKeys) {
	var face *motionMorphChannel
	var faceKeys blinkKeys
	for i := range clip.morphs {
		channel := &clip.morphs[i]
		keys, ok := steadyBlinkKeys(*channel, m.Morphs[channel.morph].Targets, start, end)
		if !ok {
			return nil, blinkKeys{}
		}
		if keys.close < 0 {
			continue
		}
		if face != nil {
			return nil, blinkKeys{}
		}
		face, faceKeys = channel, keys
	}
	return face, faceKeys
}

type blinkKeys struct {
	close     int
	modifiers []int
}

// DirectionalEyelidInfluence gives a one-sided shape key's closing influence on the left and right eyes.
func DirectionalEyelidInfluence(name string) [2]float32 {
	switch name {
	case "Fac_Eye_L_Wink", "Eye_Wink_L", "Eye_WinkA_L", "Eye_WinkB_L", "Eye_WinkC_L", "E_Close_L":
		return [2]float32{1, 0}
	case "Fac_Eye_R_Wink", "Eye_Wink_R", "Eye_WinkA_R", "Eye_WinkB_R", "Eye_WinkC_R", "E_Close_R":
		return [2]float32{0, 1}
	case "Fac_Eye_L_Open", "Fac_Eye_Open_L", "Eye_Open_L":
		return [2]float32{-1, 0}
	case "Fac_Eye_R_Open", "Fac_Eye_Open_R", "Eye_Open_R":
		return [2]float32{0, -1}
	default:
		return [2]float32{}
	}
}

func steadyBlinkKeys(channel motionMorphChannel, targets []string, start, end int) (blinkKeys, bool) {
	keys := blinkKeys{close: slices.Index(targets, "Fac_Eye_Close")}
	base := channel.weights(start, len(targets))
	var eyeKeys []int
	var wink, open [2]float32
	for key, name := range targets {
		influence := DirectionalEyelidInfluence(name)
		if influence != [2]float32{} {
			keys.modifiers = append(keys.modifiers, key)
			eyeKeys = append(eyeKeys, key)
			for side, direction := range influence {
				wink[side] += base[key] * max(direction, 0)
				open[side] -= base[key] * min(direction, 0)
			}
		} else if strings.HasPrefix(name, "Fac_Eye_") {
			eyeKeys = append(eyeKeys, key)
		}
	}
	if len(eyeKeys) == 0 {
		return keys, true
	}
	for frame := start + 1; frame < end; frame++ {
		weights := channel.weights(frame, len(targets))
		for _, key := range eyeKeys {
			if !(abs32(weights[key]-base[key]) <= steadyEyeWeight) {
				return keys, false
			}
		}
	}

	halfClose := slices.Index(targets, "Fac_Eye_HalfClose")
	if (keys.close >= 0 && base[keys.close] >= 0.2) || (halfClose >= 0 && base[halfClose] >= 0.6) {
		return keys, false
	}
	// ZZMI can encode a held squint as balanced, opposite-signed Wink and Open weights.
	return keys, max(wink[0], wink[1]) < 1-steadyEyeWeight &&
		abs32(wink[0]-wink[1]) <= steadyEyeWeight &&
		abs32(wink[0]+open[0]) <= steadyEyeWeight &&
		abs32(wink[1]+open[1]) <= steadyEyeWeight
}

type eyeRotations [2][4]float64

type eyeRotationLoop []eyeRotations

func (eyes eyeRotationLoop) index(frame int) int {
	return (frame + len(eyes)) % len(eyes)
}

func (m *CharacterMotion) loopEyeRotations(clip *CharacterMotionClip, start, end int) (eyeRotationLoop, [2]int) {
	tracks := make(map[string]int)
	for i := range clip.channels {
		channel := &clip.channels[i]
		name := m.NodeName(channel.node)
		if channel.path == motionRotation && channel.frames() > 1 &&
			strings.HasPrefix(name, "Skn_") && strings.HasSuffix(name, "_Eye") {
			tracks[name] = i
		}
	}
	pair := [2]int{-1, -1}
	for name, left := range tracks {
		prefix, ok := strings.CutSuffix(name, "_L_Eye")
		right, hasRight := tracks[prefix+"_R_Eye"]
		if !ok || !hasRight {
			continue
		}
		if pair[0] >= 0 {
			return nil, [2]int{}
		}
		pair = [2]int{left, right}
	}
	if pair[0] < 0 {
		return nil, [2]int{}
	}
	eyes := make(eyeRotationLoop, end-start)
	for i := range eyes {
		for side, channel := range pair {
			q, ok := normalizeMotionQuaternion(clip.channels[channel].key(start + i))
			if !ok {
				return nil, [2]int{}
			}
			eyes[i][side] = q
		}
	}
	return eyes, pair
}

type eyeDip struct {
	frame int
	depth float64
}

func findEyeDips(eyes eyeRotationLoop, span, maxHold int) []eyeDip {
	var dips []eyeDip
	for frame, peak := range eyes {
		before, after := eyes[eyes.index(frame-span)], eyes[eyes.index(frame+span)]
		down, up := peak.deltaFrom(before), peak.deltaFrom(after)
		depth := min(down.pitch(), up.pitch())

		// A short, balanced pitch excursion that returns to the same gaze is less likely to be a glance.
		drift := after.deltaFrom(before)
		if depth < 3 || depth > 15 ||
			max(down.left, down.right, up.left, up.right) > depth*1.5 ||
			max(down.offAxis, up.offAxis) > max(0.65, depth/3) ||
			drift.magnitude() > max(0.9, depth*0.22) {
			continue
		}
		dip := eyeDip{frame: frame, depth: depth}
		if last := len(dips) - 1; last >= 0 && !eyes.separateDips(dips[last], dip, span) {
			if depth > dips[last].depth {
				dips[last] = dip
			}
			continue
		}
		dips = append(dips, dip)
	}

	if last := len(dips) - 1; last > 0 {
		first := dips[0]
		first.frame += len(eyes)
		if !eyes.separateDips(dips[last], first, span) {
			if first.depth >= dips[last].depth {
				dips = dips[:last]
			} else {
				dips = dips[1:]
			}
		}
	}
	return slices.DeleteFunc(dips, func(dip eyeDip) bool {
		peak := eyes[dip.frame]
		hold := 0
		for _, direction := range [...]int{-1, 1} {
			for offset := 1; offset < span; offset++ {
				delta := peak.deltaFrom(eyes[eyes.index(dip.frame+direction*offset)])
				if max(delta.left, delta.right) > dip.depth*0.15 {
					break
				}
				hold++
			}
		}
		return hold > maxHold
	})
}

func (eyes eyeRotationLoop) separateDips(first, second eyeDip, span int) bool {
	if second.frame-first.frame >= 2*span {
		return true
	}
	before, after := eyes[eyes.index(first.frame-span)], eyes[eyes.index(second.frame+span)]
	tolerance := max(0.9, min(first.depth, second.depth)*0.22)
	for frame := first.frame + 1; frame < second.frame; frame++ {
		eye := eyes[eyes.index(frame)]
		if eye.deltaFrom(before).magnitude() <= tolerance && eye.deltaFrom(after).magnitude() <= tolerance {
			return true
		}
	}
	return false
}

type eyeRotationDelta struct {
	left, right float64
	offAxis     float64
}

func (d eyeRotationDelta) pitch() float64 {
	return min(d.left, d.right)
}

func (d eyeRotationDelta) magnitude() float64 {
	return max(math.Abs(d.left), math.Abs(d.right), d.offAxis)
}

func (eyes eyeRotations) deltaFrom(base eyeRotations) eyeRotationDelta {
	var pitch [2]float64
	var offAxis float64
	for side, eye := range eyes {
		q := mulMotionQuaternion(conjugateMotionQuaternion(base[side]), eye)
		// Downward pitch in the ZZMI eye joints is local -Z. The quaternion vector approximates half the angle.
		scale := math.Copysign(360/math.Pi, q[3])
		pitch[side] = -q[2] * scale
		offAxis = max(offAxis, math.Hypot(q[0], q[1])*math.Abs(scale))
	}
	return eyeRotationDelta{left: pitch[0], right: pitch[1], offAxis: offAxis}
}
