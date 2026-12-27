package agentruntime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

func TestStartRunFromUserMessageAppendsAssistantSibling(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:        "session-1",
		RoleID:    "developer",
		Title:     "Branching",
		Status:    string(types.RunStatusCompleted),
		CreatedAt: now,
		UpdatedAt: now,
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "old answer", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
		},
		LastActive: now.Add(time.Second),
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "new answer"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u1"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.sessions["developer/session-1"]
	if len(session.Messages) != 3 {
		t.Fatalf("messages = %#v", session.Messages)
	}
	last := session.Messages[2]
	if last.Type != "assistant" || last.Content != "new answer" || last.ParentMessageID != "u1" {
		t.Fatalf("last message = %#v", last)
	}
	if last.BranchID == "" || last.BranchID == "main" {
		t.Fatalf("last branch id = %q", last.BranchID)
	}
	assertPromptMessageIDs(t, fakes.provider.lastPromptMessageIDs(), []string{"u1"})
}

func TestStartRunFromUserMessageUsesOnlyParentChainContext(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:        "session-1",
		RoleID:    "developer",
		Title:     "Branching",
		Status:    string(types.RunStatusCompleted),
		CreatedAt: now,
		UpdatedAt: now,
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "old answer", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
			{ID: "a2", Type: "assistant", Content: "other answer", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(2 * time.Second), UpdatedAt: now.Add(2 * time.Second)},
			{ID: "u2", Type: "user", Content: "follow up", ParentMessageID: "a1", BranchID: "main", CreatedAt: now.Add(3 * time.Second), UpdatedAt: now.Add(3 * time.Second)},
		},
		LastActive: now.Add(3 * time.Second),
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "reply"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u2"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	assertPromptMessageIDs(t, fakes.provider.lastPromptMessageIDs(), []string{"u1", "a1", "u2"})
	session := fakes.storage.sessions["developer/session-1"]
	last := session.Messages[len(session.Messages)-1]
	if last.Type != "assistant" || last.ParentMessageID != "u2" {
		t.Fatalf("last message = %#v", last)
	}
}

func TestStartRunFromContextUserMessageAppendsAssistantSibling(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:        "session-1",
		RoleID:    "developer",
		Title:     "Regenerate User Context",
		Status:    string(types.RunStatusCompleted),
		CreatedAt: now,
		UpdatedAt: now,
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "old answer", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
		},
		LastActive: now.Add(time.Second),
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "regenerated"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", ContextMessageID: "u1"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	assertPromptMessageIDs(t, fakes.provider.lastPromptMessageIDs(), []string{"u1"})
	session := fakes.storage.sessions["developer/session-1"]
	last := session.Messages[len(session.Messages)-1]
	if last.Type != "assistant" || last.Content != "regenerated" || last.ParentMessageID != "u1" {
		t.Fatalf("last message = %#v", last)
	}
	if last.BranchID == "" || last.BranchID == "main" {
		t.Fatalf("last branch id = %q", last.BranchID)
	}
}

func TestStartRunFromContextMessageAppendsAssistantSibling(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:        "session-1",
		RoleID:    "developer",
		Title:     "Regenerate",
		Status:    string(types.RunStatusCompleted),
		CreatedAt: now,
		UpdatedAt: now,
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "tool result answer", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
			{ID: "u2", Type: "user", Content: "follow up", ParentMessageID: "a1", BranchID: "main", CreatedAt: now.Add(2 * time.Second), UpdatedAt: now.Add(2 * time.Second)},
		},
		LastActive: now.Add(2 * time.Second),
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "regenerated"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", ContextMessageID: "a1"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	assertPromptMessageIDs(t, fakes.provider.lastPromptMessageIDs(), []string{"u1", "a1"})
	session := fakes.storage.sessions["developer/session-1"]
	if session.Messages[1].Content != "tool result answer" {
		t.Fatalf("original assistant was changed: %#v", session.Messages[1])
	}
	last := session.Messages[len(session.Messages)-1]
	if last.Type != "assistant" || last.Content != "regenerated" || last.ParentMessageID != "a1" {
		t.Fatalf("last message = %#v", last)
	}
	if last.BranchID == "" || last.BranchID == "main" {
		t.Fatalf("last branch id = %q", last.BranchID)
	}
}

func TestStartRunWithParentMessageIDAppendsUserAtSelectedMessage(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:        "session-1",
		RoleID:    "developer",
		Title:     "Branching",
		Status:    string(types.RunStatusCompleted),
		CreatedAt: now,
		UpdatedAt: now,
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "answer", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
			{ID: "u2", Type: "user", Content: "existing follow up", ParentMessageID: "a1", BranchID: "main", CreatedAt: now.Add(2 * time.Second), UpdatedAt: now.Add(2 * time.Second)},
		},
		LastActive: now.Add(2 * time.Second),
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "reply"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", Message: "new branch", ParentMessageID: "a1"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.sessions["developer/session-1"]
	if len(session.Messages) != 5 {
		t.Fatalf("messages = %#v", session.Messages)
	}
	newUser := session.Messages[3]
	newAssistant := session.Messages[4]
	if newUser.Type != "user" || newUser.Content != "new branch" || newUser.ParentMessageID != "a1" {
		t.Fatalf("new user = %#v", newUser)
	}
	if newUser.BranchID == "" || newUser.BranchID == "main" {
		t.Fatalf("new user branch id = %q", newUser.BranchID)
	}
	if newAssistant.Type != "assistant" || newAssistant.ParentMessageID != newUser.ID || newAssistant.BranchID != newUser.BranchID {
		t.Fatalf("new assistant = %#v user=%#v", newAssistant, newUser)
	}
	gotState, err := system.GetRun(context.Background(), state.ID)
	if err != nil {
		t.Fatalf("GetRun() error = %v", err)
	}
	if gotState.InputMessageID != newUser.ID || gotState.LastMessageID != newAssistant.ID {
		t.Fatalf("run message ids = input %q last %q, want input %q last %q", gotState.InputMessageID, gotState.LastMessageID, newUser.ID, newAssistant.ID)
	}
	assertPromptMessageIDs(t, fakes.provider.lastPromptMessageIDs(), []string{"u1", "a1", newUser.ID})
}

func TestStartRunFromNonUserMessageFails(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:     "session-1",
		RoleID: "developer",
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "answer", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
		},
		CreatedAt: now,
		UpdatedAt: now.Add(time.Second),
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "a1"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusFailed || final.Reason == "" {
		t.Fatalf("final = %#v", final)
	}
	if calls := fakes.provider.callCount(); calls != 0 {
		t.Fatalf("provider calls = %d", calls)
	}
	if got := len(fakes.storage.sessions["developer/session-1"].Messages); got != 2 {
		t.Fatalf("messages were mutated on invalid run target: len=%d", got)
	}
}

func TestStartRunWithMissingParentMessageDoesNotMutateSession(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:        "session-1",
		RoleID:    "developer",
		Messages:  []types.Message{{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", Message: "new branch", ParentMessageID: "missing"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusFailed || final.Reason == "" {
		t.Fatalf("final = %#v", final)
	}
	if calls := fakes.provider.callCount(); calls != 0 {
		t.Fatalf("provider calls = %d", calls)
	}
	if got := len(fakes.storage.sessions["developer/session-1"].Messages); got != 1 {
		t.Fatalf("messages were mutated on missing parent: len=%d", got)
	}
}

func TestConcurrentRunsOnDifferentBranchesPreserveMessages(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:     "session-1",
		RoleID: "developer",
		Title:  "Parallel",
		Status: string(types.RunStatusCompleted),
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "root", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "answer 1", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
			{ID: "u2", Type: "user", Content: "branch 1", ParentMessageID: "a1", BranchID: "main", CreatedAt: now.Add(2 * time.Second), UpdatedAt: now.Add(2 * time.Second)},
			{ID: "a2", Type: "assistant", Content: "answer 2", ParentMessageID: "u1", BranchID: "branch-a2", CreatedAt: now.Add(3 * time.Second), UpdatedAt: now.Add(3 * time.Second)},
			{ID: "u3", Type: "user", Content: "branch 2", ParentMessageID: "a2", BranchID: "branch-a2", CreatedAt: now.Add(4 * time.Second), UpdatedAt: now.Add(4 * time.Second)},
		},
		CreatedAt:  now,
		UpdatedAt:  now.Add(4 * time.Second),
		LastActive: now.Add(4 * time.Second),
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "reply one"}, {ID: "m2", Content: "reply two"}}
	system := newTestRuntime(t, fakes, Config{})
	run1, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u2"})
	if err != nil {
		t.Fatalf("StartRun(run1) error = %v", err)
	}
	run2, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u3"})
	if err != nil {
		t.Fatalf("StartRun(run2) error = %v", err)
	}
	waitRun(t, system, run1.ID)
	waitRun(t, system, run2.ID)
	session := fakes.storage.sessions["developer/session-1"]
	if len(session.Messages) != 7 {
		t.Fatalf("messages = %#v", session.Messages)
	}
	if _, ok := messageByID(session.Messages, run1.LastMessageID); !ok {
		t.Fatalf("run1 message missing: %q messages=%#v", run1.LastMessageID, session.Messages)
	}
	if _, ok := messageByID(session.Messages, run2.LastMessageID); !ok {
		t.Fatalf("run2 message missing: %q messages=%#v", run2.LastMessageID, session.Messages)
	}
}

func TestConcurrentRunsFromSameUserMessageCreateDistinctReplySlots(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:        "session-1",
		RoleID:    "developer",
		Title:     "Parallel replies",
		Status:    string(types.RunStatusCompleted),
		Messages:  []types.Message{{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	fakes.provider.block = make(chan struct{})
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "first"}, {ID: "m2", Content: "second"}}
	system := newTestRuntime(t, fakes, Config{})
	run1, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u1"})
	if err != nil {
		t.Fatalf("StartRun(run1) error = %v", err)
	}
	run2, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u1"})
	if err != nil {
		t.Fatalf("StartRun(run2) error = %v", err)
	}
	close(fakes.provider.block)
	waitRun(t, system, run1.ID)
	waitRun(t, system, run2.ID)
	session := fakes.storage.sessions["developer/session-1"]
	answers := []types.Message{}
	for _, message := range session.Messages {
		if message.Type == "assistant" && message.ParentMessageID == "u1" {
			answers = append(answers, message)
		}
	}
	if len(answers) != 2 {
		t.Fatalf("answers = %#v messages=%#v", answers, session.Messages)
	}
	if answers[0].BranchID == "" || answers[1].BranchID == "" || answers[0].BranchID == answers[1].BranchID {
		t.Fatalf("answers share branch: %#v", answers)
	}
}

func TestRunWaitsForToolConfirmationThenCompletes(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.prepareDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusNeedsConfirmation}
	fakes.tool.confirmedDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusAllowed}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitStatus(t, system, state.ID, types.RunStatusWaitingConfirmation)
	if err := system.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "decision-1", Approved: true}); err != nil {
		t.Fatalf("SubmitToolConfirmation() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 1 {
		t.Fatalf("executeCount = %d", fakes.tool.executeCount)
	}
}

func TestRunDoesNotRecognizeTextRequestInAssistantContent(t *testing.T) {
	fakes := newRuntimeFakes()
	rawRequest := "<<<TOOL_REQUEST>>>\n[tool]: file-reader\n[path]: README.md\n<<<END_TOOL_REQUEST>>>"
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "I will check.\n\n" + rawRequest}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use text tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 0 || len(fakes.tool.normalizedIntents) != 0 || fakes.provider.callCount() != 1 {
		t.Fatalf("text request triggered tool flow execute=%d intents=%#v calls=%d", fakes.tool.executeCount, fakes.tool.normalizedIntents, fakes.provider.callCount())
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) < 2 || session.Messages[1].Content != "I will check.\n\n"+rawRequest {
		t.Fatalf("assistant message = %#v", session.Messages)
	}
	for _, part := range session.Messages[1].Parts {
		if part.Type == "tool" {
			t.Fatalf("text request created a tool part: %#v", session.Messages[1].Parts)
		}
	}
}

func TestRunExecutesNativeToolIntentIntoUnifiedToolFlow(t *testing.T) {
	fakes := newRuntimeFakes()
	rawArgs := `{"path":"README.md"}`
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "I will check.", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}, Raw: rawArgs}}},
		{ID: "m2", Content: "final"},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use native tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 1 || len(fakes.tool.normalizedIntents) != 1 || fakes.tool.normalizedIntents[0].ToolName != "file-reader" {
		t.Fatalf("tool flow execute=%d intents=%#v", fakes.tool.executeCount, fakes.tool.normalizedIntents)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) < 2 || session.Messages[1].Content != "I will check." {
		t.Fatalf("assistant message = %#v", session.Messages)
	}
	if got := toolPartByCallID(session.Messages[1], "intent-1"); got == nil || got.State != "completed" || got.Raw != rawArgs || got.Result == nil || got.Result.Content != "tool ok" || len(got.Display) != 0 {
		t.Fatalf("tool part = %#v", session.Messages[1].Parts)
	}
}

func TestRunPublishesToolOutputUpdateEvents(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "checking", ToolIntents: []types.ToolIntent{{ID: "intent-out-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.outputUpdates = []types.ToolOutputUpdate{
		{CallID: "intent-out-1", ToolName: "file-reader", Bytes: 1024, Preview: "progress-first"},
		{CallID: "intent-out-1", ToolName: "file-reader", Bytes: 2048, Preview: "progress-second"},
	}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "checking"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	got := []types.ToolOutputUpdateEventPayload{}
	deadline := time.After(4 * time.Second)
	for len(got) < 2 {
		select {
		case event := <-events:
			if event.Type != "tool_output_update" {
				continue
			}
			payload, ok := event.Payload.(types.ToolOutputUpdateEventPayload)
			if !ok {
				t.Fatalf("payload = %#v", event.Payload)
			}
			got = append(got, payload)
		case <-deadline:
			t.Fatalf("tool output updates = %#v", got)
		}
	}
	if got[0].Preview != "progress-first" || got[0].Bytes != 1024 || got[0].CallID != "intent-out-1" || got[0].ToolName != "file-reader" {
		t.Fatalf("first update = %#v", got[0])
	}
	if got[1].Preview != "progress-second" || got[1].Bytes != 2048 {
		t.Fatalf("second update = %#v", got[1])
	}
	if got[0].RunID != state.ID || got[0].SessionID == "" || got[0].MessageID == "" {
		t.Fatalf("update context = %#v", got[0])
	}
}

func TestRunNativeToolUsesUnifiedConfirmationState(t *testing.T) {
	fakes := newRuntimeFakes()
	rawArgs := `{"path":"README.md"}`
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}, Raw: rawArgs}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.prepareDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusNeedsConfirmation}
	fakes.tool.confirmedDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusAllowed}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use native tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitStatus(t, system, state.ID, types.RunStatusWaitingConfirmation)
	session := fakes.storage.lastSession()
	if len(session.Messages) < 2 || session.Messages[1].Content != "need tool" {
		t.Fatalf("assistant content = %#v", session.Messages)
	}
	part := toolPartByCallID(session.Messages[1], "intent-1")
	if part == nil || part.State != "needs_confirmation" || part.Raw != rawArgs || part.Decision == nil {
		t.Fatalf("confirmation part = %#v", session.Messages[1].Parts)
	}
	if err := system.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "decision-1", Approved: true}); err != nil {
		t.Fatalf("SubmitToolConfirmation() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	finalSession := fakes.storage.lastSession()
	part = toolPartByCallID(finalSession.Messages[1], "intent-1")
	if part == nil || part.State != "completed" || part.Result == nil || part.Result.Content != "tool ok" {
		t.Fatalf("completed part = %#v", finalSession.Messages[1].Parts)
	}
}

func TestRunExecutesMultipleToolIntentsFromOneModelResponse(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tools", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}, {ID: "intent-2", ToolName: "file-reader", Arguments: map[string]any{"path": "CHANGELOG.md"}}}},
		{ID: "m2", Content: "final"},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tools"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 2 || len(fakes.tool.normalizedIntents) != 2 {
		t.Fatalf("tool flow execute=%d intents=%#v", fakes.tool.executeCount, fakes.tool.normalizedIntents)
	}
	session := fakes.storage.lastSession()
	if got := completedToolPartCount(session.Messages[1]); got != 2 {
		t.Fatalf("completed tool part count = %d messages=%#v", got, session.Messages)
	}
}

func TestRunKeepsOneToolPartPerCallWhenCallIDsRepeat(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tools", ToolIntents: []types.ToolIntent{
			{ID: "dup", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}},
			{ID: "dup", ToolName: "file-reader", Arguments: map[string]any{"path": "CHANGELOG.md"}},
		}},
		{ID: "m2", Content: "final"},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tools"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 2 || len(fakes.tool.normalizedIntents) != 2 {
		t.Fatalf("tool flow execute=%d intents=%#v", fakes.tool.executeCount, fakes.tool.normalizedIntents)
	}
	session := fakes.storage.lastSession()
	parts := toolPartsByCallID(session.Messages[1], "dup")
	if len(parts) != 2 {
		t.Fatalf("duplicate call id must keep one part per call: %#v", session.Messages[1].Parts)
	}
	for _, part := range parts {
		if part.State != "completed" || part.Result == nil || part.Result.Content != "tool ok" {
			t.Fatalf("tool part = %#v", part)
		}
	}
	if parts[0].ID == parts[1].ID || parts[0].ID == "" {
		t.Fatalf("tool parts must carry distinct internal identities: %#v", parts)
	}
	second := fakes.provider.lastRequest()
	var assistant *types.PromptMessage
	for index := range second.Messages {
		if second.Messages[index].Role == "assistant" && len(second.Messages[index].Parts) > 0 {
			assistant = &second.Messages[index]
			break
		}
	}
	if assistant == nil {
		t.Fatalf("second request has no assistant tool message: %#v", second.Messages)
	}
	promptToolParts := 0
	for _, part := range assistant.Parts {
		if part.Type != "tool" {
			continue
		}
		promptToolParts++
		if part.Result == nil {
			t.Fatalf("assistant tool part missing result: %#v", part)
		}
	}
	if promptToolParts != 2 {
		t.Fatalf("assistant tool parts = %#v", assistant.Parts)
	}
}

func TestRunWrapsMalformedToolIntentAsFailureAndContinues(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tools", ToolIntents: []types.ToolIntent{{ID: "intent-bad", ToolName: "file-reader", ArgumentError: "failed to parse tool arguments"}, {ID: "intent-good", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final"},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tools"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 1 || len(fakes.tool.normalizedIntents) != 1 {
		t.Fatalf("tool flow execute=%d intents=%#v", fakes.tool.executeCount, fakes.tool.normalizedIntents)
	}
	session := fakes.storage.lastSession()
	bad := toolPartByCallID(session.Messages[1], "intent-bad")
	if bad == nil || bad.State != "error" || bad.Result == nil || bad.Result.Status != types.ToolStatusFailed || !strings.Contains(bad.Result.Content, "failed to parse tool arguments") {
		t.Fatalf("bad tool part = %#v", bad)
	}
	good := toolPartByCallID(session.Messages[1], "intent-good")
	if good == nil || good.State != "completed" || good.Result == nil || good.Result.Status != types.ToolStatusSuccess {
		t.Fatalf("good tool part = %#v", good)
	}
}

func TestRunPublishesAssistantMessageUpdateWhenEachToolFinishes(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tools", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "slow.md"}}, {ID: "intent-2", ToolName: "file-reader", Arguments: map[string]any{"path": "fast.md"}}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.executeDelays = map[string]time.Duration{"intent-1": 180 * time.Millisecond, "intent-2": 20 * time.Millisecond}
	fakes.storage.toolParallelLimitSet = true
	fakes.storage.toolParallelLimit = types.ToolParallelLimitConfig{MaxParallelTools: 2}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tools"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type != "assistant_message_update" {
				continue
			}
			payload, ok := event.Payload.(types.RunAssistantMessageUpdate)
			if !ok {
				t.Fatalf("assistant update payload = %#v", event.Payload)
			}
			fast := toolPartByCallID(payload.Message, "intent-2")
			slow := toolPartByCallID(payload.Message, "intent-1")
			if fast != nil && fast.State == "completed" && fast.Result != nil {
				if slow != nil && slow.State == "completed" && slow.Result != nil {
					t.Fatalf("fast tool update was only visible after slow tool completed: %#v", payload.Message.Parts)
				}
				final := waitRun(t, system, state.ID)
				if final.Status != types.RunStatusCompleted {
					t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
				}
				return
			}
		case <-deadline:
			t.Fatalf("did not receive fast tool assistant update before timeout")
		}
	}
}

func TestRunDoesNotPublishEmptyWaitingAssistantAfterToolResults(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.streamResponses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final"},
	}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Message: "use tool", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	toolCompleted := false
	emptyWaitingAfterTool := false
	deadline := time.After(100 * time.Millisecond)
	for {
		select {
		case event := <-events:
			if event.Type != "assistant_message_update" {
				continue
			}
			payload, ok := event.Payload.(types.RunAssistantMessageUpdate)
			if !ok {
				t.Fatalf("assistant update payload = %#v", event.Payload)
			}
			part := toolPartByCallID(payload.Message, "intent-1")
			if part != nil && part.State == "completed" && part.Result != nil {
				toolCompleted = true
				continue
			}
			if toolCompleted && payload.Status == types.RunStatusRunning && payload.Message.Type == "assistant" && strings.TrimSpace(payload.Message.Content) == "" && len(payload.Message.Parts) == 0 {
				emptyWaitingAfterTool = true
			}
		case <-deadline:
			if !toolCompleted {
				t.Fatalf("did not receive completed tool assistant update")
			}
			if emptyWaitingAfterTool {
				t.Fatalf("received empty assistant waiting update after tool result")
			}
			return
		}
	}
}

func TestRunPersistsReasoningWhenToolIntentHasNoVisibleAssistantText(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "", Reasoning: "先判断该调用哪个工具", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final"},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) < 2 {
		t.Fatalf("messages = %#v", session.Messages)
	}
	part := reasoningPartByType(session.Messages[1])
	if part == nil || part.Text != "先判断该调用哪个工具" {
		t.Fatalf("reasoning part = %#v", session.Messages[1].Parts)
	}
	if session.Messages[len(session.Messages)-1].Content != "final" {
		t.Fatalf("final assistant content = %#v", session.Messages)
	}
}

func TestRunExecutesToolBatchWithParallelLimit(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tools", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}, {ID: "intent-2", ToolName: "file-reader", Arguments: map[string]any{"path": "CHANGELOG.md"}}, {ID: "intent-3", ToolName: "file-reader", Arguments: map[string]any{"path": "LICENSE"}}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.executeDelay = 80 * time.Millisecond
	fakes.storage.toolParallelLimitSet = true
	fakes.storage.toolParallelLimit = types.ToolParallelLimitConfig{MaxParallelTools: 2}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tools"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 3 || fakes.tool.maxActiveExecutions != 2 {
		t.Fatalf("tool execution count=%d maxActive=%d", fakes.tool.executeCount, fakes.tool.maxActiveExecutions)
	}
}

func TestRunWaitsForMultipleToolConfirmationsThenExecutesBatch(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tools", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}, {ID: "intent-2", ToolName: "file-reader", Arguments: map[string]any{"path": "CHANGELOG.md"}}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.prepareDecisions = map[string]types.PermissionDecision{
		"intent-1": {ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusNeedsConfirmation},
		"intent-2": {ID: "decision-2", ActionID: "intent-2", ToolName: "file-reader", Status: types.PermissionStatusNeedsConfirmation},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tools"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitStatus(t, system, state.ID, types.RunStatusWaitingConfirmation)
	if err := system.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "decision-2", Approved: true}); err != nil {
		t.Fatalf("SubmitToolConfirmation(decision-2) error = %v", err)
	}
	interim, err := system.GetRun(context.Background(), state.ID)
	if err != nil {
		t.Fatalf("GetRun() error = %v", err)
	}
	if interim.Status != types.RunStatusWaitingConfirmation {
		t.Fatalf("interim status = %s", interim.Status)
	}
	interimSession := fakes.storage.lastSession()
	part1 := toolPartByCallID(interimSession.Messages[1], "intent-1")
	part2 := toolPartByCallID(interimSession.Messages[1], "intent-2")
	if part1 == nil || part1.State != "needs_confirmation" || part1.Decision == nil || part1.Decision.Status != types.PermissionStatusNeedsConfirmation {
		t.Fatalf("first pending part = %#v", part1)
	}
	if part2 == nil || part2.State != "approved" || part2.Decision == nil || part2.Decision.Status != types.PermissionStatusAllowed {
		t.Fatalf("second approved part = %#v", part2)
	}
	if err := system.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "decision-1", Approved: true}); err != nil {
		t.Fatalf("SubmitToolConfirmation(decision-1) error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 2 {
		t.Fatalf("executeCount = %d", fakes.tool.executeCount)
	}
	session := fakes.storage.lastSession()
	if got := completedToolPartCount(session.Messages[1]); got != 2 {
		t.Fatalf("completed tool part count = %d messages=%#v", got, session.Messages)
	}
}

// TestSubmitToolConfirmationDoesNotHangWhenRunCancelledConcurrently 覆盖 A2：
// 运行停在「等待确认」时并发触发「取消运行」与「提交确认」，
// 投递方必须拿到回执或明确错误而不得永久阻塞，运行也必须落到终态（取消），
// 不能停在「运行中」或「等待确认」。
func TestSubmitToolConfirmationDoesNotHangWhenRunCancelledConcurrently(t *testing.T) {
	for attempt := 0; attempt < 20; attempt++ {
		fakes := newRuntimeFakes()
		fakes.provider.responses = []types.ModelResponse{
			{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
			{ID: "m2", Content: "final"},
		}
		fakes.tool.prepareDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusNeedsConfirmation}
		fakes.tool.confirmedDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusAllowed}
		// 卡住放行后的工具执行，确保取消先于完成生效，运行必定落到取消终态。
		executeBlock := make(chan struct{})
		fakes.tool.executeBlock = executeBlock
		system := newTestRuntime(t, fakes, Config{})
		state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
		if err != nil {
			t.Fatalf("attempt %d: StartRun() error = %v", attempt, err)
		}
		waitStatus(t, system, state.ID, types.RunStatusWaitingConfirmation)

		start := make(chan struct{})
		submitResult := make(chan error, 1)
		cancelResult := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			submitResult <- system.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "decision-1", Approved: true})
		}()
		go func() {
			defer wg.Done()
			<-start
			cancelResult <- system.CancelRun(context.Background(), state.ID)
		}()
		close(start)

		select {
		case err := <-submitResult:
			// 竞态下允许明确错误；关键是必须返回，不得永久阻塞。
			if err != nil {
				t.Logf("attempt %d: SubmitToolConfirmation returned error: %v", attempt, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("attempt %d: SubmitToolConfirmation blocked forever", attempt)
		}
		select {
		case err := <-cancelResult:
			if err != nil {
				t.Fatalf("attempt %d: CancelRun() error = %v", attempt, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("attempt %d: CancelRun blocked forever", attempt)
		}
		wg.Wait()
		close(executeBlock)

		final := waitRun(t, system, state.ID)
		if final.Status != types.RunStatusCancelled {
			t.Fatalf("attempt %d: final status = %s reason=%s", attempt, final.Status, final.Reason)
		}
	}
}

// TestSubmitToolConfirmationAcceptedBeforeWaitingState 覆盖 B11：
// 客户端在运行真正进入「等待确认」之前，只要决策已随工具部件对外可见就抢先提交，
// 也必须被受理（按台账路由），而不是以「运行未在等待确认」被误拒。
func TestSubmitToolConfirmationAcceptedBeforeWaitingState(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.prepareDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusNeedsConfirmation}
	fakes.tool.confirmedDecision = types.PermissionDecision{ID: "decision-1", ActionID: "intent-1", ToolName: "file-reader", Status: types.PermissionStatusAllowed}

	// 把主脑卡在「等待确认」的落盘处：此刻决策已对外可见，但主脑尚未进入等待窗口。
	saved := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	fakes.storage.onSaveMessages = func(save types.SessionMessageSave) {
		if save.Status != types.RunStatusWaitingConfirmation {
			return
		}
		once.Do(func() {
			close(saved)
			<-release
		})
	}

	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	select {
	case <-saved:
	case <-time.After(3 * time.Second):
		t.Fatal("run never reached the waiting-confirmation save")
	}

	submitResult := make(chan error, 1)
	go func() {
		submitResult <- system.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "decision-1", Approved: true})
	}()
	// 主脑仍被卡在等待窗口之前：提交必须按台账路由并排队，而非立刻以「未在等待」被拒。
	select {
	case err := <-submitResult:
		t.Fatalf("SubmitToolConfirmation() returned before entering wait window: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)

	select {
	case err := <-submitResult:
		if err != nil {
			t.Fatalf("SubmitToolConfirmation() error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SubmitToolConfirmation blocked forever")
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.tool.executeCount != 1 {
		t.Fatalf("executeCount = %d", fakes.tool.executeCount)
	}
}

func TestRunPreservesNonErrorToolResultStates(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final"},
	}
	fakes.tool.executeResult = types.ToolResult{ID: "result-cancelled", ActionID: "intent-1", ToolName: "file-reader", Status: types.ToolStatusCancelled, Error: "cancelled by tool", CreatedAt: time.Now().UTC()}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	part := toolPartByCallID(session.Messages[1], "intent-1")
	if part == nil || part.State != "cancelled" || part.Result == nil || part.Result.Status != types.ToolStatusCancelled {
		t.Fatalf("tool part = %#v", part)
	}
}

func TestRunContinuesWhenToolExecutionReturnsError(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final after tool failure"},
	}
	fakes.tool.executeErr = errors.New("tool process failed")
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	part := toolPartByCallID(session.Messages[1], "intent-1")
	if part == nil || part.State != "error" || part.Result == nil || part.Result.Status != types.ToolStatusFailed || !strings.Contains(part.Result.Error, "tool process failed") {
		t.Fatalf("tool part = %#v", part)
	}
	if got := session.Messages[len(session.Messages)-1].Content; got != "final after tool failure" {
		t.Fatalf("final assistant content = %q", got)
	}
}
