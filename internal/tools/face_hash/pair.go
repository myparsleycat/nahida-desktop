package facehash

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"slices"
	"strconv"
	"strings"
	"sync"

	"nahida.live/desktop/internal/modini"
)

const (
	// pairMask turns the hash of a face vertex buffer into the one it has on
	// the screens that create the buffer with the other bind flags.
	pairMask = 0xB3F7BC60

	minVertices, maxVertices = 20, 6000
	faceStride               = 40

	comment = "; Paired face hash: some screens use this one instead"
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
	modini.Span
	hashLine int
	hash     uint32
}

// addPairs gives every face section without its pair a copy with the paired
// hash. Sections that hide by vertex buffer are left out: hiding the pair as
// well would hide interface parts. faces counts the face sections.
func addPairs(doc *modini.Document) (missing []Missing, faces int) {
	names, handled := map[string]bool{}, map[uint32]bool{}
	var found []faceSection
	for section := range doc.Sections() {
		names[strings.ToLower(section.Name)] = true
		if !strings.HasPrefix(strings.ToLower(section.Name), "textureoverride") {
			continue
		}
		face := faceSection{Span: section, hashLine: -1}
		acts, hides := false, false
		for i := section.Header + 1; i < section.End; i++ {
			line := modini.ParseLine(doc.Lines[i])
			key := strings.ToLower(line.Key)
			switch key {
			case "hash":
				value := modini.WithoutInlineComment(line.Value)
				if hash, err := strconv.ParseUint(value, 16, 32); err == nil && len(value) == 8 {
					face.hash, face.hashLine = uint32(hash), i
				}
			case "run", "this":
				acts = true
			case "handling":
				hides = hides || strings.EqualFold(modini.WithoutInlineComment(line.Value), "skip")
			default:
				acts = acts || len(key) == 3 && strings.HasPrefix(key, "vb") && key[2] >= '0' && key[2] <= '9'
			}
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

		end := face.End
		for end > face.Header+1 && modini.StatementText(doc.Lines[end-1]) == "" {
			end--
		}
		block := []string{"", comment, "[" + name + "]"}
		for i := face.Header + 1; i < end; i++ {
			raw := doc.Lines[i]
			line := modini.ParseLine(raw)
			switch {
			case i == face.hashLine:
				block = append(block, modini.LineIndent(raw)+"hash = "+formatHash(pair))
			case line.Text != "" && !strings.EqualFold(line.Key, "hash"):
				block = append(block, strings.TrimSuffix(raw, "\r"))
			}
		}
		doc.InsertLines(end, block...)
		missing = append(missing, Missing{
			Section: face.Name, Hash: formatHash(face.hash), Pair: formatHash(pair),
		})
	}
	slices.Reverse(missing)
	return missing, len(found)
}

func formatHash(hash uint32) string { return fmt.Sprintf("%08x", hash) }
