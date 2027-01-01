package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"devtools/common/localinst"
	"devtools/eucli-testdata/engine"
	"devtools/eucli-testdata/presets"
	"eucli-box/pkg/types"
	datastorage "eucli-box/src/data-storage-system"
)

func TestHelpFlagMentionsMockLLM(t *testing.T) {
	t.Parallel()

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := run(context.Background(), []string{"--help"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run(--help) exit code = %d, stderr = %q", code, stderr.String())
	}
	usage := stdout.String()
	for _, required := range []string{"--with-mock-llm", "--mock-llm-port"} {
		if !strings.Contains(usage, required) {
			t.Fatalf("usage missing %q:\n%s", required, usage)
		}
	}
}

func TestParseOptionsMockLLMFlags(t *testing.T) {
	t.Parallel()

	defaults, err := ParseOptions(nil)
	if err != nil {
		t.Fatalf("ParseOptions(nil) failed: %v", err)
	}
	if defaults.WithMockLLM || defaults.MockLLMPort != 0 {
		t.Fatalf("unexpected mock LLM defaults: %+v", defaults)
	}

	opts, err := ParseOptions([]string{"--with-mock-llm"})
	if err != nil {
		t.Fatalf("ParseOptions(--with-mock-llm) failed: %v", err)
	}
	if !opts.WithMockLLM || opts.MockLLMPort != 0 {
		t.Fatalf("unexpected parsed mock options: %+v", opts)
	}

	optsWithPort, err := ParseOptions([]string{"--with-mock-llm", "--mock-llm-port", "18088"})
	if err != nil {
		t.Fatalf("ParseOptions(--with-mock-llm --mock-llm-port 18088) failed: %v", err)
	}
	if !optsWithPort.WithMockLLM || optsWithPort.MockLLMPort != 18088 {
		t.Fatalf("unexpected parsed mock port options: %+v", optsWithPort)
	}

	invalidCases := []struct {
		name string
		args []string
	}{
		{name: "mock_port_without_flag", args: []string{"--mock-llm-port", "18088"}},
		{name: "mock_port_negative", args: []string{"--with-mock-llm", "--mock-llm-port", "-1"}},
		{name: "mock_port_privileged", args: []string{"--with-mock-llm", "--mock-llm-port", "80"}},
		{name: "mock_port_below_1024", args: []string{"--with-mock-llm", "--mock-llm-port", "1023"}},
		{name: "mock_port_above_65535", args: []string{"--with-mock-llm", "--mock-llm-port", "65536"}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseOptions(tc.args); err == nil {
				t.Fatalf("ParseOptions(%v) succeeded, expected error", tc.args)
			}
		})
	}
}

func TestReadyStatusWithMockLLMFields(t *testing.T) {
	t.Parallel()

	status := ReadyStatus{
		App:                  AppName,
		Branch:               "feat/mock",
		Instance:             "preview-mock",
		PID:                  100,
		DataDir:              `C:\tmp\data`,
		URL:                  "http://127.0.0.1:18080",
		Port:                 18080,
		AccessKey:            "secret-key",
		Preset:               presets.StudioShowcase,
		MockLLMURL:           "http://127.0.0.1:19090",
		MockOpenAIBaseURL:    "http://127.0.0.1:19090/openai/v1",
		MockAnthropicBaseURL: "http://127.0.0.1:19090/anthropic/v1",
	}

	payload, err := MarshalStatusCompact(status)
	if err != nil {
		t.Fatalf("MarshalStatusCompact failed: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("unmarshal payload failed: %v", err)
	}
	if raw["mockLlmUrl"] != status.MockLLMURL ||
		raw["mockOpenaiBaseUrl"] != status.MockOpenAIBaseURL ||
		raw["mockAnthropicBaseUrl"] != status.MockAnthropicBaseURL {
		t.Fatalf("unexpected mock URL fields in status JSON: %s", string(payload))
	}
}

func TestRewireAPIProvidersToMockLLM(t *testing.T) {
	t.Parallel()

	repoRoot, err := localinst.FindRepoRoot(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("FindRepoRoot failed: %v", err)
	}
	const (
		openAIURL    = "http://127.0.0.1:19991/openai/v1"
		anthropicURL = "http://127.0.0.1:19991/anthropic/v1"
	)

	t.Run("empty_dir_returns_zero_without_error", func(t *testing.T) {
		count, err := rewireAPIProvidersToMockLLM(context.Background(), t.TempDir(), openAIURL, anthropicURL)
		if err != nil {
			t.Fatalf("rewireAPIProvidersToMockLLM on empty dir failed: %v", err)
		}
		if count != 0 {
			t.Fatalf("rewired count = %d, want 0", count)
		}
	})

	t.Run("rewires_api_providers_by_protocol_and_preserves_plugin_providers", func(t *testing.T) {
		dataDir := filepath.Join(t.TempDir(), "data")
		_, err := engine.Generate(context.Background(), engine.GenerateRequest{
			OutDir:   dataDir,
			RepoRoot: repoRoot,
			Seed:     defaultPreviewSeed,
			Preset:   presets.ProviderPluginsReady,
			Mode:     engine.WriteModeFresh,
			Scale:    1,
		})
		if err != nil {
			t.Fatalf("seed provider-plugins-ready failed: %v", err)
		}

		count, err := rewireAPIProvidersToMockLLM(context.Background(), dataDir, openAIURL, anthropicURL)
		if err != nil {
			t.Fatalf("rewireAPIProvidersToMockLLM failed: %v", err)
		}
		if count == 0 {
			t.Fatal("expected at least one API provider to be rewired")
		}

		storage, err := datastorage.NewSystem(datastorage.Config{RootDir: dataDir})
		if err != nil {
			t.Fatalf("open datastorage failed: %v", err)
		}
		summaries, err := storage.ListProviders(context.Background())
		if err != nil {
			t.Fatalf("ListProviders failed: %v", err)
		}
		sawOpenAI, sawAnthropic, sawPlugin := false, false, false
		for _, summary := range summaries {
			provider, err := storage.LoadProvider(context.Background(), summary.ID)
			if err != nil {
				t.Fatalf("LoadProvider(%s) failed: %v", summary.ID, err)
			}
			if provider.ConnectionMode == types.ProviderConnectionModePlugin {
				sawPlugin = true
				if provider.BaseURL != "" {
					t.Fatalf("plugin provider %s should not get BaseURL rewritten, got %q", provider.ID, provider.BaseURL)
				}
				continue
			}
			switch provider.Protocol {
			case types.ProviderProtocolAnthropicLatest, types.ProviderProtocolAnthropicLegacy:
				sawAnthropic = true
				if provider.BaseURL != anthropicURL {
					t.Fatalf("anthropic provider %s BaseURL = %q, want %q", provider.ID, provider.BaseURL, anthropicURL)
				}
			default:
				sawOpenAI = true
				if provider.BaseURL != openAIURL {
					t.Fatalf("openai provider %s BaseURL = %q, want %q", provider.ID, provider.BaseURL, openAIURL)
				}
			}
		}
		if !sawOpenAI || !sawAnthropic || !sawPlugin {
			t.Fatalf("expected openai(%v), anthropic(%v), and plugin(%v) providers in test fixture", sawOpenAI, sawAnthropic, sawPlugin)
		}
	})
}

func TestPreviewWithMockLLMEndToEnd(t *testing.T) {
	repoRoot, err := localinst.FindRepoRoot(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("FindRepoRoot failed: %v", err)
	}
	previewExe := buildPreviewBinary(t, repoRoot)
	boxExe, cleanupBox, err := localinst.BuildTempBox(repoRoot, "dev-preview-mock-test-box")
	if err != nil {
		t.Fatalf("BuildTempBox failed: %v", err)
	}
	t.Cleanup(cleanupBox)

	session := startPreviewSubprocessWithMock(t, previewExe,
		"--root", repoRoot,
		"--preset", presets.StudioShowcase,
		"--with-mock-llm",
		"--no-build",
		"--exe", boxExe,
		"--stop-on-stdin-eof",
	)

	status := session.status
	if status.MockLLMURL == "" || status.MockOpenAIBaseURL == "" || status.MockAnthropicBaseURL == "" {
		t.Fatalf("expected non-empty mock LLM URLs in status: %+v", status)
	}
	mockPort, ok := parsePortFromEndpoint(status.MockLLMURL)
	if !ok {
		t.Fatalf("cannot parse mock LLM port from %q", status.MockLLMURL)
	}

	// 1. 核验内置 mock LLM 健康端点可用
	healthCode, _ := httpGet(t, status.MockLLMURL+"/health", "")
	if healthCode != http.StatusOK {
		t.Fatalf("GET %s/health = %d, want 200", status.MockLLMURL, healthCode)
	}

	// 2. 核验真实角色列表，并挑一个预置角色直接发起真实对话获得假供应商回复
	rolesCode, rolesBody := httpGet(t, status.URL+"/api/roles", status.AccessKey)
	if rolesCode != http.StatusOK {
		t.Fatalf("GET /api/roles = %d, body = %s", rolesCode, string(rolesBody))
	}
	var rolesResp struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rolesBody, &rolesResp); err != nil || len(rolesResp.Data) == 0 {
		t.Fatalf("unexpected roles payload: err=%v body=%s", err, string(rolesBody))
	}
	roleID := rolesResp.Data[0].ID

	createCode, createBody := httpPostJSON(t, status.URL+"/api/roles/"+roleID+"/sessions/create", status.AccessKey, map[string]any{
		"title": "mock-llm 联调验证",
	})
	if createCode != http.StatusOK && createCode != http.StatusCreated {
		t.Fatalf("create session = %d, body = %s", createCode, string(createBody))
	}
	var sessionResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(createBody, &sessionResp); err != nil || sessionResp.Data.ID == "" {
		t.Fatalf("parse created session failed: err=%v body=%s", err, string(createBody))
	}
	sessionID := sessionResp.Data.ID

	runCode, runBody := httpPostJSON(t, status.URL+"/api/runs", status.AccessKey, map[string]any{
		"roleId":    roleID,
		"sessionId": sessionID,
		"message":   "@mock:basic 验证一键假供应商联调",
		"stream":    true,
	})
	if runCode != http.StatusOK && runCode != http.StatusAccepted && runCode != http.StatusCreated {
		t.Fatalf("POST /api/runs = %d, body = %s", runCode, string(runBody))
	}
	var runResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(runBody, &runResp); err != nil || runResp.Data.ID == "" {
		t.Fatalf("parse run response failed: err=%v body=%s", err, string(runBody))
	}

	// 等待运行完成
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, body := httpGet(t, status.URL+"/api/runs/"+runResp.Data.ID, status.AccessKey)
		if code != http.StatusOK {
			t.Fatalf("GET /api/runs/%s = %d, body = %s", runResp.Data.ID, code, string(body))
		}
		var stateEnv struct {
			Data struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &stateEnv); err != nil {
			t.Fatalf("unmarshal run status failed: %v", err)
		}
		if stateEnv.Data.Status == "completed" {
			break
		}
		if stateEnv.Data.Status == "failed" || stateEnv.Data.Status == "cancelled" {
			t.Fatalf("run ended unexpectedly with status=%s error=%q", stateEnv.Data.Status, stateEnv.Data.Error)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for mock LLM run %s to complete; last status=%s", runResp.Data.ID, stateEnv.Data.Status)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 核验会话中已落盘来自 eucli-mock-llm 的真实助手回复
	loadCode, loadBody := httpGet(t, status.URL+"/api/roles/"+roleID+"/sessions/"+sessionID, status.AccessKey)
	if loadCode != http.StatusOK {
		t.Fatalf("GET session = %d, body = %s", loadCode, string(loadBody))
	}
	var loadedSession struct {
		Data struct {
			Messages []struct {
				Type    string `json:"type"`
				Content string `json:"content"`
			} `json:"messages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(loadBody, &loadedSession); err != nil {
		t.Fatalf("unmarshal loaded session failed: %v", err)
	}
	sawAssistantReply := false
	for _, msg := range loadedSession.Data.Messages {
		if msg.Type == "assistant" && strings.TrimSpace(msg.Content) != "" {
			sawAssistantReply = true
			break
		}
	}
	if !sawAssistantReply {
		t.Fatalf("expected non-empty assistant reply from embedded mock LLM, got messages: %+v", loadedSession.Data.Messages)
	}

	// 优雅停机后，eucli-box 与 mock-llm 端口均应关闭
	session.closeStdinAndWaitExit0(t)
	if portAcceptsTCP(status.Port) {
		t.Fatalf("eucli-box port %d still open after exit", status.Port)
	}
	if portAcceptsTCP(mockPort) {
		t.Fatalf("embedded mock LLM port %d still open after exit", mockPort)
	}
}

func startPreviewSubprocessWithMock(t *testing.T, previewExe string, args ...string) *runningPreview {
	t.Helper()
	cmd := exec.Command(previewExe, args...)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("open stdin pipe failed: %v", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("open stdout pipe failed: %v", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		t.Fatalf("start dev-preview failed: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	rp := &runningPreview{cmd: cmd, stdin: stdinPipe, stderr: &stderrBuf, done: done}
	t.Cleanup(func() {
		if rp.stopped {
			return
		}
		_ = rp.stdin.Close()
		select {
		case <-rp.done:
			rp.stopped = true
		case <-time.After(10 * time.Second):
			if rp.cmd.Process != nil {
				_ = rp.cmd.Process.Kill()
			}
			<-rp.done
			rp.stopped = true
		}
	})

	lineCh := make(chan string, 4)
	go func() {
		buf := make([]byte, 0, 1024)
		one := make([]byte, 1)
		for {
			n, readErr := stdoutPipe.Read(one)
			if n > 0 {
				if one[0] == '\n' {
					lineCh <- strings.TrimRight(string(buf), "\r")
					buf = buf[:0]
				} else {
					buf = append(buf, one[0])
				}
			}
			if readErr != nil {
				if len(buf) > 0 {
					lineCh <- strings.TrimRight(string(buf), "\r")
				}
				close(lineCh)
				return
			}
		}
	}()

	timeout := time.NewTimer(60 * time.Second)
	defer timeout.Stop()
	select {
	case line, ok := <-lineCh:
		if !ok {
			waitErr := <-done
			rp.stopped = true
			t.Fatalf("dev-preview exited before ready status (err=%v)\nstderr:\n%s", waitErr, stderrBuf.String())
		}
		if err := json.Unmarshal([]byte(line), &rp.status); err != nil {
			t.Fatalf("parse ready status JSON failed: %v\nline: %s", err, line)
		}
		return rp
	case waitErr := <-done:
		rp.stopped = true
		t.Fatalf("dev-preview exited prematurely: %v\nstderr:\n%s", waitErr, stderrBuf.String())
		return nil
	case <-timeout.C:
		t.Fatalf("timed out waiting for dev-preview ready status\nstderr:\n%s", stderrBuf.String())
		return nil
	}
}

func httpPostJSON(t *testing.T, targetURL string, accessKey string, bodyObj any) (int, []byte) {
	t.Helper()
	payload, err := json.Marshal(bodyObj)
	if err != nil {
		t.Fatalf("marshal request body failed: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build POST %s failed: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if accessKey != "" {
		req.Header.Set("Authorization", "Bearer "+accessKey)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", targetURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST %s body failed: %v", targetURL, err)
	}
	return resp.StatusCode, respBody
}
