package gimifx

import (
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

const glossMarker = "; StockingFX"

// GlossMask is one StockingFX texture slot with the resource bound to it.
type GlossMask struct {
	Slot     int
	Resource string
}

// GlossMasks lists the masks bound for an entry of Draws.
func (d *Document) GlossMasks(p Part) []GlossMask {
	var masks []GlossMask
	for _, i := range d.glossLines(p) {
		key, value := KeyValue(d.text.Lines[i])
		slot, err := strconv.Atoi(strings.TrimPrefix(key, "ps-t"))
		if err == nil && !strings.EqualFold(value, "null") {
			masks = append(masks, GlossMask{Slot: slot, Resource: value})
		}
	}
	return masks
}

func isGloss(text string) bool { return isGlossBind(text) || glossResetRE.MatchString(text) }

// glossLines finds the StockingFX lines of a draw: the ones around it, or all
// of the part when nothing else is drawn there.
func (d *Document) glossLines(p Part) []int {
	lines := d.text.Lines
	var found []int
	if p.Draw == nil || p.only {
		for i := p.bind; i < p.end; i++ {
			if isGloss(lines[i]) {
				found = append(found, i)
			}
		}
		return found
	}
	for i := p.Draw.line - 1; i > p.bind && isGlossBind(lines[i]); i-- {
		found = append(found, i)
	}
	slices.Reverse(found)
	for i := p.Draw.line + 1; i < p.end && glossResetRE.MatchString(lines[i]); i++ {
		found = append(found, i)
	}
	return found
}

// SetGloss binds the masks for an entry of Draws, or unbinds it when there are
// none, and drops the resources that leaves unused. Parts found earlier no
// longer describe the document afterwards.
func (d *Document) SetGloss(p Part, note string, masks []GlossMask) {
	old := d.GlossMasks(p)
	at := p.end
	if p.Draw != nil {
		at = p.Draw.line
	}
	indent := modini.LineIndent(d.text.Lines[p.bind])
	if p.Draw != nil {
		indent = modini.LineIndent(d.text.Lines[at])
	}
	for _, i := range slices.Backward(d.glossLines(p)) {
		d.text.DeleteLines(i, i+1)
		if i < at {
			at--
		}
	}
	if len(masks) > 0 {
		before, after := []string{strings.TrimSpace(indent + glossMarker + " " + note)}, []string{}
		before[0] = indent + before[0]
		for _, mask := range masks {
			slot := indent + "ps-t" + strconv.Itoa(mask.Slot)
			before, after = append(before, slot+" = "+mask.Resource), append(after, slot+" = null")
		}
		if p.Draw != nil {
			d.text.InsertLines(at+1, after...)
		} else {
			for at-1 > p.bind && modini.StatementText(d.text.Lines[at-1]) == "" {
				at--
			}
		}
		d.text.InsertLines(at, before...)
	}
	for _, mask := range old {
		d.DropUnusedResource(mask.Resource)
	}
	d.SetLines(ReorderToolLines(d.Lines()))
}

// AddResource names a file unless a resource of the name exists.
func (d *Document) AddResource(name, file string) {
	if _, ok := d.Resources()[strings.ToLower(name)]; !ok {
		d.AppendSection(name, "filename = "+file)
	}
}
