package zzmi

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	SchemaVersion       = 2
	EmbeddedTag         = "zzz-mod-fixer-v2.4.0"
	EmbeddedCommit      = "c45d500932980aa957ebaa725e8907e4904d2b0b"
	EmbeddedPublished   = "2026-12-03T14:01:12Z"
	ToolHash            = "hash"
	ToolJane            = "jane"
	ToolDialyn          = "dialyn"
	DefaultBufferStride = 32
)

type Command struct {
	Op     string         `json:"op"`
	Args   []any          `json:"args,omitempty"`
	Kwargs map[string]any `json:"kwargs,omitempty"`
}

type RemapperRules struct {
	Mapping         map[uint32]uint32 `json:"mapping"`
	Secondary       map[uint32]uint32 `json:"secondary,omitempty"`
	PositionToBlend map[string]string `json:"positionToBlend"`
	ValidHashes     []string          `json:"validHashes"`
	Stride          int               `json:"stride"`
}

type RulePack struct {
	SchemaVersion      int                      `json:"schemaVersion"`
	UpstreamTag        string                   `json:"upstreamTag"`
	CommitSHA          string                   `json:"commitSHA"`
	ReleasePublishedAt string                   `json:"releasePublishedAt,omitempty"`
	GeneratedAt        string                   `json:"generatedAt"`
	HashCommands       map[string][]Command     `json:"hashCommands"`
	Variants           map[string]VariantAnchor `json:"variants,omitempty"`
	VariantGroups      [][]string               `json:"variantGroups,omitempty"`
	Jane               RemapperRules            `json:"jane"`
	Dialyn             RemapperRules            `json:"dialyn"`
	Collisions         int                      `json:"collisions"`
}

type ValidatedRulePack struct {
	rules *RulePack
}

func newValidatedRulePack(rules *RulePack) (*ValidatedRulePack, error) {
	if err := rules.Validate(); err != nil {
		return nil, err
	}
	return &ValidatedRulePack{rules: rules}, nil
}

func (p *ValidatedRulePack) UpstreamTag() string {
	return p.rules.UpstreamTag
}

func (p *ValidatedRulePack) CommitSHA() string {
	return p.rules.CommitSHA
}

func (p *ValidatedRulePack) RemapperHashes() (janeHashes, dialynHashes map[string]bool) {
	pack := p.rules
	janeHashes = make(map[string]bool)
	dialynHashes = make(map[string]bool)

	for pos, blend := range pack.Jane.PositionToBlend {
		janeHashes[strings.ToLower(pos)] = true
		janeHashes[strings.ToLower(blend)] = true
	}
	for _, hash := range pack.Jane.ValidHashes {
		janeHashes[strings.ToLower(hash)] = true
	}

	for pos, blend := range pack.Dialyn.PositionToBlend {
		dialynHashes[strings.ToLower(pos)] = true
		dialynHashes[strings.ToLower(blend)] = true
	}
	for _, hash := range pack.Dialyn.ValidHashes {
		dialynHashes[strings.ToLower(hash)] = true
	}

	// Follow update_hash chains so indirect legacy hashes inherit remapper ownership.
	for {
		added := false
		for oldHash, commands := range pack.HashCommands {
			lowerOld := strings.ToLower(oldHash)
			for _, cmd := range commands {
				if cmd.Op == "update_hash" && len(cmd.Args) > 0 {
					if targetHash, ok := cmd.Args[0].(string); ok {
						lowerTarget := strings.ToLower(targetHash)
						if janeHashes[lowerTarget] && !janeHashes[lowerOld] {
							janeHashes[lowerOld] = true
							added = true
						}
						if dialynHashes[lowerTarget] && !dialynHashes[lowerOld] {
							dialynHashes[lowerOld] = true
							added = true
						}
					}
				}
			}
		}
		if !added {
			break
		}
	}

	return janeHashes, dialynHashes
}

type VariantAnchor struct {
	Titles []string `json:"titles"`
	Group  int      `json:"group"`
}

type Change struct {
	Path string
	Kind string
	Data []byte
}

type Result struct {
	ScannedINI   int
	ChangedINI   int
	ChangedBUF   int
	SkippedFiles int
	Warnings     []string
	Changes      []Change
}

type Logger func(message string)

func (p *RulePack) Validate() error {
	if p == nil {
		return errors.New("nil ZZMI rule pack")
	}
	if p.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported ZZMI rule schema %d", p.SchemaVersion)
	}
	if strings.TrimSpace(p.UpstreamTag) == "" || len(p.CommitSHA) != 40 {
		return errors.New("ZZMI rule pack is missing upstream identity")
	}
	if len(p.HashCommands) == 0 {
		return errors.New("ZZMI rule pack contains no hash commands")
	}
	for hash, commands := range p.HashCommands {
		if !isHash(hash) || len(commands) == 0 {
			return fmt.Errorf("invalid ZZMI hash command entry %q", hash)
		}
		for _, command := range commands {
			if _, ok := allowedOperations[command.Op]; !ok {
				return fmt.Errorf("unsupported ZZMI operation %q", command.Op)
			}
			if err := validateCommand(command); err != nil {
				return fmt.Errorf("invalid ZZMI operation %s for %s: %w", command.Op, hash, err)
			}
		}
	}
	for hash, anchor := range p.Variants {
		if !isHash(hash) || len(anchor.Titles) == 0 || anchor.Group < 0 || anchor.Group >= len(p.VariantGroups) {
			return fmt.Errorf("invalid ZZMI variant anchor for %q", hash)
		}
		for _, title := range anchor.Titles {
			if title == "" {
				return fmt.Errorf("empty ZZMI variant title for %s", hash)
			}
		}
	}
	for group, hashes := range p.VariantGroups {
		for _, hash := range hashes {
			if !isHash(hash) {
				return fmt.Errorf("invalid ZZMI hash %q in variant group %d", hash, group)
			}
		}
	}
	if err := validateRemapper("Jane", p.Jane); err != nil {
		return err
	}
	return validateRemapper("Dialyn", p.Dialyn)
}

func validateRemapper(name string, rules RemapperRules) error {
	if rules.Stride != DefaultBufferStride || len(rules.Mapping) == 0 || len(rules.ValidHashes) == 0 {
		return fmt.Errorf("invalid %s remapper rules", name)
	}
	for _, hash := range rules.ValidHashes {
		if !isHash(hash) {
			return fmt.Errorf("invalid %s remapper hash %q", name, hash)
		}
	}
	return nil
}

func NewPack(tag, commit, published string) RulePack {
	return RulePack{
		SchemaVersion: SchemaVersion, UpstreamTag: tag, CommitSHA: commit,
		ReleasePublishedAt: published, GeneratedAt: published,
		HashCommands: make(map[string][]Command),
	}
}

func validateCommand(command Command) error {
	exactArgs := func(count int) error {
		if len(command.Args) != count || len(command.Kwargs) != 0 {
			return fmt.Errorf("expected %d positional arguments", count)
		}
		return nil
	}
	switch command.Op {
	case "log":
		if len(command.Args) == 0 || len(command.Kwargs) != 0 {
			return errors.New("log requires text")
		}
	case "update_hash":
		if err := exactArgs(1); err != nil {
			return err
		}
		value, ok := command.Args[0].(string)
		if !ok || !isHash(value) {
			return errors.New("update_hash requires one hash")
		}
	case "add_section_if_missing":
		if len(command.Args) < 2 || len(command.Args) > 3 || len(command.Kwargs) != 0 {
			return errors.New("add_section_if_missing requires two or three arguments")
		}
		if !validHashValue(command.Args[0]) {
			return errors.New("invalid equivalent hash list")
		}
		if _, ok := command.Args[1].(string); !ok {
			return errors.New("section title is not a string")
		}
		if len(command.Args) == 3 {
			if _, ok := command.Args[2].(string); !ok {
				return errors.New("section content is not a string")
			}
		}
	case "multiply_section_if_missing":
		if err := exactArgs(2); err != nil {
			return err
		}
		if !validHashValue(command.Args[0]) {
			return errors.New("invalid equivalent hash list")
		}
		if _, ok := command.Args[1].(string); !ok {
			return errors.New("section title is not a string")
		}
	case "add_ib_check_if_missing":
		if err := exactArgs(0); err != nil {
			return err
		}
	case "skip_unfixable_update":
		if len(command.Args) > 2 || len(command.Kwargs) != 0 {
			return errors.New("expected up to two positional strings")
		}
		for _, arg := range command.Args {
			if _, ok := arg.(string); !ok {
				return errors.New("component and era must be strings")
			}
		}
	case "zzz_12_shrink_texcoord_color":
		if len(command.Args) < 1 || len(command.Args) > 2 || len(command.Kwargs) != 0 {
			return errors.New("expected one or two positional arguments")
		}
		if _, ok := command.Args[0].(string); !ok {
			return errors.New("fix id is not a string")
		}
		if len(command.Args) == 2 {
			switch stride := command.Args[1].(type) {
			case nil, int64:
			case json.Number:
				if _, err := stride.Int64(); err != nil {
					return errors.New("invalid integer stride")
				}
			default:
				return errors.New("invalid integer stride")
			}
		}
	case "zzz_13_remap_texcoord":
		if len(command.Args) < 3 || len(command.Args) > 4 || len(command.Kwargs) != 0 {
			return errors.New("expected three or four positional arguments")
		}
		if _, ok := command.Args[0].(string); !ok || !validStringSequence(command.Args[1]) ||
			!validStringSequence(command.Args[2]) {
			return errors.New("invalid texcoord remap arguments")
		}
		if len(command.Args) == 4 && command.Args[3] != nil {
			if hash, ok := command.Args[3].(string); !ok || !isHash(hash) {
				return errors.New("invalid blend hash")
			}
		}
	case "update_buffer_blend_indices":
		if err := exactArgs(3); err != nil {
			return err
		}
		hash, ok := command.Args[0].(string)
		if !ok || !isHash(hash) || !validIntegerSequence(command.Args[1]) || !validIntegerSequence(command.Args[2]) {
			return errors.New("invalid blend remap arguments")
		}
	case "transfer_indexed_sections", "check_indexed_sections":
		if len(command.Args) != 0 {
			return errors.New("indexed sections require keyword arguments")
		}
		transfer := command.Op == "transfer_indexed_sections"
		if transfer && (command.Kwargs["src_indices"] == nil || command.Kwargs["trg_indices"] == nil) {
			return errors.New("missing transfer indices")
		}
		for key, value := range command.Kwargs {
			switch key {
			case "fix":
				if _, ok := value.(bool); !ok {
					return errors.New("fix must be a boolean")
				}
			case "src_counts", "drop_indices":
				if transfer {
					return fmt.Errorf("unexpected transfer keyword %q", key)
				}
				fallthrough
			case "src_indices", "trg_indices", "trg_counts":
				if !isStringSequence(value) {
					return fmt.Errorf("%s must be a string sequence", key)
				}
			default:
				return fmt.Errorf("unexpected indexed-section keyword %q", key)
			}
		}
	}
	return nil
}

func validHashValue(value any) bool {
	if hash, ok := value.(string); ok {
		return isHash(hash)
	}
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return false
	}
	for _, item := range items {
		hash, ok := item.(string)
		if !ok || !isHash(hash) {
			return false
		}
	}
	return true
}

func validStringSequence(value any) bool {
	items, ok := value.([]any)
	return ok && len(items) > 0 && isStringSequence(items)
}

func isStringSequence(value any) bool {
	items, ok := value.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		if _, ok := item.(string); !ok {
			return false
		}
	}
	return true
}

func validIntegerSequence(value any) bool {
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return false
	}
	for _, item := range items {
		switch item.(type) {
		case int64, json.Number:
		default:
			return false
		}
	}
	return true
}

func SortedHashes(commands map[string][]Command) []string {
	hashes := make([]string, 0, len(commands))
	for hash := range commands {
		hashes = append(hashes, hash)
	}
	sort.Strings(hashes)
	return hashes
}

func isHash(value string) bool {
	if len(value) != 8 {
		return false
	}
	for _, char := range value {
		if !strings.ContainsRune("0123456789abcdefABCDEF", char) {
			return false
		}
	}
	return true
}

var allowedOperations = map[string]struct{}{
	"log": {}, "update_hash": {}, "add_section_if_missing": {},
	"multiply_section_if_missing": {}, "add_ib_check_if_missing": {},
	"zzz_12_shrink_texcoord_color": {}, "zzz_13_remap_texcoord": {},
	"update_buffer_blend_indices": {}, "transfer_indexed_sections": {},
	"skip_unfixable_update": {}, "check_indexed_sections": {},
}
