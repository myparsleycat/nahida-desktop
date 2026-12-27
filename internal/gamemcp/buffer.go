package gamemcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
)

type bufferQuery struct {
	captureID
	frameanalysis.BufferOptions
}

func (r *resources) inspectBuffer(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in bufferQuery,
) (*mcp.CallToolResult, frameanalysis.BufferReport, error) {
	owner := r.sessionOwner(req.Session)
	report, data, err := r.monitor.InspectBuffer(ctx, owner, in.Session, in.Capture, in.BufferOptions)
	if err != nil || len(data) == 0 {
		return nil, report, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: data}},
	}, report, nil
}
