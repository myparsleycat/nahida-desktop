package modelviewer

import (
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

type modelViewerBufferFile struct {
	path, format string
	stride       int
}

func modelViewerBufferFileOf(resource modelViewerResource) modelViewerBufferFile {
	return modelViewerBufferFile{
		path: platform.PathFoldKey(
			resource.Filename,
		),
		format: strings.ToUpper(resource.Format),
		stride: resource.Stride,
	}
}

type modelViewerVertexCapture struct {
	section       string
	dottedSection bool
	positionsByIB map[modelViewerVertexCaptureIB][]modelViewerSymbolicAssignment
}

type modelViewerVertexCaptureIB struct {
	file   modelViewerBufferFile
	dotLOD bool
}

type modelViewerVertexCaptureScan struct {
	target     string
	changedVB0 ModelViewerDNF
	conditions ModelViewerDNF
}

func collectModelViewerVertexCaptures(
	sections []modINISection,
	variables modelViewerConditionVariables,
	records []modelViewerDirectDrawRecord,
	resources map[string]modelViewerResource,
	streams modelViewerStreamReplays,
	streamPositions map[string][]modelViewerSymbolicAssignment,
) (map[string]modelViewerVertexCapture, error) {
	var writers map[string]int
	var readers map[string]map[bool][]string
	for _, record := range records {
		target := modelViewerNormalizeKey(record.state.vb0)
		resource, declared := resources[target]
		_, replayed := streams.outputs[target]
		if !declared || resource.Filename != "" || replayed || streams.ambiguous[target] ||
			len(streamPositions[target]) != 0 {
			continue
		}
		if writers == nil {
			writers = make(map[string]int)
			readers = make(map[string]map[bool][]string)
		}
		writers[target] = 0
		dotLOD := modelViewerDotLODRE.MatchString(record.sectionName)
		if readers[target] == nil {
			readers[target] = make(map[bool][]string)
		}
		ib := modelViewerNormalizeKey(record.state.ib)
		if !slices.Contains(readers[target][dotLOD], ib) {
			readers[target][dotLOD] = append(readers[target][dotLOD], ib)
		}
	}
	if len(writers) == 0 {
		return nil, nil
	}

	skippedLists := collectModelViewerSkippedLODCommands(sections)
	positionOverrides := make(map[string][]modINISection)
	for index, section := range sections {
		if skippedLists[modelViewerNormalizeKey(section.Header+section.Name)] {
			continue
		}
		override := strings.EqualFold(section.Header, "TextureOverride")
		if override {
			if isModelViewerPreviewSkippedOverride(section.Name) {
				continue
			}
			name := modelViewerDotLODRE.ReplaceAllString(section.Name, "")
			for _, suffix := range []string{"Blend", "Position"} {
				if component, ok := trimModelViewerOverrideSuffix(name, suffix); ok {
					key := modelViewerNormalizeKey(component)
					positionOverrides[key] = append(positionOverrides[key], section)
				}
			}
		}
		for _, line := range section.Lines {
			key, value, ok := modini.AssignmentParts(line)
			if !ok {
				continue
			}
			phase, assignment := splitModelViewerAssignmentTarget(key)
			target := modelViewerNormalizeKey(modelViewerResourceToken(assignment))
			previous, wanted := writers[target]
			if !wanted {
				continue
			}
			// An additional write can replace the inherited buffer between draws.
			writers[target] = -1
			if previous == 0 && override && phase != "post" &&
				modelViewerVB0CaptureRE.MatchString(value) {
				writers[target] = index + 1
			}
		}
	}

	roots := newModelViewerSymbolicRootScanner(sections, variables)
	output := make(map[string]modelViewerVertexCapture)
	positions := make(map[string][]modelViewerSymbolicAssignment)
	for target, writer := range writers {
		if writer <= 0 {
			continue
		}
		section := sections[writer-1]
		capture := modelViewerVertexCaptureScan{target: target}
		roots.vertexCapture = &capture
		state, _, err := roots.scan(section, nil)
		roots.vertexCapture = nil
		if err != nil {
			return nil, err
		}
		if len(capture.conditions) == 0 {
			continue
		}
		result := modelViewerVertexCapture{
			section:       section.Name,
			dottedSection: modelViewerDotLODRE.MatchString(section.Name),
			positionsByIB: make(map[modelViewerVertexCaptureIB][]modelViewerSymbolicAssignment),
		}
		readerIBs := readers[target]
		if result.dottedSection {
			readerIBs = map[bool][]string{true: append(slices.Clone(readerIBs[true]), readerIBs[false]...)}
		}
		explicitIBs := state.buffers["ib"]
		hasExplicitIB := slices.ContainsFunc(explicitIBs, func(binding modelViewerSymbolicAssignment) bool {
			return !binding.cleared
		})
		captureIBName := modelViewerDotLODRE.ReplaceAllString(section.Name, "") + "IB"
		for dotLOD, names := range readerIBs {
			componentOf := func(ibResource string) string {
				return modelViewerNormalizeKey(modelViewerComponentFromIB(ibResource, dotLOD))
			}
			bindings := explicitIBs
			if !hasExplicitIB {
				bindings = nil
				// A pass that suppresses the game's draw can still capture its vertex buffer.
				for _, name := range names {
					ib := resources[name]
					if ib.Filename != "" && strings.EqualFold(modelViewerIBBaseName(ib.Name, dotLOD), captureIBName) {
						bindings = append(bindings, modelViewerSymbolicAssignment{
							resource: name, conditions: modelViewerDNFTrue(),
						})
					}
				}
			}
			// A pass can bind its IB after capturing vb0. Competing IBs in the same state cannot identify that capture.
			for _, binding := range unambiguousModelViewerBufferFiles(bindings, resources, componentOf) {
				scope, exact := modelViewerExactDNFAnd(capture.conditions, binding.conditions)
				if !exact || len(scope) == 0 {
					continue
				}
				ib := resources[modelViewerNormalizeKey(binding.resource)]
				component := componentOf(ib.Name)
				if _, cached := positions[component]; !cached {
					candidates, err := collectModelViewerCapturedPositionOverrides(roots, positionOverrides[component])
					if err != nil {
						return nil, err
					}
					positions[component] = candidates
				}
				key := modelViewerVertexCaptureIB{file: modelViewerBufferFileOf(ib), dotLOD: dotLOD}
				for _, position := range positions[component] {
					conditions, exact := modelViewerExactDNFAnd(scope, position.conditions)
					if exact && len(conditions) != 0 {
						result.positionsByIB[key] = append(result.positionsByIB[key], modelViewerSymbolicAssignment{
							resource: position.resource, conditions: conditions,
						})
					}
				}
			}
		}
		stride := resources[target].Stride
		for key, candidates := range result.positionsByIB {
			bindings := unambiguousModelViewerBufferFiles(candidates, resources, nil)
			bindings = slices.DeleteFunc(bindings, func(binding modelViewerSymbolicAssignment) bool {
				resource := resources[modelViewerNormalizeKey(binding.resource)]
				return resource.Stride < 12 || stride > 0 && stride != resource.Stride
			})
			if len(bindings) == 0 {
				delete(result.positionsByIB, key)
			} else {
				result.positionsByIB[key] = bindings
			}
		}
		if len(result.positionsByIB) != 0 {
			output[target] = result
		}
	}
	return output, nil
}

func collectModelViewerSkippedLODCommands(sections []modINISection) map[string]bool {
	skippedOverride := func(section modINISection) bool {
		return strings.EqualFold(section.Header, "TextureOverride") &&
			isModelViewerPreviewSkippedOverride(section.Name)
	}
	skipped, _ := walkModelViewerCommandSections(sections, skippedOverride, modelViewerNestedSectionName)
	if len(skipped) == 0 {
		return nil
	}
	active, complete := walkModelViewerCommandSections(sections, func(section modINISection) bool {
		return !strings.EqualFold(section.Header, "CommandList") &&
			!strings.EqualFold(section.Header, "CustomShader") && !skippedOverride(section)
	}, modelViewerNestedSectionName)
	if !complete {
		return nil
	}
	for name := range active {
		delete(skipped, name)
	}
	return skipped
}

func collectModelViewerCapturedPositionOverrides(
	roots *modelViewerSymbolicRootScanner, overrides []modINISection,
) ([]modelViewerSymbolicAssignment, error) {
	var candidates []modelViewerSymbolicAssignment
	for _, override := range overrides {
		var positionScan modelViewerVertexCaptureScan
		roots.vertexCapture = &positionScan
		bindings, _, err := roots.scan(override, nil)
		roots.vertexCapture = nil
		if err != nil {
			return nil, err
		}
		if len(bindings.buffers["ib"]) != 0 {
			continue
		}
		effective, unsure := effectiveModelViewerSymbolicAssignmentsWithin(
			bindings.buffers["vb0"],
			modelViewerDNFTrue(),
		)
		candidates = append(candidates, effective...)
		unsure = modelViewerDNFMergeExact(unsure, positionScan.changedVB0)
		if len(unsure) != 0 {
			candidates = append(candidates, modelViewerSymbolicAssignment{conditions: unsure})
		}
	}
	return candidates, nil
}

func unambiguousModelViewerBufferFiles(
	bindings []modelViewerSymbolicAssignment,
	resources map[string]modelViewerResource,
	componentOf func(string) string,
) []modelViewerSymbolicAssignment {
	type bindingKey struct {
		file      modelViewerBufferFile
		component string
	}
	type bufferBinding struct {
		file modelViewerBufferFile
		modelViewerSymbolicAssignment
	}
	var files []bufferBinding
	indices := make(map[bindingKey]int)
	for _, binding := range bindings {
		resource := resources[modelViewerNormalizeKey(binding.resource)]
		key := bindingKey{file: modelViewerBufferFileOf(resource)}
		if componentOf != nil {
			key.component = componentOf(resource.Name)
		}
		if index, exists := indices[key]; exists {
			files[index].conditions = modelViewerDNFMergeExact(files[index].conditions, binding.conditions)
			continue
		}
		indices[key] = len(files)
		files = append(files, bufferBinding{file: key.file, modelViewerSymbolicAssignment: binding})
	}
	var unambiguous []modelViewerSymbolicAssignment
	for _, binding := range files {
		if binding.file.path == "" {
			continue
		}
		for _, competing := range files {
			if competing.file == binding.file || !modelViewerDNFIntersects(binding.conditions, competing.conditions) {
				continue
			}
			remaining, exact := excludeModelViewerConditions(binding.conditions, competing.conditions)
			if !exact {
				binding.conditions = nil
				break
			}
			binding.conditions = remaining
		}
		if len(binding.conditions) != 0 {
			unambiguous = append(unambiguous, binding.modelViewerSymbolicAssignment)
		}
	}
	return unambiguous
}
