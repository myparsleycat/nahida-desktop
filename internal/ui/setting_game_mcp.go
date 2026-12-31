package ui

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/clipboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamemcp"
)

type gameMCPSettings struct {
	loaded bool
	status gamemcp.Status
	draft  gamemcp.Config
	port   string
	saving bool
}

func (g *gameMCPSettings) load(status gamemcp.Status) {
	g.loaded = true
	g.status, g.draft = status, status.Config
	g.port = strconv.Itoa(g.draft.Port)
}

func (g *gameMCPSettings) dirty() bool {
	if !g.loaded || g.saving {
		return false
	}
	return g.draft != g.status.Config || strings.TrimSpace(g.port) != strconv.Itoa(g.status.Config.Port)
}

func (g *gameMCPSettings) discard() {
	if g.loaded {
		g.load(g.status)
	}
}

func (s *Shell) saveGameMCP(rotate bool) {
	g := &s.settings.agent.gameMCP
	if g.saving {
		return
	}
	config := g.draft
	port, err := strconv.ParseUint(strings.TrimSpace(g.port), 10, 16)
	if err != nil || port == 0 {
		s.toasts.Show(kit.ToastError, T("page.agent.server_port_error"), "")
		return
	}
	config.Port = int(port)
	g.saving = true
	agentCall(s, "game-mcp.configure", nil, func(ctx context.Context) (gamemcp.Status, error) {
		err := s.deps.GameMCP.Configure(ctx, config, rotate)
		return s.deps.GameMCP.Status(), err
	}, func(status gamemcp.Status, err error) {
		g.saving = false
		if err != nil {
			g.status = status
			s.agentFailed(err)
			return
		}
		g.load(status)
		s.toasts.Show(kit.ToastSuccess, T("page.agent.settings_saved"), "")
	})
}

func (s *Shell) copyGameMCP(value string) {
	if value == "" || !clipboard.SetText(value) {
		s.toasts.Show(kit.ToastError, T("page.agent.server_copy_failed"), "")
		return
	}
	s.toasts.Show(kit.ToastSuccess, T("page.agent.copied"), "")
}

func permissionControls(p *gamemcp.Permissions, busy bool) []*fairy.El {
	var rows []*fairy.El
	disabled := kit.Disabled(busy)
	for _, permission := range []struct {
		label   string
		enabled *bool
	}{
		{T("page.agent.server_read"), &p.Read},
		{T("page.agent.server_control"), &p.Control},
		{T("page.agent.server_screen"), &p.Screen},
		{T("page.agent.server_analysis"), &p.Analysis},
		{T("page.agent.server_profile"), &p.Profile},
	} {
		rows = append(
			rows,
			kit.Checkbox(*permission.enabled, func(on bool) { *permission.enabled = on }, kit.Label(permission.label), disabled).
				FontSize(12),
		)
	}
	return rows
}

func (s *Shell) gameMCPSettings() *fairy.El {
	service := s.deps.GameMCP
	if service == nil {
		return nil
	}
	g := &s.settings.agent.gameMCP
	p := &g.draft.Permissions
	status := T("page.agent.server_stopped")
	if g.status.Running {
		status = T("page.agent.server_running", "url", g.status.Config.URL(), "count", len(g.status.Clients))
	} else if g.status.Failure != "" {
		status = T("page.agent.server_failed", "error", g.status.Failure)
	}
	disabled := kit.Disabled(g.saving)
	rows := []*fairy.El{
		settingRow(
			T("page.agent.enabled"),
			status,
			kit.Switch(g.draft.Enabled, func(on bool) { g.draft.Enabled = on }, disabled).
				Label(T("page.agent.server_title")),
		).PadXY(0, 0),
		fairy.Row(
			agentField(T("page.agent.server_host"), kit.Select("settings.agent.server-host", g.draft.Host,
				[]kit.Item{{Label: "127.0.0.1", Value: "127.0.0.1"}, {Label: "::1", Value: "::1"}},
				func(host string) { g.draft.Host = host }, disabled).WFull()).Grow(1).Basis(0),
			agentField(
				T("page.agent.server_port"),
				kit.TextField(g.port, func(v string) { g.port = v }, disabled),
			).W(108),
			kit.Button(
				T("page.agent.server_refresh"),
				func() { g.status = service.Status() },
				kit.Ghost,
				kit.Small,
				disabled,
			),
		).Gap(12).Align(fairy.Center),
	}
	if len(g.status.Clients) > 0 {
		rows = append(rows, fairy.Text(strings.Join(g.status.Clients, ", ")).FontSize(12).NoWrap().Ellipsis())
	}
	rows = append(rows, permissionControls(p, g.saving)...)
	actions := fairy.Row(
		kit.Button(T("page.agent.server_rotate"), func() {
			s.Confirm(Confirmation{
				Title: T("page.agent.server_rotate"), Description: T("page.agent.server_rotate_hint"),
				ConfirmLabel: T("page.agent.server_rotate"), Danger: true,
				OnResult: func(ok bool) {
					if ok {
						s.saveGameMCP(true)
					}
				},
			})
		}, kit.Ghost, kit.Disabled(g.saving || !g.status.Running)),
	).Align(fairy.Center).Gap(4)
	if g.dirty() {
		actions.Child(
			fairy.Text(T("g.unsaved")).FontSize(12).LineHeight(16).Color(kit.T().MutedForeground),
			kit.Button(T("g.revert"), g.discard, kit.Ghost, kit.Small, disabled),
		)
	}
	actions.Child(
		fairy.Spacer(),
		kit.Button(T("g.apply"), func() { s.saveGameMCP(false) }, disabled, kit.Loading(g.saving)),
	)
	rows = append(rows, actions)
	if g.status.Running {
		endpoint := g.status.Config.URL()
		rows = append(rows,
			fairy.Text(T("page.agent.server_token_hint")).Color(kit.T().MutedForeground).FontSize(12),
			fairy.Row(
				kit.Button(
					T("page.agent.server_token"),
					func() { s.copyGameMCP(service.Token()) },
					kit.Ghost,
					kit.Small,
					disabled,
				),
				kit.Button(T("page.agent.server_copy", "client", "Codex"), func() {
					s.copyGameMCP("[mcp_servers.xxmi]\nurl = " + strconv.Quote(endpoint) +
						"\nbearer_token_env_var = \"NAHIDA_MCP_TOKEN\"\n")
				}, kit.Ghost, kit.Small, disabled),
				kit.Button(T("page.agent.server_copy", "client", "Claude Code"), func() {
					data, err := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"xxmi": map[string]any{
						"type": "http", "url": endpoint,
						"headers": map[string]string{"Authorization": "Bearer ${NAHIDA_MCP_TOKEN}"},
					}}}, "", "  ")
					if err != nil {
						s.agentFailed(err)
						return
					}
					s.copyGameMCP(string(data))
				}, kit.Ghost, kit.Small, disabled),
			).Gap(4),
		)
	}
	return agentSettingsGroup(T("page.agent.server_title"), T("page.agent.server_hint"), rows...)
}
