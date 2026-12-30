package gamemcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
)

type shaderControl struct {
	target
	Action   string `json:"action" jsonschema:"begin, status, cancel or end"`
	Analysis string `json:"analysis,omitempty" jsonschema:"Private handle from begin. Required for cancel and end."`
}

type shaderStatus struct {
	Analysis       string `json:"analysis,omitempty"`
	State          string `json:"state"`
	Scan           string `json:"scan"`
	Generation     string `json:"generation"`
	Registered     uint32 `json:"registered"`
	Ready          uint32 `json:"ready"`
	Pending        uint32 `json:"pending"`
	Unsupported    uint32 `json:"unsupported"`
	Insufficient   uint32 `json:"insufficient"`
	Ambiguous      uint32 `json:"ambiguous"`
	BudgetExceeded uint32 `json:"budget_exceeded"`
	Unavailable    uint32 `json:"source_unavailable"`
	Retained       uint64 `json:"retained_bytes"`
}

func statusReport(handle string, state gamelink.ShaderAnalysisState) *shaderStatus {
	phase := "idle"
	if state.Active {
		phase = "active"
	}
	if state.Scan == gamelink.ShaderScanCollecting {
		phase = "collecting"
	}
	return &shaderStatus{
		Analysis:       handle,
		State:          phase,
		Scan:           [...]string{"not_started", "collecting", "complete", "cancelled", "failed"}[state.Scan],
		Generation:     frame(state.Generation),
		Registered:     state.Registered,
		Ready:          state.Ready,
		Pending:        state.Pending,
		Unsupported:    state.Unsupported,
		Insufficient:   state.Insufficient,
		Ambiguous:      state.Ambiguous,
		BudgetExceeded: state.Dropped,
		Unavailable:    state.Missing,
		Retained:       state.Retained,
	}
}

func (r *resources) shaderControl(ctx context.Context, owner string, in shaderControl) (shaderStatus, error) {
	var action uint8
	switch in.Action {
	case "begin":
		action = gamelink.ShaderBegin
	case "end":
		action = gamelink.ShaderEnd
	case "cancel":
		action = gamelink.ShaderCancel
	case "status":
	default:
		return shaderStatus{}, errors.New("INVALID_ARGUMENT: unknown shader analysis action")
	}
	if action != gamelink.ShaderStatus && !r.permissions.Control {
		return shaderStatus{}, errors.New("PERMISSION_DENIED: control required for shader collection")
	}
	handle, s, err := r.monitor.ShaderAnalysis(ctx, owner, in.Session, in.Analysis, action)
	if err != nil {
		return shaderStatus{}, err
	}
	return *statusReport(handle, s), nil
}

type shaderSummary struct {
	ID         string `json:"shader_id"`
	Hash       string `json:"hash"`
	Stage      string `json:"stage"`
	Format     string `json:"format"`
	Entry      string `json:"entry,omitempty"`
	Status     string `json:"status"`
	Operations uint32 `json:"operations"`
	Portable   bool   `json:"portable"`
	shaderResources
	Outputs string `json:"outputs,omitempty"`
	shaderSimilarity
}

type shaderResources struct {
	Textures       uint32 `json:"textures"`
	Samplers       uint32 `json:"samplers"`
	Constants      uint32 `json:"constant_buffers"`
	Structured     uint32 `json:"structured"`
	Raw            uint32 `json:"raw"`
	Storage        uint32 `json:"storage"`
	ResourcesKnown bool   `json:"resources_known"`
}

type shaderSimilarity struct {
	Strict           bool    `json:"strict_match"`
	Family           bool    `json:"family_match"`
	Decision         string  `json:"decision,omitempty"`
	OperationOverlap *uint16 `json:"operation_overlap,omitempty"`
	TripleOverlap    *uint16 `json:"triple_overlap,omitempty"`
}

func summarizeShader(batch *gamecontrol.ShaderBatch, row gamelink.ShaderRow) (shaderSummary, error) {
	id, err := batch.Handle(row.ID)
	if err != nil {
		return shaderSummary{}, err
	}
	out := shaderSummary{
		ID:              id,
		Hash:            fmt.Sprintf("%016x", row.Hash),
		Stage:           row.Stage,
		Format:          row.Format,
		Entry:           row.Entry,
		Status:          row.Status,
		Operations:      row.Operations,
		Portable:        row.Portable,
		shaderResources: resourceCounts(row), Outputs: row.Outputs, shaderSimilarity: similarity(row),
	}
	return out, nil
}

func resourceCounts(row gamelink.ShaderRow) shaderResources {
	return shaderResources{
		Textures:       row.Textures,
		Samplers:       row.Samplers,
		Constants:      row.Constants,
		Structured:     row.Structured,
		Raw:            row.Raw,
		Storage:        row.Storage,
		ResourcesKnown: row.ResourcesKnown,
	}
}

func similarity(row gamelink.ShaderRow) shaderSimilarity {
	out := shaderSimilarity{Strict: row.Strict, Family: row.Family, Decision: row.Decision}
	if row.Decision == "native" || row.Decision == "operations" {
		out.OperationOverlap = &row.OperationOverlap
		out.TripleOverlap = &row.TripleOverlap
	}
	return out
}

type shaderReport struct {
	frameanalysis.ShaderReport
	ID          string         `json:"shader_id,omitempty"`
	Fingerprint *shaderSummary `json:"fingerprint,omitempty"`
}

func (r *resources) inspectShader(ctx context.Context, owner string, in shaderQuery) (shaderReport, error) {
	var out shaderReport
	var err error
	if in.Capture != "" {
		out.ShaderReport, err = r.monitor.InspectShader(ctx, owner, in.Session, in.Capture, in.ShaderOptions)
		if err != nil || !slices.Contains(in.Include, "fingerprint") || len(out.RecordData) == 0 {
			return out, err
		}
	} else if in.Draw != "" || len(in.Hash) != 16 || in.Stage == "" {
		return out, errors.New("INVALID_ARGUMENT: live inspection requires stage and a 16-digit hash")
	}
	if !r.permissions.Read {
		return out, errors.New("PERMISSION_DENIED: shader fingerprints require read access")
	}
	batch, err := r.monitor.Shaders(owner, in.Session)
	if err != nil {
		return out, err
	}
	defer batch.Close()
	q := gamelink.ShaderQuery{Stage: in.Stage, Limit: 2, Inspect: in.Capture == ""}
	if in.Capture != "" {
		id, err := batch.Import(out.RecordData)
		if err != nil {
			return out, err
		}
		q.Scope = []uint64{id}
	} else {
		q.Hash, err = parseHash(in.Hash)
		if err != nil {
			return out, err
		}
	}
	reply, data, err := batch.Query(ctx, q)
	if err != nil {
		return out, err
	}
	if reply.Total == 0 {
		return out, errors.New("NOT_COLLECTED: check xxmi_shader_analysis status and retained sources")
	}
	if reply.Total != 1 || len(reply.Rows) != 1 {
		return out, errors.New("AMBIGUOUS_SHADER: select by draw")
	}
	row := reply.Rows[0]
	if in.Capture == "" {
		api, err := r.monitor.ShaderAPI(in.Session)
		if err != nil {
			return out, err
		}
		out.ShaderReport, err = frameanalysis.LiveShader(api, row.ID, data, in.ShaderOptions)
		if err != nil {
			return out, err
		}
	}
	if row.Stage != in.Stage || out.Hash != fmt.Sprintf("%016x", row.Hash) || q.Hash != 0 && q.Hash != row.Hash {
		return out, errors.New("PROTOCOL_ERROR: shader identity mismatch")
	}
	if !slices.Contains(in.Include, "fingerprint") {
		return out, nil
	}
	summary, err := summarizeShader(batch, row)
	if err != nil {
		return out, err
	}
	out.ID, out.Fingerprint = summary.ID, &summary
	return out, nil
}

type shaderScope struct {
	target
	Scope      string `json:"scope,omitempty" jsonschema:"runtime (default) or capture"`
	Capture    string `json:"capture,omitempty"`
	Generation string `json:"generation,omitempty" jsonschema:"Reuse the page generation to detect changes between requests"`
	Offset     uint32 `json:"offset,omitempty"`
	Limit      uint16 `json:"limit,omitempty" jsonschema:"1 to 200, default 50"`
}

func (s *shaderScope) prepare(ctx context.Context, b *gamecontrol.ShaderBatch) ([]uint64, uint64, bool, error) {
	if s.Limit == 0 {
		s.Limit = 50
	}
	if s.Limit > 200 || s.Scope != "" && s.Scope != "runtime" && s.Scope != "capture" ||
		s.Scope == "runtime" && s.Capture != "" ||
		s.Scope == "capture" && s.Capture == "" {
		return nil, 0, false, errors.New("INVALID_ARGUMENT: invalid shader scope or limit")
	}
	var generation uint64
	if s.Generation != "" {
		var err error
		generation, err = strconv.ParseUint(s.Generation, 10, 64)
		if err != nil || generation == 0 {
			return nil, 0, false, errors.New("INVALID_ARGUMENT: invalid generation")
		}
	}
	ids, partial, err := b.Scope(ctx, s.Capture)
	return ids, generation, partial, err
}

type shaderSearch struct {
	shaderScope
	Reference string `json:"reference,omitempty" jsonschema:"Private shader_id for similarity search"`
	Mode      string `json:"mode,omitempty" jsonschema:"strict or family"`
	Near      bool   `json:"include_near_matches,omitempty" jsonschema:"Include candidates rejected by operation overlap"`
	Stage     string `json:"stage,omitempty"`
	Format    string `json:"format,omitempty" jsonschema:"dxbc, dxil or spirv"`
	Hash      string `json:"hash,omitempty"`
	Outputs   string `json:"match_outputs,omitempty"`
	Resources string `json:"match_resources,omitempty"`
	CBBytes   string `json:"match_cb_bytes,omitempty"`
}

type shaderResults struct {
	Generation   string          `json:"generation,omitempty"`
	Inconclusive uint32          `json:"inconclusive"`
	Evaluated    uint32          `json:"evaluated"`
	Matched      uint32          `json:"total"`
	Expected     uint32          `json:"expected_matches"`
	Additional   uint32          `json:"additional_matches,omitempty"`
	Incomplete   bool            `json:"incomplete"`
	Items        []shaderSummary `json:"items"`
	Next         uint32          `json:"next_offset,omitempty"`
}

func shaderResultsPage(
	batch *gamecontrol.ShaderBatch,
	page gamelink.ShaderPage,
	offset uint32,
	partial bool,
) (shaderResults, error) {
	out := shaderResults{
		Inconclusive: page.Inconclusive,
		Evaluated:    page.Evaluated,
		Matched:      page.Total,
		Expected:     page.Expected,
		Incomplete:   partial || page.Incomplete,
		Items:        make([]shaderSummary, 0, len(page.Rows)),
	}
	if page.Generation != 0 {
		out.Generation = frame(page.Generation)
	}
	for _, row := range page.Rows {
		item, err := summarizeShader(batch, row)
		if err != nil {
			return shaderResults{}, err
		}
		out.Items = append(out.Items, item)
	}
	if next := offset + uint32(len(out.Items)); next < out.Matched {
		out.Next = next
	}
	return out, nil
}

func shaderMode(mode string) (uint8, error) {
	switch mode {
	case "", "strict":
		return 0, nil
	case "family":
		return 1, nil
	default:
		return 0, errors.New("INVALID_ARGUMENT: mode must be strict or family")
	}
}

func (r *resources) searchShaders(ctx context.Context, owner string, in shaderSearch) (shaderResults, error) {
	var empty shaderResults
	batch, err := r.monitor.Shaders(owner, in.Session)
	if err != nil {
		return empty, err
	}
	defer batch.Close()
	scope, generation, partial, err := in.prepare(ctx, batch)
	if err != nil {
		return empty, err
	}
	mode, err := shaderMode(in.Mode)
	if err != nil {
		return empty, err
	}
	q := gamelink.ShaderQuery{
		Scope:      scope,
		Generation: generation,
		Offset:     in.Offset,
		Limit:      in.Limit,
		Mode:       mode,
		Stage:      in.Stage,
		Format:     in.Format,
		Near:       in.Near,
		Outputs:    in.Outputs,
		Resources:  in.Resources,
		CbBytes:    in.CBBytes,
	}
	if in.Stage != "" && !slices.Contains([]string{"vs", "hs", "ds", "gs", "ps", "cs"}, in.Stage) ||
		in.Format != "" && !slices.Contains([]string{"dxbc", "dxil", "spirv"}, in.Format) ||
		in.Near && in.Reference == "" {
		return empty, errors.New("INVALID_ARGUMENT: invalid stage, format or missing reference")
	}
	if in.Reference != "" {
		q.Reference, err = batch.ID(in.Reference)
		if err != nil {
			return empty, err
		}
	}
	if in.Hash != "" {
		q.Hash, err = parseHash(in.Hash)
		if err != nil {
			return empty, err
		}
	}
	reply, _, err := batch.Query(ctx, q)
	if err != nil {
		return empty, err
	}
	return shaderResultsPage(batch, reply, in.Offset, partial)
}

type shaderComparison struct {
	target
	Include   []string `json:"include,omitempty" jsonschema:"similarity, resources, outputs or slot_mapping; defaults to all"`
	Reference string   `json:"reference"`
	Candidate string   `json:"candidate"`
	Slots     []string `json:"slots,omitempty" jsonschema:"Reference texture or constant buffer slots, e.g. t5 and cb0. Ambiguous mappings are not guessed."`
}

type shaderPair[T any] struct {
	Reference T `json:"reference"`
	Candidate T `json:"candidate"`
}

type shaderDifference struct {
	Similarity *shaderSimilarity            `json:"similarity,omitempty"`
	Resources  *shaderPair[shaderResources] `json:"resources,omitempty"`
	Outputs    *shaderPair[string]          `json:"outputs,omitempty"`
	Mapping    map[string]string            `json:"slot_mapping,omitempty"`
	Unresolved []string                     `json:"unresolved_slots,omitempty"`
}

func shaderSlot(slot uint32) string {
	if slot < 128 {
		return fmt.Sprintf("t%d", slot)
	}
	return fmt.Sprintf("cb%d", slot-128)
}

func (r *resources) compareShaders(ctx context.Context, owner string, in shaderComparison) (shaderDifference, error) {
	var out shaderDifference
	for _, part := range in.Include {
		if !slices.Contains([]string{"similarity", "resources", "outputs", "slot_mapping"}, part) {
			return out, errors.New("INVALID_ARGUMENT: unknown shader comparison section")
		}
	}
	include := func(part string) bool { return len(in.Include) == 0 || slices.Contains(in.Include, part) }
	if len(in.Slots) > 142 || !include("slot_mapping") && len(in.Slots) > 0 {
		return out, errors.New("INVALID_ARGUMENT: slots require slot_mapping and at most 142 names")
	}
	slots := strings.Join(in.Slots, " ")
	if include("slot_mapping") && len(in.Slots) == 0 {
		slots = "*"
	}
	batch, err := r.monitor.Shaders(owner, in.Session)
	if err != nil {
		return out, err
	}
	defer batch.Close()
	ref, err := batch.ID(in.Reference)
	if err != nil {
		return out, err
	}
	targetID, err := batch.ID(in.Candidate)
	if err != nil {
		return out, err
	}
	reply, err := batch.Compare(ctx, ref, targetID, slots)
	if err != nil {
		return out, err
	}
	original, candidate := reply.Rows[0], reply.Rows[1]
	if include("similarity") {
		score := similarity(candidate)
		out.Similarity = &score
	}
	if include("resources") {
		out.Resources = &shaderPair[shaderResources]{resourceCounts(original), resourceCounts(candidate)}
	}
	if include("outputs") {
		out.Outputs = &shaderPair[string]{original.Outputs, candidate.Outputs}
	}
	if include("slot_mapping") {
		out.Mapping = make(map[string]string)
		for _, slot := range reply.Mappings {
			if slot.Physical == ^uint32(0) {
				out.Unresolved = append(out.Unresolved, shaderSlot(slot.Logical))
				continue
			}
			out.Mapping[shaderSlot(slot.Logical)] = shaderSlot(slot.Physical)
		}
	}
	return out, nil
}

type shaderExamples struct {
	target
	Mode    string   `json:"mode,omitempty" jsonschema:"strict (default) or family"`
	Include []string `json:"include" jsonschema:"1 to 64 shader IDs from the same stage"`
	Exclude []string `json:"exclude,omitempty"`
	Review  []string `json:"review,omitempty"`
}

type generatedRule struct {
	Rule             string          `json:"rule_id"`
	Stage            string          `json:"stage"`
	Mode             string          `json:"mode"`
	ExclusionsTested bool            `json:"exclusions_tested"`
	Outputs          string          `json:"match_outputs,omitempty"`
	Resources        string          `json:"match_resources,omitempty"`
	CBBytes          uint32          `json:"match_cb_bytes,omitempty"`
	CBUsed           uint32          `json:"match_cb_used,omitempty"`
	Review           []shaderSummary `json:"review,omitempty"`
}

func (r *resources) generateShaderRule(ctx context.Context, owner string, in shaderExamples) (generatedRule, error) {
	var out generatedRule
	mode, err := shaderMode(in.Mode)
	if err != nil {
		return out, err
	}
	batch, err := r.monitor.Shaders(owner, in.Session)
	if err != nil {
		return out, err
	}
	defer batch.Close()
	id, reply, err := batch.Generate(
		ctx,
		gamecontrol.ShaderExamples{Mode: mode, Include: in.Include, Exclude: in.Exclude, Review: in.Review},
	)
	if err != nil {
		return out, err
	}
	out = generatedRule{
		Rule:             id,
		Stage:            reply.Stage,
		Mode:             [2]string{"strict", "family"}[mode],
		ExclusionsTested: reply.Tested,
		Outputs:          reply.Outputs,
		Resources:        reply.Resources,
		CBBytes:          reply.CbBytes,
		CBUsed:           reply.CbUsed,
	}
	for _, row := range reply.Rows {
		item, err := summarizeShader(batch, row)
		if err != nil {
			return out, err
		}
		out.Review = append(out.Review, item)
	}
	return out, nil
}

type shaderValidation struct {
	shaderScope
	Rule string `json:"rule_id"`
}

func (r *resources) validateShaderRule(ctx context.Context, owner string, in shaderValidation) (shaderResults, error) {
	var empty shaderResults
	batch, err := r.monitor.Shaders(owner, in.Session)
	if err != nil {
		return empty, err
	}
	defer batch.Close()
	scope, generation, partial, err := in.prepare(ctx, batch)
	if err != nil {
		return empty, err
	}
	reply, err := batch.Validate(ctx, in.Rule, scope, generation, in.Offset, in.Limit)
	if err != nil {
		return empty, err
	}
	out, err := shaderResultsPage(batch, reply, in.Offset, partial)
	out.Additional = reply.Total - reply.Expected
	return out, err
}

type shaderExport struct {
	target
	Rule    string `json:"rule_id"`
	Section string `json:"section" jsonschema:"FingerprintOverride followed by a unique alphanumeric or underscore suffix"`
	Confirm bool   `json:"confirm" jsonschema:"Set true only with approval to create a disabled local draft"`
}

type shaderDraft struct {
	Path string `json:"path"`
}

func (r *resources) exportShaderRule(ctx context.Context, owner string, in shaderExport) (shaderDraft, error) {
	if !in.Confirm {
		return shaderDraft{}, errors.New("APPROVAL_REQUIRED: confirm draft creation")
	}
	batch, err := r.monitor.Shaders(owner, in.Session)
	if err != nil {
		return shaderDraft{}, err
	}
	defer batch.Close()
	path, err := batch.Export(ctx, in.Rule, in.Section)
	return shaderDraft{Path: path}, err
}

func (r *resources) bindShaders(server *mcp.Server) {
	ownedTool(
		r,
		server,
		"xxmi_shader_analysis",
		"Inspect collection status or begin five minutes of live shader collection without changing the INI. Control required to begin, cancel or end. Missing originals may require recreation or restart.",
		!r.permissions.Control,
		r.shaderControl,
	)
	ownedTool(
		r,
		server,
		"xxmi_search_shaders",
		"List live or captured shaders and find strict or family matches. Reuse the returned generation for pagination. Overlaps are thousandths, not confidence scores.",
		true,
		r.searchShaders,
	)
	ownedTool(
		r,
		server,
		"xxmi_compare_shaders",
		"Compare two private shader IDs with the runtime matcher. Request slots to resolve unique texture and constant buffer roles.",
		true,
		r.compareShaders,
	)
	ownedTool(
		r,
		server,
		"xxmi_generate_shader_rule",
		"Build a private selector from included and excluded shaders. Review IDs do not train the rule. Check exclusions_tested before use. No file is written.",
		true,
		r.generateShaderRule,
	)
	ownedTool(
		r,
		server,
		"xxmi_validate_shader_rule",
		"Evaluate the selector against runtime or captured originals. Additional matches need review. Incomplete coverage is not evidence of absence.",
		true,
		r.validateShaderRule,
	)
	if r.permissions.Control {
		ownedTool(
			r,
			server,
			"xxmi_export_shader_rule",
			"With explicit approval, write a new .ini.disabled draft under application data. Never edits mods or reloads configuration.",
			false,
			r.exportShaderRule,
		)
	}
}
