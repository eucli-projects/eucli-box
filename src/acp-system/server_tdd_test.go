package acpsystem

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

// ============================================================================
// 1. Initialize & Capabilities Negotiation
// ============================================================================

func TestACPInitializeAndCapabilities(t *testing.T) {
	fix := newDefaultACPFixture(t)
	if err := fix.system.Extensions().AdvertiseCapability("com.eucli/box", map[string]any{
		"relay":   true,
		"version": 1,
	}); err != nil {
		t.Fatalf("AdvertiseCapability failed: %v", err)
	}

	client := newTestACPClient(t, fix.system)
	entry := client.call(t, MethodInitialize, InitializeRequest{
		ProtocolVersion: 99, // client requests higher version; agent negotiates v1
		ClientInfo: &Implementation{
			Name:    "zed-acp",
			Version: "0.9.0",
		},
	}, nil)

	var resp InitializeResponse
	if err := json.Unmarshal(entry.Message.Result, &resp); err != nil {
		t.Fatalf("unmarshal InitializeResponse: %v", err)
	}
	if resp.ProtocolVersion != ProtocolVersionV1 {
		t.Fatalf("protocolVersion = %d, want %d", resp.ProtocolVersion, ProtocolVersionV1)
	}
	if resp.AgentInfo == nil || resp.AgentInfo.Name != "eucli-box" || resp.AgentInfo.Version != "0.1.36" {
		t.Fatalf("agentInfo = %#v, want name=eucli-box version=0.1.36", resp.AgentInfo)
	}
	if !resp.AgentCapabilities.LoadSession {
		t.Fatal("agentCapabilities.loadSession = false, want true")
	}
	if resp.AgentCapabilities.PromptCapabilities == nil ||
		!resp.AgentCapabilities.PromptCapabilities.Image ||
		!resp.AgentCapabilities.PromptCapabilities.EmbeddedContext {
		t.Fatalf("promptCapabilities = %#v, want image=true and embeddedContext=true", resp.AgentCapabilities.PromptCapabilities)
	}
	sc := resp.AgentCapabilities.SessionCapabilities
	if sc == nil || sc.List == nil || sc.Delete == nil || sc.Options == nil || sc.Title == nil || sc.Resume == nil || sc.Close == nil {
		t.Fatalf("sessionCapabilities = %#v, want list/delete/options/title/resume/close all advertised", sc)
	}

	// Verify wire JSON encodes each session capability as an object `{}` and preserves extension _meta.
	var rawResp map[string]any
	if err := json.Unmarshal(entry.Message.Result, &rawResp); err != nil {
		t.Fatalf("unmarshal raw initialize response: %v", err)
	}
	agentCaps, ok := rawResp["agentCapabilities"].(map[string]any)
	if !ok {
		t.Fatalf("missing agentCapabilities object in %#v", rawResp)
	}
	rawSessionCaps, ok := agentCaps["sessionCapabilities"].(map[string]any)
	if !ok {
		t.Fatalf("missing sessionCapabilities object in %#v", agentCaps)
	}
	for _, capKey := range []string{"list", "delete", "options", "title", "resume", "close"} {
		capObj, ok := rawSessionCaps[capKey].(map[string]any)
		if !ok {
			t.Fatalf("sessionCapabilities.%s = %#v, want JSON object {}", capKey, rawSessionCaps[capKey])
		}
		if len(capObj) != 0 {
			t.Fatalf("sessionCapabilities.%s = %#v, want empty object {}", capKey, capObj)
		}
	}

	meta, ok := agentCaps["_meta"].(map[string]any)
	if !ok {
		t.Fatalf("agentCapabilities._meta missing: %#v", agentCaps)
	}
	extCap, ok := meta["com.eucli/box"].(map[string]any)
	if !ok || extCap["relay"] != true {
		t.Fatalf("agentCapabilities._meta[\"com.eucli/box\"] = %#v, want relay=true", meta["com.eucli/box"])
	}
}

// ============================================================================
// 2. session/new Workspace Matching, Modes, ConfigOptions & Initial Config
// ============================================================================

func TestACPSessionNewWorkspaceMatchingAndConfigOptions(t *testing.T) {
	t.Run("longest_prefix_workspace_and_select_stream", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		client := newTestACPClient(t, fix.system)
		// Client does NOT advertise boolean config options.
		client.initialize(t, ClientCapabilities{})

		var resp NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{
			CWD:        "/repo/sub/deep/dir",
			MCPServers: []json.RawMessage{},
		}, &resp)

		if resp.SessionID == "" {
			t.Fatal("session/new returned empty sessionId")
		}
		stored := fix.sessions.onlySessionInScope(t, "ws-sub", "role-sub")
		if stored.WorkspaceID != "ws-sub" || stored.RoleID != "role-sub" {
			t.Fatalf("created session scope = (workspace=%q, role=%q), want (ws-sub, role-sub)", stored.WorkspaceID, stored.RoleID)
		}

		if resp.Modes == nil || resp.Modes.CurrentModeID != "role-sub" || !hasSessionMode(resp.Modes.AvailableModes, "role-sub") {
			t.Fatalf("modes = %#v, want currentModeId=role-sub in availableModes", resp.Modes)
		}

		roleOpt, ok := findConfigOption(resp.ConfigOptions, ConfigIDRole)
		if !ok || roleOpt.Category != ConfigCategoryMode || roleOpt.CurrentValue != "role-sub" {
			t.Fatalf("role config option = %#v (found=%v), want category=mode currentValue=role-sub", roleOpt, ok)
		}

		modelOpt, ok := findConfigOption(resp.ConfigOptions, ConfigIDModel)
		if !ok || modelOpt.Category != ConfigCategoryModel || modelOpt.CurrentValue != ModelValueDefault {
			t.Fatalf("model config option = %#v (found=%v), want category=model currentValue=default", modelOpt, ok)
		}
		if !hasSelectOptionValue(modelOpt.Options, ModelValueDefault) {
			t.Fatalf("model options %#v missing default", modelOpt.Options)
		}
		if _, ok := findSelectOptionMatching(modelOpt.Options, func(o SessionConfigSelectOption) bool {
			return strings.HasPrefix(o.Value, "group/") && strings.Contains(o.Value, "grp-1") && strings.Contains(o.Value, "smart")
		}); !ok {
			t.Fatalf("model options %#v missing group/... option for grp-1/smart", modelOpt.Options)
		}
		if _, ok := findSelectOptionMatching(modelOpt.Options, func(o SessionConfigSelectOption) bool {
			return strings.HasPrefix(o.Value, "provider/") && strings.Contains(o.Value, "prov-1") && strings.Contains(o.Value, "gpt-5")
		}); !ok {
			t.Fatalf("model options %#v missing provider/... option for prov-1/gpt-5", modelOpt.Options)
		}

		thoughtOpt, ok := findConfigOption(resp.ConfigOptions, ConfigIDThoughtLevel)
		if !ok || thoughtOpt.Category != ConfigCategoryThoughtLevel || !hasSelectOptionValue(thoughtOpt.Options, string(types.ReasoningEffortHigh)) {
			t.Fatalf("thought_level config option = %#v (found=%v), want category=thought_level with high option", thoughtOpt, ok)
		}

		streamOpt, ok := findConfigOption(resp.ConfigOptions, ConfigIDStream)
		if !ok || streamOpt.Category != ConfigCategoryModelConfig || streamOpt.Type != "select" || streamOpt.CurrentValue != StreamValueOn {
			t.Fatalf("stream config option = %#v (found=%v), want category=model_config type=select currentValue=on", streamOpt, ok)
		}
		if !hasSelectOptionValue(streamOpt.Options, StreamValueOn) || !hasSelectOptionValue(streamOpt.Options, StreamValueOff) {
			t.Fatalf("stream select options = %#v, want on and off", streamOpt.Options)
		}

		client.waitSessionUpdate(t, testEventTimeout, func(n SessionNotification) bool {
			return n.SessionID == resp.SessionID && hasAvailableCommand(n.Update, "compact")
		})
	})

	t.Run("unmatched_cwd_plain_session_boolean_stream_and_initial_config", func(t *testing.T) {
		fix := newDefaultACPFixture(t)
		client := newTestACPClient(t, fix.system)
		client.initialize(t, ClientCapabilities{
			Session: &ClientSessionCapabilities{
				ConfigOptions: &ClientConfigOptionsCapabilities{
					Boolean: &EmptyCapability{},
				},
			},
		})

		var resp NewSessionResponse
		client.call(t, MethodSessionNew, NewSessionRequest{
			CWD:        "/unmatched/dir",
			MCPServers: []json.RawMessage{},
			ConfigOptions: []InitialConfigOptionValue{
				{ConfigID: ConfigIDThoughtLevel, Value: string(types.ReasoningEffortHigh)},
				{ConfigID: ConfigIDStream, Type: "boolean", Value: false},
			},
		}, &resp)

		if resp.SessionID == "" {
			t.Fatal("session/new returned empty sessionId")
		}
		stored := fix.sessions.onlySessionInScope(t, "", "role-default")
		if stored.WorkspaceID != "" || stored.RoleID != "role-default" {
			t.Fatalf("created plain session = (workspace=%q, role=%q), want (\"\", role-default)", stored.WorkspaceID, stored.RoleID)
		}
		if stored.Metadata[types.SessionMetadataReasoningEffort] != string(types.ReasoningEffortHigh) {
			t.Fatalf("persisted reasoningEffort = %q, want high", stored.Metadata[types.SessionMetadataReasoningEffort])
		}
		if types.StreamEnabledFromSessionMetadata(stored.Metadata) {
			t.Fatalf("persisted streamEnabled = true, want false (metadata=%#v)", stored.Metadata)
		}

		if resp.Modes == nil || resp.Modes.CurrentModeID != "role-default" {
			t.Fatalf("modes = %#v, want currentModeId=role-default", resp.Modes)
		}
		for _, expectedRole := range []string{"role-default", "role-repo", "role-sub"} {
			if !hasSessionMode(resp.Modes.AvailableModes, expectedRole) {
				t.Fatalf("availableModes %#v missing %s", resp.Modes.AvailableModes, expectedRole)
			}
		}

		streamOpt, ok := findConfigOption(resp.ConfigOptions, ConfigIDStream)
		if !ok || streamOpt.Category != ConfigCategoryModelConfig || streamOpt.Type != "boolean" {
			t.Fatalf("stream config option = %#v (found=%v), want category=model_config type=boolean", streamOpt, ok)
		}
		boolVal, isBool := streamOpt.CurrentValue.(bool)
		if !isBool || boolVal {
			t.Fatalf("stream boolean currentValue = %#v, want false", streamOpt.CurrentValue)
		}

		thoughtOpt, ok := findConfigOption(resp.ConfigOptions, ConfigIDThoughtLevel)
		if !ok || thoughtOpt.CurrentValue != string(types.ReasoningEffortHigh) {
			t.Fatalf("thought_level currentValue = %#v, want high", thoughtOpt.CurrentValue)
		}

		client.waitSessionUpdate(t, testEventTimeout, func(n SessionNotification) bool {
			return n.SessionID == resp.SessionID && hasAvailableCommand(n.Update, "compact")
		})
	})
}

// ============================================================================
// 3. session/options Snapshot Without Side Effects
// ============================================================================

func TestACPSessionOptionsSnapshotDoesNotCreateSession(t *testing.T) {
	fix := newDefaultACPFixture(t)
	client := newTestACPClient(t, fix.system)
	client.initialize(t, ClientCapabilities{})

	var resp SessionOptionsResponse
	client.call(t, MethodSessionOptions, SessionOptionsRequest{
		CWD: "/repo/sub/app",
	}, &resp)

	if resp.Modes == nil || resp.Modes.CurrentModeID != "role-sub" || !hasSessionMode(resp.Modes.AvailableModes, "role-sub") {
		t.Fatalf("session/options modes = %#v, want currentModeId=role-sub", resp.Modes)
	}
	for _, id := range []string{ConfigIDRole, ConfigIDModel, ConfigIDThoughtLevel, ConfigIDStream} {
		if _, ok := findConfigOption(resp.ConfigOptions, id); !ok {
			t.Fatalf("session/options configOptions missing %q: %#v", id, resp.ConfigOptions)
		}
	}

	// Flush pipe with a read-only round-trip before asserting zero notifications.
	var listResp ListSessionsResponse
	client.call(t, MethodSessionList, ListSessionsRequest{}, &listResp)

	if fix.sessions.createdCount() != 0 || fix.sessions.totalSessionCount() != 0 {
		t.Fatalf("session/options created sessions: created=%d total=%d, want 0", fix.sessions.createdCount(), fix.sessions.totalSessionCount())
	}
	if updates := client.sessionUpdatesSnapshot(); len(updates) != 0 {
		t.Fatalf("session/options emitted %d session/update notifications, want 0: %#v", len(updates), updates)
	}
}

// ============================================================================
// 4. Session Lifecycle: list, load, resume, set_title, close, delete
// ============================================================================

func TestACPSessionLifecycleListLoadResumeTitleDeleteClose(t *testing.T) {
	fix := newDefaultACPFixture(t)
	client := newTestACPClient(t, fix.system)
	client.initialize(t, ClientCapabilities{})

	var newRepo NewSessionResponse
	client.call(t, MethodSessionNew, NewSessionRequest{
		CWD:        "/repo",
		MCPServers: []json.RawMessage{},
	}, &newRepo)

	var newPlain NewSessionResponse
	client.call(t, MethodSessionNew, NewSessionRequest{
		CWD:        "/unmatched/workspace",
		MCPServers: []json.RawMessage{},
	}, &newPlain)

	// List all sessions across workspaces & plain roles.
	var listAll ListSessionsResponse
	client.call(t, MethodSessionList, ListSessionsRequest{}, &listAll)
	if len(listAll.Sessions) != 2 {
		t.Fatalf("session/list all returned %d sessions, want 2: %#v", len(listAll.Sessions), listAll.Sessions)
	}
	foundRepo, foundPlain := false, false
	for _, s := range listAll.Sessions {
		if s.SessionID == newRepo.SessionID {
			foundRepo = true
		}
		if s.SessionID == newPlain.SessionID {
			foundPlain = true
		}
	}
	if !foundRepo || !foundPlain {
		t.Fatalf("session/list all = %#v, want both %s and %s", listAll.Sessions, newRepo.SessionID, newPlain.SessionID)
	}

	// Filter session/list by workspace CWD.
	var listFiltered ListSessionsResponse
	client.call(t, MethodSessionList, ListSessionsRequest{CWD: "/repo"}, &listFiltered)
	if len(listFiltered.Sessions) != 1 || listFiltered.Sessions[0].SessionID != newRepo.SessionID {
		t.Fatalf("session/list(cwd=/repo) = %#v, want only %s", listFiltered.Sessions, newRepo.SessionID)
	}

	// Seed persisted conversation history onto the repo session.
	storedRepo := fix.sessions.onlySessionInScope(t, "ws-repo", "role-repo")
	now := time.Now().UTC()
	fix.sessions.appendMessages("ws-repo", "role-repo", storedRepo.ID,
		types.Message{
			ID:        "msg-u1",
			Type:      "user",
			Content:   "Explain the architecture",
			CreatedAt: now,
			UpdatedAt: now,
		},
		types.Message{
			ID:              "msg-a1",
			Type:            "assistant",
			Content:         "The architecture uses decoupled systems.",
			ParentMessageID: "msg-u1",
			Parts: []types.MessagePart{
				{ID: "part-r1", Type: "reasoning", Text: "Recalling architecture overview."},
			},
			CreatedAt: now.Add(time.Second),
			UpdatedAt: now.Add(time.Second),
		},
	)

	// Fresh system + client verifies session/load replays persisted messages BEFORE response arrives.
	sysLoad, err := NewSystem(Config{AgentName: "eucli-box", AgentVersion: "0.1.36"}, fix.runtime, fix.sessions, fix.roles, fix.workspaces, fix.providers)
	if err != nil {
		t.Fatalf("NewSystem(load): %v", err)
	}
	clientLoad := newTestACPClient(t, sysLoad)
	clientLoad.initialize(t, ClientCapabilities{})

	var loadResp LoadSessionResponse
	loadEntry := clientLoad.call(t, MethodSessionLoad, LoadSessionRequest{
		SessionID:  newRepo.SessionID,
		CWD:        "/repo",
		MCPServers: []json.RawMessage{},
	}, &loadResp)

	if loadResp.Modes == nil || loadResp.Modes.CurrentModeID != "role-repo" {
		t.Fatalf("session/load modes = %#v, want currentModeId=role-repo", loadResp.Modes)
	}
	if len(loadResp.ConfigOptions) == 0 {
		t.Fatal("session/load returned empty configOptions")
	}

	updatesOnLoad := clientLoad.sessionUpdatesSnapshot()
	sawUserBeforeResp := false
	sawThoughtBeforeResp := false
	sawAgentBeforeResp := false
	for _, rec := range updatesOnLoad {
		if rec.Notification.SessionID != newRepo.SessionID {
			continue
		}
		if rec.WireSeq >= loadEntry.WireSeq {
			continue
		}
		switch updateTypeOf(rec.Notification.Update) {
		case "user_message_chunk":
			if strings.Contains(updateContentText(rec.Notification.Update), "Explain the architecture") {
				sawUserBeforeResp = true
			}
		case "agent_thought_chunk":
			if strings.Contains(updateContentText(rec.Notification.Update), "Recalling architecture overview.") {
				sawThoughtBeforeResp = true
			}
		case "agent_message_chunk":
			if strings.Contains(updateContentText(rec.Notification.Update), "The architecture uses decoupled systems.") {
				sawAgentBeforeResp = true
			}
		}
	}
	if !sawUserBeforeResp || !sawThoughtBeforeResp || !sawAgentBeforeResp {
		t.Fatalf("session/load must replay user/thought/assistant chunks BEFORE load response (wireSeq=%d); got user=%v thought=%v agent=%v updates=%#v",
			loadEntry.WireSeq, sawUserBeforeResp, sawThoughtBeforeResp, sawAgentBeforeResp, updatesOnLoad)
	}
	clientLoad.waitSessionUpdate(t, testEventTimeout, func(n SessionNotification) bool {
		return n.SessionID == newRepo.SessionID && hasAvailableCommand(n.Update, "compact")
	})

	// Fresh system + client verifies session/resume activates session WITHOUT replaying historical message chunks.
	sysResume, err := NewSystem(Config{AgentName: "eucli-box", AgentVersion: "0.1.36"}, fix.runtime, fix.sessions, fix.roles, fix.workspaces, fix.providers)
	if err != nil {
		t.Fatalf("NewSystem(resume): %v", err)
	}
	clientResume := newTestACPClient(t, sysResume)
	clientResume.initialize(t, ClientCapabilities{})

	var resumeResp ResumeSessionResponse
	clientResume.call(t, MethodSessionResume, ResumeSessionRequest{
		SessionID: newRepo.SessionID,
		CWD:       "/repo",
	}, &resumeResp)
	if resumeResp.Modes == nil || resumeResp.Modes.CurrentModeID != "role-repo" {
		t.Fatalf("session/resume modes = %#v, want currentModeId=role-repo", resumeResp.Modes)
	}
	// Flush wire with session/list and assert zero replayed message chunks.
	var flushList ListSessionsResponse
	clientResume.call(t, MethodSessionList, ListSessionsRequest{}, &flushList)
	for _, rec := range clientResume.sessionUpdatesSnapshot() {
		kind := updateTypeOf(rec.Notification.Update)
		if kind == "user_message_chunk" || kind == "agent_message_chunk" || kind == "agent_thought_chunk" {
			t.Fatalf("session/resume must NOT replay historical chunks, got %s: %#v", kind, rec.Notification.Update)
		}
	}

	// session/set_title updates storage title and emits session_info_update.
	var titleResp SetSessionTitleResponse
	clientResume.call(t, MethodSessionSetTitle, SetSessionTitleRequest{
		SessionID: newRepo.SessionID,
		Title:     "Renamed Repo Thread",
	}, &titleResp)
	if titleResp.Title != "Renamed Repo Thread" {
		t.Fatalf("session/set_title response title = %q, want %q", titleResp.Title, "Renamed Repo Thread")
	}
	reloaded, err := fix.sessions.LoadWorkspaceSession(context.Background(), "ws-repo", "role-repo", storedRepo.ID)
	if err != nil || reloaded.Title != "Renamed Repo Thread" {
		t.Fatalf("stored session title = %q (err=%v), want %q", reloaded.Title, err, "Renamed Repo Thread")
	}
	clientResume.waitSessionUpdate(t, testEventTimeout, func(n SessionNotification) bool {
		if n.SessionID != newRepo.SessionID || updateTypeOf(n.Update) != "session_info_update" {
			return false
		}
		title, _ := n.Update["title"].(string)
		return title == "Renamed Repo Thread"
	})

	// session/close cancels any active run and closes session handle.
	runStartedCh := make(chan string, 1)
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
			runStartedCh <- runID
		}()
		return state, nil
	}

	_, promptRespCh, err := clientResume.callAsync(MethodSessionPrompt, PromptRequest{
		SessionID: newRepo.SessionID,
		Prompt:    []ContentBlock{{Type: "text", Text: "long running task"}},
	})
	if err != nil {
		t.Fatalf("callAsync session/prompt: %v", err)
	}
	activeRunID := waitChan(t, runStartedCh, "run_started before session/close", testEventTimeout)

	var closeResp CloseSessionResponse
	clientResume.call(t, MethodSessionClose, CloseSessionRequest{
		SessionID: newRepo.SessionID,
	}, &closeResp)

	cancelledID := waitChan(t, fix.runtime.cancelCh, "CancelRun triggered by session/close", testEventTimeout)
	if cancelledID != activeRunID {
		t.Fatalf("CancelRun ID = %q, want %q", cancelledID, activeRunID)
	}
	// The in-flight prompt must also settle promptly without hanging.
	_ = clientResume.waitResponse(t, MethodSessionPrompt, promptRespCh, testEventTimeout)

	// session/delete removes session from storage; subsequent session/load returns -32002.
	var deleteResp DeleteSessionResponse
	clientResume.call(t, MethodSessionDelete, DeleteSessionRequest{
		SessionID: newRepo.SessionID,
	}, &deleteResp)

	if _, err := fix.sessions.LoadWorkspaceSession(context.Background(), "ws-repo", "role-repo", storedRepo.ID); err == nil {
		t.Fatal("deleted session still exists in storage")
	}

	rpcErr := clientResume.callExpectError(t, MethodSessionLoad, LoadSessionRequest{
		SessionID:  newRepo.SessionID,
		CWD:        "/repo",
		MCPServers: []json.RawMessage{},
	})
	if rpcErr.Code != ErrCodeResourceNotFound {
		t.Fatalf("loading deleted session error code = %d, want %d (message=%q)", rpcErr.Code, ErrCodeResourceNotFound, rpcErr.Message)
	}
}

// ============================================================================
// 5. Config Options Persistence & Legacy Mode Switching
// ============================================================================

func TestACPSessionConfigOptionsAndLegacyModeSwitching(t *testing.T) {
	fix := newDefaultACPFixture(t)
	client := newTestACPClient(t, fix.system)
	client.initialize(t, ClientCapabilities{})

	var newResp NewSessionResponse
	client.call(t, MethodSessionNew, NewSessionRequest{
		CWD:        "/plain/dir",
		MCPServers: []json.RawMessage{},
	}, &newResp)
	extSessionID := newResp.SessionID

	modelOpt, ok := findConfigOption(newResp.ConfigOptions, ConfigIDModel)
	if !ok {
		t.Fatalf("session/new missing model config option: %#v", newResp.ConfigOptions)
	}
	providerModelOpt, ok := findSelectOptionMatching(modelOpt.Options, func(o SessionConfigSelectOption) bool {
		return strings.HasPrefix(o.Value, "provider/") && strings.Contains(o.Value, "prov-1") && strings.Contains(o.Value, "gpt-5")
	})
	if !ok {
		t.Fatalf("missing provider model option in %#v", modelOpt.Options)
	}
	groupModelOpt, ok := findSelectOptionMatching(modelOpt.Options, func(o SessionConfigSelectOption) bool {
		return strings.HasPrefix(o.Value, "group/") && strings.Contains(o.Value, "grp-1") && strings.Contains(o.Value, "smart")
	})
	if !ok {
		t.Fatalf("missing group model option in %#v", modelOpt.Options)
	}

	// 1. Model override persistence + config_option_update notification.
	updatesBefore := len(client.sessionUpdatesSnapshot())
	var setModelResp SetSessionConfigOptionResponse
	client.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: extSessionID,
		ConfigID:  ConfigIDModel,
		Value:     mustRawJSON(t, providerModelOpt.Value),
	}, &setModelResp)
	if updatedModel, ok := findConfigOption(setModelResp.ConfigOptions, ConfigIDModel); !ok || updatedModel.CurrentValue != providerModelOpt.Value {
		t.Fatalf("after setting provider model, option = %#v, want %q", updatedModel, providerModelOpt.Value)
	}
	stored := fix.sessions.onlySessionInScope(t, "", "role-default")
	override, hasOverride := types.ModelOverrideFromSessionMetadata(stored.Metadata)
	if !hasOverride || override.Kind != types.ModelCoordinateKindProvider || override.ProviderID != "prov-1" || override.ModelID != "gpt-5" {
		t.Fatalf("persisted ModelOverride = %#v (ok=%v), want provider prov-1/gpt-5", override, hasOverride)
	}
	client.waitSessionUpdate(t, testEventTimeout, func(n SessionNotification) bool {
		return n.SessionID == extSessionID && updateTypeOf(n.Update) == "config_option_update"
	})

	// Switch to model group override and verify persistence.
	var setGroupResp SetSessionConfigOptionResponse
	client.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: extSessionID,
		ConfigID:  ConfigIDModel,
		Value:     mustRawJSON(t, groupModelOpt.Value),
	}, &setGroupResp)
	stored = fix.sessions.onlySessionInScope(t, "", "role-default")
	override, hasOverride = types.ModelOverrideFromSessionMetadata(stored.Metadata)
	if !hasOverride || override.Kind != types.ModelCoordinateKindGroup || override.GroupID != "grp-1" || override.ModelID != "smart" {
		t.Fatalf("persisted group ModelOverride = %#v (ok=%v), want model_group grp-1/smart", override, hasOverride)
	}

	// 2. Thought level persistence + config_option_update.
	var setThoughtResp SetSessionConfigOptionResponse
	client.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: extSessionID,
		ConfigID:  ConfigIDThoughtLevel,
		Value:     mustRawJSON(t, string(types.ReasoningEffortXHigh)),
	}, &setThoughtResp)
	if opt, ok := findConfigOption(setThoughtResp.ConfigOptions, ConfigIDThoughtLevel); !ok || opt.CurrentValue != string(types.ReasoningEffortXHigh) {
		t.Fatalf("after setting thought_level, option = %#v, want xhigh", opt)
	}
	stored = fix.sessions.onlySessionInScope(t, "", "role-default")
	if stored.Metadata[types.SessionMetadataReasoningEffort] != string(types.ReasoningEffortXHigh) {
		t.Fatalf("persisted reasoningEffort = %q, want xhigh", stored.Metadata[types.SessionMetadataReasoningEffort])
	}

	// 3. Stream toggle via select ("off"/"on") AND boolean (false/true).
	var setStreamOff SetSessionConfigOptionResponse
	client.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: extSessionID,
		ConfigID:  ConfigIDStream,
		Value:     mustRawJSON(t, StreamValueOff),
	}, &setStreamOff)
	stored = fix.sessions.onlySessionInScope(t, "", "role-default")
	if types.StreamEnabledFromSessionMetadata(stored.Metadata) {
		t.Fatalf("expected streamEnabled=false after setting 'off'")
	}
	var setStreamOn SetSessionConfigOptionResponse
	client.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: extSessionID,
		ConfigID:  ConfigIDStream,
		Value:     mustRawJSON(t, StreamValueOn),
	}, &setStreamOn)
	stored = fix.sessions.onlySessionInScope(t, "", "role-default")
	if !types.StreamEnabledFromSessionMetadata(stored.Metadata) {
		t.Fatalf("expected streamEnabled=true after setting 'on'")
	}

	// Boolean client verifies boolean false/true values persist StreamEnabled too.
	boolClient := newTestACPClient(t, fix.system)
	boolClient.initialize(t, ClientCapabilities{
		Session: &ClientSessionCapabilities{
			ConfigOptions: &ClientConfigOptionsCapabilities{
				Boolean: &EmptyCapability{},
			},
		},
	})
	var boolSess NewSessionResponse
	boolClient.call(t, MethodSessionNew, NewSessionRequest{
		CWD:        "/repo",
		MCPServers: []json.RawMessage{},
	}, &boolSess)
	var setBoolFalse SetSessionConfigOptionResponse
	boolClient.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: boolSess.SessionID,
		ConfigID:  ConfigIDStream,
		Type:      "boolean",
		Value:     mustRawJSON(t, false),
	}, &setBoolFalse)
	if opt, ok := findConfigOption(setBoolFalse.ConfigOptions, ConfigIDStream); !ok || opt.CurrentValue != false {
		t.Fatalf("boolean stream off option = %#v, want currentValue=false", opt)
	}
	storedBool := fix.sessions.onlySessionInScope(t, "ws-repo", "role-repo")
	if types.StreamEnabledFromSessionMetadata(storedBool.Metadata) {
		t.Fatal("expected streamEnabled=false after boolean false")
	}
	var setBoolTrue SetSessionConfigOptionResponse
	boolClient.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: boolSess.SessionID,
		ConfigID:  ConfigIDStream,
		Type:      "boolean",
		Value:     mustRawJSON(t, true),
	}, &setBoolTrue)
	if opt, ok := findConfigOption(setBoolTrue.ConfigOptions, ConfigIDStream); !ok || opt.CurrentValue != true {
		t.Fatalf("boolean stream on option = %#v, want currentValue=true", opt)
	}
	storedBool = fix.sessions.onlySessionInScope(t, "ws-repo", "role-repo")
	if !types.StreamEnabledFromSessionMetadata(storedBool.Metadata) {
		t.Fatal("expected streamEnabled=true after boolean true")
	}

	// Verify config_option_update notifications were emitted for option mutations.
	if after := client.sessionUpdatesSnapshot(); len(after) <= updatesBefore {
		t.Fatalf("expected config_option_update notifications after config changes")
	}

	// 4. Role switch on brand-new empty session via session/set_config_option AND legacy session/set_mode.
	var setRoleResp SetSessionConfigOptionResponse
	client.call(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: extSessionID,
		ConfigID:  ConfigIDRole,
		Value:     mustRawJSON(t, "role-repo"),
	}, &setRoleResp)
	if opt, ok := findConfigOption(setRoleResp.ConfigOptions, ConfigIDRole); !ok || opt.CurrentValue != "role-repo" {
		t.Fatalf("after role switch via set_config_option, role option = %#v, want role-repo", opt)
	}

	// Legacy session/set_mode rebinds the still-empty session to role-sub while keeping extSessionID usable.
	var setModeResp SetSessionModeResponse
	client.call(t, MethodSessionSetMode, SetSessionModeRequest{
		SessionID: extSessionID,
		ModeID:    "role-sub",
	}, &setModeResp)
	client.waitSessionUpdate(t, testEventTimeout, func(n SessionNotification) bool {
		if n.SessionID != extSessionID || updateTypeOf(n.Update) != "current_mode_update" {
			return false
		}
		modeID, _ := n.Update["currentModeId"].(string)
		return modeID == "role-sub"
	})

	// Run a prompt on extSessionID: verifies runtime receives RoleID="role-sub" and appends messages.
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
		fix.sessions.appendMessages(req.WorkspaceID, req.RoleID, req.SessionID,
			types.Message{ID: "m-u1", Type: "user", Content: req.Message, CreatedAt: now, UpdatedAt: now},
			types.Message{ID: "m-a1", Type: "assistant", Content: "Ack from role-sub", CreatedAt: now, UpdatedAt: now},
		)
		go func() {
			rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_started", Payload: state})
			done := state
			done.Status = types.RunStatusCompleted
			rt.setRunState(done)
			rt.publish(types.RunEvent{RunID: runID, WorkspaceID: req.WorkspaceID, Type: "run_completed", Payload: done})
		}()
		return state, nil
	}

	var promptResp PromptResponse
	client.call(t, MethodSessionPrompt, PromptRequest{
		SessionID: extSessionID,
		Prompt:    []ContentBlock{{Type: "text", Text: "hello rebound role"}},
	}, &promptResp)
	if promptResp.StopReason != StopReasonEndTurn {
		t.Fatalf("prompt after role rebind stopReason = %q, want %q", promptResp.StopReason, StopReasonEndTurn)
	}
	startedReq := waitChan(t, fix.runtime.startCh, "StartRun after role rebind", testEventTimeout)
	if startedReq.RoleID != "role-sub" {
		t.Fatalf("StartRun RoleID after rebind = %q, want role-sub", startedReq.RoleID)
	}

	// Switching role AFTER messages exist MUST fail with -32602 Invalid params.
	roleErr := client.callExpectError(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
		SessionID: extSessionID,
		ConfigID:  ConfigIDRole,
		Value:     mustRawJSON(t, "role-default"),
	})
	if roleErr.Code != ErrCodeInvalidParams {
		t.Fatalf("role switch via set_config_option after messages error code = %d, want %d (%q)", roleErr.Code, ErrCodeInvalidParams, roleErr.Message)
	}

	modeErr := client.callExpectError(t, MethodSessionSetMode, SetSessionModeRequest{
		SessionID: extSessionID,
		ModeID:    "role-default",
	})
	if modeErr.Code != ErrCodeInvalidParams {
		t.Fatalf("role switch via set_mode after messages error code = %d, want %d (%q)", modeErr.Code, ErrCodeInvalidParams, modeErr.Message)
	}

	// 5. Unknown configId or disallowed value MUST return -32602 Invalid params.
	invalidCases := []struct {
		name     string
		configID string
		value    any
	}{
		{name: "unknown_config_id", configID: "does_not_exist", value: "foo"},
		{name: "disallowed_thought_level", configID: ConfigIDThoughtLevel, value: "ultra_invalid"},
		{name: "disallowed_model", configID: ConfigIDModel, value: "provider/missing/model"},
		{name: "disallowed_stream", configID: ConfigIDStream, value: "maybe"},
	}
	for _, tc := range invalidCases {
		errObj := client.callExpectError(t, MethodSessionSetConfigOption, SetSessionConfigOptionRequest{
			SessionID: extSessionID,
			ConfigID:  tc.configID,
			Value:     mustRawJSON(t, tc.value),
		})
		if errObj.Code != ErrCodeInvalidParams {
			t.Fatalf("%s error code = %d, want %d (message=%q)", tc.name, errObj.Code, ErrCodeInvalidParams, errObj.Message)
		}
	}
}
