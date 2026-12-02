package modelviewer

import (
	"math"
	"slices"
)

// Zenless clips join a start, a loop and an end clip baked one after another. A loop clip can repeat its first key
// as its last, so its segment time ends a frame late, and a start clip can end in the middle of the loop's cycle,
// which the game enters at that point. In the hosted ZZMI motions of Alice, Belle, Caesar and Cissia every Run
// repeats its first loop key, and the Walk and Run starts of Alice and Cissia and the Walk start of Caesar end on the
// pose of a frame in the middle of the loop's cycle.
const (
	// motionLoopReach is how many frames from its segment time a loop boundary is looked for.
	motionLoopReach = 2
	// motionLoopCut is how many times a clip's median squared step between frames a squared step must be to join
	// two parts: twice the median step in distance.
	motionLoopCut = 4.0
	// motionLoopVisible, in square metres, is the mean squared joint distance below which two poses look the same:
	// about 3 mm per joint, so a near-still clip keeps its segment times.
	motionLoopVisible = 1e-5
)

// fitLoopSections moves each loop section that does not repeat cleanly onto the nearby frames whose poses do, and
// sets the frame the start part continues into when it does not join the loop section where it starts.
func (m *CharacterMotion) fitLoopSections() error {
	pose := m.NewPose()
	bones := make([][12]float32, len(m.nodes))
	rest := make([][3]float64, len(m.nodes))
	for i := range m.nodes {
		rest[i] = m.restPosition(i)
	}
	// Only skin joints move the meshes; other nodes carry the root motion and helpers that jump between parts.
	skinned := make([]bool, len(m.nodes))
	for _, joints := range m.skins {
		for _, node := range joints {
			if node >= 0 && node < len(skinned) {
				skinned[node] = true
			}
		}
	}
	for c := range m.Clips {
		clip := &m.Clips[c]
		if !clip.Loop || clip.LoopEnd <= clip.LoopStart+motionLoopReach*2 {
			continue
		}

		// Joint positions of every frame from just before the start part's end to just past the loop section's.
		first := max(clip.LoopStart-motionLoopReach-2, 0)
		last := min(clip.LoopEnd+motionLoopReach, clip.Frames-1)
		var shown []int
		stowed := m.StowedNodes(c)
		for i, skin := range skinned {
			if skin && (i >= len(stowed) || !stowed[i]) {
				shown = append(shown, i)
			}
		}
		joints := make([][][3]float64, last-first+1)
		for f := range joints {
			if err := pose.Evaluate(c, first+f, bones); err != nil {
				return err
			}
			joints[f] = posedJoints(bones, rest, shown)
		}
		at := func(f int) [][3]float64 { return joints[f-first] }
		dist := func(a, b int) float64 { return jointDistance(at(a), at(b)) }

		steps := make([]float64, 0, clip.LoopEnd-clip.LoopStart-1)
		for f := clip.LoopStart; f+1 < clip.LoopEnd; f++ {
			steps = append(steps, dist(f, f+1))
		}
		slices.Sort(steps)
		step := steps[len(steps)/2]
		cutStep := max(step*motionLoopCut, motionLoopVisible)

		// A start part that cuts into the loop does so at the largest step near the segment time that stands far
		// above the mean of the steps on both sides of it, which tells it from a fast but continuous move. The loop
		// section starts right there: earlier would play the cut inside it, later would leave the cut in the start
		// part, where the entry cannot bridge it.
		low, high := max(clip.LoopStart-motionLoopReach, first+1), clip.LoopStart+motionLoopReach
		if clip.LoopStart == 0 {
			low, high = 0, 0
		}
		largest, cut := cutStep, false
		for f := low; f <= high && f > 0; f++ {
			around := dist(f, f+1)
			if f-2 >= first {
				around = (around + dist(f-2, f-1)) / 2
			}
			if d := dist(f-1, f); d > largest && d > around*motionLoopCut {
				low, largest, cut = f, d, true
			}
		}
		if cut {
			high = low
		}

		// The section repeats cleanly when playing its last two frames and then its first two bends no more than
		// between any frames, which matches both the pose and the direction it moves in.
		wrap := func(a, b int) float64 {
			return jointBend(at(b-2), at(b-1), at(a)) + jointBend(at(b-1), at(a), at(a+1))
		}
		start, end := clip.LoopStart, clip.LoopEnd
		best := math.Inf(1)
		if start >= low && start <= high {
			best = wrap(start, end)
		}
		if best > max(step, motionLoopVisible) {
			for a := low; a <= high; a++ {
				for b := clip.LoopEnd - motionLoopReach; b <= last; b++ {
					if b > a+motionLoopReach {
						if d := wrap(a, b); d < best {
							start, end, best = a, b, d
						}
					}
				}
			}
		}
		clip.LoopStart, clip.LoopEnd = start, end

		// A start part that cuts into the loop section continues at the loop frame whose two frames before match its
		// last two, wrapping through the end of the section.
		clip.LoopEntry = start
		if !cut || start-2 < first {
			continue
		}
		before := func(f, n int) int { return start + (f-n-start+(end-start)*2)%(end-start) }
		cost := func(entry int) float64 {
			return dist(start-1, before(entry, 1)) + dist(start-2, before(entry, 2))
		}
		best = cost(start)
		for entry := start + 1; entry < end; entry++ {
			if d := cost(entry); d < best {
				clip.LoopEntry, best = entry, d
			}
		}
	}
	return nil
}

// posedJoints returns where bones move the rest position of each of nodes.
func posedJoints(bones [][12]float32, rest [][3]float64, nodes []int) [][3]float64 {
	joints := make([][3]float64, len(nodes))
	for j, i := range nodes {
		bone := &bones[i]
		for row := range 3 {
			joints[j][row] = float64(bone[row*4])*rest[i][0] + float64(bone[row*4+1])*rest[i][1] +
				float64(bone[row*4+2])*rest[i][2] + float64(bone[row*4+3])
		}
	}
	return joints
}

// jointDistance is the mean squared distance between the joints of two poses.
func jointDistance(a, b [][3]float64) float64 {
	var sum float64
	for i := range a {
		for k := range 3 {
			sum += (a[i][k] - b[i][k]) * (a[i][k] - b[i][k])
		}
	}
	return sum / float64(max(len(a), 1))
}

// jointBend is the mean squared second difference of the joints over three poses shown one after another: how far
// the middle one strays from halfway between its neighbours.
func jointBend(a, b, c [][3]float64) float64 {
	var sum float64
	for i := range a {
		for k := range 3 {
			d := a[i][k] - 2*b[i][k] + c[i][k]
			sum += d * d
		}
	}
	return sum / float64(max(len(a), 1))
}
