package modelviewer

import (
	"bytes"
	"crypto/sha256"
	"maps"
	"strconv"
	"strings"
)

type modelViewerStreamOutput struct {
	data         []byte
	stride       int
	surfaceFiles map[string][32]byte
}

type modelViewerStreamCopy struct {
	name   string
	output modelViewerStreamOutput
}

type modelViewerStreamReplays struct {
	outputs   map[string]modelViewerStreamOutput
	ambiguous map[string]bool
}

// Ordered three-valued logic: false < unknown < true. min/max implement AND/OR.
type modelViewerStreamBranch struct {
	active, seen    int
	uncertain       bool
	positionChanged bool
	position        string
	boundStream     bool
	otherStreamArm  bool
}

func modelViewerStreamCondition(expression string) int {
	tokens, err := tokenizeModelViewerExpression(expression)
	if err != nil {
		return 1
	}
	for _, token := range tokens {
		if token.kind == "identifier" {
			return 1
		}
	}
	value, err := evaluateModelViewerExpression(expression, nil)
	if err != nil {
		return 1
	}
	if modelViewerTruthy(value) {
		return 2
	}
	return 0
}

// Recover bind-pose positions for linear stream-output replay lists. GPU skinning
// is deliberately not emulated: draw order supplies the output vertex addresses.
// Only direct file-backed draws at the binding's branch depth are accepted.
func collectModelViewerStreamOutputs(
	modDir string,
	sections []modINISection,
	resources map[string]modelViewerResource,
	cache *modelViewerBufferCache,
) modelViewerStreamReplays {
	outputs := make(map[string]modelViewerStreamOutput)
	ambiguous := make(map[string]bool)
	aliases := make(map[string][]string)
	var allocated int64
	store := func(name string, stream modelViewerStreamOutput) {
		if previous, exists := outputs[name]; exists &&
			(previous.stride != stream.stride || !bytes.Equal(previous.data, stream.data)) {
			ambiguous[name] = true
		}
		outputs[name] = stream
	}
	for _, section := range sections {
		position, target := "", ""
		depth, bindDepth := 0, 0
		invalid := false
		stream := modelViewerStreamOutput{}
		var copies []modelViewerStreamCopy
		var branches []modelViewerStreamBranch
		// A stream is kept only when every draw ran at the depth that bound it and
		// the branch around that binding closed; a replay that is not a plain
		// linear list would make the recovered positions guesswork.
		release := func(closed bool) {
			if target == "" {
				return
			}
			if invalid || !closed {
				ambiguous[target] = true
				for _, snapshot := range copies {
					ambiguous[snapshot.name] = true
				}
			} else if len(stream.data) > 0 {
				store(target, stream)
				for _, snapshot := range copies {
					store(snapshot.name, snapshot.output)
				}
			}
			target, stream, invalid = "", modelViewerStreamOutput{}, false
			copies = nil
		}
		for _, raw := range section.Lines {
			line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
			lower := strings.ToLower(line)
			switch {
			case strings.HasPrefix(lower, "if "):
				depth++
				condition := modelViewerStreamCondition(strings.TrimSpace(line[3:]))
				branches = append(branches, modelViewerStreamBranch{
					active: condition, seen: condition, uncertain: condition == 1, position: position,
				})
				continue
			case lower == "endif":
				if len(branches) == 0 {
					continue
				}
				frame := branches[len(branches)-1]
				if frame.uncertain && frame.positionChanged {
					position = ""
				}
				branches = branches[:len(branches)-1]
				depth--
				continue
			case lower == "else" || strings.HasPrefix(lower, "else if ") || strings.HasPrefix(lower, "elif "):
				if len(branches) == 0 {
					continue
				}
				condition := 2
				if lower != "else" {
					expression := strings.TrimSpace(line[5:])
					if strings.HasPrefix(lower, "else if ") {
						expression = strings.TrimSpace(line[8:])
					}
					condition = modelViewerStreamCondition(expression)
				}
				frame := &branches[len(branches)-1]
				frame.active = min(2-frame.seen, condition)
				frame.seen = max(frame.seen, condition)
				frame.uncertain = frame.uncertain || frame.active == 1
				// Captures in this arm cannot read a binding from another arm.
				frame.otherStreamArm = frame.boundStream
				if frame.uncertain {
					position = frame.position
				}
				// Only an unresolved condition can change which draws ran
				// around the binding: a deterministic arm switch, such as the
				// inactive else of a constant if, keeps the stream valid.
				if target != "" && depth <= bindDepth && frame.uncertain {
					invalid = true
				}
				continue
			}
			active := 2
			boundInOtherArm := false
			for _, branch := range branches {
				active = min(active, branch.active)
				boundInOtherArm = boundInOtherArm || branch.otherStreamArm
			}
			if active == 0 {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
			resource := modelViewerNormalizeKey(modelViewerResourceToken(value))
			copied := strings.HasPrefix(strings.ToLower(value), "copy ")
			referenced := strings.HasPrefix(strings.ToLower(value), "ref ")
			if strings.HasPrefix(key, "resource") && resource != "" && (copied || referenced) {
				name := modelViewerNormalizeKey(modelViewerResourceToken(key))
				if name != resource {
					aliases[name] = appendUniqueModelViewer(aliases[name], resource)
				}
			}
			if target != "" && !boundInOtherArm && strings.HasPrefix(key, "resource") {
				name, reference := modelViewerStreamCaptureTarget(line)
				destination, exists := resources[name]
				if exists && destination.Filename == "" {
					switch {
					case invalid || depth != bindDepth || !reference && len(stream.data) == 0 ||
						destination.Stride != 0 && destination.Stride != resources[target].Stride:
						ambiguous[name] = true
					case reference:
						if name != target {
							aliases[name] = appendUniqueModelViewer(aliases[name], target)
						}
					default:
						output := stream
						output.data = output.data[:len(output.data):len(output.data)]
						output.surfaceFiles = maps.Clone(stream.surfaceFiles)
						copies = append(copies, modelViewerStreamCopy{name: name, output: output})
					}
				}
			}
			switch key {
			case "so0", "pre so0":
				release(depth == bindDepth)
				target, bindDepth = resource, depth
				for index := range branches {
					branches[index].boundStream = target != ""
					branches[index].otherStreamArm = false
				}
			case "vb0":
				position = resource
				for index := range branches {
					branches[index].positionChanged = true
				}
				if target != "" && depth != bindDepth {
					invalid = true
				}
			case "run", "drawindexed", "drawindexedinstanced", "drawauto":
				if target != "" {
					invalid = true
				}
			case "draw":
				if target == "" || invalid {
					continue
				}
				args := strings.Split(value, ",")
				if len(args) != 2 || depth != bindDepth {
					invalid = true
					continue
				}
				count, countErr := strconv.Atoi(strings.TrimSpace(args[0]))
				start, startErr := strconv.Atoi(strings.TrimSpace(args[1]))
				input := resources[position]
				output := resources[target]
				if countErr != nil || startErr != nil || count <= 0 || start < 0 || input.Stride < 12 ||
					output.Stride != input.Stride || input.Filename == "" || output.Filename != "" ||
					(stream.stride != 0 && stream.stride != input.Stride) {
					invalid = true
					continue
				}
				data, readOK := readModelViewerObjectBuffer(modDir, input, cache)
				if !readOK || len(data)%input.Stride != 0 || start > len(data)/input.Stride ||
					count > len(data)/input.Stride-start ||
					int64(count)*int64(input.Stride) > maxModelViewerBufferFileBytes-int64(len(stream.data)) {
					invalid = true
					continue
				}
				if int64(count)*int64(input.Stride) > maxModelViewerTotalBufferBytes-allocated {
					invalid = true
					continue
				}
				allocated += int64(count) * int64(input.Stride)
				stream.stride = input.Stride
				if cache.hashSources {
					if stream.surfaceFiles == nil {
						stream.surfaceFiles = make(map[string][32]byte)
					}
					path, _ := cache.modBufferPath(modDir, input.Filename)
					stream.surfaceFiles[path] = sha256.Sum256(data)
				}
				stream.data = append(stream.data, data[start*input.Stride:(start+count)*input.Stride]...)
			}
		}
		// A command list may end on the draw itself: the stream is complete once
		// no branch opened after the binding is still open.
		release(depth <= bindDepth)
	}
	// A snapshot and an alias can expose different points in the replay. With
	// no single source, neither the destination nor its aliases can be used.
	for name, sources := range aliases {
		if _, stored := outputs[name]; stored || len(sources) > 1 {
			ambiguous[name] = true
		}
	}
	for name := range ambiguous {
		delete(outputs, name)
	}
	for range maxModelViewerResourceAliasDepth {
		changed := false
		for name, sources := range aliases {
			if _, exists := outputs[name]; exists || ambiguous[name] {
				continue
			}
			if source := sources[0]; ambiguous[source] {
				ambiguous[name] = true
				changed = true
			} else if stream, ok := outputs[source]; ok {
				outputs[name] = stream
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return modelViewerStreamReplays{outputs: outputs, ambiguous: ambiguous}
}
