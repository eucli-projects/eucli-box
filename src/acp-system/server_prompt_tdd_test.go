package acpsystem

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

// ============================================================================
// 6. Streaming Prompt, Tool Output Deltas, Usage, Non-Streaming, Fast Fail, Concurrency
// ============================================================================

func TestACPPromptStreamingToolsOutputAndUsage(t *testing.T) {
	t.Run("streaming_turn_with_tools_output_and_usage", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})

				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "assistant_message_delta",
					Payload: types.RunMessageDelta{
						RunID:          runID,
						RoleID:         req.RoleID,
						WorkspaceID:    req.WorkspaceID,
						SessionID:      req.SessionID,
						MessageID:      "msg-stream-1",
						MessageType:    "assistant",
						Stream:         true,
						Status:         types.RunStatusRunning,
						ReasoningDelta: "Checking repo status...",
						ContentDelta:   "Running status command.",
						PartsDelta: []types.MessagePart{
							{
								ID:       "part-tool-1",
								Type:     "tool",
								CallID:   "call-1",
								ToolName: "shell_command",
								Input:    map[string]any{"command": "git status"},
								State:    "requested",
							},
						},
						CreatedAt: now,
					},
				})

				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "assistant_message_delta",
					Payload: types.RunMessageDelta{
						RunID:       runID,
						RoleID:      req.RoleID,
						WorkspaceID: req.WorkspaceID,
						SessionID:   req.SessionID,
						MessageID:   "msg-stream-1",
						MessageType: "assistant",
						Stream:      true,
						Status:      types.RunStatusRunning,
						PartsDelta: []types.MessagePart{
							{
								ID:       "part-tool-1",
								Type:     "tool",
								CallID:   "call-1",
								ToolName: "shell_command",
								Input:    map[string]any{"command": "git status"},
								State:    "running",
							},
						},
						CreatedAt: now,
					},
				})

				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "tool_output_update",
					Payload: types.ToolOutputUpdateEventPayload{
						RunID:       runID,
						RoleID:      req.RoleID,
						WorkspaceID: req.WorkspaceID,
						SessionID:   req.SessionID,
						MessageID:   "msg-stream-1",
						CallID:      "call-1",
						ToolName:    "shell_command",
						Bytes:       18,
						Preview:     "On branch main\nok\n",
						CreatedAt:   now,
					},
				})

				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "assistant_message_update",
					Payload: types.RunAssistantMessageUpdate{
						RunID:       runID,
						RoleID:      req.RoleID,
						WorkspaceID: req.WorkspaceID,
						SessionID:   req.SessionID,
						Stream:      true,
						Status:      types.RunStatusRunning,
						Message: types.Message{
							ID:            "msg-stream-1",
							Type:          "assistant",
							Content:       "Running status command.",
							ContextTokens: intPtr(4096),
							Parts: []types.MessagePart{
								{ID: "part-r1", Type: "reasoning", Text: "Checking repo status..."},
								{
									ID:       "part-tool-1",
									Type:     "tool",
									CallID:   "call-1",
									ToolName: "shell_command",
									Input:    map[string]any{"command": "git status"},
									State:    "completed",
									Result: &types.ToolPartResult{
										ID:       "res-1",
										ActionID: "call-1",
										ToolName: "shell_command",
										Status:   types.ToolStatusSuccess,
										Content:  "On branch main\nok\n",
									},
								},
							},
							CreatedAt: now,
							UpdatedAt: now,
						},
						CreatedAt: now,
					},
				})

				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "model_output",
					Payload: types.ModelResponse{
						ID:      "resp-1",
						Content: "Running status command.",
						Usage: &types.TokenUsage{
							InputTokens:  intPtr(3000),
							OutputTokens: intPtr(250),
							TotalTokens:  intPtr(3250),
						},
						CreatedAt: now,
					},
				})

				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}

		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/repo", MCPServers: []json.RawMessage{}}, &sess)

		var resp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "check git status"}},
		}, &resp)

		if resp.StopReason != StopReasonEndTurn {
			t.Fatalf("stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
		}
		if resp.Usage == nil || resp.Usage.InputTokens == nil || *resp.Usage.InputTokens != 3000 ||
			resp.Usage.OutputTokens == nil || *resp.Usage.OutputTokens != 250 ||
			resp.Usage.TotalTokens == nil || *resp.Usage.TotalTokens != 3250 {
			t.Fatalf("PromptResponse.Usage = %#v, want input=3000 output=250 total=3250", resp.Usage)
		}

		var sawThought, sawText, sawToolCall, sawTerminalDelta, sawToolCompleted, sawUsageUpdate bool
		for _, rec := range client.sessionUpdatesSnapshot() {
			if rec.Notification.SessionID != sess.SessionID {
				continue
			}
			u := rec.Notification.Update
			switch updateTypeOf(u) {
			case "agent_thought_chunk":
				if strings.Contains(updateContentText(u), "Checking repo status...") {
					sawThought = true
				}
			case "agent_message_chunk":
				if strings.Contains(updateContentText(u), "Running status command.") {
					sawText = true
				}
			case "tool_call":
				sawToolCall = true
			case "tool_call_update":
				if data, ok := extractTerminalOutputDeltaData(u); ok && strings.Contains(data, "On branch main") {
					if strings.Contains(extractToolCallContentText(u), "On branch main") {
						sawTerminalDelta = true
					}
				}
				if status, _ := u["status"].(string); status == string(ToolCallStatusCompleted) {
					sawToolCompleted = true
				}
			case "usage_update":
				if used, ok := u["used"].(float64); ok && int(used) == 4096 {
					sawUsageUpdate = true
				}
			}
		}
		if !sawThought || !sawText || !sawToolCall || !sawTerminalDelta || !sawToolCompleted || !sawUsageUpdate {
			t.Fatalf("missing streaming updates: thought=%v text=%v toolCall=%v terminalDelta+preview=%v toolCompleted=%v usageUpdate=%v",
				sawThought, sawText, sawToolCall, sawTerminalDelta, sawToolCompleted, sawUsageUpdate)
		}
	})

	t.Run("non_streaming_snapshot_only_delivers_thought_and_text_chunks", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      false,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				// Emit ONLY assistant_message_update snapshot (no assistant_message_delta events).
				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "assistant_message_update",
					Payload: types.RunAssistantMessageUpdate{
						RunID:       runID,
						RoleID:      req.RoleID,
						WorkspaceID: req.WorkspaceID,
						SessionID:   req.SessionID,
						Stream:      false,
						Status:      types.RunStatusRunning,
						Message: types.Message{
							ID:      "msg-nonstream-1",
							Type:    "assistant",
							Content: "Final non-stream answer.",
							Parts: []types.MessagePart{
								{ID: "part-r-ns", Type: "reasoning", Text: "Non-stream internal reasoning."},
							},
							CreatedAt: now,
							UpdatedAt: now,
						},
						CreatedAt: now,
					},
				})
				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}

		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{
			CWD:           "/unmatched",
			MCPServers:    []json.RawMessage{},
			ConfigOptions: []InitialConfigOptionValue{{ConfigID: ConfigIDStream, Value: StreamValueOff}},
		}, &sess)

		var resp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "answer without streaming"}},
		}, &resp)
		if resp.StopReason != StopReasonEndTurn {
			t.Fatalf("non-streaming stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
		}

		var sawThought, sawText bool
		for _, rec := range client.sessionUpdatesSnapshot() {
			if rec.Notification.SessionID != sess.SessionID {
				continue
			}
			switch updateTypeOf(rec.Notification.Update) {
			case "agent_thought_chunk":
				if strings.Contains(updateContentText(rec.Notification.Update), "Non-stream internal reasoning.") {
					sawThought = true
				}
			case "agent_message_chunk":
				if strings.Contains(updateContentText(rec.Notification.Update), "Final non-stream answer.") {
					sawText = true
				}
			}
		}
		if !sawThought || !sawText {
			t.Fatalf("non-streaming snapshot chunks missing: thought=%v text=%v", sawThought, sawText)
		}
	})

	t.Run("immediate_start_run_failed_status_returns_error_without_hanging", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Status:      types.RunStatusFailed,
				Reason:      "upstream rejected request",
				Error: &types.ErrorPayload{
					Code:    "model.upstream_error",
					Message: "upstream 500 failure",
				},
				CreatedAt: time.Now().UTC(),
				UpdatedAt: time.Now().UTC(),
			}
			rt.setRunState(state)
			// Return failed status with nil Go error and NO published events.
			return state, nil
		}

		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/unmatched", MCPServers: []json.RawMessage{}}, &sess)

		rpcErr := client.callExpectError(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "trigger immediate failure"}},
		})
		if rpcErr.Message == "" {
			t.Fatalf("expected descriptive RPC error for immediate RunStatusFailed, got %#v", rpcErr)
		}
	})

	t.Run("concurrent_prompt_on_same_session_returns_error", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		startedCh := make(chan struct{}, 1)
		releaseCh := make(chan struct{})
		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   time.Now().UTC(),
				UpdatedAt:   time.Now().UTC(),
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				startedCh <- struct{}{}
				<-releaseCh
				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}

		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/unmatched", MCPServers: []json.RawMessage{}}, &sess)

		_, firstRespCh, err := client.callAsync(MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "first turn"}},
		})
		if err != nil {
			t.Fatalf("callAsync first prompt: %v", err)
		}
		waitChan(t, startedCh, "first prompt run_started", testEventTimeout)

		secondErr := client.callExpectError(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "overlapping second turn"}},
		})
		if secondErr == nil {
			t.Fatal("expected error for concurrent session/prompt on same session")
		}

		close(releaseCh)
		firstEntry := client.waitResponse(t, MethodSessionPrompt, firstRespCh, testEventTimeout)
		if firstEntry.Message.Error != nil {
			t.Fatalf("first prompt failed unexpectedly: %#v", firstEntry.Message.Error)
		}
		var firstResp PromptResponse
		if err := json.Unmarshal(firstEntry.Message.Result, &firstResp); err != nil {
			t.Fatalf("unmarshal first prompt response: %v", err)
		}
		if firstResp.StopReason != StopReasonEndTurn {
			t.Fatalf("first prompt stopReason = %q, want %q", firstResp.StopReason, StopReasonEndTurn)
		}
	})
}

// ============================================================================
// 7. /compact Slash Command
// ============================================================================

func TestACPPromptCompactSlashCommand(t *testing.T) {
	fix := newDefaultACPFixture(t)
	const summaryText = "Compacted summary: preserved key design constraints and decisions."

	fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
		runID := rt.nextRunID()
		now := time.Now().UTC()
		state := types.RunState{
			ID:          runID,
			RoleID:      req.RoleID,
			WorkspaceID: req.WorkspaceID,
			SessionID:   req.SessionID,
			Stream:      false,
			Status:      types.RunStatusRunning,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		rt.setRunState(state)
		go func() {
			rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
			fix.sessions.appendMessages(req.WorkspaceID, req.RoleID, req.SessionID,
				types.Message{
					ID:      "msg-compact-boundary",
					Type:    types.MessageTypeSystemControl,
					Content: "已执行 /compact，上下文已压缩。",
					Control: &types.MessageControl{
						Kind:           types.MessageControlKindCompressionBoundary,
						CommandName:    "compact",
						Source:         "manual",
						SourceText:     "/compact",
						SummaryVersion: 1,
					},
					CreatedAt: now,
					UpdatedAt: now,
				},
				types.Message{
					ID:      "msg-compact-summary",
					Type:    types.MessageTypeSystemControl,
					Content: summaryText,
					Control: &types.MessageControl{
						Kind:           types.MessageControlKindCompressionSummary,
						CommandName:    "compact",
						Source:         "manual",
						SourceText:     "/compact",
						SummaryVersion: 1,
					},
					CreatedAt: now.Add(time.Millisecond),
					UpdatedAt: now.Add(time.Millisecond),
				},
			)
			done := state
			done.Status = types.RunStatusCompleted
			rt.setRunState(done)
			rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
		}()
		return state, nil
	}

	client := newTestACPClient(t, fix.system)
	client.initialize(t, ClientCapabilities{})
	var sess NewSessionResponse
	client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/repo", MCPServers: []json.RawMessage{}}, &sess)

	var resp PromptResponse
	client.call(t, MethodSessionPrompt, PromptRequest{
		SessionID: sess.SessionID,
		Prompt:    []ContentBlock{{Type: "text", Text: "/compact"}},
	}, &resp)

	if resp.StopReason != StopReasonEndTurn {
		t.Fatalf("/compact stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
	}
	req := waitChan(t, fix.runtime.startCh, "/compact StartRun request", testEventTimeout)
	if strings.TrimSpace(req.Message) != "/compact" {
		t.Fatalf("StartRun request message = %q, want %q", req.Message, "/compact")
	}

	client.waitSessionUpdate(t, testEventTimeout, func(n SessionNotification) bool {
		if n.SessionID != sess.SessionID || updateTypeOf(n.Update) != "compaction_update" {
			return false
		}
		status, _ := n.Update["status"].(string)
		return status == "completed" && strings.Contains(extractCompactionSummary(n.Update), summaryText)
	})
}

// ============================================================================
// 8. Permission Approval: Direct, Reject, Two-Layer, Relayed, Multi-Client Race
// ============================================================================

func TestACPPermissionApprovalDirectTwoLayerRelayedAndMultiClientRace(t *testing.T) {
	t.Run("direct_approve_with_allow_session", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		confirmedCh := make(chan types.ToolConfirmation, 1)

		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				plan := types.ToolRunPlan{
					ID:     "plan-direct-1",
					RoleID: req.RoleID,
					Scope:  types.ToolRunScope{RunID: runID, RoleID: req.RoleID, WorkspaceID: req.WorkspaceID, SessionID: req.SessionID},
					Action: types.ToolAction{
						ID:        "act-1",
						CallRef:   "call-1",
						ToolName:  "shell_command",
						Arguments: map[string]any{"command": "echo hello"},
					},
					Decision: types.PermissionDecision{
						ID:       "dec-direct-1",
						ActionID: "act-1",
						ToolName: "shell_command",
						Status:   types.PermissionStatusNeedsConfirmation,
						Reason:   "role policy asks before shell_command",
					},
					PlanStatus: types.ToolPlanStatusNeedsConfirmation,
					CreatedAt:  now,
				}
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_required", Payload: plan})

				conf := <-confirmedCh
				applied := plan.Decision
				applied.Status = types.PermissionStatusAllowed
				if !conf.Approved {
					applied.Status = types.PermissionStatusDenied
				}
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_applied", Payload: applied})

				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}
		fix.runtime.onSubmitConfirmation = func(ctx context.Context, rt *fakeACPRuntime, conf types.ToolConfirmation) error {
			confirmedCh <- conf
			return nil
		}

		client := newTestACPClient(t, fix.system)
		client.setPermissionHandler(func(ctx context.Context, reqID json.RawMessage, req RequestPermissionRequest) (*RequestPermissionResponse, *RPCError) {
			hasAllowSession := false
			for _, opt := range req.Options {
				if opt.OptionID == "allow_session" {
					hasAllowSession = true
				}
			}
			if !hasAllowSession {
				t.Errorf("direct confirmation options missing allow_session: %#v", req.Options)
			}
			return &RequestPermissionResponse{
				Outcome: RequestPermissionOutcome{
					Outcome:  "selected",
					OptionID: "allow_session",
				},
			}, nil
		})
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/repo", MCPServers: []json.RawMessage{}}, &sess)

		var resp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "run shell"}},
		}, &resp)
		if resp.StopReason != StopReasonEndTurn {
			t.Fatalf("stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
		}

		confs := fix.runtime.confirmationsSnapshot()
		if len(confs) != 1 || confs[0].DecisionID != "dec-direct-1" || !confs[0].Approved || !confs[0].RememberForSession {
			t.Fatalf("SubmitToolConfirmation calls = %#v, want 1 call with DecisionID=dec-direct-1 Approved=true RememberForSession=true", confs)
		}
	})

	t.Run("reject_once", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		confirmedCh := make(chan types.ToolConfirmation, 1)

		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				plan := types.ToolRunPlan{
					ID:     "plan-reject-1",
					RoleID: req.RoleID,
					Scope:  types.ToolRunScope{RunID: runID, RoleID: req.RoleID, WorkspaceID: req.WorkspaceID, SessionID: req.SessionID},
					Action: types.ToolAction{ID: "act-rej", CallRef: "call-rej", ToolName: "shell_command", Arguments: map[string]any{"command": "rm -rf /tmp/x"}},
					Decision: types.PermissionDecision{
						ID:       "dec-reject-1",
						ActionID: "act-rej",
						ToolName: "shell_command",
						Status:   types.PermissionStatusNeedsConfirmation,
						Reason:   "confirm destructive shell command",
					},
					PlanStatus: types.ToolPlanStatusNeedsConfirmation,
					CreatedAt:  now,
				}
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_required", Payload: plan})
				<-confirmedCh
				rejected := plan.Decision
				rejected.Status = types.PermissionStatusDenied
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_rejected", Payload: rejected})
				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}
		fix.runtime.onSubmitConfirmation = func(ctx context.Context, rt *fakeACPRuntime, conf types.ToolConfirmation) error {
			confirmedCh <- conf
			return nil
		}

		client := newTestACPClient(t, fix.system)
		client.setPermissionHandler(func(ctx context.Context, reqID json.RawMessage, req RequestPermissionRequest) (*RequestPermissionResponse, *RPCError) {
			return &RequestPermissionResponse{
				Outcome: RequestPermissionOutcome{
					Outcome:  "selected",
					OptionID: "reject_once",
				},
			}, nil
		})
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/repo", MCPServers: []json.RawMessage{}}, &sess)

		var resp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "delete temp"}},
		}, &resp)
		if resp.StopReason != StopReasonEndTurn {
			t.Fatalf("stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
		}
		confs := fix.runtime.confirmationsSnapshot()
		if len(confs) != 1 || confs[0].DecisionID != "dec-reject-1" || confs[0].Approved {
			t.Fatalf("SubmitToolConfirmation calls = %#v, want 1 call with DecisionID=dec-reject-1 Approved=false", confs)
		}
	})

	t.Run("two_layer_confirmation_fence_then_role_ask", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		confirmedCh := make(chan types.ToolConfirmation, 2)

		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				action := types.ToolAction{
					ID:        "act-2layer",
					CallRef:   "call-2layer",
					ToolName:  "file_editor",
					Arguments: map[string]any{"path": "/etc/hosts"},
				}
				// Layer 1: Workspace fence confirmation.
				fencePlan := types.ToolRunPlan{
					ID:     "plan-layer-1",
					RoleID: req.RoleID,
					Scope:  types.ToolRunScope{RunID: runID, RoleID: req.RoleID, WorkspaceID: req.WorkspaceID, SessionID: req.SessionID},
					Action: action,
					Decision: types.PermissionDecision{
						ID:       "dec-fence-1",
						ActionID: action.ID,
						ToolName: action.ToolName,
						Status:   types.PermissionStatusNeedsConfirmation,
						Reason:   "path is outside workspace fence",
					},
					WorkspaceFence: &types.ToolWorkspaceFence{
						WorkspaceID:          req.WorkspaceID,
						RequiresConfirmation: true,
						Paths: []types.ToolWorkspaceFencePath{
							{Argument: "path", RawPath: "/etc/hosts", AbsolutePath: "/etc/hosts", WithinWorkspace: false, Reason: "outside workspace"},
						},
					},
					PlanStatus: types.ToolPlanStatusNeedsConfirmation,
					CreatedAt:  now,
				}
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_required", Payload: fencePlan})
				<-confirmedCh

				// Layer 2: Role ask confirmation with a distinct Decision.ID.
				rolePlan := types.ToolRunPlan{
					ID:     "plan-layer-2",
					RoleID: req.RoleID,
					Scope:  types.ToolRunScope{RunID: runID, RoleID: req.RoleID, WorkspaceID: req.WorkspaceID, SessionID: req.SessionID},
					Action: action,
					Decision: types.PermissionDecision{
						ID:       "dec-role-2",
						ActionID: action.ID,
						ToolName: action.ToolName,
						Status:   types.PermissionStatusNeedsConfirmation,
						Reason:   "role policy requires confirmation for file_editor",
					},
					PlanStatus: types.ToolPlanStatusNeedsConfirmation,
					CreatedAt:  now.Add(time.Millisecond),
				}
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_required", Payload: rolePlan})
				<-confirmedCh

				applied := rolePlan.Decision
				applied.Status = types.PermissionStatusAllowed
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_applied", Payload: applied})

				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}
		fix.runtime.onSubmitConfirmation = func(ctx context.Context, rt *fakeACPRuntime, conf types.ToolConfirmation) error {
			confirmedCh <- conf
			return nil
		}

		var permCount atomic.Int32
		client := newTestACPClient(t, fix.system)
		client.setPermissionHandler(func(ctx context.Context, reqID json.RawMessage, req RequestPermissionRequest) (*RequestPermissionResponse, *RPCError) {
			permCount.Add(1)
			return &RequestPermissionResponse{
				Outcome: RequestPermissionOutcome{
					Outcome:  "selected",
					OptionID: "allow_once",
				},
			}, nil
		})
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/repo", MCPServers: []json.RawMessage{}}, &sess)

		var resp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "edit /etc/hosts"}},
		}, &resp)
		if resp.StopReason != StopReasonEndTurn {
			t.Fatalf("two-layer stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
		}
		if permCount.Load() != 2 {
			t.Fatalf("client received %d permission requests, want 2", permCount.Load())
		}
		confs := fix.runtime.confirmationsSnapshot()
		if len(confs) != 2 || confs[0].DecisionID != "dec-fence-1" || !confs[0].Approved ||
			confs[1].DecisionID != "dec-role-2" || !confs[1].Approved {
			t.Fatalf("two-layer confirmations = %#v, want [dec-fence-1, dec-role-2] both approved", confs)
		}
	})

	t.Run("relayed_child_role_confirmation_via_assistant_message_update", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		confirmedCh := make(chan types.ToolConfirmation, 1)

		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				// Child-role confirmation is projected onto parent assistant_message_update (no direct tool_confirmation_required).
				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "assistant_message_update",
					Payload: types.RunAssistantMessageUpdate{
						RunID:       runID,
						RoleID:      req.RoleID,
						WorkspaceID: req.WorkspaceID,
						SessionID:   req.SessionID,
						Stream:      true,
						Status:      types.RunStatusRunning,
						Message: types.Message{
							ID:   "msg-parent-relay",
							Type: "assistant",
							Parts: []types.MessagePart{
								{
									ID:       "part-relay-1",
									Type:     "tool",
									CallID:   "call-relay-1",
									ToolName: "send_session_message -> file_editor",
									Input:    map[string]any{"path": "/repo/app.go"},
									State:    "needs_confirmation",
									Decision: &types.ToolDecision{
										ID:        "dec-relayed",
										ActionID:  "act-child-1",
										ToolName:  "file_editor",
										Status:    types.PermissionStatusNeedsConfirmation,
										Reason:    "child role asks permission for file_editor",
										CreatedAt: now,
									},
									CreatedAt: now,
									UpdatedAt: now,
								},
							},
							CreatedAt: now,
							UpdatedAt: now,
						},
						CreatedAt: now,
					},
				})

				<-confirmedCh

				// Projection clears back to running then completes.
				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "assistant_message_update",
					Payload: types.RunAssistantMessageUpdate{
						RunID:       runID,
						RoleID:      req.RoleID,
						WorkspaceID: req.WorkspaceID,
						SessionID:   req.SessionID,
						Stream:      true,
						Status:      types.RunStatusRunning,
						Message: types.Message{
							ID:      "msg-parent-relay",
							Type:    "assistant",
							Content: "Child role completed the edit.",
							Parts: []types.MessagePart{
								{
									ID:       "part-relay-1",
									Type:     "tool",
									CallID:   "call-relay-1",
									ToolName: "send_session_message",
									State:    "completed",
									Result: &types.ToolPartResult{
										ID:       "res-relay-1",
										ActionID: "call-relay-1",
										ToolName: "send_session_message",
										Status:   types.ToolStatusSuccess,
										Content:  "done",
									},
								},
							},
							CreatedAt: now,
							UpdatedAt: now,
						},
						CreatedAt: now,
					},
				})
				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}
		fix.runtime.onSubmitConfirmation = func(ctx context.Context, rt *fakeACPRuntime, conf types.ToolConfirmation) error {
			confirmedCh <- conf
			return nil
		}

		client := newTestACPClient(t, fix.system)
		client.setPermissionHandler(func(ctx context.Context, reqID json.RawMessage, req RequestPermissionRequest) (*RequestPermissionResponse, *RPCError) {
			return &RequestPermissionResponse{
				Outcome: RequestPermissionOutcome{
					Outcome:  "selected",
					OptionID: "allow_once",
				},
			}, nil
		})
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/repo", MCPServers: []json.RawMessage{}}, &sess)

		var resp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "delegate to child role"}},
		}, &resp)
		if resp.StopReason != StopReasonEndTurn {
			t.Fatalf("relayed confirmation stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
		}
		confs := fix.runtime.confirmationsSnapshot()
		if len(confs) != 1 || confs[0].DecisionID != "dec-relayed" || !confs[0].Approved {
			t.Fatalf("relayed SubmitToolConfirmation = %#v, want DecisionID=dec-relayed Approved=true", confs)
		}
	})

	t.Run("multi_client_race_resolved_externally_and_late_reply_is_harmless", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		permArrivedCh := make(chan struct{}, 1)
		releaseLateReplyCh := make(chan struct{})
		lateReplySentCh := make(chan struct{}, 1)

		fix.runtime.onStartRun = func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				plan := types.ToolRunPlan{
					ID:     "plan-race-1",
					RoleID: req.RoleID,
					Scope:  types.ToolRunScope{RunID: runID, RoleID: req.RoleID, WorkspaceID: req.WorkspaceID, SessionID: req.SessionID},
					Action: types.ToolAction{ID: "act-race", CallRef: "call-race", ToolName: "shell_command", Arguments: map[string]any{"command": "pwd"}},
					Decision: types.PermissionDecision{
						ID:       "dec-race",
						ActionID: "act-race",
						ToolName: "shell_command",
						Status:   types.PermissionStatusNeedsConfirmation,
						Reason:   "awaiting approval",
					},
					PlanStatus: types.ToolPlanStatusNeedsConfirmation,
					CreatedAt:  now,
				}
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_required", Payload: plan})

				// Wait until ACP client has received session/request_permission, then simulate Studio approving first.
				<-permArrivedCh
				applied := plan.Decision
				applied.Status = types.PermissionStatusAllowed
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "tool_confirmation_applied", Payload: applied})
				rt.publish(types.RunEvent{
					RunID:       runID,
					WorkspaceID: req.WorkspaceID,
					Type:        "assistant_message_delta",
					Payload: types.RunMessageDelta{
						RunID:        runID,
						RoleID:       req.RoleID,
						WorkspaceID:  req.WorkspaceID,
						SessionID:    req.SessionID,
						MessageID:    "msg-race",
						MessageType:  "assistant",
						Stream:       true,
						Status:       types.RunStatusRunning,
						ContentDelta: "Approved externally by Studio.",
						CreatedAt:    now,
					},
				})
				done := state
				done.Status = types.RunStatusCompleted
				rt.setRunState(done)
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
			}()
			return state, nil
		}
		// If a late confirmation reaches runtime after resolution, real runtime returns not_found.
		fix.runtime.onSubmitConfirmation = func(ctx context.Context, rt *fakeACPRuntime, conf types.ToolConfirmation) error {
			return apperrors.Wrap("agent-runtime-system", "runtime.not_found", "pending confirmation was not found", os.ErrNotExist)
		}

		client := newTestACPClient(t, fix.system)
		client.setPermissionHandler(func(ctx context.Context, reqID json.RawMessage, req RequestPermissionRequest) (*RequestPermissionResponse, *RPCError) {
			permArrivedCh <- struct{}{}
			select {
			case <-releaseLateReplyCh:
			case <-ctx.Done():
				return nil, nil
			}
			defer func() { lateReplySentCh <- struct{}{} }()
			return &RequestPermissionResponse{
				Outcome: RequestPermissionOutcome{
					Outcome:  "selected",
					OptionID: "allow_once",
				},
			}, nil
		})
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/repo", MCPServers: []json.RawMessage{}}, &sess)

		var resp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "run pwd"}},
		}, &resp)
		if resp.StopReason != StopReasonEndTurn {
			t.Fatalf("multi-client race stopReason = %q, want %q", resp.StopReason, StopReasonEndTurn)
		}

		// Now deliver the late client reply and verify connection remains completely healthy.
		close(releaseLateReplyCh)
		waitChan(t, lateReplySentCh, "late permission reply sent", testEventTimeout)

		var listResp ListSessionsResponse
		client.call(t, MethodSessionList, ListSessionsRequest{}, &listResp)
	})
}

// ============================================================================
// 9. Cancellation (session/cancel, $/cancel_request) & Disconnect Cleanup
// ============================================================================

func TestACPCancellationAndDisconnectCleanup(t *testing.T) {
	newHangingRunStarter := func(startedCh chan<- string) func(context.Context, *fakeACPRuntime, types.RunRequest) (types.RunState, error) {
		return func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error) {
			runID := rt.nextRunID()
			now := time.Now().UTC()
			state := types.RunState{
				ID:          runID,
				RoleID:      req.RoleID,
				WorkspaceID: req.WorkspaceID,
				SessionID:   req.SessionID,
				Stream:      true,
				Status:      types.RunStatusRunning,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			rt.setRunState(state)
			go func() {
				rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
				startedCh <- runID
			}()
			return state, nil
		}
	}

	t.Run("session_cancel_returns_cancelled_and_allows_followup_prompt", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		startedCh := make(chan string, 1)
		fix.runtime.onStartRun = newHangingRunStarter(startedCh)

		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/unmatched", MCPServers: []json.RawMessage{}}, &sess)

		_, promptRespCh, err := client.callAsync(MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "start slow run"}},
		})
		if err != nil {
			t.Fatalf("callAsync prompt: %v", err)
		}
		runID := waitChan(t, startedCh, "run_started", testEventTimeout)

		client.notify(t, MethodSessionCancel, CancelNotification{SessionID: sess.SessionID})

		cancelledID := waitChan(t, fix.runtime.cancelCh, "runtime.CancelRun", testEventTimeout)
		if cancelledID != runID {
			t.Fatalf("CancelRun ID = %q, want %q", cancelledID, runID)
		}

		entry := client.waitResponse(t, MethodSessionPrompt, promptRespCh, testEventTimeout)
		if entry.Message.Error != nil {
			t.Fatalf("session/cancel prompt returned RPC error %#v, want PromptResponse{stopReason: cancelled}", entry.Message.Error)
		}
		var cancelResp PromptResponse
		if err := json.Unmarshal(entry.Message.Result, &cancelResp); err != nil {
			t.Fatalf("unmarshal cancelled PromptResponse: %v", err)
		}
		if cancelResp.StopReason != StopReasonCancelled {
			t.Fatalf("stopReason = %q, want %q", cancelResp.StopReason, StopReasonCancelled)
		}

		// Follow-up prompt on the same session must succeed cleanly.
		fix.runtime.onStartRun = nil // use default immediate completion
		var followResp PromptResponse
		client.call(t, MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "follow up after cancel"}},
		}, &followResp)
		if followResp.StopReason != StopReasonEndTurn {
			t.Fatalf("follow-up prompt stopReason = %q, want %q", followResp.StopReason, StopReasonEndTurn)
		}
	})

	t.Run("protocol_cancel_request_cancels_inflight_prompt", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		startedCh := make(chan string, 1)
		fix.runtime.onStartRun = newHangingRunStarter(startedCh)

		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/unmatched", MCPServers: []json.RawMessage{}}, &sess)

		reqID, promptRespCh, err := client.callAsync(MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "cancel via $/cancel_request"}},
		})
		if err != nil {
			t.Fatalf("callAsync prompt: %v", err)
		}
		runID := waitChan(t, startedCh, "run_started", testEventTimeout)

		client.notify(t, MethodProtocolCancelRequest, CancelRequestParams{RequestID: reqID})

		cancelledID := waitChan(t, fix.runtime.cancelCh, "runtime.CancelRun via $/cancel_request", testEventTimeout)
		if cancelledID != runID {
			t.Fatalf("CancelRun ID = %q, want %q", cancelledID, runID)
		}

		entry := client.waitResponse(t, MethodSessionPrompt, promptRespCh, testEventTimeout)
		if entry.Message.Error != nil {
			if entry.Message.Error.Code != ErrCodeRequestCancelled {
				t.Fatalf("$/cancel_request error code = %d, want %d or stopReason=cancelled", entry.Message.Error.Code, ErrCodeRequestCancelled)
			}
		} else {
			var resp PromptResponse
			if err := json.Unmarshal(entry.Message.Result, &resp); err != nil {
				t.Fatalf("unmarshal PromptResponse: %v", err)
			}
			if resp.StopReason != StopReasonCancelled {
				t.Fatalf("$/cancel_request stopReason = %q, want %q", resp.StopReason, StopReasonCancelled)
			}
		}

		// Connection stays usable after $/cancel_request.
		var listResp ListSessionsResponse
		client.call(t, MethodSessionList, ListSessionsRequest{}, &listResp)
	})

	t.Run("client_disconnect_mid_run_cancels_run_and_exits_serve_transport", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		startedCh := make(chan string, 1)
		fix.runtime.onStartRun = newHangingRunStarter(startedCh)

		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{})
		var sess NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{CWD: "/unmatched", MCPServers: []json.RawMessage{}}, &sess)

		if _, _, err := client.callAsync(MethodSessionPrompt, PromptRequest{
			SessionID: sess.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: "disconnect mid-run"}},
		}); err != nil {
			t.Fatalf("callAsync prompt: %v", err)
		}
		runID := waitChan(t, startedCh, "run_started before disconnect", testEventTimeout)

		// Abruptly close client transport mid-run.
		client.closeClientTransport()

		cancelledID := waitChan(t, fix.runtime.cancelCh, "CancelRun on transport disconnect", testEventTimeout)
		if cancelledID != runID {
			t.Fatalf("CancelRun on disconnect ID = %q, want %q", cancelledID, runID)
		}
		_ = client.waitServeDone(t, testEventTimeout)
		if cancelled := fix.runtime.cancelledRunsSnapshot(); len(cancelled) == 0 {
			t.Fatal("expected at least one CancelRun call on disconnect")
		}
	})
}

// ============================================================================
// 10. Extension Method / Notification Dispatch & Unknown Handling
// ============================================================================

func TestACPExtensionDispatchAndUnknownHandling(t *testing.T) {
	fix := newDefaultACPFixture(t)

	if err := fix.system.Extensions().RegisterMethod("_eucli/echo", func(ctx context.Context, extCtx ExtensionContext, params json.RawMessage) (any, error) {
		var req struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
		}
		if err := extCtx.SendNotification(ctx, "_eucli/echo_event", map[string]any{
			"echoed": req.Message,
		}); err != nil {
			return nil, err
		}
		return map[string]any{
			"reply": "echo:" + req.Message,
		}, nil
	}); err != nil {
		t.Fatalf("RegisterMethod(_eucli/echo) failed: %v", err)
	}

	pingCh := make(chan map[string]any, 1)
	if err := fix.system.Extensions().RegisterNotification("_eucli/ping", func(ctx context.Context, extCtx ExtensionContext, params json.RawMessage) {
		var payload map[string]any
		_ = json.Unmarshal(params, &payload)
		pingCh <- payload
	}); err != nil {
		t.Fatalf("RegisterNotification(_eucli/ping) failed: %v", err)
	}

	client := newTestACPClient(t, fix.system)
	client.initialize(t, ClientCapabilities{})

	// 1. Registered custom method returns result and emits notification via ExtensionContext.
	var echoResp map[string]any
	client.call(t, "_eucli/echo", map[string]any{"message": "hello ext"}, &echoResp)
	if echoResp["reply"] != "echo:hello ext" {
		t.Fatalf("_eucli/echo reply = %#v, want echo:hello ext", echoResp)
	}
	extNotif := client.waitNotification(t, testEventTimeout, func(m RPCMessage) bool {
		return m.Method == "_eucli/echo_event"
	})
	var extPayload map[string]any
	if err := json.Unmarshal(extNotif.Message.Params, &extPayload); err != nil || extPayload["echoed"] != "hello ext" {
		t.Fatalf("_eucli/echo_event params = %s (err=%v), want echoed=hello ext", string(extNotif.Message.Params), err)
	}

	// 2. Unknown custom method returns -32601 Method not found.
	unknownErr := client.callExpectError(t, "_eucli/unknown", map[string]any{})
	if unknownErr.Code != ErrCodeMethodNotFound {
		t.Fatalf("_eucli/unknown error code = %d, want %d (%q)", unknownErr.Code, ErrCodeMethodNotFound, unknownErr.Message)
	}

	// 3. Registered custom notification invokes handler.
	client.notify(t, "_eucli/ping", map[string]any{"seq": 7})
	pingPayload := waitChan(t, pingCh, "_eucli/ping handler", testEventTimeout)
	if seq, ok := pingPayload["seq"].(float64); !ok || int(seq) != 7 {
		t.Fatalf("_eucli/ping payload = %#v, want seq=7", pingPayload)
	}

	// 4. Unknown custom notification MUST NOT emit an error response.
	client.notify(t, "_eucli/ignored", map[string]any{"noop": true})
	// Flush wire with a normal synchronous RPC call.
	var flushEcho map[string]any
	client.call(t, "_eucli/echo", map[string]any{"message": "flush"}, &flushEcho)
	if flushEcho["reply"] != "echo:flush" {
		t.Fatalf("flush _eucli/echo reply = %#v, want echo:flush", flushEcho)
	}
	if unmatched := client.unmatchedResponsesSnapshot(); len(unmatched) != 0 {
		t.Fatalf("unknown notification _eucli/ignored emitted unexpected response frames: %#v", unmatched)
	}
}
