package ui

import (
	"encoding/json"
	"testing"

	"nahida.live/desktop/internal/agent"
)

func TestRunningAgentCanStopAfterQueuedCancellation(t *testing.T) {
	t.Parallel()
	s := &Shell{}
	s.agent.shown, s.agent.runID, s.agent.cancelling = "session", "turn", true
	s.agentEvent(agent.AgentStreamEvent{
		SessionID: "session", RunID: "turn", Sequence: 2, Type: "status", Payload: map[string]any{"status": "running"},
	})
	if s.agent.cancelling || s.agent.runID != "turn" {
		t.Fatal("Stop remained unavailable after the queued turn started")
	}
}

func TestAcceptAgentEventDropsStaleEventsPerRun(t *testing.T) {
	latest := map[string]int64{}
	steps := []struct {
		run  string
		seq  int64
		want bool
	}{
		{"a", 2, true}, {"a", 2, false}, {"a", 1, false}, {"a", 3, true}, {"b", 1, true},
	}
	for _, step := range steps {
		got := acceptAgentEvent(latest, agent.AgentStreamEvent{RunID: step.run, Sequence: step.seq})
		if got != step.want {
			t.Fatalf("accept(%s, %d) = %v, want %v", step.run, step.seq, got, step.want)
		}
	}
}

func TestUpdateAgentLiveEntriesKeepsRoundOrder(t *testing.T) {
	event := func(seq int64, kind string, payload any) agent.AgentStreamEvent {
		return agent.AgentStreamEvent{SessionID: "session", RunID: "run", Sequence: seq, Type: kind, Payload: payload}
	}
	var entries []agentEntry
	for _, e := range []agent.AgentStreamEvent{
		event(1, "assistant-delta", map[string]any{"delta": "조사 "}),
		event(2, "assistant-delta", map[string]any{"delta": "시작"}),
		event(3, "tool-start", agent.ToolCall{ID: "tool-1", Name: "read_file"}),
		event(4, "tool-end", agent.ToolEndPayload{
			ToolName: "read_file", ToolCallID: "tool-1", Result: json.RawMessage(`{"ok":true}`),
			ChangedFiles: new([]string{"mod.ini"}), Images: []agent.AgentImage{{Name: "preview.png"}},
		}),
		event(5, "reasoning-delta", map[string]any{"delta": "결과 확인"}),
		event(6, "assistant-delta", map[string]any{"delta": "완료"}),
	} {
		entries = updateAgentLiveEntries(entries, e)
	}

	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}
	if e := entries[0]; e.Text != "조사 시작" || e.streaming {
		t.Errorf("first message = %q streaming=%v, want settled text", e.Text, e.streaming)
	}
	if e := entries[1]; e.Type != "tool/end" || e.ToolCallID != "tool-1" || e.Sequence != 3 ||
		string(e.Result) != `{"ok":true}` || len(e.ChangedFiles) != 1 || e.ChangedFiles[0] != "mod.ini" ||
		len(e.Images) != 1 || e.Images[0].Name != "preview.png" {
		t.Errorf("tool entry = %+v, want tool-1 ended in place of its start", e)
	}
	if e := entries[2]; e.Reasoning != "결과 확인" || e.reasoningStreaming || e.Text != "" {
		t.Errorf("reasoning entry = %+v, want settled reasoning only", e)
	}
	if e := entries[3]; e.Text != "완료" || !e.streaming {
		t.Errorf("last message = %q streaming=%v, want streaming text", e.Text, e.streaming)
	}
}

func TestAgentPendingApprovalBlocksOnlyOpenApprovals(t *testing.T) {
	if agentPendingApproval([]agent.AgentApproval{{Status: "completed"}, {Status: "failed"}}) {
		t.Error("finished approvals block the composer")
	}
	if !agentPendingApproval([]agent.AgentApproval{{Status: "failed"}, {Status: "executing"}}) {
		t.Error("an executing approval does not block the composer")
	}
}

func TestAgentSessionGroupsUnifiesModSessionsByModID(t *testing.T) {
	sessions := []agent.AgentSessionSummary{
		{
			ID:    "s1",
			Title: "First",
			Scope: agent.AgentScope{
				Type:    "mod",
				ModID:   "mod-1",
				ModPath: `C:\Mods\Char\CoolMod`,
				ModName: "CoolMod",
			},
		},
		{
			ID:    "s2",
			Title: "Second",
			Scope: agent.AgentScope{
				Type:    "mod",
				ModID:   "mod-1",
				ModPath: `C:\Mods\Char\DISABLED CoolMod`,
				ModName: "CoolMod",
			},
		},
		{
			ID:    "s3",
			Title: "Other",
			Scope: agent.AgentScope{
				Type:    "mod",
				ModID:   "mod-2",
				ModPath: `C:\Mods\Char\OtherMod`,
				ModName: "OtherMod",
			},
		},
	}

	groups := agentSessionGroups(sessions)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2: %+v", len(groups), groups)
	}
	if len(groups[0].sessions) != 2 || groups[0].sessions[0].ID != "s1" || groups[0].sessions[1].ID != "s2" {
		t.Fatalf("first group = %+v, want s1 and s2 together", groups[0])
	}
	if !sameAgentScope(sessions[0].Scope, sessions[1].Scope) {
		t.Fatal("sameAgentScope returned false for toggled sessions sharing ModID")
	}
	unbound := agent.AgentScope{Type: "mod", ModPath: sessions[0].Scope.ModPath}
	if sameAgentScope(sessions[0].Scope, unbound) {
		t.Fatal("an untracked replacement at the old path could reuse the tracked mod's empty chat")
	}

	syncAgentSessionScope(sessions, agent.AgentSessionSummary{
		ID:    "s1",
		Title: "Renamed chat",
		Scope: agent.AgentScope{
			Type:    "mod",
			ModID:   "mod-1",
			ModPath: `C:\Mods\Char\DISABLED CoolMod`,
			ModName: "CoolMod Renamed",
		},
	})
	if sessions[0].Title != "Renamed chat" || sessions[1].Scope.ModName != "CoolMod Renamed" ||
		sessions[2].Scope.ModName != "OtherMod" {
		t.Fatalf("sessions after syncAgentSessionScope = %+v", sessions)
	}
}
