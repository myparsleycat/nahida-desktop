package modelviewer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/appdata"
)

type embeddedTexture struct {
	color, alpha []byte
}

type propWindow struct {
	From          float64 `json:"from"`
	To            float64 `json:"to"`
	AnimatedScale bool    `json:"animatedScale"`
}

type propRig struct {
	motion      CharacterMotion
	roots       []int
	attachments []propAttachment
	bindings    []propBinding
}

type propBinding struct {
	joint   int
	inverse motionAffine
}

type propAttachment struct {
	bone  int
	moves map[string]propWindow
}

func (a propAttachment) visible(clip string, frame int, fps float64, animated bool) bool {
	if a.moves == nil {
		return animated
	}
	window, ok := a.moves[clip]
	return ok && frame >= int(math.Round(window.From*fps)) && frame <= int(math.Round(window.To*fps))
}

func (t *Service) loadCharacterProps(
	ctx context.Context,
	m *CharacterMotion,
	entry characterFileEntry,
	progress CharacterFileProgress,
) error {
	if !entry.valid() {
		return errors.New("invalid character props entry")
	}
	destination, err := t.appData.Resolve(filepath.Join(appdata.CharacterOriginalDir, filepath.FromSlash(entry.File)))
	if err != nil {
		return err
	}
	data, err := t.cachedCharacterFile(ctx, t.originalFiles, characterOriginalBaseURL, entry, destination, progress)
	if err != nil {
		return err
	}
	return t.readProps(m, data, entry.SHA256)
}

func (t *Service) readProps(m *CharacterMotion, data []byte, digest string) error {
	glb, err := t.gunzipGLB(data, characterOriginalMaxGLB, "character motion")
	if err != nil {
		return err
	}
	doc, bin, err := splitCharacterGLB(glb)
	if err != nil {
		return err
	}
	if doc.Extras.Format != 3 || !strings.EqualFold(doc.Extras.Game, m.Game) || doc.Extras.Character != m.Character ||
		doc.Extras.FPS != m.FPS {
		return errors.New("props do not match character motion")
	}
	if len(doc.Nodes)+len(m.nodes) > 65535 {
		return errors.New("too many character and prop nodes")
	}

	// Accessor and material indices are specific to the exact published GLB, including archived wallpapers.
	emitters := doc.Extras.Emitters
	if emitters == nil {
		legacy, err := legacyEffects()
		if err != nil {
			return fmt.Errorf("parse legacy character effects: %w", err)
		}
		settings := legacy[strings.ToLower(digest)]
		emitters = settings.Emitters
		for i, opacity := range settings.Opacity {
			if i < 0 || i >= len(doc.Materials) || doc.Materials[i].Extras.Effect == nil {
				return fmt.Errorf("invalid legacy effect material %d", i)
			}
			doc.Materials[i].Extras.Effect.Tint[3] = opacity
		}
	}

	accessor := func(index, components int) ([]float32, error) {
		return readCharacterAccessor(doc, bin, index, components)
	}
	rig := &propRig{motion: CharacterMotion{Game: m.Game, FPS: m.FPS, unit: m.unit, toMod: m.toMod}}
	r := &rig.motion
	if err := r.readNodes(doc); err != nil {
		return err
	}
	if err := r.readClips(doc, accessor); err != nil {
		return err
	}
	if err := rig.attach(m, doc); err != nil {
		return err
	}
	fps := float32(m.FPS)
	loops := make(map[string]CharacterEffectLoop, len(m.Clips))
	for _, clip := range m.Clips {
		start, end := clip.LoopStart, clip.PartFrames(clip.LoopStart)[1]
		loops[clip.Name] = CharacterEffectLoop{Start: float32(start) / fps, End: float32(end) / fps, FPS: fps}
	}

	images := make(map[string][]byte, len(doc.Extras.Embedded))
	imageViews := make(map[int][]byte)
	for name, index := range doc.Extras.Embedded {
		if index < 0 || index >= len(doc.BufferViews) {
			return fmt.Errorf("invalid prop image %q", name)
		}
		view := doc.BufferViews[index]
		if view.ByteOffset < 0 || view.ByteLength <= 0 || view.ByteLength > len(bin)-view.ByteOffset {
			return fmt.Errorf("invalid prop image range %q", name)
		}
		if imageViews[index] == nil {
			imageViews[index] = slices.Clone(bin[view.ByteOffset:][:view.ByteLength])
		}
		images[name] = imageViews[index]
	}

	type particleGroup struct {
		clip      string
		id, limit int
	}
	groups := make(map[particleGroup][][]characterParticleTrack)
	particleTracks := make(map[int][]characterParticleTrack)
	model := &CharacterOriginal{Game: m.Game, Character: m.Character}
	slots := make(map[propBinding]int)
	for i, node := range doc.Nodes {
		if node.Mesh == nil {
			continue
		}
		if *node.Mesh < 0 || *node.Mesh >= len(doc.Meshes) || node.Skin == nil || *node.Skin < 0 ||
			*node.Skin >= len(doc.Skins) {
			return fmt.Errorf("invalid prop mesh at node %d", i)
		}
		skin := doc.Skins[*node.Skin]

		// A root's scale can be zero until its visibility window opens. Its pose supplies the transform.
		toMod := motionIdentity()
		if i != rig.roots[i] {
			toMod = r.nodes[i].rest.affine()
		}
		for k := range 4 {
			toMod[k] = -toMod[k]
		}
		inverse, ok := toMod.inverse()
		if !ok {
			return fmt.Errorf("singular prop mesh %d", i)
		}
		var matrices []float32
		if skin.InverseBindMatrices != nil {
			matrices, err = accessor(*skin.InverseBindMatrices, 16)
			if err != nil {
				return err
			}
			if len(matrices) != len(skin.Joints)*16 {
				return fmt.Errorf("invalid prop bind count at node %d", i)
			}
		}
		joints := make([]int, len(skin.Joints))
		for j, joint := range skin.Joints {
			if joint < 0 || joint >= len(r.nodes) {
				return fmt.Errorf("invalid prop joint %d", joint)
			}
			bind := motionIdentity()
			if matrices != nil {
				bind = motionInverseBind(matrices[j*16:])
			}
			binding := propBinding{joint, bind.mul(inverse)}
			slot, ok := slots[binding]
			if !ok {
				slot = len(m.nodes) + len(rig.bindings)
				if slot >= 65535 {
					return errors.New("too many character and prop bones")
				}
				slots[binding] = slot
				rig.bindings = append(rig.bindings, binding)
			}
			joints[j] = slot
		}

		var particles map[string][]characterParticleTrack
		if effect := node.Extras.Effect; effect != nil && effect.Clips != nil {
			particles = make(map[string][]characterParticleTrack, len(effect.Clips))
			for clip, index := range effect.Clips {
				if tracks, ok := particleTracks[index]; ok {
					particles[clip] = tracks
					continue
				}
				values, err := accessor(index, 4)
				if err != nil {
					return err
				}
				emitter := emitters[index]
				tracks, err := emitter.readParticleTracks(values, loops[clip])
				if err != nil {
					return fmt.Errorf("effect node %d in %s: %w", i, clip, err)
				}
				particles[clip] = tracks
				particleTracks[index] = tracks
				if emitter.Group > 0 {
					group := particleGroup{clip, emitter.Group, emitter.MaxParticles}
					groups[group] = append(groups[group], tracks)
				}
			}
		}
		root := rig.roots[i]
		for k, primitive := range doc.Meshes[*node.Mesh].Primitives {
			part, err := readOriginalPart(doc, m.Game, *node.Mesh, k, joints, toMod, accessor)
			if err != nil {
				return fmt.Errorf("prop mesh %d: %w", i, err)
			}
			part.Mesh = doc.Nodes[rig.bindings[root].joint].Name
			part.PropRoot = len(m.nodes) + root
			var material *CharacterEffectMaterial
			if index := primitive.Material; index != nil && *index >= 0 && *index < len(doc.Materials) {
				material = doc.Materials[*index].Extras.Effect
			}
			if material != nil {
				part.Effect = &CharacterEffect{CharacterEffectMaterial: *material, particles: particles}
			} else if node.Extras.Effect != nil {
				return fmt.Errorf("missing effect material at node %d", i)
			}
			for slot, texture := range part.Textures {
				image := &embeddedTexture{color: images[texture.Color.File]}
				if texture.Alpha != nil {
					image.alpha = images[texture.Alpha.File]
				}
				if image.color == nil || texture.Alpha != nil && image.alpha == nil {
					return fmt.Errorf("missing embedded prop texture %s", texture.Name)
				}
				texture.embedded = image
				part.Textures[slot] = texture
			}
			model.Parts = append(model.Parts, part)
		}
	}
	for group, variants := range groups {
		limitLoopParticles(group.limit, loops[group.clip], variants...)
	}
	m.Props, m.propRig = model, rig
	return nil
}

func (rig *propRig) attach(m *CharacterMotion, doc *characterGLTF) error {
	r := &rig.motion
	byName := make(map[string]CharacterMotionClip, len(r.Clips))
	for _, clip := range r.Clips {
		byName[clip.Name] = clip
	}
	r.Clips = make([]CharacterMotionClip, len(m.Clips))
	for i, clip := range m.Clips {
		r.Clips[i] = byName[clip.Name]
	}

	rig.roots = make([]int, len(r.nodes))
	for _, i := range r.nodeOrder {
		if parent := r.nodes[i].parent; parent >= 0 {
			rig.roots[i] = rig.roots[parent]
			continue
		}
		// Root slots precede the skin bindings so a hidden attachment suppresses all of its joints.
		rig.roots[i] = len(rig.attachments)
		rig.bindings = append(rig.bindings, propBinding{i, motionIdentity()})
		node := doc.Nodes[i]
		bone := -1
		if name := node.Extras.Attach; name != "" {
			bone = slices.Index(m.names, name)
			if bone < 0 {
				if strings.HasPrefix(node.Name, "fx_") {
					// Some outfit skeletons omit a trail anchor present on the base model.
					rig.attachments = append(rig.attachments, propAttachment{bone: -1, moves: map[string]propWindow{}})
					continue
				}
				return fmt.Errorf("missing prop attachment %q", name)
			}
		}
		rig.attachments = append(rig.attachments, propAttachment{bone: bone, moves: node.Extras.Moves})
		if r.nodes[i].rest.s != [3]float64{} {
			continue
		}
		for c, clip := range m.Clips {
			window, ok := node.Extras.Moves[clip.Name]
			if ok && !window.AnimatedScale && window.To > window.From {
				r.Clips[c].channels = append(
					r.Clips[c].channels,
					motionChannel{node: i, path: motionScale, values: []float32{1, 1, 1}},
				)
			}
		}
	}
	return nil
}

// BoneCount includes the prop palette appended after the character's own nodes.
func (m *CharacterMotion) BoneCount() int {
	n := len(m.nodes)
	if m.propRig != nil {
		n += len(m.propRig.bindings)
	}
	return n
}

func (p *CharacterMotionPose) evaluateProps(
	hold float64,
	seams []CharacterMotionSeam,
	clip, frame, next int,
	t float64,
	out [][12]float32,
) error {
	m := p.motion
	rig := m.propRig
	if p.props == nil {
		p.props = rig.motion.NewPose()
	}
	if err := p.props.sample(hold, seams, clip, frame, next, t); err != nil {
		return err
	}

	name := m.Clips[clip].Name
	animated := rig.motion.Clips[clip].Name != ""
	clear(out)
	for slot, binding := range rig.bindings {
		i := binding.joint
		root := rig.roots[i]
		attachment := rig.attachments[root]
		if slot == root {
			if !attachment.visible(name, frame, m.FPS, animated) || p.props.local[i].s == [3]float64{} {
				continue
			}
		} else if out[root] == [12]float32{} {
			continue
		}
		world := p.props.world[i]
		if bone := attachment.bone; bone >= 0 {
			world = p.world[bone].mul(world)
		}
		matrix := m.toMod.mul(world).mul(binding.inverse)
		for k, v := range matrix {
			out[slot][k] = float32(v)
		}
	}
	return nil
}
