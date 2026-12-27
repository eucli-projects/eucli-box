package agentruntime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

const testInterjectionPNGDataURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

func assertAppErrorCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %q, got nil", wantCode)
	}
	var appErr *apperrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected AppError with code %q, got %T (%v)", wantCode, err, err)
	}
	if appErr.Code != wantCode {
		t.Fatalf("error code = %q, want %q (err=%v)", appErr.Code, wantCode, err)
	}
}

func collectRunEventsUntilTerminal(t *testing.T, events <-chan types.RunEvent, runID string, timeout time.Duration) []types.RunEvent {
	t.Helper()
	deadline := time.After(timeout)
	collected := make([]types.RunEvent, 0, 16)
	for {
		select {
		case evt, ok := <-events:
			if !ok {
				t.Fatalf("event stream closed before terminal event for run %s", runID)
			}
			if evt.RunID != runID {
				continue
			}
			collected = append(collected, evt)
			if evt.Type == "run_completed" || evt.Type == "run_failed" || evt.Type == "run_cancelled" {
				return collected
			}
		case <-deadline:
			t.Fatalf("timed out waiting for terminal event for run %s (got %d events)", runID, len(collected))
		}
	}
}

func TestRunInterjection_SingleRoundNoToolConsumedBeforeCompletion(t *testing.T) {
	fakes := newRuntimeFakes()
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "first reply"},
		{ID: "m2", Content: "second reply addressing interjection"},
	}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()

	state, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "initial prompt",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	res, err := system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{
		Message: "please also explain edge cases",
	})
	if err != nil {
		t.Fatalf("EnqueueRunInterjection() error = %v", err)
	}
	if res.Item == nil || res.Item.ID == "" || res.Item.Message != "please also explain edge cases" {
		t.Fatalf("enqueued item = %#v", res.Item)
	}
	if len(res.Items) != 1 || res.Revision == 0 {
		t.Fatalf("enqueue result = %#v", res)
	}

	close(blockTurn1)
	collected := collectRunEventsUntilTerminal(t, events, state.ID, 3*time.Second)

	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", fakes.provider.callCount())
	}

	// Verify session persisted messages: user1 -> assistant1 -> user2(interjection) -> assistant2
	session := fakes.storage.lastSession()
	if len(session.Messages) != 4 {
		t.Fatalf("session messages count = %d, want 4: %#v", len(session.Messages), session.Messages)
	}
	if session.Messages[0].Type != "user" || session.Messages[0].Content != "initial prompt" {
		t.Fatalf("msg[0] = %#v", session.Messages[0])
	}
	if session.Messages[1].Type != "assistant" || session.Messages[1].Content != "first reply" {
		t.Fatalf("msg[1] = %#v", session.Messages[1])
	}
	if session.Messages[2].Type != "user" || session.Messages[2].Content != "please also explain edge cases" {
		t.Fatalf("msg[2] = %#v", session.Messages[2])
	}
	if session.Messages[2].ParentMessageID != session.Messages[1].ID {
		t.Fatalf("interjection parent = %q, want %q", session.Messages[2].ParentMessageID, session.Messages[1].ID)
	}
	if session.Messages[3].Type != "assistant" || session.Messages[3].Content != "second reply addressing interjection" {
		t.Fatalf("msg[3] = %#v", session.Messages[3])
	}
	if session.Messages[3].ParentMessageID != session.Messages[2].ID {
		t.Fatalf("second assistant parent = %q, want %q", session.Messages[3].ParentMessageID, session.Messages[2].ID)
	}

	// Verify model call 2 saw the interjection user message.
	lastReq := fakes.provider.lastRequest()
	if len(lastReq.Messages) != 3 || lastReq.Messages[2].Role != "user" || lastReq.Messages[2].Content != "please also explain edge cases" {
		t.Fatalf("second model request messages = %#v", lastReq.Messages)
	}

	// Verify queue events (enqueued -> consumed) and user message update broadcast.
	var sawEnqueued, sawConsumed, sawUserMessageBroadcast bool
	for _, evt := range collected {
		if evt.Type == types.RunEventTypeInterjectionQueueUpdated {
			upd, ok := evt.Payload.(types.RunInterjectionQueueUpdate)
			if !ok {
				t.Fatalf("queue event payload type = %T", evt.Payload)
			}
			if upd.Action == types.RunInterjectionActionEnqueued && len(upd.Items) == 1 {
				sawEnqueued = true
			}
			if upd.Action == types.RunInterjectionActionConsumed && len(upd.Items) == 0 {
				sawConsumed = true
			}
		}
		if evt.Type == "run_message_update" {
			upd, ok := evt.Payload.(types.RunAssistantMessageUpdate)
			if ok && upd.Message.Type == "user" && upd.Message.Content == "please also explain edge cases" {
				sawUserMessageBroadcast = true
			}
		}
	}
	if !sawEnqueued || !sawConsumed || !sawUserMessageBroadcast {
		t.Fatalf("events missing: enqueued=%v consumed=%v userMsg=%v", sawEnqueued, sawConsumed, sawUserMessageBroadcast)
	}
}

func TestRunInterjection_BatchOrderPreservedAsSeparateUserMessagesWithAttachments(t *testing.T) {
	fakes := newRuntimeFakes()
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "round 1"},
		{ID: "m2", Content: "round 2"},
	}
	system := newTestRuntime(t, fakes, Config{})

	state, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "start",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	// Queue 3 interjections: text-only, image-only, text+image.
	_, err = system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{
		Message: "first follow-up",
	})
	if err != nil {
		t.Fatalf("enqueue 1 error = %v", err)
	}
	_, err = system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{
		Attachments: []types.RunAttachment{{Kind: "image", Name: "diagram.png", DataURL: testInterjectionPNGDataURL}},
	})
	if err != nil {
		t.Fatalf("enqueue 2 error = %v", err)
	}
	_, err = system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{
		Message:     "third with image",
		Attachments: []types.RunAttachment{{Kind: "image", Name: "error.png", DataURL: testInterjectionPNGDataURL}},
	})
	if err != nil {
		t.Fatalf("enqueue 3 error = %v", err)
	}

	snap, err := system.ListRunInterjections(context.Background(), state.ID)
	if err != nil {
		t.Fatalf("ListRunInterjections() error = %v", err)
	}
	if len(snap.Items) != 3 {
		t.Fatalf("queued count = %d, want 3", len(snap.Items))
	}
	if snap.Items[0].Message != "first follow-up" || len(snap.Items[0].Attachments) != 0 {
		t.Fatalf("item[0] = %#v", snap.Items[0])
	}
	if snap.Items[1].Message != "" || len(snap.Items[1].Attachments) != 1 || snap.Items[1].Attachments[0].Name != "diagram.png" {
		t.Fatalf("item[1] = %#v", snap.Items[1])
	}
	if snap.Items[2].Message != "third with image" || len(snap.Items[2].Attachments) != 1 || snap.Items[2].Attachments[0].Name != "error.png" {
		t.Fatalf("item[2] = %#v", snap.Items[2])
	}

	close(blockTurn1)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}

	// Expect 6 messages: user0, assistant1, user2, user3, user4, assistant2 (NOT merged!)
	session := fakes.storage.lastSession()
	if len(session.Messages) != 6 {
		t.Fatalf("messages len = %d, want 6: %#v", len(session.Messages), session.Messages)
	}
	u1, u2, u3 := session.Messages[2], session.Messages[3], session.Messages[4]
	if u1.Type != "user" || u1.Content != "first follow-up" || len(u1.Attachments) != 0 {
		t.Fatalf("u1 = %#v", u1)
	}
	if u2.Type != "user" || u2.Content != "" || len(u2.Attachments) != 1 || u2.Attachments[0].Name != "diagram.png" {
		t.Fatalf("u2 = %#v", u2)
	}
	if u3.Type != "user" || u3.Content != "third with image" || len(u3.Attachments) != 1 || u3.Attachments[0].Name != "error.png" {
		t.Fatalf("u3 = %#v", u3)
	}
	if u1.ParentMessageID != session.Messages[1].ID || u2.ParentMessageID != u1.ID || u3.ParentMessageID != u2.ID || session.Messages[5].ParentMessageID != u3.ID {
		t.Fatalf("parent chain broken: a1=%s u1.p=%s u2.p=%s u3.p=%s a2.p=%s",
			session.Messages[1].ID, u1.ParentMessageID, u2.ParentMessageID, u3.ParentMessageID, session.Messages[5].ParentMessageID)
	}

	// Model round 2 must receive all 3 separate user messages with their respective images.
	req2 := fakes.provider.lastRequest()
	if len(req2.Messages) != 5 {
		t.Fatalf("round 2 prompt messages = %d, want 5: %#v", len(req2.Messages), req2.Messages)
	}
	if req2.Messages[2].Content != "first follow-up" || len(req2.Messages[2].Images) != 0 {
		t.Fatalf("req2.Messages[2] = %#v", req2.Messages[2])
	}
	if req2.Messages[3].Content != "" || len(req2.Messages[3].Images) != 1 || req2.Messages[3].Images[0].DataURL != testInterjectionPNGDataURL {
		t.Fatalf("req2.Messages[3] = %#v", req2.Messages[3])
	}
	if req2.Messages[4].Content != "third with image" || len(req2.Messages[4].Images) != 1 || req2.Messages[4].Images[0].DataURL != testInterjectionPNGDataURL {
		t.Fatalf("req2.Messages[4] = %#v", req2.Messages[4])
	}
}

func TestRunInterjection_ToolTurnNotInterruptedConsumedAfterAllToolsComplete(t *testing.T) {
	fakes := newRuntimeFakes()
	toolBlock := make(chan struct{})
	fakes.tool.executeBlock = toolBlock
	fakes.provider.responses = []types.ModelResponse{
		{
			ID:      "m1",
			Content: "calling tool",
			ToolIntents: []types.ToolIntent{
				{ID: "call-1", ToolName: "file-reader", Arguments: map[string]any{"path": "a.txt"}},
			},
		},
		{ID: "m2", Content: "final with tool and interjection"},
	}
	system := newTestRuntime(t, fakes, Config{})

	state, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "read a.txt",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	fakes.tool.waitExecuteCount(t, 1)

	// Enqueue while tool is executing; must NOT interrupt tool or consume before tool finishes.
	_, err = system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{
		Message: "also check b.txt",
	})
	if err != nil {
		t.Fatalf("EnqueueRunInterjection() error = %v", err)
	}
	snap, err := system.ListRunInterjections(context.Background(), state.ID)
	if err != nil || len(snap.Items) != 1 {
		t.Fatalf("queue should still hold 1 item while tool runs: snap=%#v err=%v", snap, err)
	}
	if fakes.provider.callCount() != 1 {
		t.Fatalf("provider should still be at call 1 while tool runs, got %d", fakes.provider.callCount())
	}

	close(toolBlock)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}

	// Only 2 model calls total: call 1 produced tool; after tool completed, interjection was appended before call 2!
	if fakes.provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", fakes.provider.callCount())
	}
	session := fakes.storage.lastSession()
	// Messages: user0 -> assistant1(with completed tool part) -> user2(interjection) -> assistant2
	if len(session.Messages) != 4 {
		t.Fatalf("messages len = %d, want 4: %#v", len(session.Messages), session.Messages)
	}
	if session.Messages[1].Type != "assistant" || len(session.Messages[1].Parts) == 0 {
		t.Fatalf("assistant1 missing tool parts: %#v", session.Messages[1])
	}
	if session.Messages[2].Type != "user" || session.Messages[2].Content != "also check b.txt" {
		t.Fatalf("msg[2] = %#v", session.Messages[2])
	}
	req2 := fakes.provider.lastRequest()
	if len(req2.Messages) != 3 || req2.Messages[2].Role != "user" || req2.Messages[2].Content != "also check b.txt" {
		t.Fatalf("round 2 request messages = %#v", req2.Messages)
	}
}

func TestRunInterjection_SafePointOrderAsyncToolResultsBeforeInterjections(t *testing.T) {
	fakes := newRuntimeFakes()
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "round 1"},
		{ID: "m2", Content: "round 2 saw async then interjection"},
	}

	// Seed an existing session with a ready (succeeded, uncompleted) async tool task.
	now := time.Now().UTC()
	taskResult := types.ToolResult{
		ID:        "res-async-1",
		ActionID:  "act-async-1",
		ToolName:  "bg-tool",
		Status:    types.ToolStatusSuccess,
		Content:   "async output payload",
		CreatedAt: now,
	}
	seededSession := types.Session{
		ID:     "sess-order",
		RoleID: "developer",
		Title:  "Order Test",
		Status: string(types.RunStatusCompleted),
		Messages: []types.Message{
			{ID: "m-hist-user", Type: "user", Content: "hist", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "m-hist-asst", Type: "assistant", Content: "hist reply", ParentMessageID: "m-hist-user", BranchID: "main", CreatedAt: now, UpdatedAt: now},
		},
		CreatedAt:  now,
		UpdatedAt:  now,
		LastActive: now,
	}
	fakes.storage.sessions["developer/sess-order"] = seededSession
	rt := newTestRuntime(t, fakes, Config{})

	state, err := rt.StartRun(context.Background(), types.RunRequest{
		RoleID:    "developer",
		SessionID: "sess-order",
		Stream:    types.BoolPtr(false),
		Message:   "start turn",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	// While turn 1 model call is in flight:
	// 1. An async tool task becomes ready;
	// 2. User enqueues two interjections.
	readyTask := types.AsyncToolTask{
		ID:          "async-task-1",
		RunID:       state.ID,
		RoleID:      "developer",
		SessionID:   "sess-order",
		TaskName:    "bg-tool",
		ToolName:    "bg-tool",
		Status:      types.AsyncToolTaskStatusSucceeded,
		Result:      &taskResult,
		SubmittedAt: now,
		FinishedAt:  now,
	}
	rt.(*system).upsertRuntimeAsyncToolTask(readyTask)

	if _, err := rt.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: "interject A"}); err != nil {
		t.Fatalf("enqueue A error = %v", err)
	}
	if _, err := rt.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: "interject B"}); err != nil {
		t.Fatalf("enqueue B error = %v", err)
	}

	close(blockTurn1)
	final := waitRun(t, rt, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2 (async result and interjections batched in same safe point)", fakes.provider.callCount())
	}

	session := fakes.storage.lastSession()
	// Tail after m-hist-asst: user("start turn"), assistant("round 1"), async_tool_result, user("interject A"), user("interject B"), assistant("round 2...")
	if len(session.Messages) != 8 {
		t.Fatalf("messages len = %d, want 8: %#v", len(session.Messages), session.Messages)
	}
	asyncMsg := session.Messages[4]
	interjectA := session.Messages[5]
	interjectB := session.Messages[6]
	if asyncMsg.Type != types.MessageTypeAsyncToolResult || asyncMsg.AsyncToolTaskID != "async-task-1" {
		t.Fatalf("msg[4] should be async_tool_result, got %#v", asyncMsg)
	}
	if interjectA.Type != "user" || interjectA.Content != "interject A" {
		t.Fatalf("msg[5] should be interject A, got %#v", interjectA)
	}
	if interjectB.Type != "user" || interjectB.Content != "interject B" {
		t.Fatalf("msg[6] should be interject B, got %#v", interjectB)
	}
	if interjectA.ParentMessageID != asyncMsg.ID || interjectB.ParentMessageID != interjectA.ID {
		t.Fatalf("order chain wrong: async=%s A.parent=%s B.parent=%s", asyncMsg.ID, interjectA.ParentMessageID, interjectB.ParentMessageID)
	}
}

func TestRunInterjection_RemoveSingleAndClearBeforeConsumption(t *testing.T) {
	fakes := newRuntimeFakes()
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "only round"}}
	system := newTestRuntime(t, fakes, Config{})

	state, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "hello",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	r1, err := system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: "one"})
	if err != nil {
		t.Fatalf("enqueue 1 error = %v", err)
	}
	r2, err := system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: "two"})
	if err != nil {
		t.Fatalf("enqueue 2 error = %v", err)
	}
	r3, err := system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: "three"})
	if err != nil {
		t.Fatalf("enqueue 3 error = %v", err)
	}

	// Remove middle item
	removed, err := system.RemoveRunInterjection(context.Background(), state.ID, r2.Item.ID)
	if err != nil {
		t.Fatalf("RemoveRunInterjection() error = %v", err)
	}
	if len(removed.Items) != 2 || removed.Items[0].ID != r1.Item.ID || removed.Items[1].ID != r3.Item.ID {
		t.Fatalf("remaining after remove = %#v", removed.Items)
	}

	// Removing non-existent item fails with not_found
	_, err = system.RemoveRunInterjection(context.Background(), state.ID, "missing-id")
	assertAppErrorCode(t, err, "runtime.not_found")

	// Clear all remaining items
	cleared, err := system.ClearRunInterjections(context.Background(), state.ID)
	if err != nil {
		t.Fatalf("ClearRunInterjections() error = %v", err)
	}
	if len(cleared.Items) != 0 {
		t.Fatalf("remaining after clear = %#v", cleared.Items)
	}

	close(blockTurn1)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s", final.Status)
	}
	if fakes.provider.callCount() != 1 {
		t.Fatalf("provider calls = %d, want 1 since queue was cleared", fakes.provider.callCount())
	}
}

func TestRunInterjection_RejectsTerminalUnknownCompactAndInvalid(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})

	// Unknown run
	_, err := system.EnqueueRunInterjection(context.Background(), "run-does-not-exist", types.RunInterjectionRequest{Message: "hi"})
	assertAppErrorCode(t, err, "runtime.not_found")
	_, err = system.ListRunInterjections(context.Background(), "run-does-not-exist")
	assertAppErrorCode(t, err, "runtime.not_found")

	// Completed run -> runtime.run_not_active (does NOT start a new run)
	completedState, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "finish quickly",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitRun(t, system, completedState.ID)

	_, err = system.EnqueueRunInterjection(context.Background(), completedState.ID, types.RunInterjectionRequest{Message: "too late"})
	assertAppErrorCode(t, err, "runtime.run_not_active")
	if fakes.provider.callCount() != 1 {
		t.Fatalf("must not silently start a new run, calls=%d", fakes.provider.callCount())
	}

	// Compact run -> runtime.interjection_unsupported
	now := time.Now().UTC()
	fakes.storage.compressionConfig = types.ContextCompressionConfig{
		Coordinate:           types.ModelCoordinate{Kind: "provider", ProviderID: "p1", ModelID: "m1"},
		RetainRecentMessages: 1,
	}
	fakes.storage.sessions["developer/sess-compact"] = types.Session{
		ID:     "sess-compact",
		RoleID: "developer",
		Title:  "Compact",
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "q1", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "r1", ParentMessageID: "u1", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "u2", Type: "user", Content: "q2", ParentMessageID: "a1", BranchID: "main", CreatedAt: now, UpdatedAt: now},
		},
		CreatedAt:  now,
		UpdatedAt:  now,
		LastActive: now,
	}
	compactBlock := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{compactBlock}
	fakes.provider.responses = []types.ModelResponse{{ID: "c1", Content: "summary text"}}

	compactState, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:    "developer",
		SessionID: "sess-compact",
		Message:   "/compact",
	})
	if err != nil {
		t.Fatalf("StartRun(/compact) error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 2, 2*time.Second)

	_, err = system.EnqueueRunInterjection(context.Background(), compactState.ID, types.RunInterjectionRequest{Message: "interject compact"})
	assertAppErrorCode(t, err, "runtime.interjection_unsupported")
	_, err = system.ClearRunInterjections(context.Background(), compactState.ID)
	assertAppErrorCode(t, err, "runtime.interjection_unsupported")
	close(compactBlock)
	waitRun(t, system, compactState.ID)

	// Invalid requests (empty, slash command, bad attachment)
	activeBlock := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{activeBlock}
	fakes.provider.responses = []types.ModelResponse{{ID: "m3", Content: "ok"}}
	activeState, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "running",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 3, 2*time.Second)
	defer func() {
		close(activeBlock)
		waitRun(t, system, activeState.ID)
	}()

	_, err = system.EnqueueRunInterjection(context.Background(), activeState.ID, types.RunInterjectionRequest{Message: "   "})
	assertAppErrorCode(t, err, "runtime.invalid_request")
	_, err = system.EnqueueRunInterjection(context.Background(), activeState.ID, types.RunInterjectionRequest{Message: "/compact"})
	assertAppErrorCode(t, err, "runtime.invalid_request")
	_, err = system.EnqueueRunInterjection(context.Background(), activeState.ID, types.RunInterjectionRequest{
		Attachments: []types.RunAttachment{{Kind: "file", Name: "bad.txt", DataURL: "not-a-data-url"}},
	})
	assertAppErrorCode(t, err, "runtime.invalid_request")
}

func TestRunInterjection_CancelAndFailureReturnUnconsumedItemsAndClearQueue(t *testing.T) {
	cases := []struct {
		name       string
		trigger    func(t *testing.T, sys System, fakes *runtimeFakes, runID string, block chan struct{})
		wantStatus types.RunStatus
		wantReason string
	}{
		{
			name: "cancelled",
			trigger: func(t *testing.T, sys System, _ *runtimeFakes, runID string, block chan struct{}) {
				if err := sys.CancelRun(context.Background(), runID); err != nil {
					t.Fatalf("CancelRun() error = %v", err)
				}
			},
			wantStatus: types.RunStatusCancelled,
			wantReason: string(types.RunStatusCancelled),
		},
		{
			name: "failed",
			trigger: func(_ *testing.T, _ System, fakes *runtimeFakes, _ string, block chan struct{}) {
				fakes.provider.mu.Lock()
				fakes.provider.err = errors.New("fatal upstream error")
				fakes.provider.mu.Unlock()
				close(block)
			},
			wantStatus: types.RunStatusFailed,
			wantReason: string(types.RunStatusFailed),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakes := newRuntimeFakes()
			block := make(chan struct{})
			fakes.provider.callBlocks = []chan struct{}{block}
			system := newTestRuntime(t, fakes, Config{})
			events, unsubscribe, err := system.Subscribe(context.Background())
			if err != nil {
				t.Fatalf("Subscribe() error = %v", err)
			}
			defer unsubscribe()

			state, err := system.StartRun(context.Background(), types.RunRequest{
				RoleID:  "developer",
				Stream:  types.BoolPtr(false),
				Message: "start",
			})
			if err != nil {
				t.Fatalf("StartRun() error = %v", err)
			}
			waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

			_, err = system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{
				Message:     "unsent text",
				Attachments: []types.RunAttachment{{Kind: "image", Name: "pic.png", DataURL: testInterjectionPNGDataURL}},
			})
			if err != nil {
				t.Fatalf("EnqueueRunInterjection() error = %v", err)
			}

			tc.trigger(t, system, fakes, state.ID, block)
			collected := collectRunEventsUntilTerminal(t, events, state.ID, 3*time.Second)
			final := waitRun(t, system, state.ID)
			if final.Status != tc.wantStatus {
				t.Fatalf("final status = %s, want %s", final.Status, tc.wantStatus)
			}

			// Queue must be empty (no ghost items).
			snap, err := system.ListRunInterjections(context.Background(), state.ID)
			if err != nil {
				t.Fatalf("ListRunInterjections() error = %v", err)
			}
			if len(snap.Items) != 0 {
				t.Fatalf("queue must be empty after terminal, got %#v", snap.Items)
			}

			// Returned event must carry full text and DataURL.
			var returnedEvent *types.RunInterjectionQueueUpdate
			for _, evt := range collected {
				if evt.Type == types.RunEventTypeInterjectionQueueUpdated {
					if upd, ok := evt.Payload.(types.RunInterjectionQueueUpdate); ok && upd.Action == types.RunInterjectionActionReturned {
						copyUpd := upd
						returnedEvent = &copyUpd
					}
				}
			}
			if returnedEvent == nil {
				t.Fatalf("missing returned interjection queue event")
			}
			if returnedEvent.Reason != tc.wantReason || len(returnedEvent.Items) != 0 || len(returnedEvent.ReturnedItems) != 1 {
				t.Fatalf("returned event = %#v", returnedEvent)
			}
			ret := returnedEvent.ReturnedItems[0]
			if ret.Message != "unsent text" || len(ret.Attachments) != 1 || ret.Attachments[0].DataURL != testInterjectionPNGDataURL {
				t.Fatalf("returned item = %#v", ret)
			}
		})
	}
}

func TestRunInterjection_ConcurrentEnqueueAndCompletionNoLostItem(t *testing.T) {
	for iter := 0; iter < 15; iter++ {
		fakes := newRuntimeFakes()
		fakes.provider.responses = nil // default response for every turn
		system := newTestRuntime(t, fakes, Config{})

		state, err := system.StartRun(context.Background(), types.RunRequest{
			RoleID:  "developer",
			Stream:  types.BoolPtr(false),
			Message: fmt.Sprintf("race-%d", iter),
		})
		if err != nil {
			t.Fatalf("StartRun() error = %v", err)
		}

		var mu sync.Mutex
		accepted := map[string]bool{}
		var wg sync.WaitGroup
		for worker := 0; worker < 4; worker++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				msg := fmt.Sprintf("race-%d-w%d", iter, w)
				_, enqErr := system.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: msg})
				if enqErr == nil {
					mu.Lock()
					accepted[msg] = true
					mu.Unlock()
				} else {
					var appErr *apperrors.AppError
					if !errors.As(enqErr, &appErr) || appErr.Code != "runtime.run_not_active" {
						t.Errorf("unexpected enqueue err: %v", enqErr)
					}
				}
			}(worker)
		}
		wg.Wait()

		final := waitRun(t, system, state.ID)
		if final.Status != types.RunStatusCompleted {
			t.Fatalf("iter %d final status = %s reason=%s", iter, final.Status, final.Reason)
		}

		session := fakes.storage.lastSession()
		found := map[string]bool{}
		for _, m := range session.Messages {
			if m.Type == "user" {
				found[m.Content] = true
			}
		}
		for msg := range accepted {
			if !found[msg] {
				t.Fatalf("iter %d accepted interjection %q was lost on completion! session messages=%#v", iter, msg, session.Messages)
			}
		}
	}
}

func TestRunInterjection_WaitingConfirmationAcceptsAndWaitsUntilToolFinishes(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.tool.prepareDecision = types.PermissionDecision{ID: "dec-confirm-1", Status: types.PermissionStatusNeedsConfirmation}
	fakes.tool.confirmedDecision = types.PermissionDecision{ID: "dec-confirm-1", Status: types.PermissionStatusAllowed}
	fakes.provider.responses = []types.ModelResponse{
		{
			ID:      "m1",
			Content: "need confirm",
			ToolIntents: []types.ToolIntent{
				{ID: "call-confirm-1", ToolName: "file-reader", Arguments: map[string]any{"path": "secret.txt"}},
			},
		},
		{ID: "m2", Content: "after confirm and interjection"},
	}
	rt := newTestRuntime(t, fakes, Config{})

	state, err := rt.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "check secret.txt",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitInterjectionRunStatus(t, rt, state.ID, types.RunStatusWaitingConfirmation)

	// Enqueue while waiting for confirmation.
	if _, err := rt.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: "only read first 5 lines"}); err != nil {
		t.Fatalf("EnqueueRunInterjection() during waiting_confirmation error = %v", err)
	}
	// Must remain queued while waiting confirmation.
	snap, err := rt.ListRunInterjections(context.Background(), state.ID)
	if err != nil || len(snap.Items) != 1 {
		t.Fatalf("queued items while waiting confirmation = %#v err=%v", snap.Items, err)
	}

	if err := rt.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "dec-confirm-1", Approved: true}); err != nil {
		t.Fatalf("SubmitToolConfirmation() error = %v", err)
	}
	final := waitRun(t, rt, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", fakes.provider.callCount())
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 4 || session.Messages[2].Type != "user" || session.Messages[2].Content != "only read first 5 lines" {
		t.Fatalf("messages = %#v", session.Messages)
	}
}

func TestRunInterjection_StreamingRunCreatesDistinctAssistantMessages(t *testing.T) {
	fakes := newRuntimeFakes()
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.streamEventsBatches = [][]types.ModelStreamEvent{
		{{Type: types.ModelStreamEventContentDelta, Content: "stream-1"}},
		{{Type: types.ModelStreamEventContentDelta, Content: "stream-2"}},
	}
	fakes.provider.streamResponses = []types.ModelResponse{
		{ID: "sm1", Content: "stream-1"},
		{ID: "sm2", Content: "stream-2"},
	}
	rt := newTestRuntime(t, fakes, Config{})

	state, err := rt.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(true),
		Message: "hi stream",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	if _, err := rt.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{Message: "stream follow-up"}); err != nil {
		t.Fatalf("EnqueueRunInterjection() error = %v", err)
	}
	close(blockTurn1)
	final := waitRun(t, rt, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 4 {
		t.Fatalf("messages count = %d, want 4: %#v", len(session.Messages), session.Messages)
	}
	if session.Messages[1].ID == session.Messages[3].ID {
		t.Fatalf("round 2 assistant message must have distinct ID from round 1: %s", session.Messages[1].ID)
	}
	if session.Messages[1].Content != "stream-1" || session.Messages[2].Content != "stream follow-up" || session.Messages[3].Content != "stream-2" {
		t.Fatalf("stream messages = %#v", session.Messages)
	}
}

type failingAttachmentStorage struct {
	*fakeRuntimeStorage
	mu  sync.Mutex
	err error
}

func (f *failingAttachmentStorage) SaveSessionMessageAttachment(ctx context.Context, roleID string, sessionID string, attachment types.RunAttachment) (types.MessageAttachment, error) {
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return types.MessageAttachment{}, err
	}
	return f.fakeRuntimeStorage.SaveSessionMessageAttachment(ctx, roleID, sessionID, attachment)
}

func waitInterjectionRunStatus(t *testing.T, rt System, runID string, want types.RunStatus) types.RunState {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		state, err := rt.GetRun(context.Background(), runID)
		if err == nil && state.Status == want {
			return state
		}
		time.Sleep(10 * time.Millisecond)
	}
	state, err := rt.GetRun(context.Background(), runID)
	t.Fatalf("run %s did not reach status %s (last=%s err=%v)", runID, want, state.Status, err)
	return types.RunState{}
}

func TestRunInterjection_SaveFailureDuringConsumeReturnsItemsOnFailedTerminal(t *testing.T) {
	fakes := newRuntimeFakes()
	wrappedStorage := &failingAttachmentStorage{fakeRuntimeStorage: fakes.storage}
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "round 1"}}
	rt, err := NewSystem(Config{}, wrappedStorage, fakes.roles, fakes.provider, fakes.tool, fakes.placeholders)
	if err != nil {
		t.Fatalf("NewSystem() error = %v", err)
	}
	events, unsubscribe, err := rt.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()

	state, err := rt.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "initial",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	// Enqueue an interjection with attachment, then fail attachment saving on consume.
	if _, err := rt.EnqueueRunInterjection(context.Background(), state.ID, types.RunInterjectionRequest{
		Message:     "must not evaporate",
		Attachments: []types.RunAttachment{{Kind: "image", Name: "fail.png", DataURL: testInterjectionPNGDataURL}},
	}); err != nil {
		t.Fatalf("EnqueueRunInterjection() error = %v", err)
	}
	wrappedStorage.mu.Lock()
	wrappedStorage.err = errors.New("disk full")
	wrappedStorage.mu.Unlock()

	close(blockTurn1)
	collected := collectRunEventsUntilTerminal(t, events, state.ID, 3*time.Second)
	final := waitRun(t, rt, state.ID)
	if final.Status != types.RunStatusFailed {
		t.Fatalf("final status = %s, want failed", final.Status)
	}

	var returned *types.RunInterjectionQueueUpdate
	for _, evt := range collected {
		if evt.Type == types.RunEventTypeInterjectionQueueUpdated {
			if upd, ok := evt.Payload.(types.RunInterjectionQueueUpdate); ok && upd.Action == types.RunInterjectionActionReturned {
				copyUpd := upd
				returned = &copyUpd
			}
		}
	}
	if returned == nil || len(returned.ReturnedItems) != 1 || returned.ReturnedItems[0].Message != "must not evaporate" {
		t.Fatalf("expected interjection returned after consume failure, got %#v", returned)
	}
}

