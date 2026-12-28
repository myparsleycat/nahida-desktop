package ui

import (
	"context"
	"slices"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/agent/integration"
	"nahida.live/desktop/internal/gamemcp"
)

type integrationSettings struct {
	location integration.Location
	status   integration.Status
	draft    integration.Config
	busy     bool
	failure  error
}

func (s *Shell) inspectIntegration(loc integration.Location) {
	g := &s.settings.agent.link
	if g.busy {
		return
	}
	if loc.Client == "" {
		loc.Client = gamemcp.Builtin
	}
	g.location, g.busy, g.failure = loc, true, nil
	agentCall(s, "integration.inspect", nil, func(ctx context.Context) (integration.Status, error) {
		return s.deps.Agent.Integrations.Inspect(ctx, loc)
	}, func(status integration.Status, err error) {
		g.busy, g.failure = false, err
		g.status = status
		g.draft = status.Config
		g.draft.Skills = slices.Clone(status.Skills)
		if !status.Managed && loc.Client != gamemcp.Builtin && err == nil {
			g.draft.MCP = status.Server != integration.Conflict
			for _, name := range integration.CoreSkills() {
				if status.States[name] != integration.Conflict {
					g.draft.Skills = append(g.draft.Skills, name)
				}
			}
		}
	})
}

func (s *Shell) saveIntegration(remove bool) {
	g := &s.settings.agent.link
	cfg := g.draft
	if remove {
		cfg = integration.Config{Location: g.location}
	}
	if !cfg.MCP && len(cfg.Skills) == 0 {
		remove = true
	}
	label := T("g.apply")
	hint := T("page.agent.link_confirm")
	if cfg.Client != gamemcp.Builtin && cfg.Project != "" {
		hint = T("page.agent.link_confirm_project")
	}
	forget := remove && g.failure != nil
	if remove {
		label = T("page.agent.link_remove")
		hint = T("page.agent.link_remove_hint")
	}
	if forget {
		label = T("page.agent.link_forget")
		hint = T("page.agent.link_forget_hint")
	} else if cfg.Client != gamemcp.Builtin {
		hint += "\n\n" + g.status.ConfigFile + "\n" + g.status.SkillDirectory
	}
	s.Confirm(
		Confirmation{
			Title:        T("page.agent.link_title"),
			Description:  hint,
			ConfirmLabel: label,
			Danger:       remove,
			OnResult: func(ok bool) {
				if !ok {
					return
				}
				g.busy = true
				agentCall(s, "integration.save", nil, func(ctx context.Context) ([]string, error) {
					if forget {
						return nil, s.deps.Agent.Integrations.Forget(ctx, cfg.Location)
					}
					return s.deps.Agent.Integrations.Save(ctx, cfg)
				}, func(kept []string, err error) {
					g.busy = false
					if err != nil {
						s.agentFailed(err)
						return
					}
					if len(kept) > 0 {
						s.toasts.Show(kit.ToastWarning, T("page.agent.link_kept"), strings.Join(kept, "\n"))
					} else {
						s.toasts.Show(kit.ToastSuccess, T("page.agent.settings_saved"), "")
					}
					s.inspectIntegration(cfg.Location)
				})
			},
		},
	)
}

func (s *Shell) testIntegration(loc integration.Location) {
	g := &s.settings.agent.link
	g.busy = true
	agentCall(s, "integration.test", nil, func(ctx context.Context) (int, error) {
		return s.deps.Agent.Integrations.Test(ctx, loc)
	}, func(count int, err error) {
		g.busy = false
		if err != nil {
			s.agentFailed(err)
			return
		}
		s.toasts.Show(kit.ToastSuccess, T("page.agent.link_tested", "count", count), "")
	})
}

func (s *Shell) integrationSettings() *fairy.El {
	if s.deps.Agent.Integrations == nil {
		return nil
	}
	g := &s.settings.agent.link
	loc, view, draft := g.location, g.status, &g.draft
	disabled := kit.Disabled(g.busy)
	muted := kit.T().MutedForeground
	clients := []kit.Item{
		{Label: T("page.agent.title"), Value: gamemcp.Builtin},
		{Label: "Codex", Value: integration.Codex},
		{Label: "Claude Code", Value: integration.Claude},
		{Label: "Antigravity", Value: integration.Antigravity},
	}
	rows := []*fairy.El{fairy.Row(
		kit.Select("settings.agent.link-client", loc.Client, clients, func(client string) { s.inspectIntegration(integration.Location{Client: client}) }, disabled).
			Grow(1).
			Basis(0).
			Label(T("page.agent.link_title")),
		kit.Button(
			T("page.agent.server_refresh"),
			func() { s.inspectIntegration(loc) },
			kit.Ghost,
			kit.Small,
			disabled,
		),
	).Gap(8).Align(fairy.Center)}
	builtin := loc.Client == gamemcp.Builtin
	if !builtin {
		scopes := []kit.Item{{Label: T("page.agent.link_user"), Value: "user"}}
		projects := slices.Clone(view.Projects)
		slices.SortFunc(projects, s.nameCompare())
		if loc.Project != "" && !slices.Contains(projects, loc.Project) {
			projects = append(projects, loc.Project)
		}
		value := "user"
		for _, path := range projects {
			scopes = append(scopes, kit.Item{Label: path, Value: path})
		}
		if loc.Project != "" {
			value = loc.Project
		}
		rows = append(rows, fairy.Row(
			kit.Select("settings.agent.link-scope", value, scopes, func(scope string) {
				if scope == "user" {
					scope = ""
				}
				s.inspectIntegration(integration.Location{Client: loc.Client, Project: scope})
			}, disabled).Label(T("page.agent.link_scope")).Grow(1).Basis(0).MinW(0),
			kit.Button(T("page.agent.link_project"), func() {
				g.busy = true
				go func() {
					result, err := s.deps.Dialog.SelectDirectory("xxmi-agent-project")
					fairy.Go(func() {
						g.busy = false
						if err != nil {
							s.agentFailed(err)
						} else if !result.Canceled {
							s.inspectIntegration(integration.Location{Client: loc.Client, Project: result.FilePath})
						}
					})
				}()
			}, kit.Ghost, kit.Small, disabled),
		).Gap(8).Align(fairy.Center))
	}
	if g.busy {
		rows = append(rows, kit.Spinner(18))
	} else if g.failure != nil {
		rows = append(rows, fairy.Text(g.failure.Error()).Color(kit.T().Destructive))
		if view.Managed {
			rows = append(
				rows,
				kit.Button(T("page.agent.link_forget"), func() { s.saveIntegration(true) }, kit.Ghost, kit.Small),
			)
		}
	} else {
		status := T("page.agent.link_" + string(view.Server))
		if view.Running {
			status += " · " + T("page.agent.link_sessions", "count", view.Connections)
		}
		if builtin {
			rows = append(rows, fairy.Text(T("page.agent.link_builtin")).FontSize(12).Color(muted))
		} else {
			cli := view.CLI
			if cli == "" {
				cli = T("page.agent.link_no_cli")
			}
			rows = append(rows, fairy.Text(cli+"\n"+view.ConfigFile+"\n"+view.SkillDirectory).FontSize(12).Color(muted))
		}
		rows = append(
			rows,
			settingRow(
				"XXMI MCP",
				status,
				kit.Switch(draft.MCP, func(on bool) { draft.MCP = on }, kit.Disabled(view.Server == integration.Conflict && !view.MCP)).
					Label("XXMI MCP"),
			).PadXY(0, 0),
		)
		if draft.MCP {
			rows = append(rows, permissionControls(&draft.Permissions, false)...)
		}
		if !builtin {
			rows = append(rows, agentFieldLabel(T("page.agent.skills")))
			grid := fairy.Col().Gap(7)
			for i, name := range integration.Skills() {
				if i == len(integration.CoreSkills()) {
					grid.Child(agentFieldLabel(T("page.agent.link_optional")))
				}
				state := view.States[name]
				selected := slices.Contains(draft.Skills, name)
				grid.Child(fairy.Row(kit.Checkbox(selected, func(on bool) {
					if on {
						draft.Skills = append(draft.Skills, name)
					} else {
						draft.Skills = slices.DeleteFunc(draft.Skills, func(v string) bool { return v == name })
					}
				}, kit.Label(name), kit.Disabled(state == integration.Conflict && !slices.Contains(view.Skills, name))).FontSize(12),
					fairy.Spacer(), fairy.Text(T("page.agent.link_"+string(state))).Color(muted).FontSize(12)).Gap(4))
			}
			rows = append(
				rows,
				grid,
				kit.Checkbox(draft.AutoUpdate, func(on bool) { draft.AutoUpdate = on }, kit.Label(T("page.agent.link_auto")), kit.Disabled(len(draft.Skills) == 0)).
					FontSize(12),
			)
		}
		buttons := fairy.Row().Align(fairy.Center).Gap(4)
		if view.Managed {
			buttons.Child(
				kit.Button(T("page.agent.link_remove"), func() { s.saveIntegration(true) }, kit.Ghost, kit.Small),
			)
		}
		buttons.Child(fairy.Spacer())
		if view.MCP {
			buttons.Child(
				kit.Button(
					T("page.agent.test_connection"),
					func() { s.testIntegration(loc) },
					kit.Ghost,
					kit.Small,
					kit.Disabled(!view.Running || view.Server != integration.Installed),
				),
			)
		}
		buttons.Child(
			kit.Button(
				T("g.apply"),
				func() { s.saveIntegration(false) },
				kit.Disabled(!view.Managed && !draft.MCP && len(draft.Skills) == 0),
			),
		)
		rows = append(rows, buttons)
	}
	return agentSettingsGroup(T("page.agent.link_title"), T("page.agent.link_hint"), rows...)
}
