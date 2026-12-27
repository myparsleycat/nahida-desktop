package gamemcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
)

type variantQuery struct {
	target
	gamecontrol.SweepOptions
	Region *crop `json:"region,omitempty"`
}

func (t gameTools) sweepVariants(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	in variantQuery,
) (*mcp.CallToolResult, gamecontrol.SweepReport, error) {
	rect, err := in.Region.rectangle()
	if err != nil {
		return nil, gamecontrol.SweepReport{}, err
	}
	report, images, err := t.games.Sweep(ctx, in.Session, in.SweepOptions, rect)
	if err != nil {
		return nil, report, err
	}
	result := &mcp.CallToolResult{}
	for _, data := range images {
		result.Content = append(result.Content, &mcp.ImageContent{MIMEType: "image/png", Data: data})
	}
	return result, report, nil
}
