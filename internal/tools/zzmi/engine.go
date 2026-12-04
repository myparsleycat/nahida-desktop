package zzmi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/x448/float16"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

var assignmentPattern = regexp.MustCompile(`(?i)^\s*([a-z0-9_]+)\s*=\s*(.*?)\s*$`)

type textEncoding struct {
	name string
	bom  bool
	crlf bool
}

type section struct {
	start int
	end   int
	title string
	body  string
}

type engine struct {
	ctx           context.Context
	root          string
	pack          *RulePack
	log           Logger
	buffers       map[string][]byte
	bufferPaths   map[string]string
	bufferKind    map[string]string
	applied       map[string]map[string]bool
	repacked      map[bufferFix]bool
	ledger        map[string][]ledgerEntry
	loadedFolders map[string]bool
	warnings      []string
}

func Run(ctx context.Context, target, tool string, pack *ValidatedRulePack, log Logger) (Result, error) {
	if pack == nil || pack.rules == nil {
		return Result{}, errors.New("nil ZZMI rule pack")
	}
	root, err := platform.ResolveLinks(target)
	if err != nil {
		return Result{}, fmt.Errorf("resolve ZZMI target: %w", err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return Result{}, err
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return Result{}, infra.WithCause(errors.New("ZZMI target is not a directory"), err)
	}
	if tool != ToolHash && tool != ToolJane && tool != ToolDialyn {
		return Result{}, fmt.Errorf("unsupported ZZMI fixer tool %q", tool)
	}
	eng := &engine{
		ctx:           ctx,
		root:          root,
		pack:          pack.rules,
		log:           log,
		buffers:       map[string][]byte{},
		bufferPaths:   map[string]string{},
		bufferKind:    map[string]string{},
		applied:       map[string]map[string]bool{},
		repacked:      map[bufferFix]bool{},
		ledger:        map[string][]ledgerEntry{},
		loadedFolders: map[string]bool{},
	}
	inis, err := eng.scanINI()
	if err != nil {
		return Result{}, err
	}
	result := Result{ScannedINI: len(inis)}
	changes := map[string]Change{}
	for _, filename := range inis {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if log != nil {
			log("Scanning " + relativeDisplay(root, filename))
		}

		// A failed INI rolls back its staged bytes, repack history and in-memory ledger together.
		repackedBefore := maps.Clone(eng.repacked)
		ledgerBefore := maps.Clone(eng.ledger)
		foldersBefore := maps.Clone(eng.loadedFolders)
		buffersBefore := maps.Clone(eng.buffers)
		pathsBefore := maps.Clone(eng.bufferPaths)
		kindsBefore := maps.Clone(eng.bufferKind)
		appliedBefore := cloneApplied(eng.applied)

		var fileChanges []Change
		if tool == ToolHash {
			fileChanges, err = eng.fixHashFile(filename)
		} else {
			fileChanges, err = eng.fixRemapperFile(filename, tool)
		}
		if err != nil {
			eng.repacked, eng.ledger, eng.loadedFolders = repackedBefore, ledgerBefore, foldersBefore
			eng.buffers = buffersBefore
			eng.bufferPaths = pathsBefore
			eng.bufferKind = kindsBefore
			eng.applied = appliedBefore
			result.SkippedFiles++
			eng.warn(fmt.Sprintf("Skipped %s: %v", relativeDisplay(root, filename), err))
			continue
		}
		for _, change := range fileChanges {
			changes[strings.ToLower(filepath.Clean(change.Path))] = change
			if change.Kind == "ini" {
				result.ChangedINI++
			}
		}
	}
	for key, data := range eng.buffers {
		filename := eng.bufferPaths[key]
		original, readErr := os.ReadFile(filename)
		if readErr != nil {
			return Result{}, fmt.Errorf("read staged buffer %s: %w", filename, readErr)
		}
		if bytes.Equal(original, data) {
			continue
		}
		changes[strings.ToLower(filepath.Clean(filename))] = Change{Path: filename, Kind: "buf", Data: data}
		result.ChangedBUF++
	}
	result.Changes = make([]Change, 0, len(changes))
	for _, change := range changes {
		result.Changes = append(result.Changes, change)
	}
	sort.Slice(result.Changes, func(i, j int) bool {
		return strings.ToLower(result.Changes[i].Path) < strings.ToLower(result.Changes[j].Path)
	})
	result.Warnings = append(result.Warnings, eng.warnings...)
	return result, nil
}

func (e *engine) scanINI() ([]string, error) {
	files := []string{}
	err := filepath.WalkDir(e.root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := e.ctx.Err(); err != nil {
			return err
		}
		if path != e.root && entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		// Go skips disabled/desktop directories and accepts any case of the INI extension.
		upper := strings.ToUpper(entry.Name())
		if path != e.root && entry.IsDir() &&
			(strings.HasPrefix(upper, "DISABLED") || strings.HasPrefix(upper, "DESKTOP")) {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".ini") ||
			strings.HasPrefix(upper, "DISABLED") ||
			strings.HasPrefix(upper, "DESKTOP") {
			return nil
		}
		resolved, err := e.securePath(path)
		if err != nil {
			e.warn(fmt.Sprintf("Skipped unsafe path %s: %v", relativeDisplay(e.root, path), err))
			return nil
		}
		files = append(files, resolved)
		return nil
	})

	// A stable file order also fixes the order of operations on shared buffers.
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i]) < strings.ToLower(files[j]) })
	return files, err
}

type hashINI struct {
	*engine
	filename string
	content  string
	hashes   []string
	done     map[string]bool
	touched  bool
	skipped  []string
	failed   []string
}

type hashBlock struct {
	*hashINI
	active      string
	sectionHash string
	data        map[string]string
	keys        []string
}

type executionResult struct {
	touched       bool
	failed        bool
	signalBreak   bool
	queueHashes   []string
	queueCommands []queuedCommand
}

type queuedOperation string

const (
	logMessage            queuedOperation = "log"
	captureSection        queuedOperation = "capture_section"
	removeIndexedSections queuedOperation = "remove_indexed_sections"
	createSection         queuedOperation = "create_new_section"
)

type queuedCommand struct {
	operation queuedOperation
	message   string
	section   sectionEditOptions
}

func (e *engine) fixHashFile(filename string) ([]Change, error) {
	original, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	text, encoding, err := decodeINI(original)
	if err != nil {
		return nil, err
	}
	content := strings.ReplaceAll(text, "\r\n", "\n")
	ini := &hashINI{
		engine:   e,
		filename: filename,
		content:  content,
		hashes:   collectHashes(content),
		done:     map[string]bool{},
	}
	for len(ini.hashes) > 0 {
		if err := e.ctx.Err(); err != nil {
			return nil, err
		}
		last := len(ini.hashes) - 1
		hash := ini.hashes[last]
		ini.hashes = ini.hashes[:last]
		if !ini.done[hash] {
			block := hashBlock{hashINI: ini, active: hash, data: map[string]string{}}
			if err := block.execute(e.pack.HashCommands[hash]); err != nil {
				return nil, err
			}
			ini.done[hash] = true
		}
	}

	for _, pair := range trailHashPairs(ini.content) {
		if ini.done[pair[0]] {
			continue
		}
		var commands []Command
		for _, cmd := range e.pack.HashCommands[pair[0]] {
			switch cmd.Op {
			case "zzz_12_shrink_texcoord_color", "zzz_13_remap_texcoord", "update_buffer_blend_indices":
				commands = append(commands, cmd)
			}
		}
		block := hashBlock{hashINI: ini, active: pair[0], sectionHash: pair[1], data: map[string]string{}}
		if err := block.execute(commands); err != nil {
			return nil, err
		}
	}

	var changes []Change
	if ini.touched {
		updated, err := encodeINI(ini.content, encoding)
		if err != nil {
			return nil, err
		}

		// Run stages changes for its caller without creating upstream's backups.
		if !bytes.Equal(original, updated) {
			changes = append(changes, Change{Path: filename, Kind: "ini", Data: updated})
		}
	}
	if len(ini.skipped) > 0 {
		e.warn(
			fmt.Sprintf(
				"%d part(s) were left untouched: the model changed in a newer game version,\nso a hash replacement there would reuse old geometry and corrupt the mod.\n    - %s",
				len(ini.skipped),
				strings.Join(ini.skipped, "\n    - "),
			),
		)
	}
	if len(ini.failed) > 0 {
		e.warn(
			fmt.Sprintf(
				"%d part(s) could not be repaired: the command chain stopped there,\nso the rest of that part was left as it was.\n    - %s",
				len(ini.failed),
				strings.Join(ini.failed, "\n    - "),
			),
		)
	}
	return changes, nil
}

func (b *hashBlock) execute(commands []Command) error {
	for _, cmd := range commands {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		result, err := b.command(cmd)
		stop, err := b.finishCommand(cmd.Op, result, err)
		if stop || err != nil {
			return err
		}
	}
	return nil
}

func (b *hashBlock) executeQueued(commands []queuedCommand) error {
	for _, command := range commands {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		result, err := b.runQueuedCommand(command)
		stop, err := b.finishCommand(string(command.operation), result, err)
		if stop || err != nil {
			return err
		}
	}
	return nil
}

func (b *hashBlock) finishCommand(operation string, result executionResult, err error) (bool, error) {
	if err != nil {
		return true, fmt.Errorf("%s %s: %w", b.active, operation, err)
	}
	b.touched = b.touched || result.touched
	if result.failed {
		b.failed = append(b.failed, b.active)
		return true, nil
	}
	for _, hash := range result.queueHashes {
		hash = strings.ToLower(hash)
		if !b.done[hash] {
			b.hashes = append(b.hashes, hash)
		}
	}
	return result.signalBreak, b.executeQueued(result.queueCommands)
}

func logCommand(message string) queuedCommand {
	return queuedCommand{operation: logMessage, message: message}
}

func (b *hashBlock) command(cmd Command) (executionResult, error) {
	var result executionResult
	var err error
	switch cmd.Op {
	case "log":
		if b.log != nil {
			parts := make([]string, len(cmd.Args))
			for i, arg := range cmd.Args {
				parts[i] = fmt.Sprint(arg)
			}
			b.log(strings.Join(parts, " - "))
		}
	case "skip_unfixable_update":
		component, _ := stringArg(cmd.Args, 0)
		era, _ := stringArg(cmd.Args, 1)
		entry := strings.TrimSpace(b.active + " " + component)
		if era != "" {
			entry += " (changed in " + era + ")"
		}
		b.warn("Skipped (model changed): " + entry)
		b.skipped = append(b.skipped, entry)
	case "update_hash":
		next := cmd.Args[0].(string)
		var count int
		b.content, count = replaceHashLines(b.content, b.active, next)
		note := fmt.Sprintf("+ Updating %d hash(es) to %s", count, next)
		if count == 0 {
			note = "+ hash = " + b.active + " is already the latest"
		}
		b.active = next
		result = executionResult{
			touched:       count > 0,
			queueHashes:   []string{next},
			queueCommands: []queuedCommand{logCommand(note)},
		}
	case "add_section_if_missing", "multiply_section_if_missing":
		result = b.addSection(cmd)
	case "add_ib_check_if_missing":
		result = b.addIBChecks()
	case "transfer_indexed_sections":
		sourceIndices, _ := stringSlice(cmd.Kwargs["src_indices"])
		targetIndices, _ := stringSlice(cmd.Kwargs["trg_indices"])
		result, err = b.planTransfer(sourceIndices, targetIndices)
	case "check_indexed_sections":
		sourceIndices, _ := stringSlice(cmd.Kwargs["src_indices"])
		targetIndices, _ := stringSlice(cmd.Kwargs["trg_indices"])
		sourceCounts, _ := stringSlice(cmd.Kwargs["src_counts"])
		targetCounts, _ := stringSlice(cmd.Kwargs["trg_counts"])
		droppedIndices, _ := stringSlice(cmd.Kwargs["drop_indices"])
		fix, _ := cmd.Kwargs["fix"].(bool)
		result = b.checkIndexed(indexedCheckOptions{
			sourceIndices:  sourceIndices,
			targetIndices:  targetIndices,
			sourceCounts:   sourceCounts,
			targetCounts:   targetCounts,
			droppedIndices: droppedIndices,
			fix:            fix,
		})
	case "update_buffer_blend_indices":
		result.touched, err = b.updateBlend(cmd.Args)
	case "zzz_12_shrink_texcoord_color", "zzz_13_remap_texcoord":
		result.touched, err = b.updateTexcoord(cmd)
	default:
		err = fmt.Errorf("unsupported operation %s", cmd.Op)
	}
	return result, err
}

func (e *engine) fixRemapperFile(filename, tool string) ([]Change, error) {
	raw, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	content, _, err := decodeINI(raw)
	if err != nil {
		return nil, err
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	rules := e.pack.Dialyn
	if tool == ToolJane {
		rules = e.pack.Jane
	}
	valid := map[string]bool{}
	for _, hash := range rules.ValidHashes {
		valid[strings.ToLower(hash)] = true
	}
	resourceTargets := map[string]string{}
	for _, item := range parseSections(content) {
		hash := strings.ToLower(assignmentValue(item.body, "hash"))
		if mapped := rules.PositionToBlend[hash]; mapped != "" {
			hash = mapped
		}
		if !valid[hash] {
			continue
		}
		resource := trimResourcePrefix(assignmentValue(item.body, "vb2"))
		if resource != "" {
			resourceTargets[strings.ToLower(resource)] = hash
		}
	}
	if len(resourceTargets) == 0 {
		for _, item := range parseSections(content) {
			resource := trimResourcePrefix(assignmentValue(item.body, "vb2"))
			lower := strings.ToLower(resource)
			if tool == ToolDialyn && lower != "" {
				resourceTargets[lower] = rules.ValidHashes[0]
				continue
			}
			switch {
			case containsAnyToken(lower, "hair", "head"):
				resourceTargets[lower] = rules.ValidHashes[0]
			case containsAnyToken(lower, "hand", "finger", "accessor", "knife"):
				resourceTargets[lower] = rules.ValidHashes[len(rules.ValidHashes)-1]
			}
		}
	}
	for _, resource := range slices.Sorted(maps.Keys(resourceTargets)) {
		hash := resourceTargets[resource]
		path, stride, pathErr := e.resourceFile(filename, content, resource)
		if pathErr != nil {
			e.warn(fmt.Sprintf("Skipped resource %s in %s: %v", resource, relativeDisplay(e.root, filename), pathErr))
			continue
		}
		if stride != rules.Stride {
			e.warn(fmt.Sprintf("Skipped %s: stride is %d", relativeDisplay(e.root, path), stride))
			continue
		}
		mapping := rules.Mapping
		if tool == ToolJane && hash == rules.ValidHashes[len(rules.ValidHashes)-1] {
			mapping = rules.Secondary
		}
		if err := e.remapBlend(path, mapping, tool+":"+hash); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (e *engine) remapBlend(path string, mapping map[uint32]uint32, kind string) error {
	key := canonicalBufferKey(path)
	if e.alreadyApplied(path, kind) {
		return nil
	}
	if previous := e.bufferKind[key]; previous != "" && previous != kind {
		e.warn(fmt.Sprintf("Skipped conflicting remap for %s (%s, %s)", relativeDisplay(e.root, path), previous, kind))
		return nil
	}
	data, err := e.buffer(path)
	if err != nil {
		return err
	}
	if len(data)%DefaultBufferStride != 0 {
		return errors.New("blend buffer length is not divisible by 32")
	}
	out := bytes.Clone(data)
	changed := false
	for offset := 0; offset < len(out); offset += DefaultBufferStride {
		for component := range 4 {
			indexOffset := offset + 16 + component*4
			value := binary.LittleEndian.Uint32(out[indexOffset:])
			if mapped, ok := mapping[value]; ok && mapped != value {
				binary.LittleEndian.PutUint32(out[indexOffset:], mapped)
				changed = true
			}
		}
	}
	if changed {
		e.setBuffer(path, out, kind)
	}
	e.markApplied(path, kind)
	return nil
}

// containsAnyToken reports whether value contains any of the given tokens.
func containsAnyToken(value string, tokens ...string) bool {
	for _, token := range tokens {
		if strings.Contains(value, token) {
			return true
		}
	}
	return false
}

func (e *engine) resourceFile(iniPath, content, name string) (string, int, error) {
	name = trimResourcePrefix(name)
	for _, item := range parseSections(content) {
		if !strings.EqualFold(item.title, "Resource"+name) {
			continue
		}
		if !strings.EqualFold(assignmentValue(item.body, "type"), "Buffer") {
			return "", 0, errors.New("resource is not a Buffer")
		}
		stride, err := strconv.Atoi(assignmentValue(item.body, "stride"))
		if err != nil || stride <= 0 {
			return "", 0, infra.WithCause(errors.New("resource has invalid stride"), err)
		}
		filename := strings.TrimSpace(assignmentValue(item.body, "filename"))
		if filename == "" {
			return "", 0, errors.New("resource has no filename")
		}
		resolved, err := e.securePath(
			filepath.Join(filepath.Dir(iniPath), filepath.FromSlash(strings.ReplaceAll(filename, "\\", "/"))),
		)
		return resolved, stride, err
	}
	return "", 0, fmt.Errorf("resource %s was not found", name)
}

// Restrict all fixer reads to the selected tree, including indirect buffer references.
func (e *engine) securePath(candidate string) (string, error) {
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return "", err
	}
	logicalRelative, err := filepath.Rel(e.root, abs)
	if err != nil || logicalRelative == ".." || strings.HasPrefix(logicalRelative, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(logicalRelative) {
		return "", infra.WithCause(errors.New("path escapes the selected ZZMI target"), err)
	}
	current := e.root
	for _, part := range strings.Split(logicalRelative, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if statErr != nil {
			return "", statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("symbolic links and reparse points are not allowed")
		}
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(e.root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(relative) {
		return "", infra.WithCause(errors.New("path escapes the selected ZZMI target"), err)
	}
	return resolved, nil
}

func (e *engine) buffer(path string) ([]byte, error) {
	key := canonicalBufferKey(path)
	if data, ok := e.buffers[key]; ok {
		return data, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (e *engine) setBuffer(path string, data []byte, kind string) {
	key := canonicalBufferKey(path)
	e.buffers[key] = data
	e.bufferPaths[key] = path
	e.bufferKind[key] = kind
}

func (e *engine) alreadyApplied(path, kind string) bool {
	return e.applied[canonicalBufferKey(path)][kind]
}

func (e *engine) markApplied(path, kind string) {
	key := canonicalBufferKey(path)
	if e.applied[key] == nil {
		e.applied[key] = map[string]bool{}
	}
	e.applied[key][kind] = true
}

func canonicalBufferKey(path string) string {
	return strings.ToLower(filepath.Clean(path))
}

func cloneApplied(source map[string]map[string]bool) map[string]map[string]bool {
	result := make(map[string]map[string]bool, len(source))
	for path, fixes := range source {
		result[path] = maps.Clone(fixes)
	}
	return result
}

func trimResourcePrefix(value string) string {
	value = strings.TrimSpace(value)
	const prefix = "Resource"
	if len(value) >= len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
		return value[len(prefix):]
	}
	return value
}

func unormByte(value float32) byte {
	scaled := float64(value) * 255
	if math.IsNaN(scaled) || scaled <= 0 {
		return 0
	}
	if scaled >= 255 {
		return 255
	}
	return byte(scaled)
}

func (e *engine) warn(message string) {
	e.warnings = append(e.warnings, message)
	if e.log != nil {
		e.log("Warning: " + message)
	}
}

func decodeINI(data []byte) (string, textEncoding, error) {
	// Go parses UTF-8 without its BOM, restores it on write, and uses GBK for legacy text.
	pairs := bytes.Count(data, []byte("\r\n"))
	encoding := textEncoding{crlf: pairs > 0 && pairs == bytes.Count(data, []byte("\n"))}
	if bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		encoding.name, encoding.bom, data = "utf8", true, data[3:]
		return string(data), encoding, nil
	}
	if utf8.Valid(data) {
		encoding.name = "utf8"
		return string(data), encoding, nil
	}
	decoded, err := ioReadAll(transform.NewReader(bytes.NewReader(data), simplifiedchinese.GBK.NewDecoder()))
	if err != nil {
		return "", encoding, infra.WithCause(errors.New("INI is neither UTF-8 nor GBK"), err)
	}
	encoding.name = "gbk"
	return string(decoded), encoding, nil
}

func encodeINI(content string, encoding textEncoding) ([]byte, error) {
	if encoding.crlf {
		content = strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\n", "\r\n")
	}
	if encoding.name == "gbk" {
		return ioReadAll(transform.NewReader(strings.NewReader(content), simplifiedchinese.GBK.NewEncoder()))
	}
	data := []byte(content)
	if encoding.bom {
		data = append([]byte{0xef, 0xbb, 0xbf}, data...)
	}
	return data, nil
}

var ioReadAll = func(reader interface{ Read([]byte) (int, error) }) ([]byte, error) {
	var buffer bytes.Buffer
	_, err := buffer.ReadFrom(reader)
	return buffer.Bytes(), err
}

func parseSections(content string) []section {
	lines := strings.SplitAfter(content, "\n")
	sections := []section{}
	offset := 0
	current := -1
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\n"))
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if current >= 0 {
				sections[current].end = offset
				sections[current].body = content[sections[current].start:offset]
			}
			sections = append(sections, section{start: offset, title: strings.TrimSpace(trimmed[1 : len(trimmed)-1])})
			current = len(sections) - 1
		}
		offset += len(line)
	}
	if current >= 0 {
		sections[current].end = len(content)
		sections[current].body = content[sections[current].start:]
	}
	return sections
}

func assignmentValue(body, key string) string {
	for _, line := range strings.Split(body, "\n") {
		if m := assignmentPattern.FindStringSubmatch(line); len(m) == 3 && strings.EqualFold(m[1], key) {
			return strings.TrimSpace(m[2])
		}
	}
	return ""
}

func stringArg(args []any, index int) (string, error) {
	if index >= len(args) {
		return "", errors.New("missing string argument")
	}
	value, ok := args[index].(string)
	if !ok {
		return "", errors.New("argument is not a string")
	}
	return value, nil
}

func stringSlice(value any) ([]string, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("argument is not a sequence")
	}
	result := make([]string, len(items))
	for i, item := range items {
		value, ok := item.(string)
		if !ok {
			return nil, errors.New("sequence contains a non-string")
		}
		result[i] = value
	}
	return result, nil
}

func uintSlice(value any) ([]uint32, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("argument is not a sequence")
	}
	result := make([]uint32, len(items))
	for i, item := range items {
		number, ok := integerValue(item)
		if !ok || number < 0 || number > math.MaxUint32 {
			return nil, errors.New("sequence contains an invalid integer")
		}
		result[i] = uint32(number)
	}
	return result, nil
}

func integerValue(value any) (int64, bool) {
	switch number := value.(type) {
	case int64:
		return number, true
	case json.Number:
		parsed, err := number.Int64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func hashArgs(args []any, index int) ([]string, error) {
	if index >= len(args) {
		return nil, errors.New("missing hash argument")
	}
	if value, ok := args[index].(string); ok {
		return []string{value}, nil
	}
	return stringSlice(args[index])
}

func relativeDisplay(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.Base(path)
	}
	return relative
}

func formatStride(chunks []string) (int, error) {
	total := 0
	for _, chunk := range chunks {
		size, err := chunkSize(chunk)
		if err != nil {
			return 0, err
		}
		if size > math.MaxInt-total {
			return 0, errors.New("texcoord stride exceeds the maximum size")
		}
		total += size
	}
	return total, nil
}

func chunkSize(chunk string) (int, error) {
	if len(chunk) < 2 {
		return 0, errors.New("invalid struct format")
	}
	count, err := strconv.Atoi(chunk[:len(chunk)-1])
	if err != nil {
		return 0, err
	}
	size := map[byte]int{'B': 1, 'e': 2, 'f': 4}[chunk[len(chunk)-1]]
	if size == 0 {
		return 0, errors.New("unsupported struct format")
	}
	if count < 0 || count > math.MaxInt/size {
		return 0, errors.New("invalid texcoord element count")
	}
	return count * size, nil
}

func convertChunk(data []byte, oldChunk, newChunk string, first bool) ([]byte, error) {
	oldCount, _ := strconv.Atoi(oldChunk[:len(oldChunk)-1])
	newCount, _ := strconv.Atoi(newChunk[:len(newChunk)-1])
	if oldCount != newCount {
		return nil, errors.New("texcoord element count changed")
	}
	colour := first && (oldChunk == "4B" && newChunk == "4f" || oldChunk == "4f" && newChunk == "4B")
	size, _ := chunkSize(newChunk)
	out := make([]byte, 0, size)
	for i := range oldCount {
		var value float32
		switch oldChunk[len(oldChunk)-1] {
		case 'B':
			value = float32(data[i])
			if colour {
				value /= 255
			}
		case 'e':
			raw := binary.LittleEndian.Uint16(data[i*2:])
			value = float16.Frombits(raw).Float32()
			if math.IsNaN(float64(value)) {
				value = math.Float32frombits(uint32(raw&0x8000)<<16 | 0x7fc00000)
			}
		case 'f':
			value = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
		}
		switch newChunk[len(newChunk)-1] {
		case 'B':
			if !colour || math.IsInf(float64(value), 0) {
				return nil, errors.New("cannot pack texcoord value as a byte")
			}
			out = append(out, unormByte(value))
		case 'f':
			out = binary.LittleEndian.AppendUint32(out, math.Float32bits(value))
		case 'e':
			half := float16.Fromfloat32(value)
			if half.IsInf(0) && !math.IsInf(float64(value), 0) {
				return nil, errors.New("texcoord value overflows half precision")
			}
			bits := half.Bits()
			if half.IsNaN() {
				bits = bits&0x8000 | 0x7e00
			}
			out = binary.LittleEndian.AppendUint16(out, bits)
		}
	}
	return out, nil
}
