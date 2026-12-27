package agentruntime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

func TestAsyncToolAcceptanceDoesNotWaitForExecutionResult(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need async tool", ToolIntents: []types.ToolIntent{{ID: "intent-async", ToolName: "file-reader", InvocationMode: types.ToolInvocationModeAsync, Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "continued before async result"},
	}
	executeBlock := make(chan struct{})
	fakes.tool.executeBlock = executeBlock
	system := newTestRuntime(t, fakes, Config{})

	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use async tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	fakes.tool.waitExecuteCount(t, 1)
	waitProviderCallCount(t, fakes.provider, 2, 500*time.Millisecond)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if got := fakes.provider.callCount(); got != 2 {
		t.Fatalf("model call count = %d, want 2", got)
	}
	session := fakes.storage.lastSession()
	foundAsyncResult := false
	for _, message := range session.Messages {
		if message.Type == types.MessageTypeAsyncToolResult {
			foundAsyncResult = true
		}
	}
	if foundAsyncResult {
		t.Fatalf("async result was flushed before it was ready: %#v", session.Messages)
	}
	if got := session.Messages[len(session.Messages)-1].Content; got != "continued before async result" {
		t.Fatalf("final assistant content = %q", got)
	}

	close(executeBlock)
	fakes.tool.waitExecuteIdle(t)
}

func TestReadyAsyncToolResultStartsNextModelRound(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.hookLibrary = types.HookPromptLibrary{Presets: []types.HookPromptPreset{{ID: "preset-session", Name: "Preset", Messages: []types.HookPromptMessage{{ID: "h-session", Role: types.HookPromptRoleSystem, Position: types.HookPromptPositionSessionTop, Content: "session preset", Order: 0}}}}}
	fakes.storage.sessions["developer/session-1"] = types.Session{ID: "session-1", RoleID: "developer", Title: "Existing", CreatedAt: now, UpdatedAt: now, LastActive: now, Messages: []types.Message{}}
	fakes.provider.streamEventsBatches = [][]types.ModelStreamEvent{
		{},
		{},
		{{Type: types.ModelStreamEventContentDelta, Content: "second final", CreatedAt: now}},
	}
	fakes.provider.streamResponses = []types.ModelResponse{
		{ID: "m1", Content: "need async tool", ToolIntents: []types.ToolIntent{{ID: "intent-async", ToolName: "file-reader", InvocationMode: types.ToolInvocationModeAsync, Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "first final"},
		{ID: "m3", Content: "second final"},
	}
	executeBlock := make(chan struct{})
	fakes.tool.executeBlock = executeBlock
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	override := types.ModelCoordinate{Kind: types.ModelCoordinateKindProvider, ProviderID: "anthropic-main", ModelID: "claude-sonnet-4"}

	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", SessionID: "session-1", Message: "use async tool", Stream: types.BoolPtr(true), ReasoningEffort: types.ReasoningEffortHigh, ModelOverride: &override, HookPromptMode: types.HookPromptSelectionModePreset, HookPromptPresetID: "preset-session"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	close(executeBlock)
	waitAsyncToolTaskStatus(t, system, types.AsyncToolTaskQuery{RoleID: "developer", SessionID: state.SessionID}, types.AsyncToolTaskStatusCompleted)
	waitProviderCallCount(t, fakes.provider, 3, 2*time.Second)
	session := waitStoredSessionLastContent(t, fakes.storage, "second final")
	if !fakes.provider.lastRequest().Stream {
		t.Fatalf("async continuation did not keep stream request")
	}
	lastRequest := fakes.provider.lastRequest()
	if lastRequest.ReasoningEffort != types.ReasoningEffortHigh || lastRequest.Coordinate.ProviderID != "anthropic-main" || lastRequest.Coordinate.ModelID != "claude-sonnet-4" {
		t.Fatalf("async continuation request = %#v", lastRequest)
	}
	if !strings.Contains(strings.Join(promptMessageContents(lastRequest.Messages), "|"), "session preset") {
		t.Fatalf("async continuation prompt messages = %#v", promptMessageContents(lastRequest.Messages))
	}
	waitStreamDeltaContent(t, events, "second final")
	foundAsyncResult := false
	for _, message := range session.Messages {
		if message.Type == types.MessageTypeAsyncToolResult && message.ToolName == "file-reader" && strings.Contains(message.Content, "tool ok") {
			foundAsyncResult = true
		}
	}
	if !foundAsyncResult {
		t.Fatalf("ready async result was not flushed into session messages: %#v", session.Messages)
	}
}

func TestAsyncToolResultFlushesAfterActiveModelOutput(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need async tool", ToolIntents: []types.ToolIntent{{ID: "intent-async", ToolName: "file-reader", InvocationMode: types.ToolInvocationModeAsync, Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "first final"},
		{ID: "m3", Content: "after async result"},
	}
	executeBlock := make(chan struct{})
	modelBlock := make(chan struct{})
	fakes.tool.executeBlock = executeBlock
	fakes.provider.callBlocks = []chan struct{}{nil, modelBlock}
	system := newTestRuntime(t, fakes, Config{})

	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use async tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	fakes.tool.waitExecuteCount(t, 1)
	waitProviderCallCount(t, fakes.provider, 2, 2*time.Second)
	close(executeBlock)
	waitAsyncToolTaskStatus(t, system, types.AsyncToolTaskQuery{RoleID: "developer", SessionID: state.SessionID}, types.AsyncToolTaskStatusSucceeded)
	close(modelBlock)
	waitProviderCallCount(t, fakes.provider, 3, 2*time.Second)
	session := waitStoredSessionLastContent(t, fakes.storage, "after async result")

	foundAsyncResult := false
	var firstFinal types.Message
	var asyncResult types.Message
	var finalReply types.Message
	for _, message := range session.Messages {
		if message.Type == types.MessageTypeAsyncToolResult && strings.Contains(message.Content, "tool ok") {
			foundAsyncResult = true
			asyncResult = message
		}
		if message.Type == "assistant" && message.Content == "first final" {
			firstFinal = message
		}
		if message.Type == "assistant" && message.Content == "after async result" {
			finalReply = message
		}
	}
	if !foundAsyncResult {
		t.Fatalf("async result was not flushed after active model output: %#v", session.Messages)
	}
	if strings.TrimSpace(firstFinal.ID) == "" {
		t.Fatalf("assistant output before async result was overwritten: %#v", session.Messages)
	}
	if finalReply.ParentMessageID != asyncResult.ID {
		t.Fatalf("final reply parent = %q, want async result %q; messages = %#v", finalReply.ParentMessageID, asyncResult.ID, session.Messages)
	}
}

func TestAsyncResultReadyDuringConfirmationWaitDoesNotAbandonToolBatch(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need async tool", ToolIntents: []types.ToolIntent{{ID: "intent-async", ToolName: "file-reader", InvocationMode: types.ToolInvocationModeAsync, Arguments: map[string]any{"path": "async.md"}}}},
		{ID: "m2", Content: "need confirm and ready", ToolIntents: []types.ToolIntent{
			{ID: "intent-confirm", ToolName: "file-reader", Arguments: map[string]any{"path": "confirm.md"}},
			{ID: "intent-ready", ToolName: "file-reader", Arguments: map[string]any{"path": "ready.md"}},
		}},
		{ID: "m3", Content: "final after batch"},
	}
	fakes.tool.prepareDecisions = map[string]types.PermissionDecision{
		"intent-confirm": {ID: "decision-confirm", ActionID: "intent-confirm", ToolName: "file-reader", Status: types.PermissionStatusNeedsConfirmation},
		"intent-ready":   {ID: "decision-ready", ActionID: "intent-ready", ToolName: "file-reader", Status: types.PermissionStatusAllowed},
	}
	fakes.tool.confirmedDecision = types.PermissionDecision{ID: "decision-confirm", ActionID: "intent-confirm", ToolName: "file-reader", Status: types.PermissionStatusAllowed}
	executeBlock := make(chan struct{})
	fakes.tool.executeBlock = executeBlock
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
	waitStatus(t, system, state.ID, types.RunStatusWaitingConfirmation)
	// 放开异步任务，使其恰好在确认等待期间就绪。
	close(executeBlock)
	waitAsyncResultFlushEvent(t, events)
	if err := system.SubmitToolConfirmation(context.Background(), types.ToolConfirmation{DecisionID: "decision-confirm", Approved: true}); err != nil {
		t.Fatalf("SubmitToolConfirmation() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	if asyncResultMessage(session).ID == "" {
		t.Fatalf("async result was not flushed into session: %#v", session.Messages)
	}
	// 同批次里「需确认」与「就绪」的工具都必须落定，不得留下无结果的悬空部件。
	for _, callID := range []string{"intent-confirm", "intent-ready"} {
		part := toolPartByCallIDInSession(session, callID)
		if part == nil || part.State != "completed" || part.Result == nil {
			t.Fatalf("tool part %s = %#v; messages = %#v", callID, part, session.Messages)
		}
	}
	asyncResult := asyncResultMessage(session)
	finalReply := lastAssistantMessage(session)
	if finalReply.Content != "final after batch" {
		t.Fatalf("final content = %q", finalReply.Content)
	}
	if finalReply.ParentMessageID != asyncResult.ID {
		t.Fatalf("final reply parent = %q, want async result %q; messages = %#v", finalReply.ParentMessageID, asyncResult.ID, session.Messages)
	}
}

func TestRuntimeMessageToPromptTranslatesAsyncToolResultAsToolResult(t *testing.T) {
	system, ok := newTestRuntime(t, newRuntimeFakes(), Config{}).(*system)
	if !ok {
		t.Fatalf("runtime system has unexpected type")
	}
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	prompt, err := system.runtimeMessageToPrompt(context.Background(), types.Message{ID: "m1", Type: types.MessageTypeAsyncToolResult, ToolName: "file-reader", Content: "以下是异步任务 async-1 的执行结果", CreatedAt: now, UpdatedAt: now}, 0, nil)
	if err != nil {
		t.Fatalf("runtimeMessageToPrompt() error = %v", err)
	}
	if prompt.Role != "user" || !strings.Contains(prompt.Content, "Tool file-reader returned:") || !strings.Contains(prompt.Content, "异步任务 async-1") {
		t.Fatalf("prompt = %#v", prompt)
	}
}

// TestRuntimeMessageToPromptRoutesToolImagesToToolChannel 钉住工具产物图分流：
// 助手消息的附件进入 ToolImages（跟随工具结果），用户消息附件仍走普通 Images。
func TestRuntimeMessageToPromptRoutesToolImagesToToolChannel(t *testing.T) {
	fakes := newRuntimeFakes()
	system, ok := newTestRuntime(t, fakes, Config{}).(*system)
	if !ok {
		t.Fatalf("runtime system has unexpected type")
	}
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	attachment := types.MessageAttachment{ID: "att-9", Kind: "image", Name: "生成图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/att-9/image.png", CallID: "call-1"}
	fakes.storage.images[attachment.Path] = "data:image/png;base64,iVBORw0KGgo="
	assistantPrompt, err := system.runtimeMessageToPrompt(context.Background(), types.Message{
		ID: "a1", Type: "assistant", Content: "画好了",
		Parts:       []types.MessagePart{{Type: "tool", CallID: "call-1", ToolName: "ai-image", Result: &types.ToolPartResult{Status: types.ToolStatusSuccess, Content: "ok"}}},
		Attachments: []types.MessageAttachment{attachment},
		CreatedAt:   now, UpdatedAt: now,
	}, 0, nil)
	if err != nil {
		t.Fatalf("runtimeMessageToPrompt(assistant) error = %v", err)
	}
	if len(assistantPrompt.Images) != 0 {
		t.Fatalf("assistant prompt must not carry plain images: %#v", assistantPrompt.Images)
	}
	if len(assistantPrompt.ToolImages) != 1 || assistantPrompt.ToolImages[0].CallID != "call-1" || assistantPrompt.ToolImages[0].AttachmentID != "att-9" {
		t.Fatalf("assistant tool images = %#v", assistantPrompt.ToolImages)
	}
	userAttachment := types.MessageAttachment{ID: "att-10", Kind: "image", Name: "素材", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/att-10/image.png"}
	fakes.storage.images[userAttachment.Path] = "data:image/png;base64,iVBORw0KGgo="
	userPrompt, err := system.runtimeMessageToPrompt(context.Background(), types.Message{
		ID: "u1", Type: "user", Content: "看这个",
		Attachments: []types.MessageAttachment{userAttachment},
		CreatedAt:   now, UpdatedAt: now,
	}, 1, nil)
	if err != nil {
		t.Fatalf("runtimeMessageToPrompt(user) error = %v", err)
	}
	if len(userPrompt.Images) != 1 || len(userPrompt.ToolImages) != 0 {
		t.Fatalf("user prompt images = %#v toolImages = %#v", userPrompt.Images, userPrompt.ToolImages)
	}
}

// TestRuntimeMessageToPromptFailsUnpairedToolImage 钉住配对失败快速暴露：
// 工具产物图配不到工具调用时明确失败，不静默丢弃。
func TestRuntimeMessageToPromptFailsUnpairedToolImage(t *testing.T) {
	fakes := newRuntimeFakes()
	system, ok := newTestRuntime(t, fakes, Config{}).(*system)
	if !ok {
		t.Fatalf("runtime system has unexpected type")
	}
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	attachment := types.MessageAttachment{ID: "att-9", Kind: "image", Name: "生成图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/att-9/image.png", CallID: "call-missing"}
	fakes.storage.images[attachment.Path] = "data:image/png;base64,iVBORw0KGgo="
	_, err := system.runtimeMessageToPrompt(context.Background(), types.Message{
		ID: "a1", Type: "assistant", Content: "画好了",
		Parts:       []types.MessagePart{{Type: "tool", CallID: "call-1", ToolName: "ai-image", Result: &types.ToolPartResult{Status: types.ToolStatusSuccess, Content: "ok"}}},
		Attachments: []types.MessageAttachment{attachment},
		CreatedAt:   now, UpdatedAt: now,
	}, 0, nil)
	if err == nil {
		t.Fatal("unpaired tool image must fail")
	}
}

// TestConversationImagePlanAppliesBothBudgets 钉住图片预算叠加逻辑：
// 历史预算决定保留张数（超出占位并注明 ID），原图预算决定保留者中
// 最近的若干张用原图，其余用小副本。
func TestConversationImagePlanAppliesBothBudgets(t *testing.T) {
	fakes := newRuntimeFakes()
	system, ok := newTestRuntime(t, fakes, Config{}).(*system)
	if !ok {
		t.Fatalf("runtime system has unexpected type")
	}
	fakes.storage.conversationImage = types.ConversationImageConfig{MultiVersionEnabled: true, OriginalBudgetEnabled: true, OriginalBudgetCount: 2, HistoryBudgetEnabled: true, HistoryBudgetCount: 3}
	messages := []types.Message{}
	for index := 0; index < 5; index++ {
		id := "att-" + string(rune('a'+index))
		messages = append(messages, types.Message{ID: "m" + id, Type: "user", Attachments: []types.MessageAttachment{{ID: id, Kind: "image", Name: "图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/" + id + "/image.png", PreviewPath: "sessions/roles/developer/session-1/attachments/" + id + "/preview.jpg"}}})
	}
	plan, err := system.buildConversationImagePlan(context.Background(), messages)
	if err != nil {
		t.Fatalf("buildConversationImagePlan() error = %v", err)
	}
	if decision := plan.decisionFor(0, 0); decision.Placeholder != "此图片超出此会话的图片预算上限，图片 ID：att-a" || decision.UsePreview {
		t.Fatalf("oldest image decision = %#v", decision)
	}
	if decision := plan.decisionFor(1, 0); decision.Placeholder != "此图片超出此会话的图片预算上限，图片 ID：att-b" || decision.UsePreview {
		t.Fatalf("second oldest image decision = %#v", decision)
	}
	if decision := plan.decisionFor(2, 0); decision.Placeholder != "" || !decision.UsePreview {
		t.Fatalf("third image is kept but outside original budget, decision = %#v", decision)
	}
	if decision := plan.decisionFor(3, 0); decision.Placeholder != "" || decision.UsePreview {
		t.Fatalf("fourth image is within original budget, decision = %#v", decision)
	}
	if decision := plan.decisionFor(4, 0); decision.Placeholder != "" || decision.UsePreview {
		t.Fatalf("newest image must be sent as original, decision = %#v", decision)
	}
}

// TestConversationImagePlanDisabledSwitches 钉住开关语义：
// 多版本存图关闭时全部原图、预算不生效；预算单项关闭时对应限制不生效。
func TestConversationImagePlanDisabledSwitches(t *testing.T) {
	fakes := newRuntimeFakes()
	system, ok := newTestRuntime(t, fakes, Config{}).(*system)
	if !ok {
		t.Fatalf("runtime system has unexpected type")
	}
	messages := []types.Message{}
	for index := 0; index < 8; index++ {
		id := "att-" + string(rune('a'+index))
		messages = append(messages, types.Message{ID: "m" + id, Type: "user", Attachments: []types.MessageAttachment{{ID: id, Kind: "image", Name: "图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/" + id + "/image.png", PreviewPath: "sessions/roles/developer/session-1/attachments/" + id + "/preview.jpg"}}})
	}

	fakes.storage.conversationImage = types.ConversationImageConfig{MultiVersionEnabled: false}
	plan, err := system.buildConversationImagePlan(context.Background(), messages)
	if err != nil {
		t.Fatalf("buildConversationImagePlan() error = %v", err)
	}
	for index := 0; index < len(messages); index++ {
		if decision := plan.decisionFor(index, 0); decision.Placeholder != "" || decision.UsePreview {
			t.Fatalf("multi-version disabled must send originals, index %d decision = %#v", index, decision)
		}
	}

	fakes.storage.conversationImage = types.ConversationImageConfig{MultiVersionEnabled: true, OriginalBudgetEnabled: false, OriginalBudgetCount: 2, HistoryBudgetEnabled: true, HistoryBudgetCount: 6}
	plan, err = system.buildConversationImagePlan(context.Background(), messages)
	if err != nil {
		t.Fatalf("buildConversationImagePlan() error = %v", err)
	}
	if decision := plan.decisionFor(0, 0); decision.Placeholder == "" {
		t.Fatalf("history budget must still apply when original budget disabled, decision = %#v", decision)
	}
	if decision := plan.decisionFor(7, 0); !decision.UsePreview {
		t.Fatalf("original budget disabled must send previews, decision = %#v", decision)
	}
}

// TestConversationImagePlanCoversToolImages 钉住预算覆盖范围：
// 工具产物图与用户图片统一计数，超出预算的工具图同样以占位替代。
func TestConversationImagePlanCoversToolImages(t *testing.T) {
	fakes := newRuntimeFakes()
	system, ok := newTestRuntime(t, fakes, Config{}).(*system)
	if !ok {
		t.Fatalf("runtime system has unexpected type")
	}
	fakes.storage.conversationImage = types.ConversationImageConfig{MultiVersionEnabled: true, OriginalBudgetEnabled: false, OriginalBudgetCount: 2, HistoryBudgetEnabled: true, HistoryBudgetCount: 2}
	attachment := func(id string) types.MessageAttachment {
		return types.MessageAttachment{ID: id, Kind: "image", Name: "图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/" + id + "/image.png", PreviewPath: "sessions/roles/developer/session-1/attachments/" + id + "/preview.jpg"}
	}
	messages := []types.Message{
		{ID: "u1", Type: "user", Attachments: []types.MessageAttachment{attachment("att-old")}},
		{ID: "a1", Type: "assistant", Content: "画好了", Parts: []types.MessagePart{{Type: "tool", CallID: "call-1", ToolName: "ai-image", Result: &types.ToolPartResult{Status: types.ToolStatusSuccess, Content: "ok"}}}, Attachments: []types.MessageAttachment{{ID: "att-tool", Kind: "image", Name: "生成图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/att-tool/image.png", PreviewPath: "sessions/roles/developer/session-1/attachments/att-tool/preview.jpg", CallID: "call-1"}}},
		{ID: "u2", Type: "user", Attachments: []types.MessageAttachment{attachment("att-new")}},
	}
	plan, err := system.buildConversationImagePlan(context.Background(), messages)
	if err != nil {
		t.Fatalf("buildConversationImagePlan() error = %v", err)
	}
	if decision := plan.decisionFor(0, 0); decision.Placeholder != "此图片超出此会话的图片预算上限，图片 ID：att-old" {
		t.Fatalf("old user image decision = %#v", decision)
	}
	if decision := plan.decisionFor(1, 0); decision.Placeholder != "" || !decision.UsePreview {
		t.Fatalf("tool image within budget must be sent as preview, decision = %#v", decision)
	}
	if decision := plan.decisionFor(2, 0); decision.Placeholder != "" || !decision.UsePreview {
		t.Fatalf("newest user image decision = %#v", decision)
	}
}

// TestModelMessagesApplyConversationImageBudget 钉住端到端组装：
// 超预算图片在提示词消息上只留占位文字，不发图片本体。
func TestModelMessagesApplyConversationImageBudget(t *testing.T) {
	fakes := newRuntimeFakes()
	system, ok := newTestRuntime(t, fakes, Config{}).(*system)
	if !ok {
		t.Fatalf("runtime system has unexpected type")
	}
	fakes.storage.conversationImage = types.ConversationImageConfig{MultiVersionEnabled: true, OriginalBudgetEnabled: false, OriginalBudgetCount: 1, HistoryBudgetEnabled: true, HistoryBudgetCount: 1}
	oldAttachment := types.MessageAttachment{ID: "att-old", Kind: "image", Name: "旧图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/att-old/image.png", PreviewPath: "sessions/roles/developer/session-1/attachments/att-old/preview.jpg"}
	newAttachment := types.MessageAttachment{ID: "att-new", Kind: "image", Name: "新图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/att-new/image.png", PreviewPath: "sessions/roles/developer/session-1/attachments/att-new/preview.jpg"}
	fakes.storage.images[oldAttachment.PreviewPath] = "data:image/jpeg;base64,b2xk"
	fakes.storage.images[newAttachment.PreviewPath] = "data:image/jpeg;base64,bmV3"
	record := &runRecord{runID: "run-1"}
	roleContext := types.RoleContext{Messages: []types.Message{
		{ID: "u1", Type: "user", Content: "旧图", Attachments: []types.MessageAttachment{oldAttachment}},
		{ID: "u2", Type: "user", Content: "新图", Attachments: []types.MessageAttachment{newAttachment}},
	}}
	messages, err := system.modelMessages(context.Background(), record, roleContext)
	if err != nil {
		t.Fatalf("modelMessages() error = %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %#v", messages)
	}
	if len(messages[0].Images) != 1 || messages[0].Images[0].Placeholder != "此图片超出此会话的图片预算上限，图片 ID：att-old" || messages[0].Images[0].DataURL != "" {
		t.Fatalf("old image prompt = %#v", messages[0].Images)
	}
	if len(messages[1].Images) != 1 || messages[1].Images[0].Placeholder != "" || messages[1].Images[0].DataURL != "data:image/jpeg;base64,bmV3" {
		t.Fatalf("new image prompt = %#v", messages[1].Images)
	}
}

func TestListAsyncToolTasksDoesNotRecoverLiveTaskAsFailed(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need async tool", ToolIntents: []types.ToolIntent{{ID: "intent-async", ToolName: "file-reader", InvocationMode: types.ToolInvocationModeAsync, Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final after async tool"},
	}
	fakes.tool.executeDelay = 200 * time.Millisecond
	system := newTestRuntime(t, fakes, Config{})

	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use async tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	fakes.tool.waitExecuteCount(t, 1)
	tasks, err := system.ListAsyncToolTasks(context.Background(), types.AsyncToolTaskQuery{RoleID: "developer", SessionID: state.SessionID})
	if err != nil {
		t.Fatalf("ListAsyncToolTasks() error = %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %#v", tasks)
	}
	if tasks[0].Status == types.AsyncToolTaskStatusFailed || !tasks[0].FinishedAt.IsZero() {
		t.Fatalf("live task was recovered as failed: %#v", tasks[0])
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
}

// TestListAsyncToolTasksDoesNotMutateSession 钉住约束 9：读取只读快照。
// 列表查询遇到已就绪的异步任务，不得回灌消息、不得落盘。
func TestListAsyncToolTasksDoesNotMutateSession(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:         "session-1",
		RoleID:     "developer",
		Title:      "Existing",
		Status:     string(types.RunStatusCompleted),
		CreatedAt:  now,
		UpdatedAt:  now,
		LastActive: now,
		Messages:   []types.Message{{ID: "u1", Type: "user", Content: "before", BranchID: defaultRuntimeBranchID, CreatedAt: now, UpdatedAt: now}},
		AsyncToolTasks: []types.AsyncToolTask{{
			ID:          "async-1",
			RoleID:      "developer",
			SessionID:   "session-1",
			TaskName:    "file-reader",
			ToolName:    "file-reader",
			Status:      types.AsyncToolTaskStatusSucceeded,
			SubmittedAt: now,
			FinishedAt:  now,
			Result:      &types.ToolResult{ID: "result-1", ToolName: "file-reader", Status: types.ToolStatusSuccess, Content: "ready", CreatedAt: now},
		}},
	}
	runtime := newTestRuntime(t, fakes, Config{}).(*system)
	// 启动恢复已处理落盘任务；这里再放一条运行期就绪任务，验证列表只读。
	runtime.upsertRuntimeAsyncToolTask(types.AsyncToolTask{ID: "async-live", RoleID: "developer", SessionID: "session-1", ToolName: "file-reader", Status: types.AsyncToolTaskStatusSucceeded, Result: &types.ToolResult{ID: "result-live", ToolName: "file-reader", Status: types.ToolStatusSuccess, Content: "ready", CreatedAt: now}})
	beforeCount := fakes.storage.messageSaveCount
	beforeMessages := len(fakes.storage.sessions["developer/session-1"].Messages)
	tasks, err := runtime.ListAsyncToolTasks(context.Background(), types.AsyncToolTaskQuery{RoleID: "developer", SessionID: "session-1"})
	if err != nil {
		t.Fatalf("ListAsyncToolTasks() error = %v", err)
	}
	found := false
	for _, task := range tasks {
		if task.ID == "async-live" {
			found = true
		}
	}
	if !found {
		t.Fatalf("runtime task not listed: %#v", tasks)
	}
	if fakes.storage.messageSaveCount != beforeCount {
		t.Fatalf("list wrote to storage: before=%d after=%d", beforeCount, fakes.storage.messageSaveCount)
	}
	if after := len(fakes.storage.sessions["developer/session-1"].Messages); after != beforeMessages {
		t.Fatalf("list mutated session messages: before=%d after=%d", beforeMessages, after)
	}
}

// TestAsyncToolExecutionGoroutineDoesNotWriteSession 钉住约束 1/2/7：
// 后台执行协程只做真实执行与运行期登记，绝不落盘会话；落盘由所属运行完成。
func TestAsyncToolExecutionGoroutineDoesNotWriteSession(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{ID: "session-1", RoleID: "developer", Title: "Existing", Status: string(types.RunStatusRunning), CreatedAt: now, UpdatedAt: now, LastActive: now, Messages: []types.Message{}}
	system := newTestRuntime(t, fakes, Config{}).(*system)
	task := types.AsyncToolTask{ID: "async-1", RunID: "run-1", RoleID: "developer", SessionID: "session-1", ToolName: "file-reader", Status: types.AsyncToolTaskStatusPending, Plan: types.ToolRunPlan{Action: types.ToolAction{ID: "intent-1", ToolName: "file-reader"}}}
	before := fakes.storage.messageSaveCount
	system.executeAsyncToolTask(task)
	if fakes.storage.messageSaveCount != before {
		t.Fatalf("execution goroutine wrote session: before=%d after=%d", before, fakes.storage.messageSaveCount)
	}
	session := fakes.storage.sessions["developer/session-1"]
	if len(session.AsyncToolTasks) != 0 {
		t.Fatalf("execution goroutine persisted task: %#v", session.AsyncToolTasks)
	}
	runtimeTasks := system.runtimeAsyncToolTasks(types.AsyncToolTaskQuery{RoleID: "developer", SessionID: "session-1"})
	if len(runtimeTasks) != 1 || runtimeTasks[0].Status != types.AsyncToolTaskStatusSucceeded {
		t.Fatalf("runtime task was not registered: %#v", runtimeTasks)
	}
}

// TestCancelRunPublishesSingleTerminalEvent 钉住约束 5：
// 停止接口只发信号，终态通知由运行自己发一次，不重复。
func TestCancelRunPublishesSingleTerminalEvent(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.block = make(chan struct{})
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	// 模型调用被阻塞，运行保持进行中；停止信号应让运行自己收尾。
	if err := system.CancelRun(context.Background(), state.ID); err != nil {
		t.Fatalf("CancelRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCancelled {
		t.Fatalf("status = %s", final.Status)
	}
	close(fakes.provider.block)
	// 排空订阅：终态事件必须恰好一次。
	cancelledEvents := 0
	deadline := time.After(200 * time.Millisecond)
	for {
		select {
		case event := <-events:
			if event.RunID == state.ID && event.Type == "run_cancelled" {
				cancelledEvents++
			}
		case <-deadline:
			if cancelledEvents != 1 {
				t.Fatalf("run_cancelled events = %d, want 1", cancelledEvents)
			}
			return
		}
	}
}

func TestNewSystemRecoversReadyAsyncToolTaskIntoSession(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:         "session-1",
		RoleID:     "developer",
		Title:      "Existing",
		Status:     string(types.RunStatusCompleted),
		CreatedAt:  now,
		UpdatedAt:  now,
		LastActive: now,
		Messages:   []types.Message{{ID: "u1", Type: "user", Content: "before", BranchID: defaultRuntimeBranchID, CreatedAt: now, UpdatedAt: now}},
		AsyncToolTasks: []types.AsyncToolTask{{
			ID:          "async-1",
			RoleID:      "developer",
			SessionID:   "session-1",
			TaskName:    "file-reader",
			ToolName:    "file-reader",
			Status:      types.AsyncToolTaskStatusSucceeded,
			SubmittedAt: now,
			FinishedAt:  now,
			Result:      &types.ToolResult{ID: "result-1", ToolName: "file-reader", Status: types.ToolStatusSuccess, Content: "recovered result", CreatedAt: now},
		}},
	}

	_ = newTestRuntime(t, fakes, Config{})
	session := fakes.storage.sessions["developer/session-1"]
	if len(session.Messages) != 2 || session.Messages[1].Type != types.MessageTypeAsyncToolResult || !strings.Contains(session.Messages[1].Content, `<eucli-box-async-tool-result task-id="async-1"`) || !strings.Contains(session.Messages[1].Content, "recovered result") {
		t.Fatalf("recovered messages = %#v", session.Messages)
	}
	if len(session.AsyncToolTasks) != 1 || session.AsyncToolTasks[0].Status != types.AsyncToolTaskStatusCompleted || session.AsyncToolTasks[0].CompletedAt.IsZero() {
		t.Fatalf("recovered task = %#v", session.AsyncToolTasks)
	}
}

func TestNewSystemMarksLostRunningAsyncToolTaskFailedAndBackfills(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID:         "session-1",
		RoleID:     "developer",
		Title:      "Existing",
		Status:     string(types.RunStatusRunning),
		CreatedAt:  now,
		UpdatedAt:  now,
		LastActive: now,
		Messages:   []types.Message{{ID: "u1", Type: "user", Content: "before", BranchID: defaultRuntimeBranchID, CreatedAt: now, UpdatedAt: now}},
		AsyncToolTasks: []types.AsyncToolTask{{
			ID:          "async-1",
			RoleID:      "developer",
			SessionID:   "session-1",
			TaskName:    "file-reader",
			ToolName:    "file-reader",
			Status:      types.AsyncToolTaskStatusRunning,
			SubmittedAt: now,
			StartedAt:   now,
		}},
	}

	_ = newTestRuntime(t, fakes, Config{})
	session := fakes.storage.sessions["developer/session-1"]
	if len(session.Messages) != 2 || session.Messages[1].Type != types.MessageTypeAsyncToolResult || !strings.Contains(session.Messages[1].Content, `status="failed"`) || !strings.Contains(session.Messages[1].Content, "background task process ended") {
		t.Fatalf("recovered messages = %#v", session.Messages)
	}
	if len(session.AsyncToolTasks) != 1 || session.AsyncToolTasks[0].Status != types.AsyncToolTaskStatusCompleted || session.AsyncToolTasks[0].Result == nil || session.AsyncToolTasks[0].Result.Status != types.ToolStatusFailed {
		t.Fatalf("recovered task = %#v", session.AsyncToolTasks)
	}
}

func TestRunCancellationDuringToolExecutionDoesNotRecordToolFailure(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "should not continue after cancellation"},
	}
	fakes.tool.executeDelay = time.Second
	fakes.tool.executeCancelResult = types.ToolResult{ID: "result-after-cancel", Status: types.ToolStatusFailed, Error: "tool observed cancellation", CreatedAt: time.Now().UTC()}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	fakes.tool.waitExecuteCount(t, 1)
	if err := system.CancelRun(context.Background(), state.ID); err != nil {
		t.Fatalf("CancelRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCancelled {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := waitStoredSessionStatus(t, fakes.storage, types.RunStatusCancelled)
	part := toolPartByCallID(session.Messages[1], "intent-1")
	if part == nil {
		t.Fatalf("tool part was not recorded: %#v", session.Messages)
	}
	if part.State != "cancelled" || part.Result == nil || part.Result.Status != types.ToolStatusCancelled {
		t.Fatalf("cancelled run did not settle tool part: %#v", part)
	}
	if part.Result.Status == types.ToolStatusFailed || part.State == "error" {
		t.Fatalf("cancelled run recorded tool failure: %#v", part)
	}
	waitCancelledToolPartUpdate(t, events, state.ID, "intent-1")
	if got := fakes.provider.callCount(); got != 1 {
		t.Fatalf("model call count = %d", got)
	}
}

func waitCancelledToolPartUpdate(t *testing.T, events <-chan types.RunEvent, runID string, callID string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.RunID != runID || event.Type != "assistant_message_update" {
				continue
			}
			payload, ok := event.Payload.(types.RunAssistantMessageUpdate)
			if !ok || payload.Status != types.RunStatusCancelled {
				continue
			}
			part := toolPartByCallID(payload.Message, callID)
			if part != nil && part.State == "cancelled" && part.Result != nil && part.Result.Status == types.ToolStatusCancelled {
				return
			}
		case <-deadline:
			t.Fatalf("cancelled assistant message update did not settle tool part")
		}
	}
}

func TestRunContinuesWhenToolPrepareReturnsError(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final after prepare failure"},
	}
	fakes.tool.prepareErr = errors.New("tool executable missing")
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
	if part == nil || part.State != "error" || part.Result == nil || part.Result.Status != types.ToolStatusFailed || !strings.Contains(part.Result.Error, "tool executable missing") {
		t.Fatalf("tool part = %#v", part)
	}
	if got := session.Messages[len(session.Messages)-1].Content; got != "final after prepare failure" {
		t.Fatalf("final assistant content = %q", got)
	}
}

func toolPartByCallID(message types.Message, callID string) *types.MessagePart {
	for index := range message.Parts {
		if message.Parts[index].Type == "tool" && message.Parts[index].CallID == callID {
			return &message.Parts[index]
		}
	}
	return nil
}

func toolPartsByCallID(message types.Message, callID string) []*types.MessagePart {
	parts := []*types.MessagePart{}
	for index := range message.Parts {
		if message.Parts[index].Type == "tool" && message.Parts[index].CallID == callID {
			parts = append(parts, &message.Parts[index])
		}
	}
	return parts
}

func reasoningPartByType(message types.Message) *types.MessagePart {
	for index := range message.Parts {
		if message.Parts[index].Type == "reasoning" {
			return &message.Parts[index]
		}
	}
	return nil
}

func textPartByType(message types.Message) *types.MessagePart {
	for index := range message.Parts {
		if message.Parts[index].Type == "text" {
			return &message.Parts[index]
		}
	}
	return nil
}

func completedToolPartCount(message types.Message) int {
	count := 0
	for _, part := range message.Parts {
		if part.Type == "tool" && part.State == "completed" && part.Result != nil {
			count++
		}
	}
	return count
}

func toolPartByCallIDInSession(session types.Session, callID string) *types.MessagePart {
	for _, message := range session.Messages {
		if part := toolPartByCallID(message, callID); part != nil {
			return part
		}
	}
	return nil
}

func asyncResultMessage(session types.Session) types.Message {
	for _, message := range session.Messages {
		if message.Type == types.MessageTypeAsyncToolResult {
			return message
		}
	}
	return types.Message{}
}

func userMessageInSession(session types.Session) types.Message {
	for _, message := range session.Messages {
		if message.Type == "user" {
			return message
		}
	}
	return types.Message{}
}

func lastAssistantMessage(session types.Session) types.Message {
	for index := len(session.Messages) - 1; index >= 0; index-- {
		if session.Messages[index].Type == "assistant" {
			return session.Messages[index]
		}
	}
	return types.Message{}
}

func waitAsyncResultFlushEvent(t *testing.T, events <-chan types.RunEvent) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type != "run_message_update" {
				continue
			}
			payload, ok := event.Payload.(types.RunAssistantMessageUpdate)
			if ok && payload.Message.Type == types.MessageTypeAsyncToolResult {
				return
			}
		case <-deadline:
			t.Fatalf("async result flush event was not published")
		}
	}
}

func TestRunContinuesAcrossManyToolRounds(t *testing.T) {
	fakes := newRuntimeFakes()
	const rounds = 10
	for index := 0; index < rounds; index++ {
		intentID := "intent-" + string(rune('a'+index))
		fakes.provider.responses = append(fakes.provider.responses, types.ModelResponse{ID: "m-tool", Content: "need tool", ToolIntents: []types.ToolIntent{{ID: intentID, ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}})
	}
	fakes.provider.responses = append(fakes.provider.responses, types.ModelResponse{ID: "m-final", Content: "final"})
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tools"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}
	if fakes.tool.executeCount != rounds {
		t.Fatalf("executeCount = %d, want %d", fakes.tool.executeCount, rounds)
	}
}

func TestRunFailureStoresAssistantErrorWithoutFailureMessage(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.err = apperrors.WrapWithDetails("model-provider-system", "provider.service_failed", "upstream says no", nil, map[string]any{"body": `{"error":{"message":"upstream says no"}}`})
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusFailed || final.Error == nil || final.Error.Message != "failed to complete model request" || final.Error.Cause == nil || final.Error.Cause.Message != "upstream says no" {
		t.Fatalf("final = %#v", final)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 2 {
		t.Fatalf("messages = %#v", session.Messages)
	}
	if session.Messages[1].Type != "assistant" || session.Messages[1].Error == nil || session.Messages[1].Error.Message != "failed to complete model request" || session.Messages[1].Error.Cause == nil || session.Messages[1].Error.Cause.Message != "upstream says no" {
		t.Fatalf("assistant error = %#v", session.Messages[1])
	}
	for _, message := range session.Messages {
		if message.Type == "failure" {
			t.Fatalf("failure message should not be appended: %#v", session.Messages)
		}
	}
}

func TestRunFailsWhenOwnedInputMessageIsExternallyEdited(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.block = make(chan struct{})
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	if state.InputMessageID == "" {
		t.Fatalf("input message id is empty: %#v", state)
	}
	fakes.storage.updateMessageContent(t, "developer", state.SessionID, state.InputMessageID, "user edited")
	close(fakes.provider.block)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusFailed || !strings.Contains(final.Reason, "message was changed or deleted") {
		t.Fatalf("final = %#v", final)
	}
	session := fakes.storage.lastSession()
	if session.Status != string(types.RunStatusFailed) {
		t.Fatalf("session status after conflict = %q", session.Status)
	}
	if len(session.Messages) != 1 || session.Messages[0].Content != "user edited" {
		t.Fatalf("session messages after conflict = %#v", session.Messages)
	}
	assertNoAssistantUpdateBeforeRunFailed(t, events, state.ID)
}

func TestRunFailsWhenDependencyMessageIsExternallyEdited(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{ID: "session-1", RoleID: "developer", Title: "Existing", Status: string(types.RunStatusCompleted), CreatedAt: now, UpdatedAt: now, LastActive: now, Messages: []types.Message{{ID: "u1", Type: "user", Content: "question", BranchID: "main", CreatedAt: now, UpdatedAt: now}}}
	fakes.provider.block = make(chan struct{})
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u1"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	fakes.storage.updateMessageContent(t, "developer", "session-1", "u1", "edited question")
	close(fakes.provider.block)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusFailed || !strings.Contains(final.Reason, "message was changed or deleted") {
		t.Fatalf("final = %#v", final)
	}
	session := fakes.storage.sessions["developer/session-1"]
	if session.Status != string(types.RunStatusFailed) {
		t.Fatalf("session status after conflict = %q", session.Status)
	}
	if len(session.Messages) != 1 || session.Messages[0].Content != "edited question" {
		t.Fatalf("session messages after conflict = %#v", session.Messages)
	}
	assertNoAssistantUpdateBeforeRunFailed(t, events, state.ID)
}

func TestRunPanicFallsToFailedAndNotifies(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.panicValue = "boom"
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	// 主脑协程在模型调用处崩溃；兜底必须让它按既有失败收口路径落定，绝不留在「运行中」。
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusFailed || !strings.Contains(final.Reason, "panicked") {
		t.Fatalf("final = %#v", final)
	}
	failedEvents := 0
	deadline := time.After(200 * time.Millisecond)
	for {
		select {
		case event := <-events:
			if event.RunID == state.ID && event.Type == "run_failed" {
				failedEvents++
			}
		case <-deadline:
			if failedEvents != 1 {
				t.Fatalf("run_failed events = %d, want 1", failedEvents)
			}
			return
		}
	}
}

// TestRunPanicDuringTerminalWrapUpPublishesSingleConsistentTerminalEvent 钉住 B12：
// 终态收尾途中崩溃（panic）后，顶层兜底重入收口时不得发出第二条矛盾的终态事件；
// 同一条运行最终恰好发一条终态事件，且事件类型与最终落定状态一致。
func TestRunPanicDuringTerminalWrapUpPublishesSingleConsistentTerminalEvent(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "hello"}}
	// 终态收尾的会话落盘处崩溃：此时终态已被认领落定，收尾尚未返回。
	fakes.storage.onSaveMessages = func(save types.SessionMessageSave) {
		if save.Status == types.RunStatusCompleted {
			panic("boom during terminal wrap-up")
		}
	}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s, want completed", final.Status)
	}
	// 排空订阅：终态事件必须恰好一次，且与最终落定状态一致；兜底重入不得补发第二条。
	terminalEvents := []string{}
	deadline := time.After(200 * time.Millisecond)
	for {
		select {
		case event := <-events:
			if event.RunID == state.ID && isTerminalRunEvent(event.Type) {
				terminalEvents = append(terminalEvents, event.Type)
			}
		case <-deadline:
			if len(terminalEvents) != 1 || terminalEvents[0] != "run_completed" {
				t.Fatalf("terminal events = %v, want [run_completed]", terminalEvents)
			}
			return
		}
	}
}

func isTerminalRunEvent(eventType string) bool {
	switch eventType {
	case "run_completed", "run_cancelled", "run_failed":
		return true
	default:
		return false
	}
}

func assertNoAssistantUpdateBeforeRunFailed(t *testing.T, events <-chan types.RunEvent, runID string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.RunID != runID {
				continue
			}
			if event.Type == "assistant_message_update" {
				t.Fatalf("assistant update published for unsaved conflict message: %#v", event.Payload)
			}
			if event.Type == "run_failed" {
				return
			}
		case <-deadline:
			t.Fatalf("run_failed event was not published for %s", runID)
		}
	}
}

func newTestRuntime(t *testing.T, fakes *runtimeFakes, config Config) System {
	t.Helper()
	system, err := NewSystem(config, fakes.storage, fakes.roles, fakes.provider, fakes.tool, fakes.placeholders)
	if err != nil {
		t.Fatalf("NewSystem() error = %v", err)
	}
	system.RecoverPersistedSessions(context.Background())
	return system
}

func TestNewSystemToleratesAsyncRecoveryFailure(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.storage.listScopesErr = errors.New("作用域数据损坏")
	system, err := NewSystem(Config{}, fakes.storage, fakes.roles, fakes.provider, fakes.tool, fakes.placeholders)
	if err != nil {
		t.Fatalf("NewSystem() error = %v, want nil（恢复失败不阻断启动）", err)
	}
	system.RecoverPersistedSessions(context.Background())
	if system == nil {
		t.Fatal("NewSystem() = nil")
	}
}

func waitRun(t *testing.T, system System, runID string) types.RunState {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state, err := system.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatalf("GetRun() error = %v", err)
		}
		if state.Status == types.RunStatusCompleted || state.Status == types.RunStatusFailed || state.Status == types.RunStatusCancelled {
			return state
		}
		time.Sleep(10 * time.Millisecond)
	}
	state, _ := system.GetRun(context.Background(), runID)
	t.Fatalf("run did not finish, last state = %#v", state)
	return types.RunState{}
}

func waitStatus(t *testing.T, system System, runID string, status types.RunStatus) types.RunState {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state, err := system.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatalf("GetRun() error = %v", err)
		}
		if state.Status == status {
			return state
		}
		if state.Status == types.RunStatusFailed || state.Status == types.RunStatusCancelled || state.Status == types.RunStatusCompleted {
			t.Fatalf("run reached terminal state before %s: %#v", status, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("run did not reach status %s", status)
	return types.RunState{}
}

func waitAsyncToolTaskStatus(t *testing.T, system System, query types.AsyncToolTaskQuery, status types.AsyncToolTaskStatus) types.AsyncToolTask {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tasks, err := system.ListAsyncToolTasks(context.Background(), query)
		if err != nil {
			t.Fatalf("ListAsyncToolTasks() error = %v", err)
		}
		for _, task := range tasks {
			if task.Status == status {
				return task
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("async tool task did not reach status %s", status)
	return types.AsyncToolTask{}
}

func waitRunRetrying(t *testing.T, events <-chan types.RunEvent, runID string) types.RunState {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.RunID != runID || event.Type != "run_retrying" {
				continue
			}
			payload, ok := event.Payload.(types.RunState)
			if !ok {
				t.Fatalf("run_retrying payload = %#v", event.Payload)
			}
			return payload
		case <-deadline:
			t.Fatalf("run_retrying event was not published for %s", runID)
		}
	}
}

func retryableProviderServiceError(message string, retryAfterMs string) error {
	return apperrors.WrapWithDetails("model-provider-system", "provider.service_failed", message, nil, map[string]any{"statusCode": 429, "headers": map[string][]string{"retry-after-ms": []string{retryAfterMs}}})
}

func waitStoredSessionStatus(t *testing.T, storage *fakeRuntimeStorage, status types.RunStatus) types.Session {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		session := storage.lastSession()
		if session.Status == string(status) {
			return session
		}
		time.Sleep(10 * time.Millisecond)
	}
	session := storage.lastSession()
	t.Fatalf("stored session did not reach status %s, last session = %#v", status, session)
	return types.Session{}
}

func waitStoredSessionLastContent(t *testing.T, storage *fakeRuntimeStorage, content string) types.Session {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		session := storage.lastSession()
		if len(session.Messages) > 0 && session.Messages[len(session.Messages)-1].Content == content {
			return session
		}
		time.Sleep(10 * time.Millisecond)
	}
	session := storage.lastSession()
	t.Fatalf("stored session last content did not reach %q, last session = %#v", content, session)
	return types.Session{}
}

func TestSlowSubscriberReceivesAllContentWithoutLoss(t *testing.T) {
	fakes := newRuntimeFakes()
	events := []types.ModelStreamEvent{}
	for _, ch := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		events = append(events, types.ModelStreamEvent{Type: types.ModelStreamEventContentDelta, ContentDelta: ch, Content: strings.Repeat(ch, 1), CreatedAt: time.Now().UTC()})
	}
	// 让每段增量都有不同累计内容，确保增量事件真实产生。
	accumulated := ""
	for index := range events {
		accumulated += events[index].ContentDelta
		events[index].Content = accumulated
	}
	fakes.provider.streamEvents = events
	fakes.provider.streamResponse = types.ModelResponse{ID: "stream-slow", Content: accumulated}
	system := newTestRuntime(t, fakes, Config{})
	sub, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()

	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Message: "hello", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s", final.Status)
	}

	// 订阅者故意不读，直到运行结束；投递缓冲必须靠合并保住全部内容。
	got := ""
	deadline := time.After(2 * time.Second)
	for got != accumulated {
		select {
		case event, ok := <-sub:
			if !ok {
				t.Fatalf("subscriber channel closed early, got %q", got)
			}
			if event.Type != "assistant_message_delta" {
				continue
			}
			delta, ok := event.Payload.(types.RunMessageDelta)
			if !ok {
				continue
			}
			if delta.ContentReset {
				got = delta.ContentDelta
			} else {
				got += delta.ContentDelta
			}
		case <-deadline:
			t.Fatalf("slow subscriber content = %q want %q", got, accumulated)
		}
	}
}

func TestAssistantDeltaCarriesOnlyNewChanges(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.streamEvents = []types.ModelStreamEvent{
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "he", Content: "he", CreatedAt: time.Now().UTC()},
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "llo", Content: "hello", CreatedAt: time.Now().UTC()},
	}
	fakes.provider.streamResponse = types.ModelResponse{ID: "stream-delta", Content: "hello"}
	system := newTestRuntime(t, fakes, Config{})
	sub, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()

	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Message: "hi", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitRun(t, system, state.ID)

	// 纯追加流式：增量拼接即全文，且不得要求整体替换（替换才是全量快照的标志）。
	accumulated := ""
	resetSeen := false
	deadline := time.After(2 * time.Second)
	for accumulated != "hello" {
		select {
		case event := <-sub:
			if event.Type != "assistant_message_delta" {
				continue
			}
			delta, ok := event.Payload.(types.RunMessageDelta)
			if !ok {
				continue
			}
			if delta.ContentReset {
				resetSeen = true
			}
			accumulated += delta.ContentDelta
		case <-deadline:
			t.Fatalf("accumulated = %q", accumulated)
		}
	}
	if resetSeen {
		t.Fatalf("pure append stream must not signal content reset")
	}
}

func waitStreamDeltaContent(t *testing.T, events <-chan types.RunEvent, content string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	accumulated := ""
	for {
		select {
		case event := <-events:
			if event.Type != "assistant_message_delta" {
				continue
			}
			payload, ok := event.Payload.(types.RunMessageDelta)
			if ok && payload.ContentDelta != "" {
				if payload.ContentReset {
					accumulated = payload.ContentDelta
				} else {
					accumulated += payload.ContentDelta
				}
			}
			if accumulated == content {
				return
			}
		case <-deadline:
			t.Fatalf("stream delta content did not reach %q (got %q)", content, accumulated)
		}
	}
}

func assertPromptMessageIDs(t *testing.T, got []string, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("prompt ids = %#v want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("prompt ids = %#v want %#v", got, want)
		}
	}
}
