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

func TestStartRunCompletesWithoutTool(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 2 || session.Messages[0].Type != "user" || session.Messages[1].Type != "assistant" {
		t.Fatalf("messages = %#v", session.Messages)
	}
	if session.Metadata[types.SessionMetadataStreamEnabled] != "false" {
		t.Fatalf("new session stream preference = %#v", session.Metadata)
	}
	if session.Messages[1].ParentMessageID != session.Messages[0].ID {
		t.Fatalf("assistant parent = %q user=%q", session.Messages[1].ParentMessageID, session.Messages[0].ID)
	}
}

func TestStartRunPersistsContextFactsOnInputAndReplyMessages(t *testing.T) {
	fakes := newRuntimeFakes()
	rate := 0.75
	inputTokens := 12000
	totalTokens := 12500
	requestModel := types.RequestModel{ProviderID: "openai-main", ProviderName: "主供应商", ModelID: "gpt-4.1"}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done", CacheRate: &rate, ContextTokens: &inputTokens, ContextTotalTokens: &totalTokens, RequestModel: &requestModel}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	user := userMessageInSession(session)
	if user.ContextTokens == nil || *user.ContextTokens != 12000 {
		t.Fatalf("user message context tokens = %#v", user.ContextTokens)
	}
	reply := lastAssistantMessage(session)
	if reply.CacheRate == nil || *reply.CacheRate != 0.75 {
		t.Fatalf("message cache rate = %#v", reply.CacheRate)
	}
	if reply.ContextTokens == nil || *reply.ContextTokens != 12500 {
		t.Fatalf("reply context tokens = %#v", reply.ContextTokens)
	}
	if reply.RequestModel == nil || reply.RequestModel.ProviderID != "openai-main" || reply.RequestModel.ModelID != "gpt-4.1" {
		t.Fatalf("reply request model = %#v", reply.RequestModel)
	}
}

func TestStartRunLeavesMessageFactsEmptyWithoutUpstreamTruth(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	user := userMessageInSession(session)
	if user.ContextTokens != nil {
		t.Fatalf("user message context tokens should stay empty without truth: %#v", user.ContextTokens)
	}
	reply := lastAssistantMessage(session)
	if reply.CacheRate != nil || reply.ContextTokens != nil {
		t.Fatalf("reply facts should stay empty without truth: cacheRate=%#v contextTokens=%#v", reply.CacheRate, reply.ContextTokens)
	}
}

func TestStartRunSettlesReplyContextFromLatestModelCall(t *testing.T) {
	fakes := newRuntimeFakes()
	firstRate := 0.2
	firstInputTokens := 1000
	firstTotalTokens := 1100
	secondRate := 0.9
	secondInputTokens := 2000
	secondTotalTokens := 2200
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", CacheRate: &firstRate, ContextTokens: &firstInputTokens, ContextTotalTokens: &firstTotalTokens, ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "final", CacheRate: &secondRate, ContextTokens: &secondInputTokens, ContextTotalTokens: &secondTotalTokens},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	// 用户消息记「发出去那一刻」的规模，工具回合不再改写它。
	user := userMessageInSession(session)
	if user.ContextTokens == nil || *user.ContextTokens != 1000 {
		t.Fatalf("user message context tokens = %#v", user.ContextTokens)
	}
	reply := lastAssistantMessage(session)
	if reply.CacheRate == nil || *reply.CacheRate != 0.9 {
		t.Fatalf("reply cache rate = %#v", reply.CacheRate)
	}
	if reply.ContextTokens == nil || *reply.ContextTokens != 2200 {
		t.Fatalf("reply context tokens = %#v", reply.ContextTokens)
	}
}

func TestStartRunContinuesWhenSingleToolLoadFails(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.tool.toolSummaries = []types.ToolSummary{
		{ID: "file-reader", Name: "file-reader", Description: "Read files", Type: "local"},
		{ID: "broken-tool", Name: "broken-tool", Description: "Broken tool", Type: "local"},
	}
	fakes.roles.policy = types.ToolPolicy{
		Tools:       []string{"file-reader", "broken-tool"},
		NativeTools: []string{"file-reader", "broken-tool"},
		RunModes:    map[string]types.ToolRunMode{"file-reader": types.ToolRunAsk, "broken-tool": types.ToolRunAsk},
	}
	fakes.tool.loadToolErrors = map[string]error{"broken-tool": errors.New("tool body missing")}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	tools := fakes.provider.lastRequest().Tools
	if len(tools) != 1 || tools[0].ID != "file-reader" {
		t.Fatalf("model tools = %#v, want only file-reader", tools)
	}
}

func TestStartRunReusesToolMarkedUnavailableByRegistry(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.tool.toolSummaries = []types.ToolSummary{
		{ID: "file-reader", Name: "file-reader", Description: "Read files", Type: "local"},
		{ID: "retired-tool", Name: "retired-tool", Description: "Retired tool", Type: "local", Status: types.ToolAvailabilityUnavailable, StatusMessage: "工具本体资料不可读取"},
	}
	fakes.roles.policy = types.ToolPolicy{
		Tools:       []string{"file-reader", "retired-tool"},
		NativeTools: []string{"file-reader", "retired-tool"},
		RunModes:    map[string]types.ToolRunMode{"file-reader": types.ToolRunAsk, "retired-tool": types.ToolRunAsk},
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	tools := fakes.provider.lastRequest().Tools
	if len(tools) != 1 || tools[0].ID != "file-reader" {
		t.Fatalf("model tools = %#v, want only file-reader", tools)
	}
	for _, id := range fakes.tool.loadedToolIDSnapshot() {
		if id == "retired-tool" {
			t.Fatalf("retired-tool must not be reloaded, loaded = %#v", fakes.tool.loadedToolIDSnapshot())
		}
	}
}

func TestStartRunUsesFirstUserMessageAsSessionTitle(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	message := "请帮我分析这个会话标题是否会和正文重复保存"
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: message})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitRun(t, system, state.ID)
	session := fakes.storage.lastSession()
	if session.Title != message {
		t.Fatalf("session title = %q, want %q", session.Title, message)
	}
	if len(session.Messages) == 0 || session.Messages[0].Content != message {
		t.Fatalf("messages = %#v", session.Messages)
	}
}

func TestStartRunTruncatesLongFirstMessageTitle(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	message := strings.Repeat("很长的标题", 30)
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: message})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitRun(t, system, state.ID)
	session := fakes.storage.lastSession()
	want := string([]rune(message)[:80])
	if session.Title != want {
		t.Fatalf("session title = %q, want %q", session.Title, want)
	}
}

func TestStartRunSavesAttachmentsAndPassesThemToModel(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	imageDataURL := "data:image/png;base64,iVBORw0KGgo="
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Attachments: []types.RunAttachment{{Kind: "image", Name: "shot.png", DataURL: imageDataURL}}})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 2 || len(session.Messages[0].Attachments) != 1 {
		t.Fatalf("messages = %#v", session.Messages)
	}
	if session.Title != types.DefaultSessionTitle {
		t.Fatalf("session title = %q, want %q", session.Title, types.DefaultSessionTitle)
	}
	request := fakes.provider.lastRequest()
	if len(request.Messages) != 1 || len(request.Messages[0].Images) != 1 || request.Messages[0].Images[0].DataURL != imageDataURL {
		t.Fatalf("model request messages = %#v", request.Messages)
	}
	if request.Messages[0].Content != "" {
		t.Fatalf("prompt content = %q, want empty", request.Messages[0].Content)
	}
}

func TestStartRunAppliesHookPromptPresetOnlyToModelRequest(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{ID: "session-1", RoleID: "developer", Title: "Existing", Metadata: map[string]string{types.SessionMetadataHookPromptPresetID: "preset-1"}, Messages: []types.Message{}, CreatedAt: now, UpdatedAt: now, LastActive: now}
	fakes.storage.hookLibrary = types.HookPromptLibrary{Presets: []types.HookPromptPreset{{ID: "preset-1", Name: "Preset", Messages: []types.HookPromptMessage{
		{ID: "h-session", Role: types.HookPromptRoleSystem, Position: types.HookPromptPositionSessionTop, Content: "session top", Order: 0},
		{ID: "h-before-user", Role: types.HookPromptRoleUser, Position: types.HookPromptPositionBeforeUser, Content: "before user", Order: 0},
		{ID: "h-after-user", Role: types.HookPromptRoleAssistant, Position: types.HookPromptPositionAfterUser, Content: "after user", Order: 0},
		{ID: "h-before-latest", Role: types.HookPromptRoleSystem, Position: types.HookPromptPositionBeforeLatest, Content: "before latest", Order: 0},
		{ID: "h-after-latest", Role: types.HookPromptRoleUser, Position: types.HookPromptPositionAfterLatest, Content: "after latest", Order: 0},
		{ID: "h-inside-top", Role: types.HookPromptRoleUser, Position: types.HookPromptPositionInsideUserTop, Content: "inside top", Order: 0},
		{ID: "h-inside-bottom", Role: types.HookPromptRoleUser, Position: types.HookPromptPositionInsideUserBottom, Content: "inside bottom", Order: 0},
	}}}}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	request := fakes.provider.lastRequest()
	contents := promptMessageContents(request.Messages)
	want := []string{"session top", "before user", "before latest", "inside top\n\nhello\n\ninside bottom", "after user", "after latest"}
	if strings.Join(contents, "|") != strings.Join(want, "|") {
		t.Fatalf("model message contents = %#v, want %#v", contents, want)
	}
	session := fakes.storage.sessions["developer/session-1"]
	if len(session.Messages) != 2 || session.Messages[0].Content != "hello" || session.Messages[1].Content != "done" {
		t.Fatalf("stored messages = %#v", session.Messages)
	}
	for _, message := range session.Messages {
		if strings.Contains(message.Content, "inside top") || strings.Contains(message.Content, "session top") {
			t.Fatalf("hook prompt leaked into session messages: %#v", session.Messages)
		}
	}
}

func TestStartRunAppliesPlaceholdersOnlyToModelRequest(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.placeholders.library = types.PlaceholderLibrary{Placeholders: []types.PlaceholderItem{{Name: "角色", Value: "工程师"}, {Name: "问候", Value: "你好，{{角色}}"}}}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "{{问候}}"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	contents := promptMessageContents(fakes.provider.lastRequest().Messages)
	if strings.Join(contents, "|") != "你好，工程师" {
		t.Fatalf("model message contents = %#v", contents)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 2 || session.Messages[0].Content != "{{问候}}" {
		t.Fatalf("stored messages = %#v", session.Messages)
	}
}

func TestStartRunUsesRoleDefaultHookPromptPreset(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.roles.hookPromptPresetID = "preset-role"
	fakes.storage.hookLibrary = types.HookPromptLibrary{Presets: []types.HookPromptPreset{{ID: "preset-role", Name: "Role", Messages: []types.HookPromptMessage{{ID: "h-role", Role: types.HookPromptRoleSystem, Position: types.HookPromptPositionSessionTop, Content: "role default", Order: 0}}}}}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitRun(t, system, state.ID)
	contents := promptMessageContents(fakes.provider.lastRequest().Messages)
	want := []string{"role default", "hello"}
	if strings.Join(contents, "|") != strings.Join(want, "|") {
		t.Fatalf("model message contents = %#v, want %#v", contents, want)
	}
}

func TestStartRunHookPromptPresetOverridesRoleDefault(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.roles.hookPromptPresetID = "preset-role"
	fakes.storage.hookLibrary = types.HookPromptLibrary{Presets: []types.HookPromptPreset{
		{ID: "preset-role", Name: "Role", Messages: []types.HookPromptMessage{{ID: "h-role", Role: types.HookPromptRoleSystem, Position: types.HookPromptPositionSessionTop, Content: "role default", Order: 0}}},
		{ID: "preset-session", Name: "Session", Messages: []types.HookPromptMessage{{ID: "h-session", Role: types.HookPromptRoleSystem, Position: types.HookPromptPositionSessionTop, Content: "session override", Order: 0}}},
	}}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello", HookPromptMode: types.HookPromptSelectionModePreset, HookPromptPresetID: "preset-session"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitRun(t, system, state.ID)
	contents := promptMessageContents(fakes.provider.lastRequest().Messages)
	want := []string{"session override", "hello"}
	if strings.Join(contents, "|") != strings.Join(want, "|") {
		t.Fatalf("model message contents = %#v, want %#v", contents, want)
	}
	session := fakes.storage.lastSession()
	if session.Metadata[types.SessionMetadataHookPromptMode] != types.HookPromptSelectionModePreset || session.Metadata[types.SessionMetadataHookPromptPresetID] != "preset-session" {
		t.Fatalf("session hook prompt metadata = %#v", session.Metadata)
	}
}

func TestStartRunHookPromptNoneDisablesRoleDefault(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.roles.hookPromptPresetID = "preset-role"
	fakes.storage.hookLibrary = types.HookPromptLibrary{Presets: []types.HookPromptPreset{{ID: "preset-role", Name: "Role", Messages: []types.HookPromptMessage{{ID: "h-role", Role: types.HookPromptRoleSystem, Position: types.HookPromptPositionSessionTop, Content: "role default", Order: 0}}}}}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello", HookPromptMode: types.HookPromptSelectionModeNone})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitRun(t, system, state.ID)
	contents := promptMessageContents(fakes.provider.lastRequest().Messages)
	want := []string{"hello"}
	if strings.Join(contents, "|") != strings.Join(want, "|") {
		t.Fatalf("model message contents = %#v, want %#v", contents, want)
	}
	session := fakes.storage.lastSession()
	if session.Metadata[types.SessionMetadataHookPromptMode] != types.HookPromptSelectionModeNone || session.Metadata[types.SessionMetadataHookPromptPresetID] != "" {
		t.Fatalf("session hook prompt metadata = %#v", session.Metadata)
	}
}

func promptMessageContents(messages []types.PromptMessage) []string {
	contents := make([]string, 0, len(messages))
	for _, message := range messages {
		contents = append(contents, message.Content)
	}
	return contents
}

func TestStartRunDoesNotAutoInjectToolInstructionsOrNativeTools(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	request := fakes.provider.lastRequest()
	if len(request.Tools) != 0 {
		t.Fatalf("native tools = %#v", request.Tools)
	}
	for _, message := range request.Messages {
		if strings.Contains(message.Content, "<<<TOOL_REQUEST>>>") {
			t.Fatalf("tool instructions were auto injected: %#v", request.Messages)
		}
	}
}

func TestStartRunPassesReasoningEffortToModelAndSessionMetadata(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello", ReasoningEffort: types.ReasoningEffortHigh})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	request := fakes.provider.lastRequest()
	if request.ReasoningEffort != types.ReasoningEffortHigh {
		t.Fatalf("reasoning effort = %q", request.ReasoningEffort)
	}
	session := fakes.storage.lastSession()
	if session.Metadata["reasoningEffort"] != string(types.ReasoningEffortHigh) {
		t.Fatalf("session metadata = %#v", session.Metadata)
	}
}

func TestStartRunUsesModelOverrideAndSessionMetadata(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	override := types.ModelCoordinate{Kind: types.ModelCoordinateKindProvider, ProviderID: "anthropic-main", ModelID: "claude-sonnet-4"}
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello", ModelOverride: &override})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	request := fakes.provider.lastRequest()
	if request.Coordinate.Kind != types.ModelCoordinateKindProvider || request.Coordinate.ProviderID != "anthropic-main" || request.Coordinate.ModelID != "claude-sonnet-4" {
		t.Fatalf("model coordinate = %#v", request.Coordinate)
	}
	session := fakes.storage.lastSession()
	if session.Metadata[types.SessionMetadataModelOverrideKind] != types.ModelCoordinateKindProvider || session.Metadata[types.SessionMetadataModelOverrideProviderID] != "anthropic-main" || session.Metadata[types.SessionMetadataModelOverrideModelID] != "claude-sonnet-4" {
		t.Fatalf("session metadata = %#v", session.Metadata)
	}
}

func TestStartRunUsesExistingSessionModelOverride(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{ID: "session-1", RoleID: "developer", Title: "Existing", Metadata: map[string]string{types.SessionMetadataModelOverrideKind: types.ModelCoordinateKindProvider, types.SessionMetadataModelOverrideProviderID: "anthropic-main", types.SessionMetadataModelOverrideModelID: "claude-sonnet-4"}, Messages: []types.Message{{ID: "u1", Type: "user", Content: "hello", BranchID: "main", CreatedAt: now, UpdatedAt: now}}, CreatedAt: now, UpdatedAt: now, LastActive: now}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u1"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	request := fakes.provider.lastRequest()
	if request.Coordinate.ProviderID != "anthropic-main" || request.Coordinate.ModelID != "claude-sonnet-4" {
		t.Fatalf("model coordinate = %#v", request.Coordinate)
	}
}

func TestRunMessageSaveDoesNotOverwriteNewerSessionReasoningEffort(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.block = make(chan struct{})
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello", ReasoningEffort: types.ReasoningEffortHigh})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	session := fakes.storage.lastSession()
	session.Metadata["reasoningEffort"] = string(types.ReasoningEffortLow)
	if err := fakes.storage.SaveSession(context.Background(), session); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}
	close(fakes.provider.block)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	after := fakes.storage.lastSession()
	if after.Metadata["reasoningEffort"] != string(types.ReasoningEffortLow) {
		t.Fatalf("newer session reasoning effort was overwritten: %#v", after.Metadata)
	}
}

func TestStartRunPersistsNewReasoningEffortForExistingSession(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/session-1"] = types.Session{ID: "session-1", RoleID: "developer", Title: "Existing", Metadata: map[string]string{"reasoningEffort": string(types.ReasoningEffortLow)}, Messages: []types.Message{{ID: "u1", Type: "user", Content: "hello", BranchID: "main", CreatedAt: now, UpdatedAt: now}}, CreatedAt: now, UpdatedAt: now, LastActive: now}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", UserMessageID: "u1", ReasoningEffort: types.ReasoningEffortHigh})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	after := fakes.storage.sessions["developer/session-1"]
	if after.Metadata["reasoningEffort"] != string(types.ReasoningEffortHigh) {
		t.Fatalf("reasoning effort was not persisted: %#v", after.Metadata)
	}
}

func TestStartRunRejectsInvalidReasoningEffort(t *testing.T) {
	fakes := newRuntimeFakes()
	system := newTestRuntime(t, fakes, Config{})
	_, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello", ReasoningEffort: "extreme"})
	var appErr *apperrors.AppError
	if !errors.As(err, &appErr) || appErr.Code != "runtime.invalid_request" {
		t.Fatalf("error = %#v", err)
	}
}

func TestStartRunPassesOnlyNativeToolsToProvider(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.roles.policy = types.ToolPolicy{
		Tools:       []string{"file-reader", "web-search"},
		NativeTools: []string{"web-search"},
		RunModes:    map[string]types.ToolRunMode{"file-reader": types.ToolRunAsk, "web-search": types.ToolRunAsk},
	}
	fakes.tool.toolSummaries = []types.ToolSummary{{ID: "file-reader", Name: "file-reader", Description: "Read files", Type: "local"}, {ID: "web-search", Name: "web-search", Description: "Search web", Type: "network"}}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	request := fakes.provider.lastRequest()
	if len(request.Tools) != 1 || request.Tools[0].Name != "web-search" {
		t.Fatalf("native tools = %#v", request.Tools)
	}
	if len(request.Messages) != 1 || request.Messages[0].Role != "user" {
		t.Fatalf("model messages = %#v", request.Messages)
	}
}

func TestStartRunPersistsInputMessageBeforeReturning(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.block = make(chan struct{})
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	if state.InputMessageID == "" || state.LastMessageID != state.InputMessageID {
		t.Fatalf("initial run message ids = input %q last %q", state.InputMessageID, state.LastMessageID)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 1 {
		t.Fatalf("messages before model response = %#v", session.Messages)
	}
	if session.Messages[0].ID != state.InputMessageID || session.Messages[0].Type != "user" || session.Messages[0].Content != "hello" {
		t.Fatalf("input message = %#v state=%#v", session.Messages[0], state)
	}
	close(fakes.provider.block)
	waitRun(t, system, state.ID)
}

func TestStartRunStreamCreatesAssistantAndPublishesDeltas(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.block = make(chan struct{})
	fakes.provider.streamEvents = []types.ModelStreamEvent{
		{Type: types.ModelStreamEventReasoningDelta, ReasoningDelta: "先想一下", Reasoning: "先想一下", CreatedAt: time.Now().UTC()},
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "he", Content: "he", CreatedAt: time.Now().UTC()},
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "llo", Content: "hello", CreatedAt: time.Now().UTC()},
	}
	fakes.provider.streamResponse = types.ModelResponse{ID: "stream-1", Content: "hello", Reasoning: "先想一下"}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Message: "hello", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	if !state.Stream {
		t.Fatalf("state stream = false")
	}
	if state.InputMessageID == "" || state.LastMessageID != state.InputMessageID {
		t.Fatalf("initial stream message ids = input %q last %q", state.InputMessageID, state.LastMessageID)
	}
	sessionBeforeModel := fakes.storage.lastSession()
	if len(sessionBeforeModel.Messages) != 1 || sessionBeforeModel.Messages[0].Type != "user" {
		t.Fatalf("stream initial messages = %#v", sessionBeforeModel.Messages)
	}
	close(fakes.provider.block)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted || final.LastMessageID == "" || final.LastMessageID == state.LastMessageID {
		t.Fatalf("final = %#v initial=%#v", final, state)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 2 || session.Messages[1].Content != "hello" || session.Messages[1].ID != final.LastMessageID {
		t.Fatalf("final stream messages = %#v", session.Messages)
	}
	if part := reasoningPartByType(session.Messages[1]); part == nil || part.Text != "先想一下" {
		t.Fatalf("reasoning part = %#v", session.Messages[1].Parts)
	}
	gotContent := ""
	gotReasoning := ""
	deadline := time.After(2 * time.Second)
	for gotContent != "hello" || gotReasoning != "先想一下" {
		select {
		case event := <-events:
			if event.Type != "assistant_message_delta" {
				continue
			}
			payload, ok := event.Payload.(types.RunMessageDelta)
			if !ok {
				t.Fatalf("delta payload = %#v", event.Payload)
			}
			if payload.MessageID == "" {
				t.Fatalf("delta missing message id: %#v", payload)
			}
			gotContent += payload.ContentDelta
			gotReasoning += payload.ReasoningDelta
		case <-deadline:
			t.Fatalf("stream deltas content=%q reasoning=%q", gotContent, gotReasoning)
		}
	}
}

func TestRunRecordsModelTimingForStreamingReply(t *testing.T) {
	fakes := newRuntimeFakes()
	const gap = 30 * time.Millisecond
	fakes.provider.streamEventGap = gap
	fakes.provider.streamFirstEventDelay = gap
	fakes.provider.streamEvents = []types.ModelStreamEvent{
		{Type: types.ModelStreamEventReasoningDelta, ReasoningDelta: "想", Reasoning: "想", CreatedAt: time.Now().UTC()},
		{Type: types.ModelStreamEventReasoningDelta, ReasoningDelta: "法", Reasoning: "想法", CreatedAt: time.Now().UTC()},
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "你", Content: "你", CreatedAt: time.Now().UTC()},
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "好", Content: "你好", CreatedAt: time.Now().UTC()},
	}
	fakes.provider.streamResponse = types.ModelResponse{ID: "stream-timing", Content: "你好", Reasoning: "想法"}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Message: "hi", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}
	session := fakes.storage.lastSession()
	message := session.Messages[len(session.Messages)-1]
	if message.Type != "assistant" {
		t.Fatalf("last message = %#v", message)
	}
	gapMs := int64(gap / time.Millisecond)
	if message.ModelDurationMs < gapMs {
		t.Fatalf("modelDurationMs = %d, want >= %d", message.ModelDurationMs, gapMs)
	}
	// 首字 = 调用开始到首个真实增量（这里是首个思考增量）到达的等待。
	if message.FirstTokenMs < gapMs/2 || message.FirstTokenMs > message.ModelDurationMs {
		t.Fatalf("firstTokenMs = %d, want between %d and %d", message.FirstTokenMs, gapMs/2, message.ModelDurationMs)
	}
	reasoning := reasoningPartByType(message)
	if reasoning == nil || reasoning.DurationMs < gapMs/2 {
		t.Fatalf("reasoning duration = %#v, want >= %d", reasoning, gapMs/2)
	}
	text := textPartByType(message)
	if text == nil || text.DurationMs < gapMs/2 {
		t.Fatalf("text duration = %#v, want >= %d", text, gapMs/2)
	}
	if message.ModelDurationMs < reasoning.DurationMs || message.ModelDurationMs < text.DurationMs {
		t.Fatalf("model duration %d should not be less than reasoning %d / text %d", message.ModelDurationMs, reasoning.DurationMs, text.DurationMs)
	}
}

func TestRunRecordsFirstTokenFromContentWithoutReasoning(t *testing.T) {
	fakes := newRuntimeFakes()
	const gap = 30 * time.Millisecond
	fakes.provider.streamEventGap = gap
	fakes.provider.streamFirstEventDelay = gap
	fakes.provider.streamEvents = []types.ModelStreamEvent{
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "你", Content: "你", CreatedAt: time.Now().UTC()},
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "好", Content: "你好", CreatedAt: time.Now().UTC()},
	}
	fakes.provider.streamResponse = types.ModelResponse{ID: "stream-content-first", Content: "你好"}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Message: "hi", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}
	session := fakes.storage.lastSession()
	message := session.Messages[len(session.Messages)-1]
	gapMs := int64(gap / time.Millisecond)
	// 没有思考增量时，正文的首个增量就是首字。
	if message.FirstTokenMs < gapMs/2 || message.FirstTokenMs > message.ModelDurationMs {
		t.Fatalf("firstTokenMs = %d, want between %d and %d", message.FirstTokenMs, gapMs/2, message.ModelDurationMs)
	}
}

func TestRunRecordsModelDurationForNonStreamingReply(t *testing.T) {
	fakes := newRuntimeFakes()
	const delay = 40 * time.Millisecond
	fakes.provider.completeDelay = delay
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "答", Reasoning: "想"}}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hi"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}
	session := fakes.storage.lastSession()
	message := session.Messages[len(session.Messages)-1]
	if message.ModelDurationMs < int64(delay/time.Millisecond)/2 {
		t.Fatalf("modelDurationMs = %d, want >= %d", message.ModelDurationMs, int64(delay/time.Millisecond)/2)
	}
	// 非流式没有增量到达的时刻，首字留空，不拿总耗时冒充。
	if message.FirstTokenMs != 0 {
		t.Fatalf("non-streaming firstTokenMs = %d, want 0", message.FirstTokenMs)
	}
	// 非流式没有可依据的阶段跨度：思考与正文部件即使存在，耗时也保持为空。
	if reasoning := reasoningPartByType(message); reasoning != nil && reasoning.DurationMs != 0 {
		t.Fatalf("non-streaming reasoning duration = %#v, want empty", reasoning)
	}
	if text := textPartByType(message); text != nil && text.DurationMs != 0 {
		t.Fatalf("non-streaming text duration = %#v, want empty", text)
	}
}

// TestRunCarriesProducedToolImagesIntoNextModelRequest 钉住生图闭环的下一轮请求：
// 工具产出附件挂到助手消息并记录产出调用标识；下一轮组装时进入 ToolImages，
// 不混入助手消息的普通图片通道。
func TestRunCarriesProducedToolImagesIntoNextModelRequest(t *testing.T) {
	fakes := newRuntimeFakes()
	imageDataURL := "data:image/png;base64,iVBORw0KGgo="
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "ai-image", Arguments: map[string]any{"prompt": "猫"}}}},
		{ID: "m2", Content: "完成"},
	}
	fakes.tool.executeResult = types.ToolResult{
		ID: "result-1", Status: types.ToolStatusSuccess, Content: "图片已生成",
		ProducedAttachments: []types.MessageAttachment{{ID: "att-9", Kind: "image", Name: "生成图", Mime: "image/png", Path: "sessions/roles/developer/session-1/attachments/att-9/image.png"}},
		CreatedAt:           time.Now().UTC(),
	}
	fakes.storage.images["sessions/roles/developer/session-1/attachments/att-9/image.png"] = imageDataURL
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "画一只猫"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}
	requests := fakes.provider.requests
	if len(requests) != 2 {
		t.Fatalf("model requests = %d", len(requests))
	}
	second := requests[1]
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
	if len(assistant.Images) != 0 {
		t.Fatalf("assistant must not carry plain images: %#v", assistant.Images)
	}
	if len(assistant.ToolImages) != 1 || assistant.ToolImages[0].CallID != "intent-1" || assistant.ToolImages[0].AttachmentID != "att-9" {
		t.Fatalf("assistant tool images = %#v", assistant.ToolImages)
	}
}

func TestRunCopiesToolExecutionDurationIntoPartResult(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.completeDelay = 20 * time.Millisecond
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader"}}},
		{ID: "m2", Content: "完成"},
	}
	fakes.tool.executeResult = types.ToolResult{ID: "result-1", Status: types.ToolStatusSuccess, Content: "tool ok", DurationMs: 321, CreatedAt: time.Now().UTC()}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "use tool"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}
	session := fakes.storage.lastSession()
	var part *types.MessagePart
	var toolMessage *types.Message
	for index := range session.Messages {
		if found := toolPartByCallID(session.Messages[index], "intent-1"); found != nil {
			part = found
			toolMessage = &session.Messages[index]
			break
		}
	}
	if part == nil || part.Result == nil || part.Result.DurationMs != 321 {
		t.Fatalf("tool part result = %#v", part)
	}
	if toolMessage == nil || toolMessage.ModelDurationMs <= 0 {
		t.Fatalf("tool round model duration = %#v", toolMessage)
	}
}

func TestStartRunStreamPreferenceComesFromSessionFact(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.streamEvents = []types.ModelStreamEvent{
		{Type: types.ModelStreamEventContentDelta, ContentDelta: "hi", Content: "hi", CreatedAt: time.Now().UTC()},
	}
	fakes.provider.streamResponse = types.ModelResponse{ID: "stream-1", Content: "hi"}
	now := time.Now().UTC()
	// 会话事实：显式非流式。
	fakes.storage.sessions["developer/session-1"] = types.Session{
		ID: "session-1", RoleID: "developer", Title: "Chat", Status: string(types.RunStatusCreated),
		Metadata: map[string]string{types.SessionMetadataStreamEnabled: "false"},
		Messages: []types.Message{}, CreatedAt: now, UpdatedAt: now, LastActive: now,
	}
	system := newTestRuntime(t, fakes, Config{})

	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), SessionID: "session-1", Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	if state.Stream {
		t.Fatalf("run should follow session fact (non-stream), got stream=true")
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}

	// 请求显式指定优先于会话事实。
	state, err = system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", SessionID: "session-1", Message: "hello again", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() explicit error = %v", err)
	}
	if !state.Stream {
		t.Fatalf("explicit request stream should win, got stream=false")
	}
	waitRun(t, system, state.ID)
}

func TestListActiveRunsReturnsOnlyLiveRuns(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.block = make(chan struct{})
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	runs, err := system.ListActiveRuns(context.Background())
	if err != nil {
		t.Fatalf("ListActiveRuns() error = %v", err)
	}
	if len(runs) != 1 || runs[0].ID != state.ID || runs[0].Status != types.RunStatusRunning || runs[0].InputMessageID == "" {
		t.Fatalf("active runs = %#v state=%#v", runs, state)
	}
	close(fakes.provider.block)
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final = %#v", final)
	}
	runs, err = system.ListActiveRuns(context.Background())
	if err != nil {
		t.Fatalf("ListActiveRuns() after complete error = %v", err)
	}
	if len(runs) != 0 {
		t.Fatalf("active runs after complete = %#v", runs)
	}
}

func TestModelRetryPublishesFailureAndThenCompletes(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.errors = []error{retryableProviderServiceError("upstream temporarily busy", "1")}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done after retry"}}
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
	retrying := waitRunRetrying(t, events, state.ID)
	if retrying.Status != types.RunStatusRunning || retrying.Error != nil || retrying.Retry == nil {
		t.Fatalf("retrying state = %#v", retrying)
	}
	if retrying.Retry.Attempt != 1 || retrying.Retry.MaxAttempts != modelRetryMaxAttempts || retrying.Retry.DelayMs != 1 {
		t.Fatalf("retry info = %#v", retrying.Retry)
	}
	failure := retrying.Retry.Failure
	if failure == nil || failure.Message != "failed to complete model request" || failure.Cause == nil || failure.Cause.Message != "upstream temporarily busy" {
		t.Fatalf("retry failure = %#v", failure)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted || final.Retry != nil || final.Error != nil {
		t.Fatalf("final = %#v", final)
	}
	if got := fakes.provider.callCount(); got != 2 {
		t.Fatalf("model call count = %d", got)
	}
}

func TestModelRetrySkipsPermanentFailure(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.errors = []error{apperrors.New("model-provider-system", "provider.invalid_request", "bad request")}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Stream: types.BoolPtr(false), Message: "hello"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusFailed || final.Retry != nil || final.Error == nil {
		t.Fatalf("final = %#v", final)
	}
	if got := fakes.provider.callCount(); got != 1 {
		t.Fatalf("model call count = %d", got)
	}
}

func TestModelRetryWaitingCanBeCancelled(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.errors = []error{retryableProviderServiceError("upstream asks to wait", "1000")}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "should not be used"}}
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
	retrying := waitRunRetrying(t, events, state.ID)
	if retrying.Retry == nil || retrying.Retry.Failure == nil {
		t.Fatalf("retrying = %#v", retrying)
	}
	if err := system.CancelRun(context.Background(), state.ID); err != nil {
		t.Fatalf("CancelRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCancelled || final.Error != nil || final.Retry != nil {
		t.Fatalf("final = %#v", final)
	}
	if got := fakes.provider.callCount(); got != 1 {
		t.Fatalf("model call count = %d", got)
	}
}

// TestStreamRetryRollsBackFailedAttemptOutput 钉住 B4：
// 流式首次尝试先产出正文再失败，重试只返回工具调用时，
// 上一次失败尝试写进助手消息的正文必须被回滚干净，不得与本次产出拼在同一条消息上。
func TestStreamRetryRollsBackFailedAttemptOutput(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.streamEventsBatches = [][]types.ModelStreamEvent{
		{{Type: types.ModelStreamEventContentDelta, ContentDelta: "stale draft", Content: "stale draft", CreatedAt: time.Now().UTC()}},
		{},
		{{Type: types.ModelStreamEventContentDelta, ContentDelta: "final", Content: "final", CreatedAt: time.Now().UTC()}},
	}
	fakes.provider.streamPostErrors = []error{retryableProviderServiceError("upstream temporarily busy", "1"), nil, nil}
	fakes.provider.streamResponses = []types.ModelResponse{
		{ID: "m1"},
		{ID: "m2", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m3", Content: "final"},
	}
	system := newTestRuntime(t, fakes, Config{})
	state, err := system.StartRun(context.Background(), types.RunRequest{RoleID: "developer", Message: "hi", Stream: types.BoolPtr(true)})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	final := waitRun(t, system, state.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("status = %s reason=%s", final.Status, final.Reason)
	}
	if got := fakes.provider.callCount(); got != 3 {
		t.Fatalf("model call count = %d, want 3", got)
	}
	session := fakes.storage.lastSession()
	for _, message := range session.Messages {
		if strings.Contains(message.Content, "stale draft") {
			t.Fatalf("failed attempt residue leaked into stored session: %#v", session.Messages)
		}
	}
	part := toolPartByCallIDInSession(session, "intent-1")
	if part == nil || part.State != "completed" || part.Result == nil {
		t.Fatalf("tool part = %#v; messages = %#v", part, session.Messages)
	}
}

// TestRunStartedEventCarriesSessionIdentity 钉住启动通知的身份完整性：
// 新建会话的运行，公布启动时必须已经带上会话标识——否则订阅方无法把它挂到
// 任何会话上，停止入口与运行占位都会凭空消失。
func TestRunStartedEventCarriesSessionIdentity(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "done"}}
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
	deadline := time.After(3 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("event stream closed before run_started")
			}
			if event.RunID != state.ID || event.Type != "run_started" {
				continue
			}
			snapshot, ok := event.Payload.(types.RunState)
			if !ok {
				t.Fatalf("run_started payload = %#v", event.Payload)
			}
			if strings.TrimSpace(snapshot.SessionID) == "" {
				t.Fatal("run_started must carry the session identity")
			}
			if strings.TrimSpace(snapshot.RoleID) == "" {
				t.Fatal("run_started must carry the role identity")
			}
			return
		case <-deadline:
			t.Fatal("run_started was never published")
		}
	}
}
