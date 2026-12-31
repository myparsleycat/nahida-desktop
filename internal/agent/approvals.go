package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	agentactions "nahida.live/desktop/internal/agent/actions"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
)

const interruptedApprovalErrorMessage = "application restarted while action was executing"

func (s *Service) repairInterruptedApprovals(ctx context.Context, client *db.Client) error {
	rows, err := client.AgentApprovals.ListStatus(ctx, "failed")
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Error != interruptedApprovalErrorMessage {
			continue
		}
		events, err := client.AgentEvents.List(ctx, row.SessionID)
		if err != nil {
			return err
		}
		hasToolEnd, hasApprovalUpdate := false, false
		for _, event := range events {
			if event.TurnID != row.TurnID {
				continue
			}
			switch event.EventType {
			case "tool/end":
				var payload struct {
					ToolCallID string `json:"toolCallId"`
				}
				if json.Unmarshal([]byte(event.Payload), &payload) == nil && payload.ToolCallID == row.ToolCallID {
					hasToolEnd = true
				}
			case "approval/updated":
				var approval AgentApproval
				if json.Unmarshal([]byte(event.Payload), &approval) == nil && approval.ID == row.ID {
					hasApprovalUpdate = true
				}
			}
		}
		if !hasToolEnd {
			payload := ToolEndPayload{
				ToolName:   approvalToolName(row.ActionID),
				ToolCallID: row.ToolCallID,
				Result:     json.RawMessage(`{"completed":false}`),
				Error:      new(interruptedApprovalErrorMessage),
			}
			if _, err := s.appendEvent(ctx, db.AgentEventRow{
				SessionID: row.SessionID, TurnID: row.TurnID, EventType: "tool/end",
			}, payload); err != nil {
				return err
			}
		}
		if !hasApprovalUpdate {
			if _, err := s.appendEvent(ctx, db.AgentEventRow{
				SessionID: row.SessionID, TurnID: row.TurnID, EventType: "approval/updated",
			}, agentApproval(row)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) ApproveAction(ctx context.Context, approvalID string) error {
	return s.approveAction(ctx, approvalID, false)
}

// ApproveActionForSession approves a pending script run and lets later scripts in the same
// conversation start without asking again.
func (s *Service) ApproveActionForSession(ctx context.Context, approvalID string) error {
	return s.approveAction(ctx, approvalID, true)
}

func (s *Service) approveAction(ctx context.Context, approvalID string, allowScripts bool) error {
	client, err := s.dbClient()
	if err != nil {
		return err
	}
	pending, err := client.AgentApprovals.Get(ctx, approvalID)
	if err != nil {
		return err
	}
	if err := s.validateApprovalContext(ctx, client, pending); err != nil {
		return err
	}
	if allowScripts && pending.ActionID != scriptActionID {
		return errors.New("only a script run can be allowed for the whole conversation")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	row, err := client.AgentApprovals.Transition(ctx, approvalID, "pending", "executing", now)
	if err != nil {
		return err
	}
	if allowScripts {
		if _, err := s.appendEvent(
			ctx,
			db.AgentEventRow{SessionID: row.SessionID, TurnID: row.TurnID, EventType: scriptSessionAllowedEvent},
			map[string]any{"approvalId": row.ID},
		); err != nil {
			return s.failApprovalDetached(*row, err)
		}
	}
	approval := agentApproval(*row)
	s.emit(row.SessionID, row.TurnID, 0, "approval-updated", approval)
	result := make(chan error, 1)
	worker := s.worker(row.SessionID)
	if worker == nil {
		return s.failApprovalDetached(*row, errors.New("agent shut down before the approved action started"))
	}
	select {
	case worker.queue <- queuedRun{id: row.TurnID, approvalID: row.ID, result: result}:
	case <-s.stop:
		return s.failApprovalDetached(*row, errors.New("agent shut down before the approved action started"))
	case <-ctx.Done():
		return s.failApprovalDetached(*row, ctx.Err())
	}

	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stop:
		return errors.New("agent is shutting down")
	}
}

func (s *Service) executeApprovedAction(ctx context.Context, approvalID string) error {
	client, err := s.dbClient()
	if err != nil {
		return err
	}
	row, err := client.AgentApprovals.Get(ctx, approvalID)
	if err != nil {
		if ctx.Err() != nil {
			persistCtx, cancel := s.persistenceContext(ctx)
			defer cancel()
			interrupted, getErr := client.AgentApprovals.Get(persistCtx, approvalID)
			if getErr == nil && interrupted != nil {
				return s.failApproval(persistCtx, *interrupted, ctx.Err())
			}
			return errors.Join(ctx.Err(), getErr)
		}
		return err
	}
	if row == nil {
		return errors.New("agent approval not found")
	}
	if row.Status != "executing" {
		return fmt.Errorf("agent approval is %s, expected executing", row.Status)
	}
	session, err := client.AgentSessions.Get(ctx, row.SessionID)
	if err != nil || session == nil {
		return s.failApprovalDetached(*row, errors.New("agent session not found"))
	}
	resolvedSession, roots, err := s.resolveSessionScope(ctx, client, *session)
	if err != nil {
		return s.failApprovalDetached(*row, err)
	}
	*session = resolvedSession
	events, err := client.AgentEvents.List(ctx, row.SessionID)
	if err != nil {
		return s.failApprovalDetached(*row, err)
	}
	roots = mergeSandboxRoots(roots, sandboxRootsFromEvents(events))
	sandbox, err := NewSandbox(roots)
	if err != nil {
		return s.failApprovalDetached(*row, err)
	}
	defer func() { _ = sandbox.Close() }()
	settings, err := readSettings(ctx, client, s.crypto)
	if err != nil {
		return s.failApprovalDetached(*row, err)
	}

	executor := &toolExecutor{sandbox: sandbox, skills: s.skills, desktop: s.actions,
		scope: rowScope(*session), sessionID: row.SessionID, supportsImages: settings.SupportsImages,
		toolCallID: row.ToolCallID, appData: s.appData, log: s.log}
	kind := "desktop"
	switch {
	case strings.HasPrefix(row.ActionID, "sandbox."):
		kind = "sandbox"
	case row.ActionID == scriptActionID:
		kind = "script"
	}
	result, actionErr := executor.ExecuteApproved(ctx, row.ActionID, kind, json.RawMessage(row.Arguments))
	if actionErr != nil {
		actionErr = s.reportActionError(actionErr, *row, rowScope(*session))
	}
	output, artifact := s.toolOutput(row.SessionID, row.TurnID, row.ToolCallID, result.Output)
	payload := ToolEndPayload{
		ToolName: approvalToolName(row.ActionID), ToolCallID: row.ToolCallID, Result: output,
		ChangedFiles: &result.ChangedFiles, Artifact: &artifact,
	}
	if len(result.Images) > 0 {
		if images, imageErr := s.storeImages(row.SessionID, result.Images); imageErr != nil {
			_ = infra.ReportError(s.log, imageErr, "Agent", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "agent-tool", Stage: "store-images",
				Fields: map[string]any{"sessionId": row.SessionID, "runId": row.TurnID, "tool": row.ActionID},
			})
		} else {
			payload.Images = images
		}
	}
	status, errorMessage := "completed", ""
	if actionErr != nil {
		status, errorMessage = "failed", actionErr.Error()
		payload.Error = &errorMessage
	}
	encodedResult, _ := json.Marshal(output)
	completedAt := time.Now().UTC().Format(time.RFC3339Nano)
	completionEvents, updated, err := approvalCompletionEvents(
		*row, status, string(encodedResult), errorMessage, completedAt, payload,
	)
	if err != nil {
		return err
	}
	persistCtx, cancel := s.persistenceContext(ctx)
	defer cancel()
	if err := client.AgentApprovals.CompleteWithEvents(
		persistCtx,
		row.ID,
		"executing",
		status,
		string(encodedResult),
		errorMessage,
		completedAt,
		completionEvents,
	); err != nil {
		return err
	}
	s.emit(row.SessionID, row.TurnID, 0, "tool-end", payload)
	s.emit(row.SessionID, row.TurnID, 0, "approval-updated", updated)
	s.enqueueResume(row.SessionID, row.TurnID)
	return nil
}

func (s *Service) RejectAction(ctx context.Context, approvalID string) error {
	client, err := s.dbClient()
	if err != nil {
		return err
	}
	pending, err := client.AgentApprovals.Get(ctx, approvalID)
	if err != nil {
		return err
	}
	if err := s.validateApprovalContext(ctx, client, pending); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	row, err := client.AgentApprovals.Transition(ctx, approvalID, "pending", "rejected", now)
	if err != nil {
		return err
	}
	result := json.RawMessage(`{"approved":false,"reason":"user rejected the action"}`)
	payload := ToolEndPayload{
		ToolName:   approvalToolName(row.ActionID),
		ToolCallID: row.ToolCallID,
		Result:     result,
	}
	completionEvents, updated, err := approvalCompletionEvents(*row, "rejected", string(result), "", now, payload)
	if err != nil {
		return err
	}
	if err := client.AgentApprovals.CompleteWithEvents(
		ctx, row.ID, "rejected", "rejected", string(result), "", now, completionEvents,
	); err != nil {
		return err
	}
	s.emit(row.SessionID, row.TurnID, 0, "tool-end", payload)
	s.emit(row.SessionID, row.TurnID, 0, "approval-updated", updated)
	s.enqueueResume(row.SessionID, row.TurnID)
	return nil
}

func (s *Service) validateApprovalContext(
	ctx context.Context,
	client *db.Client,
	row *db.AgentApprovalRow,
) error {
	if row == nil {
		return errors.New("agent approval not found")
	}
	if row.Status != "pending" {
		return fmt.Errorf("agent approval is %s, expected pending", row.Status)
	}
	events, err := client.AgentEvents.List(ctx, row.SessionID)
	if err != nil {
		return err
	}
	hasToolStart, hasApprovalRequest, hasToolEnd := false, false, false
	for _, event := range events {
		if event.TurnID != row.TurnID {
			continue
		}
		switch event.EventType {
		case "tool/start":
			var call ToolCall
			if json.Unmarshal([]byte(event.Payload), &call) == nil && call.ID == row.ToolCallID {
				hasToolStart = true
			}
		case "approval/requested":
			var approval AgentApproval
			if json.Unmarshal([]byte(event.Payload), &approval) == nil && approval.ID == row.ID &&
				approval.ToolCallID == row.ToolCallID {
				hasApprovalRequest = true
			}
		case "tool/end":
			var payload struct {
				ToolCallID string `json:"toolCallId"`
			}
			if json.Unmarshal([]byte(event.Payload), &payload) == nil && payload.ToolCallID == row.ToolCallID {
				hasToolEnd = true
			}
		}
	}
	if !hasToolStart || !hasApprovalRequest || hasToolEnd {
		return errors.New("agent approval context is invalid or already completed")
	}
	return nil
}

func (s *Service) requestApproval(
	ctx context.Context,
	sessionID, turnID, toolCallID string,
	proposal agentactions.Proposal,
) (AgentApproval, error) {
	client, err := s.dbClient()
	if err != nil {
		return AgentApproval{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	row := db.AgentApprovalRow{ID: uuid.NewString(), SessionID: sessionID, TurnID: turnID,
		ToolCallID: toolCallID, ActionID: proposal.ActionID, Arguments: string(proposal.Arguments),
		Summary: proposal.Summary, Target: proposal.Target, Impact: proposal.Impact, Status: "pending", CreatedAt: now}
	if err := client.AgentApprovals.Insert(ctx, row); err != nil {
		return AgentApproval{}, err
	}
	return agentApproval(row), nil
}

func (s *Service) failApproval(ctx context.Context, row db.AgentApprovalRow, cause error) error {
	client, err := s.dbClient()
	if err != nil {
		return errors.Join(cause, err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	errorMessage := cause.Error()
	payload := ToolEndPayload{
		ToolName: approvalToolName(row.ActionID), ToolCallID: row.ToolCallID,
		Result: json.RawMessage(`{"completed":false}`), Error: &errorMessage,
	}
	completionEvents, updated, eventErr := approvalCompletionEvents(row, "failed", "", errorMessage, now, payload)
	if eventErr != nil {
		return errors.Join(cause, eventErr)
	}
	if completeErr := client.AgentApprovals.CompleteWithEvents(
		ctx, row.ID, "executing", "failed", "", errorMessage, now, completionEvents,
	); completeErr != nil {
		return errors.Join(cause, completeErr)
	}
	s.emit(row.SessionID, row.TurnID, 0, "tool-end", payload)
	s.emit(row.SessionID, row.TurnID, 0, "approval-updated", updated)
	s.enqueueResume(row.SessionID, row.TurnID)
	return cause
}

func approvalCompletionEvents(
	row db.AgentApprovalRow,
	status, result, errorMessage, completedAt string,
	toolPayload ToolEndPayload,
) ([]db.AgentEventRow, AgentApproval, error) {
	row.Status = status
	row.Result = result
	row.Error = errorMessage
	row.CompletedAt = &completedAt
	updated := agentApproval(row)
	toolData, err := json.Marshal(toolPayload)
	if err != nil {
		return nil, AgentApproval{}, fmt.Errorf("encode approval tool result: %w", err)
	}
	approvalData, err := json.Marshal(updated)
	if err != nil {
		return nil, AgentApproval{}, fmt.Errorf("encode completed approval: %w", err)
	}
	return []db.AgentEventRow{
		{
			SessionID: row.SessionID,
			TurnID:    row.TurnID,
			EventType: "tool/end",
			Payload:   string(toolData),
			CreatedAt: completedAt,
		},
		{
			SessionID: row.SessionID,
			TurnID:    row.TurnID,
			EventType: "approval/updated",
			Payload:   string(approvalData),
			CreatedAt: completedAt,
		},
	}, updated, nil
}

func (s *Service) failApprovalDetached(row db.AgentApprovalRow, cause error) error {
	ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
	defer cancel()
	return s.failApproval(ctx, row, cause)
}

func (s *Service) enqueueResume(sessionID, turnID string) {
	if s.closing.Load() {
		return
	}
	worker := s.worker(sessionID)
	if worker == nil {
		return
	}
	select {
	case worker.queue <- queuedRun{id: turnID, resume: true}:
	case <-s.stop:
	}
}

func approvalToolName(actionID string) string {
	switch actionID {
	case "sandbox.apply_patch":
		return "apply_patch"
	case "sandbox.move_path":
		return "move_path"
	case scriptActionID:
		return "run_script"
	default:
		return "run_desktop_action"
	}
}

func agentApproval(row db.AgentApprovalRow) AgentApproval {
	approval := AgentApproval{ID: row.ID, SessionID: row.SessionID, TurnID: row.TurnID,
		ToolCallID: row.ToolCallID, ActionID: row.ActionID, Arguments: json.RawMessage(row.Arguments),
		Summary: row.Summary, Target: row.Target, Impact: row.Impact, Status: row.Status,
		Error: row.Error, CreatedAt: row.CreatedAt}
	if row.Result != "" {
		approval.Result = json.RawMessage(row.Result)
	}
	if row.DecidedAt != nil {
		approval.DecidedAt = *row.DecidedAt
	}
	if row.CompletedAt != nil {
		approval.CompletedAt = *row.CompletedAt
	}
	return approval
}
