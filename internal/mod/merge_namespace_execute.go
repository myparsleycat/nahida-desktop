package mod

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/modini"
)

func (m *Mod) executeNamespaceMerge(
	ctx context.Context,
	node MergePlanNode,
	packs []MergePackClassification,
	request MergeModsRequest,
	created *[]mergeRollback,
) (string, error) {
	workingPacks := packs
	if request.Placement == "in_place" {
		var err error
		workingPacks, err = enablePackFolders(packs, created)
		if err != nil {
			return "", err
		}
	}
	namespacePacks := make([]MergePackClassification, 0, len(workingPacks))
	for _, pack := range workingPacks {
		if pack.Family == "namespace_merge" {
			namespacePacks = append(namespacePacks, pack)
		}
	}
	host := workingPacks[0]
	if len(namespacePacks) > 0 {
		host = namespacePacks[0]
		for _, pack := range namespacePacks {
			if pack.PrimaryIniPath != nil && isMasterIniPath(*pack.PrimaryIniPath) {
				host = pack
				break
			}
		}
	}
	hostMasterPath := ""
	if host.PrimaryIniPath != nil && isMasterIniPath(*host.PrimaryIniPath) {
		hostMasterPath = *host.PrimaryIniPath
	}

	var masterDir string
	var iniRoots []string
	existingMasterPath := ""
	var disableRoots []string
	if request.Placement == "new_folder" {
		var err error
		masterDir, err = createUniqueMergeFolder(request.GroupPath, node.Name, created)
		if err != nil {
			return "", err
		}
		names, err := enabledMergeNames(workingPacks, masterDir)
		if err != nil {
			return "", err
		}
		for i, pack := range workingPacks {
			destination := filepath.Join(masterDir, names[i])
			if err := copyMergePack(ctx, pack.Path, destination); err != nil {
				return "", err
			}
			*created = append(*created, mergeRollback{kind: "remove", path: destination})
			iniRoots = append(iniRoots, destination)
			if err := disableOriginalForMerge(pack.Path, created); err != nil {
				return "", err
			}
		}
		disableRoots = []string{masterDir}
	} else {
		if hostMasterPath != "" {
			masterDir = filepath.Dir(hostMasterPath)
		} else {
			masterDir = host.Path
		}
		for _, pack := range workingPacks {
			if hostMasterPath == "" || pack.Path != host.Path {
				iniRoots = append(iniRoots, pack.Path)
			}
		}
		existingMasterPath = hostMasterPath
		for _, pack := range workingPacks {
			disableRoots = append(disableRoots, pack.Path)
		}
	}

	name, err := sanitizeMergeToken(node.Name)
	if err != nil || name == "" {
		name, err = sanitizeMergeToken(request.PackName)
	}
	if err != nil {
		return "", err
	}

	var existingChildren []string
	if existingMasterPath != "" {
		existingChildren, err = collectNamespaceChildren(ctx, existingMasterPath, request.GroupPath)
		if err != nil {
			return "", err
		}
	}
	sources, err := buildNamespaceSources(ctx, iniRoots, existingChildren, node.IncludeVanilla)
	if err != nil {
		return "", err
	}
	if len(sources) == 0 {
		return "", errors.New("NAMESPACE_MERGE_NEEDS_CHILD")
	}
	masterPath, err := writeNamespaceMerge(ctx, namespaceMergeOptions{
		masterDir:          masterDir,
		name:               name,
		sources:            sources,
		forwardKey:         node.ForwardKey,
		backKey:            node.BackKey,
		includeVanilla:     node.IncludeVanilla,
		existingMasterPath: existingMasterPath,
		created:            created,
	})
	if err != nil {
		return "", err
	}
	if err := disableForeignMasters(disableRoots, masterPath, created); err != nil {
		return "", err
	}
	return filepath.Dir(masterPath), nil
}

func wrapNamespaceHashes(text, name string, index int) string {
	doc := modini.ParseString(text)
	last := len(doc.Lines) - 1
	unterminated := last >= 0 && doc.LineEnding(last) == ""
	if unterminated {
		// A newly inserted endif can move the former final line into the body.
		doc.Lines[last] += doc.EOL()
	}

	output := make([]string, 0, len(doc.Lines)+8)
	priority := fmt.Sprintf("match_priority = %d", index) + doc.EOL()
	condition := fmt.Sprintf("if $\\%s\\Master\\swapvar==%d", name, index) + doc.EOL()
	end := "endif" + doc.EOL()
	start := 0
	for section := range doc.Sections() {
		hash := doc.AssignmentIndex(section, "hash")
		if hash < 0 {
			continue
		}

		// Commands above the hash switch with the rest of its override.
		output = append(output, doc.Lines[start:section.Header+1]...)
		body := doc.Lines[section.Header+1 : section.End]
		hash -= section.Header + 1
		for {
			next := len(body)
			for i := hash + 1; i < len(body); i++ {
				key, _, ok := modini.AssignmentParts(body[i])
				if ok && strings.EqualFold(key, "hash") {
					next = i
					break
				}
			}

			output = append(output, body[hash], priority)
			commands := make([]string, 0, next)
			lastCode := -1
			for i, raw := range body[:next] {
				if i == hash {
					continue
				}
				line := modini.ParseLine(raw)
				switch {
				case strings.EqualFold(line.Key, "match_priority"):
					continue
				case isOverrideMatchKey(line.Key):
					output = append(output, strings.TrimLeft(raw, " \t"))
					continue
				case line.Kind != modini.Blank && line.Kind != modini.Comment:
					lastCode = len(commands)
					raw = "\t" + raw
				}
				commands = append(commands, raw)
			}
			if lastCode == -1 {
				lastCode = len(commands) - 1
			}
			output = append(output, condition)
			output = append(output, commands[:lastCode+1]...)
			output = append(output, end)
			output = append(output, commands[lastCode+1:]...)
			if (next < len(body) || section.End < len(doc.Lines)) && strings.TrimSpace(output[len(output)-1]) != "" {
				output = append(output, doc.EOL())
			}
			if next == len(body) {
				break
			}
			body, hash = body[next:], 0
		}
		start = section.End
	}
	if start == 0 {
		return text
	}
	output = append(output, doc.Lines[start:]...)
	if unterminated {
		output[len(output)-1] = strings.TrimSuffix(output[len(output)-1], "\r")
	}
	return doc.WithLines(output).String()
}

var overrideMatchKeys = map[string]bool{
	"match_first_index": true, "match_index_count": true, "match_byte_width": true,
	"match_stride": true, "match_type": true, "match_usage": true, "match_format": true,
	"match_width": true, "match_height": true, "filter_index": true, "allow_duplicate_hash": true,
}

func isOverrideMatchKey(key string) bool {
	return overrideMatchKeys[strings.ToLower(key)]
}
