package gamemcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

type analysisQuery struct {
	target
	Capture string `json:"capture,omitempty" jsonschema:"Private capture ID. Omit to check readiness and supported options."`
	WaitMS  int    `json:"wait_ms,omitempty" jsonschema:"Wait up to 45000 ms for this capture to finish. Zero returns current status."`
}

type analysisStart struct {
	target
	Hunt         string   `json:"hunt,omitempty" jsonschema:"Pass the active hunting handle if hunting is reserved"`
	Trial        string   `json:"trial,omitempty" jsonschema:"Pass the active variable trial handle if applicable"`
	Frames       uint16   `json:"frames,omitempty" jsonschema:"Number of consecutive frames from 1 to 60, default 1"`
	Resources    []string `json:"resources,omitempty" jsonschema:"Select ib, vb, cb, texture, rt_uav or depth. Omit for logs only. rt_uav enables both render targets and writable resources."`
	Formats      []string `json:"formats,omitempty" jsonschema:"Optional buf or txt for buffers and dds for images. Defaults to buf and dds."`
	Metadata     []string `json:"metadata,omitempty" jsonschema:"Optional bindings for buffers, commands for execution traces and pipelines for original D3D12 shaders and pipeline state on disk. Check support with xxmi_get_analysis."`
	FirstDraw    uint32   `json:"first_draw,omitempty" jsonschema:"First draw to dump, inclusive and one-based, zero for no lower bound"`
	LastDraw     uint32   `json:"last_draw,omitempty" jsonschema:"Last draw to dump, inclusive, zero for no upper bound"`
	Shader       string   `json:"shader,omitempty" jsonschema:"Only dump bindings on draws matching this hexadecimal shader hash. Other draws remain in the log."`
	MaxResources uint16   `json:"max_resources,omitempty" jsonschema:"Resource limit for the capture from 1 to 4096, default 128"`
	ReadbackMB   uint16   `json:"readback_mb,omitempty" jsonschema:"Readback budget in MiB from 1 to 512, default 64"`
}

type captureID struct {
	target
	Capture string `json:"capture" jsonschema:"Private capture ID returned by xxmi_start_analysis"`
}

type analysisResult struct {
	Frame         string   `json:"frame"`
	Ready         bool     `json:"ready"`
	Phase         string   `json:"phase"`
	Capture       string   `json:"capture,omitempty"`
	Resources     []string `json:"resources"`
	Formats       []string `json:"formats"`
	Metadata      []string `json:"metadata,omitempty"`
	Requested     uint16   `json:"requested_frames"`
	Recorded      uint16   `json:"recorded_frames"`
	Draws         uint32   `json:"draws"`
	Matched       uint32   `json:"matched_draws"`
	Attempts      uint32   `json:"resource_attempts"`
	Missing       uint32   `json:"missing"`
	ReservedBytes string   `json:"reserved_bytes"`
	Directory     string   `json:"directory,omitempty"`
	Detail        string   `json:"detail,omitempty"`
}

var analysisOptions = [...]string{
	"rt_uav",
	"depth",
	"texture",
	"cb",
	"vb",
	"ib",
	8: "dds",
	"buf",
	"txt",
	25: "bindings",
	26: "commands",
	28: "pipelines",
}
var phases = []string{"idle", "recording", "saving", "complete", "partial", "failed", "cancelled", "external"}

func analysisMask(names []string, start, end int) (uint32, error) {
	var mask uint32
	for _, name := range names {
		found := false
		for bit := start; bit < end; bit++ {
			if name != "" && analysisOptions[bit] == name && mask&(1<<bit) == 0 {
				mask |= 1 << bit
				found = true
				break
			}
		}
		if !found {
			return 0, fmt.Errorf("INVALID_ARGUMENT: unknown or duplicate capture option %q", name)
		}
	}
	return mask, nil
}

func (in analysisStart) request() (gamecontrol.AnalysisRequest, error) {
	if in.Frames == 0 {
		in.Frames = 1
	}
	if in.MaxResources == 0 {
		in.MaxResources = 128
	}
	if in.ReadbackMB == 0 {
		in.ReadbackMB = 64
	}
	if in.Frames > 60 || in.MaxResources > 4096 || in.ReadbackMB > 512 ||
		in.LastDraw != 0 && in.FirstDraw > in.LastDraw {
		return gamecontrol.AnalysisRequest{}, errors.New("INVALID_ARGUMENT: invalid frame, draw or resource limits")
	}
	resources, err := analysisMask(in.Resources, 0, 6)
	if err != nil {
		return gamecontrol.AnalysisRequest{}, err
	}
	formats, err := analysisMask(in.Formats, 8, 11)
	if err != nil {
		return gamecontrol.AnalysisRequest{}, err
	}
	metadata, err := analysisMask(in.Metadata, 25, len(analysisOptions))
	if err != nil {
		return gamecontrol.AnalysisRequest{}, err
	}
	if resources == 0 && formats != 0 {
		return gamecontrol.AnalysisRequest{}, errors.New("INVALID_ARGUMENT: choose resources before formats")
	}
	if metadata&(1<<25) != 0 && resources&0x3d == 0 {
		return gamecontrol.AnalysisRequest{}, errors.New("INVALID_ARGUMENT: bindings require buffer resources")
	}
	if resources&7 != 0 {
		formats |= 0x100
	}
	if resources&0x3c != 0 && formats&0x600 == 0 {
		formats |= 0x200
	}
	cmd := gamelink.Analyse{
		Action:       gamelink.AnalysisBegin,
		Frames:       in.Frames,
		Options:      resources | formats | metadata,
		FirstDraw:    in.FirstDraw,
		LastDraw:     in.LastDraw,
		MaxResources: in.MaxResources,
		ReadbackMB:   in.ReadbackMB,
	}
	if in.Shader != "" {
		cmd.Shader, err = parseHash(in.Shader)
		if err != nil {
			return gamecontrol.AnalysisRequest{}, err
		}
	}
	return gamecontrol.AnalysisRequest{Session: in.Session, Hunt: in.Hunt, Trial: in.Trial, Command: cmd}, nil
}

func (r *resources) startAnalysis(ctx context.Context, owner string, in analysisStart) (analysisResult, error) {
	req, err := in.request()
	if err != nil {
		return analysisResult{}, err
	}
	_, state, err := r.monitor.Analyse(ctx, owner, gamecontrol.AnalysisRequest{Session: in.Session})
	if err != nil {
		return analysisResult{}, err
	}
	if len(in.Metadata) != 0 && req.Command.Options&^state.Options != 0 {
		return analysisResult{}, errors.New("UNSUPPORTED_METADATA: query supported analysis options before capture")
	}
	req.Command.Options |= state.Options & gamelink.AnalysisDirectory
	return r.analysis(ctx, owner, req)
}

func (r *resources) getAnalysis(ctx context.Context, owner string, in analysisQuery) (analysisResult, error) {
	if in.WaitMS < 0 || in.WaitMS > 45000 || in.WaitMS != 0 && in.Capture == "" {
		return analysisResult{}, errors.New("INVALID_ARGUMENT: wait_ms requires a capture and must be 0..45000")
	}
	var last analysisResult
	err := poll(ctx, in.WaitMS, 100*time.Millisecond, func(ctx context.Context) (bool, error) {
		out, err := r.analysis(ctx, owner, gamecontrol.AnalysisRequest{Session: in.Session, Capture: in.Capture})
		if err == nil {
			last = out
		}
		return out.Phase != "recording" && out.Phase != "saving", err
	})
	if errors.Is(err, errWaitExpired) && last.Capture != "" {
		return last, nil
	}
	return last, err
}

func (r *resources) cancelAnalysis(ctx context.Context, owner string, in captureID) (analysisResult, error) {
	return r.analysis(
		ctx,
		owner,
		gamecontrol.AnalysisRequest{
			Session: in.Session,
			Capture: in.Capture,
			Command: gamelink.Analyse{Action: gamelink.AnalysisCancel},
		},
	)
}

func (r *resources) analysis(
	ctx context.Context,
	owner string,
	in gamecontrol.AnalysisRequest,
) (analysisResult, error) {
	id, state, err := r.monitor.Analyse(ctx, owner, in)
	if err != nil {
		return analysisResult{}, err
	}
	return describeAnalysis(id, state)
}

func describeAnalysis(id string, state gamelink.AnalysisState) (analysisResult, error) {
	if int(state.Phase) >= len(phases) {
		return analysisResult{}, errors.New("PROTOCOL_ERROR: unknown analysis phase")
	}
	out := analysisResult{
		Frame:         frame(state.Frame),
		Ready:         state.Ready,
		Phase:         phases[state.Phase],
		Capture:       id,
		Resources:     []string{},
		Formats:       []string{},
		Requested:     state.Requested,
		Recorded:      state.Recorded,
		Draws:         state.Draws,
		Matched:       state.Matched,
		Attempts:      state.Resources,
		Missing:       state.Missing,
		ReservedBytes: frame(state.ReservedBytes),
		Directory:     state.Directory,
		Detail:        state.Detail,
	}
	for bit, name := range analysisOptions {
		if name != "" && state.Options&(1<<bit) != 0 {
			if bit < 6 {
				out.Resources = append(out.Resources, name)
			} else if bit >= 25 {
				out.Metadata = append(out.Metadata, name)
			} else {
				out.Formats = append(out.Formats, name)
			}
		}
	}
	return out, nil
}

type captureListing struct {
	listing
	Capture string `json:"capture" jsonschema:"Private ID of a finished capture"`
}

func (r *resources) analysisFiles(
	ctx context.Context,
	owner string,
	in captureListing,
) (page[gamecontrol.CaptureFile], error) {
	files, err := r.monitor.CaptureFiles(ctx, owner, in.Session, in.Capture)
	if err != nil {
		return page[gamecontrol.CaptureFile]{}, err
	}
	return paginate(in.listing, files, func(file gamecontrol.CaptureFile) bool { return in.matches(file.Name) })
}

func (r *resources) bindAnalysis(server *mcp.Server) {
	r.bindResults(server)
	if r.permissions.Read {
		r.bindShaders(server)
	}
	ownedTool(
		r,
		server,
		"xxmi_match_broken_hashes",
		"Rank hash candidates using a saved pre-update baseline or before_capture. Use match_shaders with one previous hash to compare runtime fingerprints against a capture or the live registry. Other actions: save_baseline, list_baselines, match, delete_baseline. Baselines persist locally across sessions. Never edits mods. Scores measure similarity, not probability.",
		!r.permissions.Control,
		r.matchHashes,
	)
	ownedTool(
		r,
		server,
		"xxmi_get_hunting",
		"Get hunting status, supported targets, selections and a page of recently visited hashes. D3D11 render targets use temporary IDs.",
		true,
		r.hunting,
	)
	ownedTool(
		r,
		server,
		"xxmi_hunt",
		"Begin a private hunt, then navigate, select, change marking mode or mark a target. Mark runs the configured shader dump without clipboard or snapshots. End to restore previous selections and mode. Changes renew the two-minute lease.",
		false,
		r.hunt,
	)
	ownedTool(
		r,
		server,
		"xxmi_get_analysis",
		"Check frame analysis readiness and available options, or inspect a capture by ID. Wait for complete, partial, failed or cancelled before reading files.",
		true,
		r.getAnalysis,
	)
	ownedTool(
		r,
		server,
		"xxmi_start_analysis",
		"Record frames in the importer folder. Enable hunting first. For complete startup tracking start the game with hunting=1. Track the returned ID through GPU readback and file writes. With analyse_fingerprints=1 check logged texture signatures in xxmi_search_bindings.",
		false,
		r.startAnalysis,
	)
	ownedTool(
		r,
		server,
		"xxmi_cancel_analysis",
		"Stop recording at a render boundary. Submitted GPU work may still be saving. Check final status with xxmi_get_analysis.",
		false,
		r.cancelAnalysis,
	)
	ownedTool(
		r,
		server,
		"xxmi_list_analysis_files",
		"List files in a finished capture. Filter by file name or extension. Use next_offset for another page.",
		true,
		r.analysisFiles,
	)
}
