package modelviewer

import "strings"

// HairIB identifies the pass that suppresses the game's own hair in XXMI exports. The sibling draws
// under the same hash can also replace the index buffer, or merely change the original hair's textures.
func collectModelViewerOriginalHairOverrides(
	sections []modINISection,
	variables modelViewerConditionVariables,
) (map[string]ModelViewerDNF, error) {
	var overrides map[string]ModelViewerDNF
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		lod := modelViewerDotLODRE.FindStringSubmatchIndex(section.Name)
		if lod == nil || section.Name[lod[2]:lod[3]] != "0" ||
			!strings.HasSuffix(strings.ToLower(section.Name[:lod[0]]), "hairib") {
			continue
		}
		hash := strings.ToLower(modelViewerSectionValue(section, "hash"))
		if hash != "" {
			if overrides == nil {
				overrides = make(map[string]ModelViewerDNF)
			}
			overrides[hash] = nil
		}
	}
	if len(overrides) == 0 {
		return nil, nil
	}

	roots := newModelViewerSymbolicRootScanner(sections, variables)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") || isModelViewerPreviewSkippedOverride(section.Name) {
			continue
		}
		hash := strings.ToLower(modelViewerSectionValue(section, "hash"))
		previous, known := overrides[hash]
		if !known || modelViewerDNFIsTrue(previous) {
			continue
		}
		var conditions ModelViewerDNF
		_, scanned, err := roots.scan(section, &conditions)
		if err != nil {
			return nil, err
		}
		overrides[hash] = normalizeModelViewerDNFWithDomains(
			modelViewerDNFOr(previous, conditions),
			scanned.domains,
		)
	}
	return overrides, nil
}
