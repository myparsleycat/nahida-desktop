package facehash

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	// pairMask turns the hash of a face vertex buffer into the one it has on
	// the screens that create the buffer with the other bind flags.
	pairMask = 0xB3F7BC60

	minVertices, maxVertices = 20, 6000
	faceStride               = 40

	comment = "; Paired face hash: some screens use this one instead"
)

var (
	hashRE   = regexp.MustCompile(`(?i)^(\s*hash\s*=\s*)([0-9a-f]{8})(\s*(?:;.*)?)$`)
	actionRE = regexp.MustCompile(`(?i)^\s*(run|this|vb\d)\s*=`)
	skipRE   = regexp.MustCompile(`(?i)^\s*handling\s*=\s*skip`)
)

// faceHashes is every hash a face part can have. Its vertex buffer is hashed
// from the description alone, which only the vertex count changes; bodies and
// weapons hash their content, so they are never among these.
var faceHashes = sync.OnceValue(func() map[uint32]bool {
	table := crc32.MakeTable(crc32.Castagnoli)
	hashes := make(map[uint32]bool, 2*(maxVertices-minVertices+1))
	for vertices := minVertices; vertices <= maxVertices; vertices++ {
		var description []byte
		for _, field := range []uint32{uint32(vertices * faceStride), 2, 9, 0x10000, 0, 0} {
			description = binary.LittleEndian.AppendUint32(description, field)
		}
		hash := crc32.Checksum(description, table)
		hashes[hash], hashes[hash^pairMask] = true, true
	}
	return hashes
})

// Missing is a face section whose paired hash no section handles.
type Missing struct {
	Section string `json:"section"`
	Hash    string `json:"hash"`
	Pair    string `json:"pair"`
}

type faceSection struct {
	gimifx.Section
	hashLine int
	hash     uint32
}

// addPairs gives every face section without its pair a copy with the paired
// hash. Sections that hide by vertex buffer are left out: hiding the pair as
// well would hide interface parts. faces counts the face sections.
func addPairs(doc *gimifx.Document) (missing []Missing, faces int) {
	names, handled := map[string]bool{}, map[uint32]bool{}
	var found []faceSection
	for _, section := range doc.Sections() {
		names[strings.ToLower(section.Name)] = true
		if !strings.HasPrefix(strings.ToLower(section.Name), "textureoverride") {
			continue
		}
		face := faceSection{Section: section, hashLine: -1}
		acts, hides := false, false
		for i, text := range section.Lines {
			if match := hashRE.FindStringSubmatch(text); match != nil {
				hash, _ := strconv.ParseUint(match[2], 16, 32)
				face.hash, face.hashLine = uint32(hash), i
			}
			acts = acts || actionRE.MatchString(text)
			hides = hides || skipRE.MatchString(text)
		}
		if face.hashLine < 0 {
			continue
		}
		handled[face.hash] = true
		if faceHashes()[face.hash] && acts && !hides {
			found = append(found, face)
		}
	}

	for _, face := range slices.Backward(found) {
		pair := face.hash ^ pairMask
		if handled[pair] {
			continue
		}
		handled[pair] = true
		name := face.Name + "B"
		for names[strings.ToLower(name)] {
			name += "_2"
		}
		names[strings.ToLower(name)] = true

		end := len(face.Lines)
		for end > 0 && isBlankOrComment(face.Lines[end-1]) {
			end--
		}
		block := []string{"", comment, "[" + name + "]"}
		for i, text := range face.Lines[:end] {
			match := hashRE.FindStringSubmatch(text)
			switch {
			case i == face.hashLine:
				block = append(block, match[1]+formatHash(pair))
			case match == nil && !isBlankOrComment(text):
				block = append(block, text)
			}
		}
		doc.InsertLines(face.Start+1+end, block...)
		missing = append(missing, Missing{
			Section: face.Name, Hash: formatHash(face.hash), Pair: formatHash(pair),
		})
	}
	slices.Reverse(missing)
	return missing, len(found)
}

func isBlankOrComment(text string) bool {
	text = strings.TrimSpace(text)
	return text == "" || strings.HasPrefix(text, ";")
}

func formatHash(hash uint32) string { return fmt.Sprintf("%08x", hash) }
