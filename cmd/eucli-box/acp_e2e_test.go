package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"eucli-box/pkg/launchconfig"
	"eucli-box/pkg/localrun"
	"eucli-box/pkg/types"
	acpsystem "eucli-box/src/acp-system"
)

const (
	acpE2EGatewayKey  = "acp-e2e-gateway-token"
	acpE2EUpstreamKey = "acp-e2e-upstream-token"
)

func TestACPCLIFlagsAndTargetResolution(t *testing.T) {
	t.Parallel()

	t.Run("parseCLIOptions parses ACP flags alongside existing flags", func(t *testing.T) {
		t.Parallel()

		opts, help, err := parseCLIOptions([]string{
			"-acp",
			"-acp-url", "http://127.0.0.1:9999",
			"-acp-key", "test-key",
			"-data-dir", "/tmp/box-acp-data",
			"-instance", "acp-dev",
			"-port", "18888",
		}, &bytes.Buffer{})
		if err != nil || help {
			t.Fatalf("parseCLIOptions() = %+v, help=%t, err=%v", opts, help, err)
		}
		if !opts.acp {
			t.Fatalf("expected opts.acp = true, got false")
		}
		if opts.acpURL != "http://127.0.0.1:9999" || opts.acpKey != "test-key" {
			t.Fatalf("unexpected ACP flags: url=%q key=%q", opts.acpURL, opts.acpKey)
		}
		if opts.dataDir != "/tmp/box-acp-data" || opts.instance != "acp-dev" || opts.port != "18888" {
			t.Fatalf("unexpected core flags: %+v", opts)
		}

		defaultOpts, help, err := parseCLIOptions([]string{"-instance", "plain-box"}, &bytes.Buffer{})
		if err != nil || help {
			t.Fatalf("parseCLIOptions(default) = %+v, help=%t, err=%v", defaultOpts, help, err)
		}
		if defaultOpts.acp || defaultOpts.acpURL != "" || defaultOpts.acpKey != "" {
			t.Fatalf("expected ACP flags empty by default, got %+v", defaultOpts)
		}
	})

	emptyEnv := func(string) string { return "" }

	t.Run("explicit HTTP acp-url converts to ws /ws/acp and uses explicit key", func(t *testing.T) {
		t.Parallel()

		got, err := resolveACPRelayTarget(cliOptions{
			acp:    true,
			acpURL: "http://127.0.0.1:9999",
			acpKey: "test-key",
		}, launchconfig.Config{}, t.TempDir(), emptyEnv)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget() error = %v", err)
		}
		if got.WSURL != "ws://127.0.0.1:9999/ws/acp" || got.Key != "test-key" {
			t.Fatalf("resolveACPRelayTarget() = %+v, want WSURL=ws://127.0.0.1:9999/ws/acp Key=test-key", got)
		}
	})

	t.Run("explicit ws /ws/acp URL is preserved cleanly", func(t *testing.T) {
		t.Parallel()

		got, err := resolveACPRelayTarget(cliOptions{
			acp:    true,
			acpURL: "ws://127.0.0.1:9999/ws/acp",
			acpKey: "ws-explicit-token",
		}, launchconfig.Config{}, t.TempDir(), emptyEnv)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget() error = %v", err)
		}
		if got.WSURL != "ws://127.0.0.1:9999/ws/acp" || got.Key != "ws-explicit-token" {
			t.Fatalf("resolveACPRelayTarget() = %+v, want WSURL=ws://127.0.0.1:9999/ws/acp Key=ws-explicit-token", got)
		}
	})

	t.Run("env vars work when flags omitted and flags override env vars", func(t *testing.T) {
		t.Parallel()

		env := map[string]string{
			envACPURL: "http://127.0.0.1:9876",
			envACPKey: "env-acp-token",
		}
		getenv := func(k string) string { return env[k] }

		fromEnv, err := resolveACPRelayTarget(cliOptions{acp: true}, launchconfig.Config{}, t.TempDir(), getenv)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget(env) error = %v", err)
		}
		if fromEnv.WSURL != "ws://127.0.0.1:9876/ws/acp" || fromEnv.Key != "env-acp-token" {
			t.Fatalf("fromEnv = %+v, want WSURL=ws://127.0.0.1:9876/ws/acp Key=env-acp-token", fromEnv)
		}

		fromFlags, err := resolveACPRelayTarget(cliOptions{
			acp:    true,
			acpURL: "ws://127.0.0.1:9999/ws/acp",
			acpKey: "flag-acp-token",
		}, launchconfig.Config{}, t.TempDir(), getenv)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget(flag override) error = %v", err)
		}
		if fromFlags.WSURL != "ws://127.0.0.1:9999/ws/acp" || fromFlags.Key != "flag-acp-token" {
			t.Fatalf("fromFlags = %+v, want WSURL=ws://127.0.0.1:9999/ws/acp Key=flag-acp-token", fromFlags)
		}
	})

	t.Run("fallback reads service-profile.json from -data-dir without creating or acquiring data.lock", func(t *testing.T) {
		t.Parallel()

		dataDir := filepath.Join(t.TempDir(), "box-flag", "data")
		writeACPTestServiceProfile(t, dataDir, 18765, "profile-flag-token")
		lockPath := mustACPDataLockPath(t, dataDir)

		got, err := resolveACPRelayTarget(cliOptions{
			acp:     true,
			dataDir: dataDir,
		}, launchconfig.Config{}, t.TempDir(), emptyEnv)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget(-data-dir) error = %v", err)
		}
		if got.WSURL != "ws://127.0.0.1:18765/ws/acp" || got.Key != "profile-flag-token" {
			t.Fatalf("got = %+v, want WSURL=ws://127.0.0.1:18765/ws/acp Key=profile-flag-token", got)
		}
		if _, statErr := os.Stat(lockPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("resolveACPRelayTarget must not create data.lock at %s (statErr=%v)", lockPath, statErr)
		}

		// Simulate a running single-instance Box holding data.lock; relay target resolution must still succeed.
		lock, err := localrun.AcquireDataLock(dataDir)
		if err != nil {
			t.Fatalf("AcquireDataLock() error = %v", err)
		}
		defer func() { _ = lock.Release() }()

		gotUnderLock, err := resolveACPRelayTarget(cliOptions{
			acp:     true,
			dataDir: dataDir,
		}, launchconfig.Config{}, t.TempDir(), emptyEnv)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget while data.lock is held error = %v", err)
		}
		if gotUnderLock != got {
			t.Fatalf("gotUnderLock = %+v, want %+v", gotUnderLock, got)
		}
	})

	t.Run("fallback reads service-profile.json from EUCLI_BOX_DATA_DIR without creating data.lock", func(t *testing.T) {
		t.Parallel()

		dataDir := filepath.Join(t.TempDir(), "box-env", "data")
		writeACPTestServiceProfile(t, dataDir, 18766, "profile-env-token")
		lockPath := mustACPDataLockPath(t, dataDir)

		getenv := func(k string) string {
			if k == envDataDir {
				return dataDir
			}
			return ""
		}
		got, err := resolveACPRelayTarget(cliOptions{acp: true}, launchconfig.Config{}, t.TempDir(), getenv)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget(EUCLI_BOX_DATA_DIR) error = %v", err)
		}
		if got.WSURL != "ws://127.0.0.1:18766/ws/acp" || got.Key != "profile-env-token" {
			t.Fatalf("got = %+v, want WSURL=ws://127.0.0.1:18766/ws/acp Key=profile-env-token", got)
		}
		if _, statErr := os.Stat(lockPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("resolveACPRelayTarget must not create data.lock at %s (statErr=%v)", lockPath, statErr)
		}
	})

	t.Run("fallback reads service-profile.json from launch.local.json without creating data.lock", func(t *testing.T) {
		t.Parallel()

		launchRoot := filepath.Join(t.TempDir(), "box-launch")
		dataDir := filepath.Join(launchRoot, "data")
		writeACPTestServiceProfile(t, dataDir, 18767, "profile-launch-token")
		lockPath := mustACPDataLockPath(t, dataDir)

		got, err := resolveACPRelayTarget(
			cliOptions{acp: true},
			launchconfig.Config{DataDir: launchRoot},
			t.TempDir(),
			emptyEnv,
		)
		if err != nil {
			t.Fatalf("resolveACPRelayTarget(launch.local.json) error = %v", err)
		}
		if got.WSURL != "ws://127.0.0.1:18767/ws/acp" || got.Key != "profile-launch-token" {
			t.Fatalf("got = %+v, want WSURL=ws://127.0.0.1:18767/ws/acp Key=profile-launch-token", got)
		}
		if _, statErr := os.Stat(lockPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("resolveACPRelayTarget must not create data.lock at %s (statErr=%v)", lockPath, statErr)
		}
	})

	t.Run("missing service-profile.json and no URL returns clear error", func(t *testing.T) {
		t.Parallel()

		missingDataDir := filepath.Join(t.TempDir(), "missing-profile", "data")
		if err := os.MkdirAll(missingDataDir, 0o755); err != nil {
			t.Fatalf("MkdirAll() error = %v", err)
		}

		_, err := resolveACPRelayTarget(cliOptions{
			acp:     true,
			dataDir: missingDataDir,
		}, launchconfig.Config{}, t.TempDir(), emptyEnv)
		if err == nil {
			t.Fatal("expected error when service-profile.json is missing and no URL is specified")
		}
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "not implemented") {
			t.Fatalf("expected clear target resolution error, got unimplemented stub: %v", err)
		}
		if !errors.Is(err, os.ErrNotExist) &&
			!strings.Contains(lower, "service-profile") &&
			!strings.Contains(lower, "acp-url") &&
			!strings.Contains(err.Error(), "画像") {
			t.Fatalf("expected clear error mentioning service-profile / acp-url / missing file, got: %v", err)
		}
	})
}

func TestACPEndToEndRealStack(t *testing.T) {
	stack := newACPE2EStack(t)

	t.Run("real /ws/acp full session lifecycle", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		client := dialACPWebSocketClient(t, stack.acpWSURL(), stack.gatewayKey)
		defer client.Close()

		var initResp acpsystem.InitializeResponse
		if err := client.Call(ctx, acpsystem.MethodInitialize, acpsystem.InitializeRequest{
			ProtocolVersion: acpsystem.ProtocolVersionV1,
			ClientInfo:      &acpsystem.Implementation{Name: "acp-e2e-suite", Version: "1.0.0"},
		}, &initResp); err != nil {
			t.Fatalf("initialize error = %v", err)
		}
		if initResp.ProtocolVersion != acpsystem.ProtocolVersionV1 {
			t.Fatalf("initialize protocolVersion = %d, want %d", initResp.ProtocolVersion, acpsystem.ProtocolVersionV1)
		}
		if !initResp.AgentCapabilities.LoadSession {
			t.Fatalf("initialize agentCapabilities.loadSession = false, want true")
		}
		if initResp.AgentCapabilities.SessionCapabilities == nil ||
			initResp.AgentCapabilities.SessionCapabilities.List == nil ||
			initResp.AgentCapabilities.SessionCapabilities.Delete == nil ||
			initResp.AgentCapabilities.SessionCapabilities.Title == nil {
			t.Fatalf("initialize missing expected sessionCapabilities: %+v", initResp.AgentCapabilities.SessionCapabilities)
		}

		var newResp acpsystem.NewSessionResponse
		if err := client.Call(ctx, acpsystem.MethodSessionNew, acpsystem.NewSessionRequest{
			CWD:        stack.wsDir,
			MCPServers: []json.RawMessage{},
		}, &newResp); err != nil {
			t.Fatalf("session/new error = %v", err)
		}
		if strings.TrimSpace(newResp.SessionID) == "" {
			t.Fatalf("session/new returned empty sessionId")
		}
		assertACPConfigOptionValue(t, newResp.ConfigOptions, acpsystem.ConfigIDRole, "role-workspace")
		assertACPConfigOptionExists(t, newResp.ConfigOptions, acpsystem.ConfigIDModel)
		assertACPConfigOptionExists(t, newResp.ConfigOptions, acpsystem.ConfigIDThoughtLevel)
		assertACPConfigOptionExists(t, newResp.ConfigOptions, acpsystem.ConfigIDStream)
		if newResp.Modes != nil && newResp.Modes.CurrentModeID != "role-workspace" {
			t.Fatalf("session/new modes.currentModeId = %q, want role-workspace", newResp.Modes.CurrentModeID)
		}

		// Verify workspace matching created a real workspace session under ws-acp-project + role-workspace.
		wsSessions, err := stack.storage.ListWorkspaceSessions(ctx, stack.workspaceID, "role-workspace")
		if err != nil {
			t.Fatalf("ListWorkspaceSessions() error = %v", err)
		}
		if len(wsSessions) == 0 {
			t.Fatalf("expected session/new with cwd=%s to persist a workspace session under %s/role-workspace", stack.wsDir, stack.workspaceID)
		}

		client.ClearNotifications()
		promptText := "Explain ACP lifecycle streaming"
		var promptResp acpsystem.PromptResponse
		if err := client.Call(ctx, acpsystem.MethodSessionPrompt, acpsystem.PromptRequest{
			SessionID: newResp.SessionID,
			Prompt:    []acpsystem.ContentBlock{{Type: "text", Text: promptText}},
		}, &promptResp); err != nil {
			t.Fatalf("session/prompt error = %v", err)
		}
		if promptResp.StopReason != acpsystem.StopReasonEndTurn {
			t.Fatalf("session/prompt stopReason = %q, want %q", promptResp.StopReason, acpsystem.StopReasonEndTurn)
		}

		thoughtText, msgText, _ := collectACPSessionChunkTexts(client.Notifications(), newResp.SessionID)
		if !strings.Contains(thoughtText, "Thinking:") || !strings.Contains(thoughtText, "analyzing request") {
			t.Fatalf("expected streamed agent_thought_chunk containing reasoning, got %q", thoughtText)
		}
		if !strings.Contains(msgText, "Answer for "+promptText) {
			t.Fatalf("expected streamed agent_message_chunk containing %q, got %q", "Answer for "+promptText, msgText)
		}

		var listResp acpsystem.ListSessionsResponse
		if err := client.Call(ctx, acpsystem.MethodSessionList, acpsystem.ListSessionsRequest{
			CWD: stack.wsDir,
		}, &listResp); err != nil {
			t.Fatalf("session/list error = %v", err)
		}
		if !containsACPSessionID(listResp.Sessions, newResp.SessionID) {
			t.Fatalf("session/list did not include %q: %+v", newResp.SessionID, listResp.Sessions)
		}

		const updatedTitle = "ACP Lifecycle Renamed Session"
		var titleResp acpsystem.SetSessionTitleResponse
		if err := client.Call(ctx, acpsystem.MethodSessionSetTitle, acpsystem.SetSessionTitleRequest{
			SessionID: newResp.SessionID,
			Title:     updatedTitle,
		}, &titleResp); err != nil {
			t.Fatalf("session/set_title error = %v", err)
		}
		if titleResp.Title != updatedTitle {
			t.Fatalf("session/set_title returned %q, want %q", titleResp.Title, updatedTitle)
		}

		var listAfterTitle acpsystem.ListSessionsResponse
		if err := client.Call(ctx, acpsystem.MethodSessionList, acpsystem.ListSessionsRequest{
			CWD: stack.wsDir,
		}, &listAfterTitle); err != nil {
			t.Fatalf("session/list after set_title error = %v", err)
		}
		foundTitle, ok := findACPSessionTitle(listAfterTitle.Sessions, newResp.SessionID)
		if !ok || foundTitle != updatedTitle {
			t.Fatalf("session/list after set_title found=%t title=%q, want %q", ok, foundTitle, updatedTitle)
		}

		// Close first WebSocket connection, reconnect on a fresh connection, and load history.
		client.Close()

		reconnected := dialACPWebSocketClient(t, stack.acpWSURL(), stack.gatewayKey)
		defer reconnected.Close()

		var reconnectInit acpsystem.InitializeResponse
		if err := reconnected.Call(ctx, acpsystem.MethodInitialize, acpsystem.InitializeRequest{
			ProtocolVersion: acpsystem.ProtocolVersionV1,
			ClientInfo:      &acpsystem.Implementation{Name: "acp-e2e-reconnect", Version: "1.0.0"},
		}, &reconnectInit); err != nil {
			t.Fatalf("reconnected initialize error = %v", err)
		}

		reconnected.ClearNotifications()
		var loadResp acpsystem.LoadSessionResponse
		if err := reconnected.Call(ctx, acpsystem.MethodSessionLoad, acpsystem.LoadSessionRequest{
			SessionID:  newResp.SessionID,
			CWD:        stack.wsDir,
			MCPServers: []json.RawMessage{},
		}, &loadResp); err != nil {
			t.Fatalf("session/load error = %v", err)
		}
		assertACPConfigOptionValue(t, loadResp.ConfigOptions, acpsystem.ConfigIDRole, "role-workspace")

		replayThought, replayMsg, replayUser := collectACPSessionChunkTexts(reconnected.Notifications(), newResp.SessionID)
		if !strings.Contains(replayUser, promptText) {
			t.Fatalf("session/load history replay missing user_message_chunk %q, got %q", promptText, replayUser)
		}
		if !strings.Contains(replayThought, "Thinking:") {
			t.Fatalf("session/load history replay missing agent_thought_chunk, got %q", replayThought)
		}
		if !strings.Contains(replayMsg, "Answer for "+promptText) {
			t.Fatalf("session/load history replay missing agent_message_chunk %q, got %q", "Answer for "+promptText, replayMsg)
		}

		var delResp acpsystem.DeleteSessionResponse
		if err := reconnected.Call(ctx, acpsystem.MethodSessionDelete, acpsystem.DeleteSessionRequest{
			SessionID: newResp.SessionID,
		}, &delResp); err != nil {
			t.Fatalf("session/delete error = %v", err)
		}

		var listAfterDelete acpsystem.ListSessionsResponse
		if err := reconnected.Call(ctx, acpsystem.MethodSessionList, acpsystem.ListSessionsRequest{
			CWD: stack.wsDir,
		}, &listAfterDelete); err != nil {
			t.Fatalf("session/list after delete error = %v", err)
		}
		if containsACPSessionID(listAfterDelete.Sessions, newResp.SessionID) {
			t.Fatalf("session/list still contains deleted session %q", newResp.SessionID)
		}
	})

	t.Run("two concurrent stdio relays to single Box instance", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		client1 := startACPStdioRelayClient(t, stack.acpWSURL(), stack.gatewayKey)
		defer client1.Close()

		client2 := startACPStdioRelayClient(t, stack.acpWSURL(), stack.gatewayKey)
		defer client2.Close()

		type relayOutcome struct {
			sessionID string
			thought   string
			message   string
			err       error
		}

		startBarrier := make(chan struct{})
		runClient := func(client *acpTestRPCClient, name string, prompt string) relayOutcome {
			<-startBarrier

			var initResp acpsystem.InitializeResponse
			if err := client.Call(ctx, acpsystem.MethodInitialize, acpsystem.InitializeRequest{
				ProtocolVersion: acpsystem.ProtocolVersionV1,
				ClientInfo:      &acpsystem.Implementation{Name: name, Version: "1.0.0"},
			}, &initResp); err != nil {
				return relayOutcome{err: fmt.Errorf("%s initialize: %w", name, err)}
			}

			var newResp acpsystem.NewSessionResponse
			if err := client.Call(ctx, acpsystem.MethodSessionNew, acpsystem.NewSessionRequest{
				CWD:        stack.wsDir,
				MCPServers: []json.RawMessage{},
			}, &newResp); err != nil {
				return relayOutcome{err: fmt.Errorf("%s session/new: %w", name, err)}
			}

			client.ClearNotifications()
			var promptResp acpsystem.PromptResponse
			if err := client.Call(ctx, acpsystem.MethodSessionPrompt, acpsystem.PromptRequest{
				SessionID: newResp.SessionID,
				Prompt:    []acpsystem.ContentBlock{{Type: "text", Text: prompt}},
			}, &promptResp); err != nil {
				return relayOutcome{err: fmt.Errorf("%s session/prompt: %w", name, err)}
			}
			if promptResp.StopReason != acpsystem.StopReasonEndTurn {
				return relayOutcome{err: fmt.Errorf("%s stopReason = %q, want %q", name, promptResp.StopReason, acpsystem.StopReasonEndTurn)}
			}
			thought, msg, _ := collectACPSessionChunkTexts(client.Notifications(), newResp.SessionID)
			return relayOutcome{
				sessionID: newResp.SessionID,
				thought:   thought,
				message:   msg,
			}
		}

		res1Ch := make(chan relayOutcome, 1)
		res2Ch := make(chan relayOutcome, 1)
		go func() { res1Ch <- runClient(client1, "stdio-client-1", "concurrent-alpha-request") }()
		go func() { res2Ch <- runClient(client2, "stdio-client-2", "concurrent-beta-request") }()
		close(startBarrier)

		res1 := <-res1Ch
		res2 := <-res2Ch
		if res1.err != nil {
			t.Fatalf("stdio relay client 1 failed: %v", res1.err)
		}
		if res2.err != nil {
			t.Fatalf("stdio relay client 2 failed: %v", res2.err)
		}
		if res1.sessionID == "" || res2.sessionID == "" || res1.sessionID == res2.sessionID {
			t.Fatalf("expected two distinct non-empty session IDs, got %q and %q", res1.sessionID, res2.sessionID)
		}
		if !strings.Contains(res1.message, "Answer for concurrent-alpha-request") {
			t.Fatalf("client 1 message = %q, want Answer for concurrent-alpha-request", res1.message)
		}
		if !strings.Contains(res2.message, "Answer for concurrent-beta-request") {
			t.Fatalf("client 2 message = %q, want Answer for concurrent-beta-request", res2.message)
		}

		// Both stdio clients share the same Box storage: client 2 sees client 1's session in session/list.
		var listResp acpsystem.ListSessionsResponse
		if err := client2.Call(ctx, acpsystem.MethodSessionList, acpsystem.ListSessionsRequest{
			CWD: stack.wsDir,
		}, &listResp); err != nil {
			t.Fatalf("client 2 session/list error = %v", err)
		}
		if !containsACPSessionID(listResp.Sessions, res1.sessionID) || !containsACPSessionID(listResp.Sessions, res2.sessionID) {
			t.Fatalf("client 2 session/list missing shared sessions (%q, %q): %+v", res1.sessionID, res2.sessionID, listResp.Sessions)
		}
	})

	t.Run("cancellation E2E", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		client := dialACPWebSocketClient(t, stack.acpWSURL(), stack.gatewayKey)
		defer client.Close()

		var initResp acpsystem.InitializeResponse
		if err := client.Call(ctx, acpsystem.MethodInitialize, acpsystem.InitializeRequest{
			ProtocolVersion: acpsystem.ProtocolVersionV1,
			ClientInfo:      &acpsystem.Implementation{Name: "acp-e2e-cancel", Version: "1.0.0"},
		}, &initResp); err != nil {
			t.Fatalf("initialize error = %v", err)
		}

		var newResp acpsystem.NewSessionResponse
		if err := client.Call(ctx, acpsystem.MethodSessionNew, acpsystem.NewSessionRequest{
			CWD:        stack.wsDir,
			MCPServers: []json.RawMessage{},
		}, &newResp); err != nil {
			t.Fatalf("session/new error = %v", err)
		}

		blockStarted := stack.llm.EnableBlocking()
		defer stack.llm.DisableBlocking()

		promptCh, err := client.StartCall(acpsystem.MethodSessionPrompt, acpsystem.PromptRequest{
			SessionID: newResp.SessionID,
			Prompt:    []acpsystem.ContentBlock{{Type: "text", Text: "long blocking task"}},
		})
		if err != nil {
			t.Fatalf("start blocking session/prompt error = %v", err)
		}

		select {
		case <-blockStarted:
		case early := <-promptCh:
			t.Fatalf("blocking prompt ended before stream started: err=%v result=%s", early.err, string(early.result))
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for blocking SSE stream to start")
		}

		cancelSentAt := time.Now()
		if err := client.Notify(acpsystem.MethodSessionCancel, acpsystem.CancelNotification{
			SessionID: newResp.SessionID,
		}); err != nil {
			t.Fatalf("send session/cancel notification error = %v", err)
		}

		var cancelOutcome acpRPCResult
		select {
		case cancelOutcome = <-promptCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for cancelled session/prompt response")
		}
		if cancelOutcome.err != nil {
			t.Fatalf("cancelled session/prompt returned RPC error = %v", cancelOutcome.err)
		}
		var cancelResp acpsystem.PromptResponse
		if err := json.Unmarshal(cancelOutcome.result, &cancelResp); err != nil {
			t.Fatalf("unmarshal cancelled PromptResponse error = %v (raw=%s)", err, string(cancelOutcome.result))
		}
		if cancelResp.StopReason != acpsystem.StopReasonCancelled {
			t.Fatalf("cancelled session/prompt stopReason = %q, want %q", cancelResp.StopReason, acpsystem.StopReasonCancelled)
		}
		if elapsed := time.Since(cancelSentAt); elapsed > 3*time.Second {
			t.Fatalf("cancellation took too long: %v", elapsed)
		}

		// Restore normal streaming and verify a follow-up prompt on the same session succeeds.
		stack.llm.DisableBlocking()
		client.ClearNotifications()

		followUpText := "follow-up after cancel"
		var followUpResp acpsystem.PromptResponse
		if err := client.Call(ctx, acpsystem.MethodSessionPrompt, acpsystem.PromptRequest{
			SessionID: newResp.SessionID,
			Prompt:    []acpsystem.ContentBlock{{Type: "text", Text: followUpText}},
		}, &followUpResp); err != nil {
			t.Fatalf("follow-up session/prompt error = %v", err)
		}
		if followUpResp.StopReason != acpsystem.StopReasonEndTurn {
			t.Fatalf("follow-up stopReason = %q, want %q", followUpResp.StopReason, acpsystem.StopReasonEndTurn)
		}
		_, followUpMsg, _ := collectACPSessionChunkTexts(client.Notifications(), newResp.SessionID)
		if !strings.Contains(followUpMsg, "Answer for "+followUpText) {
			t.Fatalf("follow-up message = %q, want Answer for %s", followUpMsg, followUpText)
		}
	})

	t.Run("zero regression on existing REST and /ws/events", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		httpClient := &http.Client{Timeout: 5 * time.Second}

		// 1. Existing REST GET /api/roles works identically with Bearer auth.
		rolesReq, err := http.NewRequestWithContext(ctx, http.MethodGet, stack.gateway.Endpoint()+"/api/roles", nil)
		if err != nil {
			t.Fatalf("NewRequest(GET /api/roles) error = %v", err)
		}
		rolesReq.Header.Set("Authorization", "Bearer "+stack.gatewayKey)
		rolesResp, err := httpClient.Do(rolesReq)
		if err != nil {
			t.Fatalf("GET /api/roles error = %v", err)
		}
		defer func() { _ = rolesResp.Body.Close() }()
		if rolesResp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(rolesResp.Body)
			t.Fatalf("GET /api/roles status = %d, body = %s", rolesResp.StatusCode, string(body))
		}
		var rolesPayload struct {
			Data []types.RoleSummary `json:"data"`
		}
		if err := json.NewDecoder(rolesResp.Body).Decode(&rolesPayload); err != nil {
			t.Fatalf("decode GET /api/roles error = %v", err)
		}
		seenRoles := map[string]bool{}
		for _, role := range rolesPayload.Data {
			seenRoles[role.ID] = true
		}
		if !seenRoles["role-default"] || !seenRoles["role-workspace"] {
			t.Fatalf("GET /api/roles missing seeded roles: %+v", rolesPayload.Data)
		}

		// 2. Existing WebSocket GET /ws/events streams real session change events identically.
		headers := http.Header{"Authorization": []string{"Bearer " + stack.gatewayKey}}
		eventsConn, wsResp, err := websocket.DefaultDialer.DialContext(ctx, stack.eventsWSURL(), headers)
		if wsResp != nil && wsResp.Body != nil {
			_ = wsResp.Body.Close()
		}
		if err != nil {
			t.Fatalf("dial /ws/events error = %v", err)
		}
		defer func() { _ = eventsConn.Close() }()

		// Give the server handler a brief moment to register its subscription on /ws/events.
		time.Sleep(50 * time.Millisecond)

		createReq, err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			stack.gateway.Endpoint()+"/api/roles/role-default/sessions/create",
			strings.NewReader(`{"title":"events-regression-probe"}`),
		)
		if err != nil {
			t.Fatalf("NewRequest(create session) error = %v", err)
		}
		createReq.Header.Set("Authorization", "Bearer "+stack.gatewayKey)
		createReq.Header.Set("Content-Type", "application/json")
		createResp, err := httpClient.Do(createReq)
		if err != nil {
			t.Fatalf("POST create session error = %v", err)
		}
		defer func() { _ = createResp.Body.Close() }()
		if createResp.StatusCode != http.StatusCreated && createResp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(createResp.Body)
			t.Fatalf("POST create session status = %d body = %s", createResp.StatusCode, string(body))
		}
		var createdSession struct {
			Data types.Session `json:"data"`
		}
		if err := json.NewDecoder(createResp.Body).Decode(&createdSession); err != nil {
			t.Fatalf("decode created session error = %v", err)
		}

		if err := eventsConn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatalf("SetReadDeadline() error = %v", err)
		}
		for {
			_, rawFrame, err := eventsConn.ReadMessage()
			if err != nil {
				t.Fatalf("reading /ws/events frame error = %v", err)
			}
			var event types.SessionChangeEvent
			if err := json.Unmarshal(rawFrame, &event); err != nil {
				continue
			}
			if event.Location.SessionID == createdSession.Data.ID {
				if event.ChangeType != types.SessionChangeSessionPersisted {
					t.Fatalf("/ws/events changeType = %q, want %q", event.ChangeType, types.SessionChangeSessionPersisted)
				}
				break
			}
		}
	})
}

// TestACPRelayRealBinarySubprocess 编译真实的 eucli-box 可执行文件，
// 在单实例主服务持有 data.lock 并写入 service-profile.json 的情况下，
// 以真实子进程方式启动 `eucli-box -acp -data-dir <dataDir>`，验证纯 NDJSON stdio 全链路且零撞锁。
func TestACPRelayRealBinarySubprocess(t *testing.T) {
	stack := newACPE2EStack(t)

	// 从主服务监听地址解析实际端口，并写入 service-profile.json，模拟真实单实例主服务。
	endpoint := stack.gateway.Endpoint()
	idx := strings.LastIndex(endpoint, ":")
	if idx < 0 {
		t.Fatalf("unexpected gateway endpoint: %q", endpoint)
	}
	port, err := strconv.Atoi(endpoint[idx+1:])
	if err != nil {
		t.Fatalf("parse gateway port from %q: %v", endpoint, err)
	}
	writeACPTestServiceProfile(t, stack.dataDir, port, stack.gatewayKey)

	binName := "eucli-box"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build eucli-box binary failed: %v\n%s", err, string(out))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, binPath, "-acp", "-data-dir", stack.dataDir)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe() error = %v", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe() error = %v", err)
	}
	stderrBuf := &acpLockedBuffer{}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		t.Fatalf("start eucli-box -acp subprocess: %v", err)
	}

	done := make(chan struct{})
	var waitErrMu sync.Mutex
	var waitErr error
	go func() {
		defer close(done)
		err := cmd.Wait()
		waitErrMu.Lock()
		waitErr = err
		waitErrMu.Unlock()
	}()

	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	client := newACPTestRPCClient(&acpNDJSONPipeConn{
		scanner: scanner,
		writer:  stdinPipe,
		reader:  stdoutPipe,
		cancel:  cancel,
		done:    done,
		relayErr: func() error {
			waitErrMu.Lock()
			defer waitErrMu.Unlock()
			return waitErr
		},
	})
	defer client.Close()

	var initResp acpsystem.InitializeResponse
	if err := client.Call(ctx, acpsystem.MethodInitialize, acpsystem.InitializeRequest{
		ProtocolVersion: acpsystem.ProtocolVersionV1,
		ClientInfo:      &acpsystem.Implementation{Name: "subprocess-acp-client", Version: "1.0.0"},
	}, &initResp); err != nil {
		t.Fatalf("subprocess initialize error = %v (stderr=%s)", err, stderrBuf.String())
	}
	if initResp.ProtocolVersion != acpsystem.ProtocolVersionV1 {
		t.Fatalf("subprocess protocolVersion = %d, want %d", initResp.ProtocolVersion, acpsystem.ProtocolVersionV1)
	}

	var newResp acpsystem.NewSessionResponse
	if err := client.Call(ctx, acpsystem.MethodSessionNew, acpsystem.NewSessionRequest{
		CWD:        stack.wsDir,
		MCPServers: []json.RawMessage{},
	}, &newResp); err != nil {
		t.Fatalf("subprocess session/new error = %v (stderr=%s)", err, stderrBuf.String())
	}

	client.ClearNotifications()
	var promptResp acpsystem.PromptResponse
	if err := client.Call(ctx, acpsystem.MethodSessionPrompt, acpsystem.PromptRequest{
		SessionID: newResp.SessionID,
		Prompt:    []acpsystem.ContentBlock{{Type: "text", Text: "subprocess-stdio-check"}},
	}, &promptResp); err != nil {
		t.Fatalf("subprocess session/prompt error = %v (stderr=%s)", err, stderrBuf.String())
	}
	if promptResp.StopReason != acpsystem.StopReasonEndTurn {
		t.Fatalf("subprocess stopReason = %q, want %q", promptResp.StopReason, acpsystem.StopReasonEndTurn)
	}
	_, msgText, _ := collectACPSessionChunkTexts(client.Notifications(), newResp.SessionID)
	if !strings.Contains(msgText, "Answer for subprocess-stdio-check") {
		t.Fatalf("subprocess message = %q, want Answer for subprocess-stdio-check", msgText)
	}

	// 关闭 stdin，验证子进程干净退出（退出码 0）。
	if err := stdinPipe.Close(); err != nil {
		t.Fatalf("close subprocess stdin: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("eucli-box -acp subprocess did not exit after stdin EOF (stderr=%s)", stderrBuf.String())
	}
	waitErrMu.Lock()
	exitErr := waitErr
	waitErrMu.Unlock()
	if exitErr != nil {
		t.Fatalf("eucli-box -acp subprocess exited with error: %v (stderr=%s)", exitErr, stderrBuf.String())
	}
}
