package zzmi

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // The upstream ledger and mapping IDs use SHA-1.
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type bufferFix struct{ path, id string }

type ledgerEntry struct {
	id     string
	SHA1   string `json:"sha1"`
	Stride int    `json:"stride"`
}

func bufferSHA(data []byte) string {
	sum := sha1.Sum(data) //nolint:gosec // Compare content with the upstream ledger.
	return hex.EncodeToString(sum[:])
}

func (e *engine) loadLedger(folder string) {
	key := canonicalBufferKey(folder)
	if e.loadedFolders[key] {
		return
	}
	e.loadedFolders[key] = true
	path, err := e.securePath(filepath.Join(folder, ".zzz-fixer-state.json"))
	if err != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var ledger struct {
		Buffers map[string]json.RawMessage `json:"buffers"`
	}
	if json.Unmarshal(data, &ledger) != nil {
		return
	}
	for name, raw := range ledger.Buffers {
		if filepath.Base(name) != name {
			continue
		}
		// Python returns the first matching fix in the order recorded in the JSON object.
		records := json.NewDecoder(bytes.NewReader(raw))
		if token, err := records.Token(); err != nil || token != json.Delim('{') {
			continue
		}
		key := canonicalBufferKey(filepath.Join(folder, name))
		for records.More() {
			id, err := records.Token()
			var record json.RawMessage
			if err != nil || records.Decode(&record) != nil {
				break
			}
			var entry ledgerEntry
			if json.Unmarshal(record, &entry) == nil && entry.SHA1 != "" {
				entry.id = id.(string)
				e.ledger[key] = append(e.ledger[key], entry)
			}
		}
	}
}

func (e *engine) recordedBuffer(path string, data []byte, prefix string) (ledgerEntry, bool) {
	e.loadLedger(filepath.Dir(path))
	digest := ""
	for _, entry := range e.ledger[canonicalBufferKey(path)] {
		if !strings.HasPrefix(entry.id, prefix) {
			continue
		}
		if digest == "" {
			digest = bufferSHA(data)
		}
		if digest == entry.SHA1 {
			return entry, true
		}
	}
	return ledgerEntry{}, false
}

func (e *engine) recordBuffer(path, id string, stride int, data []byte) {
	// Keep records in memory only. A later INI sharing the bytes can correct its stale stride.
	key := canonicalBufferKey(path)
	records := slices.Clone(e.ledger[key])
	entry := ledgerEntry{id: id, SHA1: bufferSHA(data), Stride: stride}
	if i := slices.IndexFunc(records, func(record ledgerEntry) bool { return record.id == id }); i >= 0 {
		records[i] = entry
	} else {
		records = append(records, entry)
	}
	e.ledger[key] = records
}

var (
	strideMarker = regexp.MustCompile(`(?im)^[ \t]*;[ \t]*stride[ \t]*=[ \t]*([0-9]+)[ \t]*$`)
	blendMarker  = regexp.MustCompile(
		`(?im)^[ \t]*;[ \t]*blend_indices[ \t]*=[ \t]*remapped\([ \t]*([a-f0-9]+)[ \t]*\)[ \t]*$`,
	)
	bufferLine   = iniPattern(`(?i)^\s*(filename|stride)\s*=\s*(.*)\s*$`)
	texcoordName = regexp.MustCompile(`(?i)texcoord`)
)

type resourceSection struct {
	sectionMatch
	name, path, key string
	stride          int
	hasStride       bool
}

func (b *hashBlock) bufferPath(name string) (string, error) {
	path := filepath.FromSlash(name)
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(b.filename), path)
	}
	return b.securePath(path)
}

func (b *hashBlock) bufferResources(hash, target string) ([]resourceSection, error) {
	var out []resourceSection
	sections := map[int]bool{}
	for _, name := range referencedResources(b.content, hash, target) {
		m, ok := firstSection(b.content, name, false)
		if !ok {
			b.warn("Skipping missing resource " + name)
			continue
		}
		// Names that differ under ToLower can still match one section header case-insensitively.
		if sections[m.start] {
			continue
		}
		sections[m.start] = true
		r := resourceSection{sectionMatch: m, name: name}
		var filename string
		var found bool
		for _, line := range splitLines(b.content[m.start:m.end]) {
			field := bufferLine.FindStringSubmatch(line)
			if field == nil {
				continue
			}
			if strings.EqualFold(field[1], "filename") {
				if !found {
					filename = field[2]
					found = true
				}
			} else {
				n, err := strconv.Atoi(strings.TrimSpace(field[2]))
				r.stride, r.hasStride = n, err == nil
			}
		}
		if filename == "" {
			b.warn("Skipping " + name + ": resource section has no filename line")
			continue
		}
		path, err := b.bufferPath(filename)
		if errors.Is(err, os.ErrNotExist) {
			b.warn("Skipping " + name + ": buffer " + filename + " not found")
			continue
		}
		if err != nil {
			return nil, err
		}
		r.path, r.key = path, canonicalBufferKey(path)
		out = append(out, r)
	}
	return out, nil
}

func rewriteStride(body string, stride int, mark bool) string {
	lines := splitLines(body)
	for i, line := range lines {
		m := bufferLine.FindStringSubmatch(line)
		if m == nil || !strings.EqualFold(m[1], "stride") {
			continue
		}
		lines[i] = "stride = " + strconv.Itoa(stride)
		if mark {
			lines[i] += "\n;" + line
		}
	}
	return strings.Join(lines, "\n")
}

func legacyColourLayout(data []byte, stride int) bool {
	if len(data) == 0 || stride < 16 || len(data)%stride != 0 {
		return false
	}
	for offset := 0; offset < len(data); offset += stride {
		for i := range 4 {
			v := math.Float32frombits(binary.LittleEndian.Uint32(data[offset+4*i:]))
			if !(v >= 0 && v <= 1) {
				return false
			}
		}
	}
	return true
}

type bufferState int

const (
	uncertain bufferState = iota
	fresh
	legacy
)

// markerText extends a resource section to the next section header. The markers are written after the last
// `[$\w]` line, outside the match upstream reads them from, so upstream relies on its ledger to skip a converted
// buffer. Reading the trailing lines lets a rerun skip it without writing a ledger.
func markerText(content string, m sectionMatch) string {
	end := m.end
	for end < len(content) && content[end] == '\n' {
		next := lineEnd(content, end+1)
		if strings.HasPrefix(strings.TrimLeft(content[end+1:next], " \t"), "[") {
			break
		}
		end = next
	}
	return content[m.start:end]
}

func shrinkState(
	data []byte,
	declared, expected int,
	marker bool,
	ownMarker int,
	recorded bool,
	entry ledgerEntry,
) (bufferState, int) {
	next := declared - 12
	if expected != 0 {
		next = expected
	}
	if recorded {
		if expected != 0 && entry.Stride != 0 && entry.Stride != expected {
			return uncertain, next
		}
		if expected == 0 && entry.Stride != 0 {
			next = entry.Stride
		}
		return fresh, next
	}
	// rewriteStride leaves `;stride = N+12` under `stride = N` after a shrink; deviation from upstream, which
	// would shrink the buffer again on a rerun without its ledger.
	if expected == 0 && ownMarker == declared+12 {
		return fresh, declared
	}
	if expected != 0 {
		if declared == expected {
			return fresh, next
		}
		if declared != expected+12 {
			return uncertain, next
		}
	}
	if len(data)%declared != 0 {
		if expected == 0 && marker && next > 0 && len(data)%next == 0 {
			return fresh, next
		}
		return uncertain, next
	}
	if next > 0 && next != declared && len(data)%next == 0 && !legacyColourLayout(data, declared) {
		return uncertain, next
	}
	return legacy, next
}

func (b *hashBlock) blendVertexCount(hash, texPath string) (int, error) {
	path := ""
	if hash != "" {
		for _, name := range referencedResources(b.content, hash, "vb2") {
			m, ok := firstSection(b.content, name, false)
			if !ok {
				continue
			}
			field := blendFilename.FindStringSubmatch(b.content[m.start:m.end])
			if field == nil {
				continue
			}
			candidate, err := b.bufferPath(strings.TrimSpace(field[1]))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return 0, err
			}
			path = candidate
			break
		}
	}
	if path == "" {
		// Upstream substitutes in the full path; only the part below the selected folder is used here, so the
		// folder's own name cannot redirect the lookup outside it.
		relative, err := filepath.Rel(b.root, texPath)
		if err != nil {
			return 0, err
		}
		m := texcoordName.FindStringIndex(relative)
		if m == nil {
			return 0, nil
		}
		candidate, err := b.securePath(filepath.Join(b.root, relative[:m[0]]+"Blend"+relative[m[1]:]))
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		path = candidate
	}
	info, err := os.Stat(path)
	if err != nil {
		b.warn(fmt.Sprintf("Skipping unreadable Blend buffer %s: %v", filepath.Base(path), err))
	} else if info.Size() > 0 && info.Size()%DefaultBufferStride == 0 {
		return int(info.Size() / DefaultBufferStride), nil
	}
	return 0, nil
}

var blendFilename = iniPattern(`(?im)^\s*filename\s*=\s*(.*)\s*$`)

type texcoordFormat struct {
	old, new             []string
	sizes                []int
	oldStride, newStride int
	blendHash            string
}

func texcoordFormats(args []any) (texcoordFormat, error) {
	var f texcoordFormat
	f.old, _ = stringSlice(args[1])
	f.new, _ = stringSlice(args[2])
	if len(f.old) != len(f.new) {
		return f, errors.New("texcoord format-list lengths differ")
	}
	var err error
	f.oldStride, err = formatStride(f.old)
	if err != nil {
		return f, err
	}
	f.newStride, err = formatStride(f.new)
	if err != nil {
		return f, err
	}
	if f.oldStride <= 0 || f.newStride <= 0 {
		return f, errors.New("invalid texcoord stride")
	}
	for _, chunk := range f.old {
		size, _ := chunkSize(chunk)
		f.sizes = append(f.sizes, size)
	}
	f.blendHash, _ = stringArg(args, 3)
	return f, nil
}

func (b *hashBlock) remapState(f texcoordFormat, r resourceSection, data []byte, marker bool) (bufferState, error) {
	if marker && r.stride == f.newStride || len(data)%f.oldStride != 0 {
		return fresh, nil
	}
	if len(data)%f.newStride == 0 {
		count, err := b.blendVertexCount(f.blendHash, r.path)
		if err != nil {
			return uncertain, err
		}
		if count > 0 && count*f.newStride == len(data) {
			return fresh, nil
		}
		if count == 0 || count*f.oldStride != len(data) {
			b.warn(
				fmt.Sprintf(
					"Skipping %s: %d bytes fit both strides and the Blend buffer does not confirm the legacy vertex count",
					r.name,
					len(data),
				),
			)
			return uncertain, nil
		}
	}
	if r.stride != f.oldStride {
		b.warn(
			fmt.Sprintf(
				"%s: expected buffer stride %d but got %d. Overriding and continuing.",
				r.name,
				f.oldStride,
				r.stride,
			),
		)
	}
	return legacy, nil
}

type texcoordDecision struct {
	state            bufferState
	stride, declared int
	data             []byte
}

func (b *hashBlock) updateTexcoord(cmd Command) (bool, error) {
	shrink := cmd.Op == "zzz_12_shrink_texcoord_color"
	var format texcoordFormat
	var err error
	expected := 0
	if !shrink {
		format, err = texcoordFormats(cmd.Args)
		if err != nil {
			return false, err
		}
	} else if len(cmd.Args) > 1 {
		n, _ := integerValue(cmd.Args[1])
		expected = int(n)
	}
	hash := b.active
	if b.sectionHash != "" {
		hash = b.sectionHash
	}
	resources, err := b.bufferResources(hash, "vb1")
	if err != nil {
		return false, err
	}
	decisions := map[string]texcoordDecision{}
	var edits []sectionEdit
	var plan []resourceSection
	for _, r := range resources {
		if !r.hasStride || shrink && r.stride <= 12 {
			b.warn("Skipping " + r.name + ": resource section has no usable stride")
			continue
		}
		body := b.content[r.start:r.end]
		decision, ok := decisions[r.key]
		if !shrink || !ok {
			data, err := b.buffer(r.path)
			if err != nil {
				return false, err
			}
			decision = texcoordDecision{data: data, declared: r.stride}
			if shrink {
				entry, recorded := b.recordedBuffer(r.path, data, "zzz_12_shrink:")
				ownMarker := 0
				if m := strideMarker.FindStringSubmatch(markerText(b.content, r.sectionMatch)); m != nil {
					ownMarker, _ = strconv.Atoi(m[1])
				}
				decision.state, decision.stride = shrinkState(
					data,
					r.stride,
					expected,
					strideMarker.MatchString(body),
					ownMarker,
					recorded,
					entry,
				)
				if decision.state == uncertain {
					b.warn(
						fmt.Sprintf(
							"Skipping %s: %d bytes do not fit the declared stride %d (converted stride %d)",
							r.name,
							len(data),
							r.stride,
							decision.stride,
						),
					)
					continue
				}
			} else {
				state, err := b.remapState(
					format,
					r,
					data,
					strideMarker.MatchString(markerText(b.content, r.sectionMatch)),
				)
				if err != nil {
					return false, err
				}
				if state != legacy {
					continue
				}
				decision.state, decision.stride = state, format.newStride
			}
			decisions[r.key] = decision
		}
		if !shrink || r.stride != decision.stride {
			edits = append(
				edits,
				sectionEdit{r.sectionMatch, rewriteStride(body, decision.stride, decision.state == legacy)},
			)
		}
		plan = append(plan, r)
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	b.content = applySectionEdits(b.content, edits)
	changed := len(edits) > 0
	id := cmd.Args[0].(string) + "-texcoord_remap"
	if shrink {
		id = cmd.Args[0].(string) + "-zzz_12_shrink_texcoord_color"
	}
	for _, r := range plan {
		decision := decisions[r.key]
		fix := bufferFix{r.key, id}
		if decision.state != legacy || b.repacked[fix] {
			continue
		}
		var out []byte
		if shrink {
			out, err = shrinkColours(decision.data, decision.declared)
		} else {
			out, err = format.repack(decision.data)
		}
		if err != nil {
			return false, err
		}
		b.repacked[fix] = true
		b.buffers[r.key], b.bufferPaths[r.key] = out, r.path
		if shrink {
			b.recordBuffer(r.path, "zzz_12_shrink:"+strconv.Itoa(decision.stride), decision.stride, out)
		}
		changed = true
	}
	return changed, nil
}

func shrinkColours(data []byte, stride int) ([]byte, error) {
	if len(data) > 0 && stride < 16 {
		return nil, errors.New("texcoord stride is smaller than four colour floats")
	}
	out := make([]byte, 0, len(data)/stride*(stride-12))
	for offset := 0; offset < len(data); offset += stride {
		for j := range 4 {
			v := math.Float32frombits(binary.LittleEndian.Uint32(data[offset+j*4:]))
			if math.IsInf(float64(v), 0) {
				return nil, errors.New("cannot convert infinite colour to an integer")
			}
			out = append(out, unormByte(v))
		}
		out = append(out, data[offset+16:offset+stride]...)
	}
	return out, nil
}

func (f texcoordFormat) repack(data []byte) ([]byte, error) {
	out := make([]byte, 0, len(data)/f.oldStride*f.newStride)
	for offset := 0; offset < len(data); offset += f.oldStride {
		cursor := offset
		for i, size := range f.sizes {
			chunk := data[cursor : cursor+size]
			cursor += size
			if f.old[i] == f.new[i] {
				out = append(out, chunk...)
				continue
			}
			converted, err := convertChunk(chunk, f.old[i], f.new[i], i == 0)
			if err != nil {
				return nil, err
			}
			out = append(out, converted...)
		}
	}
	return out, nil
}

func tupleRepr(values []uint32) string {
	items := make([]string, len(values))
	for i, v := range values {
		items[i] = strconv.FormatUint(uint64(v), 10)
	}
	if len(items) == 1 {
		return "(" + items[0] + ",)"
	}
	return "(" + strings.Join(items, ", ") + ")"
}

func (b *hashBlock) updateBlend(args []any) (bool, error) {
	old, err := uintSlice(args[1])
	if err != nil {
		return false, err
	}
	next, err := uintSlice(args[2])
	if err != nil {
		return false, err
	}
	id := bufferSHA([]byte("(" + tupleRepr(old) + ", " + tupleRepr(next) + ")"))[:12]
	hash := args[0].(string)
	if b.sectionHash != "" && !strings.EqualFold(hash, b.sectionHash) {
		if _, found := firstSection(b.content, hash, true); !found {
			hash = b.sectionHash
		}
	}
	resources, err := b.bufferResources(hash, "vb2")
	if err != nil {
		return false, err
	}
	decisions := map[string][]byte{}
	var plan []resourceSection
	for _, r := range resources {
		if _, ok := decisions[r.key]; !ok {
			data, err := b.buffer(r.path)
			if err != nil {
				return false, err
			}
			if len(data)%DefaultBufferStride != 0 {
				b.warn(
					fmt.Sprintf(
						"Skipping %s: %d bytes is not a multiple of the 32 byte blend stride",
						r.name,
						len(data),
					),
				)
				continue
			}
			// Any mapping's marker skips the buffer, as upstream's ledger does for any blend_remap record.
			if m := blendMarker.FindStringSubmatch(markerText(b.content, r.sectionMatch)); m != nil {
				b.warn("Skipping " + r.name + ": already remapped by mapping " + m[1])
				continue
			}
			if _, ok := b.recordedBuffer(r.path, data, "blend_remap:"); ok {
				b.warn("Skipping " + r.name + ": buffer already carries a recorded remap")
				continue
			}
			decisions[r.key] = data
		}
		plan = append(plan, r)
	}
	sort.Slice(plan, func(i, j int) bool { return plan[i].start > plan[j].start })
	for _, r := range plan {
		data, ok := decisions[r.key]
		if !ok {
			continue
		}
		delete(decisions, r.key)
		out := bytes.Clone(data)
		for offset := 0; offset < len(out); offset += DefaultBufferStride {
			for j := range 4 {
				weight := out[offset+4*j:]
				bits := binary.LittleEndian.Uint32(weight)
				if bits&0x7fffffff > 0x7f800000 {
					binary.LittleEndian.PutUint32(weight, bits|0x400000)
				}
				slot := out[offset+16+4*j:]
				i := slices.Index(old, binary.LittleEndian.Uint32(slot))
				if i < 0 {
					continue
				}
				if i >= len(next) {
					return false, errors.New("missing replacement blend index")
				}
				binary.LittleEndian.PutUint32(slot, next[i])
			}
		}
		b.content = b.content[:r.end] + "\n;blend_indices = remapped(" + id + ")" + b.content[r.end:]
		b.buffers[r.key], b.bufferPaths[r.key] = out, r.path
		b.recordBuffer(r.path, "blend_remap:"+id, DefaultBufferStride, out)
	}
	return len(plan) > 0, nil
}
