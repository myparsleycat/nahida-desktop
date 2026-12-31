package normalmap

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	marker = "; NormalFX"
	slot   = "ps-t94"
	reset  = slot + " = null"
	opens  = `if $\NormalFX\on == 1`
)

var (
	openRE    = regexp.MustCompile(`(?i)^\s*if\s+\$\\NormalFX\\on\s*==\s*1\s*$`)
	bindRE    = regexp.MustCompile(`(?i)^\s*ps-t94\s*=`)
	closeRE   = regexp.MustCompile(`(?i)^\s*endif\s*$`)
	diffuseRE = regexp.MustCompile(`(?i)diffuse`)
	variantRE = regexp.MustCompile(`\.\d+$`)
)

// boundMap returns the resource of the normal map the part has from this tool.
func boundMap(doc *gimifx.Document, part gimifx.Part) string {
	texts, _ := doc.PartLines(part)
	for _, text := range texts {
		if key, value := gimifx.KeyValue(text); key == slot && !strings.EqualFold(value, "null") {
			return value
		}
	}
	return ""
}

// disconnect removes the normal map lines of the part and the resource section
// they leave unused. The texture file stays.
func disconnect(doc *gimifx.Document, id string) {
	part, ok := doc.Part(id)
	if !ok {
		return
	}
	resource := boundMap(doc, part)
	texts, _ := doc.PartLines(part)
	drop := make([]bool, len(texts))
	for i := range texts {
		if !openRE.MatchString(texts[i]) {
			continue
		}
		end := i + 1
		for end < len(texts) && bindRE.MatchString(texts[end]) {
			end++
		}
		if end == i+1 || end == len(texts) || !closeRE.MatchString(texts[end]) {
			continue
		}
		start := i
		if i > 0 && strings.HasPrefix(strings.TrimSpace(texts[i-1]), marker) {
			start--
		}
		for k := start; k <= end; k++ {
			drop[k] = true
		}
	}
	for i, text := range texts {
		drop[i] = drop[i] || bindRE.MatchString(text)
	}
	doc.DropPartLines(part, drop)
	if resource != "" {
		doc.DropUnusedResource(resource)
	}
}

// connect gives the part the normal map in file, named relative to the INI.
func connect(doc *gimifx.Document, id, file string) {
	disconnect(doc, id)
	part, ok := doc.Part(id)
	if !ok {
		return
	}
	resources := doc.Resources()
	name := ""
	for _, key := range slices.Sorted(resourceNames(resources)) {
		resource := resources[key]
		if strings.Contains(key, "normal") && sameFile(resource.Values["filename"], file) {
			name = resource.Name
			break
		}
	}
	if name == "" {
		variant := variantRE.FindString(part.Name)
		base := "Resource" + strings.TrimSuffix(part.Name, variant) + "NormalMap"
		name = base + variant
		for n := 2; ; n++ {
			if _, taken := resources[strings.ToLower(name)]; !taken {
				break
			}
			name = base + "FX" + strconv.Itoa(n) + variant
		}
		doc.AppendSection(name, "filename = "+file)
		part, _ = doc.Part(id)
	}
	doc.InsertPartLines(part, []string{marker, opens, "    " + slot + " = " + name, "endif"}, reset)
}

func resourceNames(resources map[string]gimifx.Resource) func(func(string) bool) {
	return func(yield func(string) bool) {
		for name := range resources {
			if !yield(name) {
				return
			}
		}
	}
}

func sameFile(a, b string) bool {
	clean := func(name string) string { return strings.ToLower(strings.ReplaceAll(name, "/", `\`)) }
	return clean(a) == clean(b)
}

// mapFile names the normal map after the diffuse it is made from.
func mapFile(diffuse string) string {
	name := strings.TrimSuffix(diffuse, filepath.Ext(diffuse))
	if diffuseRE.MatchString(name) {
		return diffuseRE.ReplaceAllString(name, "NormalMap") + ".dds"
	}
	return name + "NormalMap.dds"
}
