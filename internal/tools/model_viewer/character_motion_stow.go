package modelviewer

import (
	"fmt"
	"math"
	"slices"
)

// Some clips move a prop metres away from its rest offset for their whole length and stretch the joints that join it
// to the body, as Burnice's Walk does with her guns and hoses. The thresholds below come from the hosted GIMI, SRMI,
// ZZMI and EFMI motions: in Burnice's Walk the guns stay 3.5 m from their rest offset and 2.7 m from the body, and
// the hoses keep a scale of 24 to 28. The weapons SRMI battle stances move travel under 2 m, the props that stay 3 m
// from their rest offset but lie 1.0 to 1.8 m from the body (Yanqing, Himeko) stay shown, and no other joint keeps a
// scale of 20 for a whole clip. The props found this way carry at most 20 joints, under a tenth of the skin joints,
// while Jing Yuan's Root_M_Spt_JNT, which his battle stance keeps 5 m from its rest offset, carries a fifth.
const (
	// motionStowDistance, in metres, is how far from its rest offset a joint's translation must stay on every frame.
	motionStowDistance = 3.0
	// motionStowScale is the scale a joint must keep on some axis on every frame.
	motionStowScale = 20.0
	// motionStowClearance, in metres, is how far a joint put away by its translation must also stay from every
	// joint left in place on every frame, so a prop the hand still holds is not put away.
	motionStowClearance = 2.0
	// motionStowShare is the largest share of the skin joints the subtree of a joint put away may hold.
	motionStowShare = 0.125
	// motionStowPartSeconds is how long a part of a clip must last for the joints it puts away to be put away in it
	// alone, so a prop that only passes far from its rest offset is not hidden for a few frames. Of the hosted ZZMI
	// motions, only Burnice's Walk puts joints away in some of its parts: its loop section of 70 frames and its end
	// part of 181.
	motionStowPartSeconds = 0.5
)

// StowedNodes reports, by node, which nodes clip puts out of sight, or returns nil when it puts none away. A clip
// puts away a skin joint it keeps far from its rest offset or stretched for its whole length, together with the
// nodes below it. Joints most clips move that way, and joints carrying more than motionStowShare of the skin joints,
// are never put away.
func (m *CharacterMotion) StowedNodes(clip int) []bool {
	if clip < 0 || clip >= len(m.Clips) {
		return nil
	}
	return m.Clips[clip].stowed
}

// StowedNodesAt is StowedNodes for the part of clip that frame lies in: a clip that puts a joint away in its loop
// section only, after its start part holds it, puts it away there.
func (m *CharacterMotion) StowedNodesAt(clip, frame int) []bool {
	if clip < 0 || clip >= len(m.Clips) {
		return nil
	}
	c := &m.Clips[clip]
	part := 1
	switch {
	case frame < c.LoopStart:
		part = 0
	case c.LoopEnd > c.LoopStart && frame >= c.LoopEnd:
		part = 2
	}
	if stowed := c.partStowed[part]; stowed != nil {
		return stowed
	}
	return c.stowed
}

// StowedNodesBetween is StowedNodesAt for a pose drawn between frame and next of clip: a node that either frame's
// part puts away is hidden while the pose moves between them.
func (m *CharacterMotion) StowedNodesBetween(clip, frame, next int) []bool {
	return UnionStowed(m.StowedNodesAt(clip, frame), m.StowedNodesAt(clip, next))
}

// UnionStowed marks the nodes a or b marks; it returns a or b itself when the other marks none or the same.
func UnionStowed(a, b []bool) []bool {
	if a == nil {
		return b
	}
	if b == nil || slices.Equal(a, b) {
		return a
	}
	out := make([]bool, max(len(a), len(b)))
	for i := range out {
		out[i] = i < len(a) && a[i] || i < len(b) && b[i]
	}
	return out
}

// markStowed records the nodes each clip puts out of sight (see StowedNodes).
func (m *CharacterMotion) markStowed() error {
	inSkin, eligible := m.stowable()
	pose := m.NewPose()
	put := make([][]bool, len(m.Clips))
	counts := make([]int, len(m.nodes))
	for c := range m.Clips {
		var err error
		if put[c], err = m.stowedJoints(pose, c, 0, m.Clips[c].Frames, inSkin, eligible); err != nil {
			return fmt.Errorf("clip %s: %w", m.Clips[c].Name, err)
		}
		for node, ok := range put[c] {
			if ok {
				counts[node]++
			}
		}
	}

	// Joints most clips move this way stay shown.
	m.stowKept = make([]bool, len(m.nodes))
	for node, count := range counts {
		m.stowKept[node] = count*2 > len(m.Clips)
	}
	for c, marked := range put {
		if stowed := m.stowedBelow(marked); stowed != nil {
			m.Clips[c].stowed = stowed
		}
	}
	return nil
}

// markPartStowed records the nodes each part of a clip with a start part or an end part puts out of sight beyond
// those the whole clip does (see StowedNodesAt).
func (m *CharacterMotion) markPartStowed() error {
	inSkin, eligible := m.stowable()
	pose := m.NewPose()
	fps := m.FPS
	if !(fps > 0) {
		fps = 60
	}
	shortest := int(math.Ceil(motionStowPartSeconds * fps))
	for c := range m.Clips {
		clip := &m.Clips[c]
		clip.partStowed = [3][]bool{}
		if !clip.Loop || clip.LoopStart <= 0 && (clip.LoopEnd <= clip.LoopStart || clip.LoopEnd >= clip.Frames) {
			continue
		}
		end := clip.Frames
		if clip.LoopEnd > clip.LoopStart {
			end = min(clip.LoopEnd, clip.Frames)
		}
		for part, span := range [3][2]int{{0, clip.LoopStart}, {clip.LoopStart, end}, {end, clip.Frames}} {
			if span[1]-span[0] < shortest {
				continue
			}
			marked, err := m.stowedJoints(pose, c, span[0], span[1], inSkin, eligible)
			if err != nil {
				return fmt.Errorf("clip %s: %w", clip.Name, err)
			}
			stowed := m.stowedBelow(marked)
			if stowed == nil {
				continue
			}
			for node, ok := range clip.stowed {
				stowed[node] = stowed[node] || ok
			}
			if !slices.Equal(stowed, clip.stowed) {
				clip.partStowed[part] = stowed
			}
		}
	}
	return nil
}

// stowedBelow returns the nodes at or below a joint marked that most clips do not put away (see stowKept), or nil
// for none.
func (m *CharacterMotion) stowedBelow(marked []bool) []bool {
	if marked == nil {
		return nil
	}
	stowed := m.belowAny(func(node int) bool { return marked[node] && !m.stowKept[node] })
	if !slices.Contains(stowed, true) {
		return nil
	}
	return stowed
}

// stowable returns the skin joints, and which of them may be put away: those whose subtree holds at most
// motionStowShare of the skin joints.
func (m *CharacterMotion) stowable() (inSkin []bool, eligible func(node int) bool) {
	inSkin = make([]bool, len(m.nodes))
	joints := 0
	for _, skin := range m.skins {
		for _, node := range skin {
			if !inSkin[node] {
				inSkin[node] = true
				joints++
			}
		}
	}
	// carried counts the skin joints in each node's subtree.
	carried := make([]int, len(m.nodes))
	for node, ok := range inSkin {
		if !ok {
			continue
		}
		for ancestor := node; ancestor >= 0; ancestor = m.nodes[ancestor].parent {
			carried[ancestor]++
		}
	}

	return inSkin, func(node int) bool { return float64(carried[node]) <= motionStowShare*float64(joints) }
}

// stowedJoints returns, by node, the skin joints clip puts away over its frames from from up to to, those eligible
// accepts, or nil for none. pose evaluates those frames when a joint put away by its translation needs its clearance
// checked.
func (m *CharacterMotion) stowedJoints(
	pose *CharacterMotionPose,
	clip, from, to int,
	inSkin []bool,
	eligible func(node int) bool,
) ([]bool, error) {
	put := make([]bool, len(m.nodes))
	// translated marks the joints put away by their translation alone, which must also clear the body.
	translated := make([]bool, len(m.nodes))
	for _, channel := range m.Clips[clip].channels {
		node := channel.node
		if !inSkin[node] || !eligible(node) {
			continue
		}
		switch {
		case channel.path == motionScale && motionScaleStowed(channel.keys(from, to)):
			put[node], translated[node] = true, false
		case channel.path == motionTranslation && !put[node] && m.translationStowed(node, channel.keys(from, to)):
			put[node], translated[node] = true, true
		}
	}
	if !slices.Contains(put, true) {
		return nil, nil
	}
	if !slices.Contains(translated, true) {
		return put, nil
	}

	// The body is every skin joint outside the subtrees of the joints put away. A joint that comes too close to it
	// joins it with its subtree, and the joints still put away are checked again against the larger body.
	clearance := m.fromMetres(motionStowClearance)
	bones := make([][12]float32, len(m.nodes))
	for joined := true; joined && slices.Contains(translated, true); {
		joined = false
		inPut := m.belowAny(func(node int) bool { return put[node] })
		var body []int
		for node, ok := range inSkin {
			if ok && !inPut[node] {
				body = append(body, node)
			}
		}
		for frame := from; frame < to; frame++ {
			if err := pose.Evaluate(clip, frame, bones); err != nil {
				return nil, err
			}
			for node, ok := range translated {
				if ok && m.nearestBody(pose.world, node, body) < clearance {
					put[node], translated[node], joined = false, false, true
				}
			}
			if joined {
				break
			}
		}
	}
	if !slices.Contains(put, true) {
		return nil, nil
	}
	return put, nil
}

// translationStowed reports whether a translation channel of node keeps the node at least motionStowDistance from
// its rest offset on every frame, measured in mod space.
func (m *CharacterMotion) translationStowed(node int, values []float32) bool {
	for i := 0; i+3 <= len(values); i += 3 {
		if !m.translationKeyStowed(node, values[i:i+3]) {
			return false
		}
	}
	return len(values) >= 3
}

// translationKeyStowed reports whether the translation key puts node at least motionStowDistance from its rest
// offset, measured in mod space.
func (m *CharacterMotion) translationKeyStowed(node int, key []float32) bool {
	rest := m.nodes[node].rest.t
	d := [3]float64{float64(key[0]) - rest[0], float64(key[1]) - rest[1], float64(key[2]) - rest[2]}
	return m.translationLength(node, d) >= m.fromMetres(motionStowDistance)
}

// translationOffset returns how far node moves in mod space, at its parent's rest pose, between translation keys
// from and to.
func (m *CharacterMotion) translationOffset(node int, from, to []float32) float64 {
	d := [3]float64{
		float64(to[0]) - float64(from[0]),
		float64(to[1]) - float64(from[1]),
		float64(to[2]) - float64(from[2]),
	}
	return m.translationLength(node, d)
}

// translationLength returns the mod-space length of the change d in node's translation, at its parent's rest pose,
// or 0 when it is not a number.
func (m *CharacterMotion) translationLength(node int, d [3]float64) float64 {
	toMod := m.toMod
	if parent := m.nodes[node].parent; parent >= 0 {
		toMod = toMod.mul(m.nodes[parent].world)
	}
	var moved [3]float64
	for row := range 3 {
		moved[row] = toMod[row*4]*d[0] + toMod[row*4+1]*d[1] + toMod[row*4+2]*d[2]
	}
	length := math.Sqrt(moved[0]*moved[0] + moved[1]*moved[1] + moved[2]*moved[2])
	if math.IsNaN(length) {
		return 0
	}
	return length
}

// motionScaleStowed reports whether a scale channel keeps some axis at motionStowScale or more on every frame.
func motionScaleStowed(values []float32) bool {
	for i := 0; i+3 <= len(values); i += 3 {
		if !motionScaleKeyStowed(values[i : i+3]) {
			return false
		}
	}
	return len(values) >= 3
}

// motionScaleKeyStowed reports whether the scale key has some axis at motionStowScale or more.
func motionScaleKeyStowed(key []float32) bool {
	return max(key[0], key[1], key[2]) >= motionStowScale
}

// nearestBody returns the distance, in mod units, from node to the nearest node of body, by world matrices.
func (m *CharacterMotion) nearestBody(worlds []motionAffine, node int, body []int) float64 {
	p := m.toMod.apply([3]float64{worlds[node][3], worlds[node][7], worlds[node][11]})
	nearest := math.Inf(1)
	for _, other := range body {
		q := m.toMod.apply([3]float64{worlds[other][3], worlds[other][7], worlds[other][11]})
		nearest = min(nearest, math.Sqrt(squaredDistance(p, q)))
	}
	return nearest
}

// belowAny marks, by node, the nodes that match or have an ancestor that matches.
func (m *CharacterMotion) belowAny(match func(node int) bool) []bool {
	out := make([]bool, len(m.nodes))
	for node := range m.nodes {
		for ancestor := node; ancestor >= 0; ancestor = m.nodes[ancestor].parent {
			if match(ancestor) {
				out[node] = true
				break
			}
		}
	}
	return out
}
