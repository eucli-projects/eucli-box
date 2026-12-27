package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"eucli-box/internal/boxrelease"
	"eucli-box/pkg/datapaths"
	"eucli-box/pkg/localrun"
	"eucli-box/pkg/releasecheck"
	"eucli-box/pkg/types"
	accesssystem "eucli-box/src/access-system"
	acpsystem "eucli-box/src/acp-system"
	agentruntime "eucli-box/src/agent-runtime-system"
	apirelay "eucli-box/src/api-relay-system"
	datastorage "eucli-box/src/data-storage-system"
	gateway "eucli-box/src/gateway-system"
	modelprovider "eucli-box/src/model-provider-system"
	networkrequest "eucli-box/src/network-request-system"
	permission "eucli-box/src/permission-system"
	placeholdersystem "eucli-box/src/placeholder-system"
	requestrecord "eucli-box/src/request-record-system"
	roleprompt "eucli-box/src/role-prompt-system"
	toolcalling "eucli-box/src/tool-calling-system"
)

type acpE2EStack struct {
	dataDir     string
	wsDir       string
	workspaceID string
	gatewayKey  string

	storage  datastorage.System
	roles    roleprompt.System
	provider modelprovider.System
	runtime  agentruntime.System
	access   accesssystem.System
	acp      acpsystem.System
	gateway  gateway.System
	llm      *acpMockOpenAIServer
}

func (s *acpE2EStack) acpWSURL() string {
	return "ws://" + strings.TrimPrefix(s.gateway.Endpoint(), "http://") + "/ws/acp"
}

func (s *acpE2EStack) eventsWSURL() string {
	return "ws://" + strings.TrimPrefix(s.gateway.Endpoint(), "http://") + "/ws/events"
}

func newACPE2EStack(t *testing.T) *acpE2EStack {
	t.Helper()

	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	toolBodiesRoot := filepath.Join(root, "programs", "ai-tools")
	wsDir := filepath.Join(root, "project-workspace")
	for _, dir := range []string{dataDir, toolBodiesRoot, wsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%s) error = %v", dir, err)
		}
	}

	// Hold the real single-instance data.lock for the lifetime of this Box stack.
	dataLock, err := localrun.AcquireDataLock(dataDir)
	if err != nil {
		t.Fatalf("AcquireDataLock() error = %v", err)
	}
	t.Cleanup(func() { _ = dataLock.Release() })

	boxRelease, err := boxrelease.Load()
	if err != nil {
		t.Fatalf("boxrelease.Load() error = %v", err)
	}

	now := time.Now().UTC()
	if err := datastorage.WriteStorageVersion(ctx, dataDir, datastorage.StorageVersion{Version: "1.0.0", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("WriteStorageVersion() error = %v", err)
	}
	storage, err := datastorage.NewSystem(datastorage.Config{RootDir: dataDir, ToolBodiesRoot: toolBodiesRoot})
	if err != nil {
		t.Fatalf("datastorage.NewSystem() error = %v", err)
	}
	if err := storage.Initialize(ctx); err != nil {
		t.Fatalf("storage.Initialize() error = %v", err)
	}

	llm := newACPMockOpenAIServer(t)

	network, err := networkrequest.NewSystem(networkrequest.Config{MaxTimeout: time.Millisecond * time.Duration(types.ModelRequestCompletionTimeoutMaxMs)})
	if err != nil {
		t.Fatalf("networkrequest.NewSystem() error = %v", err)
	}
	records, err := requestrecord.NewSystem(network, storage)
	if err != nil {
		t.Fatalf("requestrecord.NewSystem() error = %v", err)
	}
	provider, err := modelprovider.NewSystem(modelprovider.Config{}, records, storage)
	if err != nil {
		t.Fatalf("modelprovider.NewSystem() error = %v", err)
	}
	relay, err := apirelay.NewSystem(provider)
	if err != nil {
		t.Fatalf("apirelay.NewSystem() error = %v", err)
	}
	roles, err := roleprompt.NewSystem(roleprompt.Config{}, storage, provider)
	if err != nil {
		t.Fatalf("roleprompt.NewSystem() error = %v", err)
	}
	perm, err := permission.NewSystem(permission.Config{}, roles)
	if err != nil {
		t.Fatalf("permission.NewSystem() error = %v", err)
	}
	officialDoer := boxOfficialHTTPDoer{network: network}
	officialChecker, err := releasecheck.New(releasecheck.Config{Client: officialDoer})
	if err != nil {
		t.Fatalf("releasecheck.New() error = %v", err)
	}
	install, err := loadInstallContext(ctx, storage, officialChecker, officialDoer)
	if err != nil {
		t.Fatalf("loadInstallContext() error = %v", err)
	}
	tools, err := toolcalling.NewSystem(toolcalling.Config{
		BoxVersion:  boxRelease.Version,
		ProgramRoot: toolBodiesRoot,
		DataRoot:    dataDir,
		Candidates:  install.toolCandidates,
		HTTPClient:  install.fetch,
	}, perm, storage)
	if err != nil {
		t.Fatalf("toolcalling.NewSystem() error = %v", err)
	}
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tools.Shutdown(shutdownCtx)
	})

	placeholders, err := placeholdersystem.NewSystem(placeholdersystem.Config{RootDir: dataDir})
	if err != nil {
		t.Fatalf("placeholdersystem.NewSystem() error = %v", err)
	}
	rt, err := agentruntime.NewSystem(agentruntime.Config{}, storage, roles, provider, tools, placeholders)
	if err != nil {
		t.Fatalf("agentruntime.NewSystem() error = %v", err)
	}
	if err := tools.SetMessageSystem(rt); err != nil {
		t.Fatalf("tools.SetMessageSystem() error = %v", err)
	}
	if err := tools.SetConfirmationBridge(rt); err != nil {
		t.Fatalf("tools.SetConfirmationBridge() error = %v", err)
	}

	access, err := accesssystem.NewSystemWithProtector(dataDir, relayE2EMemoryProtector{})
	if err != nil {
		t.Fatalf("accesssystem.NewSystemWithProtector() error = %v", err)
	}
	acpSys, err := acpsystem.NewSystem(acpsystem.Config{
		AgentName:    "eucli-box",
		AgentTitle:   "Eucli Box",
		AgentVersion: boxRelease.Version,
	}, rt, storage, roles, storage, provider)
	if err != nil {
		t.Fatalf("acpsystem.NewSystem() error = %v", err)
	}

	stubs := parallelLimitE2EStubs{}
	gw, err := gateway.NewSystem(gateway.Config{
		Addr:           "127.0.0.1:0",
		Key:            acpE2EGatewayKey,
		BoxVersion:     boxRelease.Version,
		Access:         access,
		Relay:          relay,
		ACP:            acpSys,
		SessionChanges: storage,
	}, rt, roles, storage, provider, tools, storage, storage, storage, placeholders, stubs, stubs, stubs, records, storage, storage, storage)
	if err != nil {
		t.Fatalf("gateway.NewSystem() error = %v", err)
	}
	access.SetHandler(gw.LongTermHandler())
	if err := gw.Start(ctx); err != nil {
		t.Fatalf("gateway.Start() error = %v", err)
	}
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		access.Shutdown(shutdownCtx)
		_ = gw.Shutdown(shutdownCtx)
	})

	stack := &acpE2EStack{
		dataDir:     dataDir,
		wsDir:       wsDir,
		workspaceID: "ws-acp-project",
		gatewayKey:  acpE2EGatewayKey,
		storage:     storage,
		roles:       roles,
		provider:    provider,
		runtime:     rt,
		access:      access,
		acp:         acpSys,
		gateway:     gw,
		llm:         llm,
	}
	stack.seedFixtures(t)
	return stack
}

func (s *acpE2EStack) seedFixtures(t *testing.T) {
	t.Helper()
	ctx := context.Background()

	if err := s.provider.SaveProvider(ctx, types.Provider{
		ID:             "p-acp-openai",
		Name:           "ACP OpenAI Provider",
		ConnectionMode: types.ProviderConnectionModeAPI,
		Protocol:       types.ProviderProtocolOpenAI,
		BaseURL:        s.llm.server.URL,
		APIKeys: []types.ProviderAPIKey{{
			ID:      "acp-openai-key",
			Name:    "Primary",
			Key:     acpE2EUpstreamKey,
			Enabled: true,
			Weight:  1,
		}},
		RegisteredModels: []types.ProviderRegisteredModel{{
			ID:                     "gpt-acp-1",
			SourceModelID:          "gpt-acp-1",
			SupportsReasoning:      true,
			DefaultReasoningEffort: types.ReasoningEffortMedium,
		}},
	}); err != nil {
		t.Fatalf("SaveProvider() error = %v", err)
	}

	if _, err := s.provider.SaveModelGroups(ctx, []types.ModelGroup{{
		ID:   "grp-acp",
		Name: "ACP Group",
		Models: []types.ModelGroupModel{{
			ID:                     "auto-acp",
			Strategy:               types.RotationStrategySequential,
			SupportsReasoning:      true,
			DefaultReasoningEffort: types.ReasoningEffortMedium,
			Members: []types.ModelGroupMember{{
				ProviderID: "p-acp-openai",
				ModelID:    "gpt-acp-1",
				Weight:     1,
			}},
		}},
	}}); err != nil {
		t.Fatalf("SaveModelGroups() error = %v", err)
	}

	seededRoles := []types.Role{
		{
			ID:          "role-default",
			Name:        "Default Role",
			Description: "General purpose fallback role",
			Prompts:     []types.PromptMessage{{ID: "sys-default", Role: "system", Content: "You are the default role."}},
			ModelConfig: types.ModelConfig{
				DefaultCandidateID: "cand-default",
				Candidates: []types.RoleModelCandidate{{
					ID:         "cand-default",
					Coordinate: types.ModelCoordinate{ProviderID: "p-acp-openai", ModelID: "gpt-acp-1"},
				}},
			},
		},
		{
			ID:          "role-workspace",
			Name:        "Workspace Role",
			Description: "Specialist role registered on the ACP project workspace",
			Prompts:     []types.PromptMessage{{ID: "sys-workspace", Role: "system", Content: "You are the workspace role."}},
			ModelConfig: types.ModelConfig{
				DefaultCandidateID: "cand-workspace",
				Candidates: []types.RoleModelCandidate{{
					ID:         "cand-workspace",
					Coordinate: types.ModelCoordinate{ProviderID: "p-acp-openai", ModelID: "gpt-acp-1"},
				}},
			},
		},
	}
	for _, role := range seededRoles {
		if err := s.roles.SaveRole(ctx, role); err != nil {
			t.Fatalf("SaveRole(%s) error = %v", role.ID, err)
		}
	}

	if err := s.storage.SaveWorkspace(ctx, types.Workspace{
		ID:                s.workspaceID,
		Name:              "ACP Project Workspace",
		Description:       "Temporary workspace for ACP full-stack E2E tests",
		Directories:       []types.WorkspaceDirectory{{Path: s.wsDir, Alias: "project"}},
		RegisteredRoleIDs: []string{"role-workspace"},
	}); err != nil {
		t.Fatalf("SaveWorkspace() error = %v", err)
	}
}

// acpMockOpenAIServer serves real OpenAI-compatible SSE responses for ACP E2E tests,
// supporting concurrent normal streaming and a controllable blocking mode for cancellation.
type acpMockOpenAIServer struct {
	server *httptest.Server

	mu           sync.Mutex
	blocking     bool
	blockStarted chan struct{}
	blockRelease chan struct{}
	startedOnce  *sync.Once
}

func newACPMockOpenAIServer(t *testing.T) *acpMockOpenAIServer {
	t.Helper()
	m := &acpMockOpenAIServer{}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(func() {
		m.DisableBlocking()
		m.server.Close()
	})
	return m
}

func (m *acpMockOpenAIServer) EnableBlocking() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.blockRelease != nil {
		close(m.blockRelease)
	}
	m.blocking = true
	m.blockStarted = make(chan struct{})
	m.blockRelease = make(chan struct{})
	m.startedOnce = &sync.Once{}
	return m.blockStarted
}

func (m *acpMockOpenAIServer) DisableBlocking() {
	m.mu.Lock()
	release := m.blockRelease
	m.blocking = false
	m.blockRelease = nil
	m.mu.Unlock()
	if release != nil {
		close(release)
	}
}

func (m *acpMockOpenAIServer) handle(w http.ResponseWriter, r *http.Request) {
	rawBody, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	lastUser := extractLastOpenAIUserText(rawBody)

	m.mu.Lock()
	blocking := m.blocking
	startedCh := m.blockStarted
	releaseCh := m.blockRelease
	startedOnce := m.startedOnce
	m.mu.Unlock()

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")

	if blocking {
		writeACPSSEJSON(w, flusher, map[string]any{
			"id": "acp-block-1",
			"choices": []map[string]any{{
				"delta": map[string]any{"reasoning_content": "holding stream open..."},
			}},
		})
		if startedOnce != nil && startedCh != nil {
			startedOnce.Do(func() { close(startedCh) })
		}
		select {
		case <-r.Context().Done():
		case <-releaseCh:
		}
		return
	}

	writeACPSSEJSON(w, flusher, map[string]any{
		"id": "acp-sse-1",
		"choices": []map[string]any{{
			"delta": map[string]any{"reasoning_content": "Thinking: "},
		}},
	})
	time.Sleep(15 * time.Millisecond)
	writeACPSSEJSON(w, flusher, map[string]any{
		"id": "acp-sse-1",
		"choices": []map[string]any{{
			"delta": map[string]any{"reasoning_content": "analyzing request"},
		}},
	})
	time.Sleep(15 * time.Millisecond)
	writeACPSSEJSON(w, flusher, map[string]any{
		"id": "acp-sse-1",
		"choices": []map[string]any{{
			"delta": map[string]any{"content": "Answer for "},
		}},
	})
	time.Sleep(15 * time.Millisecond)
	writeACPSSEJSON(w, flusher, map[string]any{
		"id": "acp-sse-1",
		"choices": []map[string]any{{
			"delta": map[string]any{"content": lastUser},
		}},
	})
	writeACPSSEJSON(w, flusher, map[string]any{
		"id":      "acp-sse-1",
		"choices": []map[string]any{},
		"usage": map[string]any{
			"prompt_tokens":     100,
			"completion_tokens": 30,
			"total_tokens":      130,
		},
	})
	writeSSE(w, flusher, "[DONE]")
}

func writeACPSSEJSON(w http.ResponseWriter, flusher http.Flusher, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if flusher != nil {
		writeSSE(w, flusher, string(raw))
		return
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", string(raw))
}

func extractLastOpenAIUserText(rawBody []byte) string {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		return "unknown"
	}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role != "user" {
			continue
		}
		var text string
		if err := json.Unmarshal(req.Messages[i].Content, &text); err == nil {
			return text
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Messages[i].Content, &parts); err == nil {
			var sb strings.Builder
			for _, part := range parts {
				if part.Type == "text" {
					sb.WriteString(part.Text)
				}
			}
			if sb.Len() > 0 {
				return sb.String()
			}
		}
	}
	return "unknown"
}

// acpTestFrameConn abstracts WebSocket and NDJSON pipe framing for the test JSON-RPC client.
type acpTestFrameConn interface {
	ReadFrame() ([]byte, error)
	WriteFrame(payload []byte) error
	Close() error
}

type acpWSFrameConn struct {
	conn *websocket.Conn
}

func (c *acpWSFrameConn) ReadFrame() ([]byte, error) {
	_, raw, err := c.conn.ReadMessage()
	return raw, err
}

func (c *acpWSFrameConn) WriteFrame(payload []byte) error {
	return c.conn.WriteMessage(websocket.TextMessage, payload)
}

func (c *acpWSFrameConn) Close() error {
	return c.conn.Close()
}

type acpNDJSONPipeConn struct {
	scanner  *bufio.Scanner
	writer   io.WriteCloser
	reader   io.ReadCloser
	cancel   context.CancelFunc
	done     <-chan struct{}
	relayErr func() error
}

func (c *acpNDJSONPipeConn) ReadFrame() ([]byte, error) {
	if c.scanner.Scan() {
		return append([]byte(nil), c.scanner.Bytes()...), nil
	}
	if err := c.scanner.Err(); err != nil {
		return nil, err
	}
	select {
	case <-c.done:
		if err := c.relayErr(); err != nil {
			return nil, err
		}
	default:
	}
	return nil, io.EOF
}

func (c *acpNDJSONPipeConn) WriteFrame(payload []byte) error {
	line := append(append([]byte(nil), payload...), '\n')
	_, err := c.writer.Write(line)
	return err
}

func (c *acpNDJSONPipeConn) Close() error {
	c.cancel()
	_ = c.writer.Close()
	_ = c.reader.Close()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

type acpRPCResult struct {
	result json.RawMessage
	err    error
}

type acpTestRPCClient struct {
	conn    acpTestFrameConn
	writeMu sync.Mutex

	nextID atomic.Int64

	mu            sync.Mutex
	pending       map[string]chan acpRPCResult
	notifications []acpsystem.SessionNotification
	readErr       error
	closed        bool
	readerDone    chan struct{}
}

func newACPTestRPCClient(conn acpTestFrameConn) *acpTestRPCClient {
	c := &acpTestRPCClient{
		conn:       conn,
		pending:    make(map[string]chan acpRPCResult),
		readerDone: make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func dialACPWebSocketClient(t *testing.T, wsURL string, bearerKey string) *acpTestRPCClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	headers := http.Header{}
	if strings.TrimSpace(bearerKey) != "" {
		headers.Set("Authorization", "Bearer "+bearerKey)
	}
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, wsURL, headers)
	if resp != nil && resp.Body != nil {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("dial %s failed: err=%v status=%d body=%s", wsURL, err, resp.StatusCode, strings.TrimSpace(string(body)))
		}
	} else if err != nil {
		t.Fatalf("dial %s failed: %v", wsURL, err)
	}
	return newACPTestRPCClient(&acpWSFrameConn{conn: conn})
}

func startACPStdioRelayClient(t *testing.T, wsURL string, bearerKey string) *acpTestRPCClient {
	t.Helper()
	stdinReader, stdinWriter := io.Pipe()
	stdoutReader, stdoutWriter := io.Pipe()
	relayCtx, cancel := context.WithCancel(context.Background())

	var relayErrMu sync.Mutex
	var relayErr error
	done := make(chan struct{})
	go func() {
		defer func() {
			close(done)
			_ = stdoutWriter.Close()
			_ = stdinReader.Close()
		}()
		err := acpsystem.RelayStdioToWebSocket(relayCtx, stdinReader, stdoutWriter, wsURL, bearerKey)
		relayErrMu.Lock()
		relayErr = err
		relayErrMu.Unlock()
	}()

	scanner := bufio.NewScanner(stdoutReader)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	return newACPTestRPCClient(&acpNDJSONPipeConn{
		scanner: scanner,
		writer:  stdinWriter,
		reader:  stdoutReader,
		cancel:  cancel,
		done:    done,
		relayErr: func() error {
			relayErrMu.Lock()
			defer relayErrMu.Unlock()
			return relayErr
		},
	})
}

func (c *acpTestRPCClient) readLoop() {
	defer close(c.readerDone)
	for {
		raw, err := c.conn.ReadFrame()
		if err != nil {
			c.failAllPending(err)
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		var msg acpsystem.RPCMessage
		if err := json.Unmarshal(trimmed, &msg); err != nil {
			c.failAllPending(fmt.Errorf("decode JSON-RPC frame %q: %w", string(trimmed), err))
			return
		}
		if msg.Method != "" && len(bytes.TrimSpace(msg.ID)) == 0 {
			if msg.Method == acpsystem.MethodSessionUpdate {
				var note acpsystem.SessionNotification
				if err := json.Unmarshal(msg.Params, &note); err == nil {
					c.mu.Lock()
					c.notifications = append(c.notifications, note)
					c.mu.Unlock()
				}
			}
			continue
		}
		if len(bytes.TrimSpace(msg.ID)) > 0 {
			key := normalizeRPCID(msg.ID)
			c.mu.Lock()
			ch := c.pending[key]
			delete(c.pending, key)
			c.mu.Unlock()
			if ch != nil {
				if msg.Error != nil {
					ch <- acpRPCResult{err: msg.Error}
				} else {
					ch <- acpRPCResult{result: msg.Result}
				}
			}
		}
	}
}

func (c *acpTestRPCClient) failAllPending(err error) {
	c.mu.Lock()
	c.readErr = err
	pending := c.pending
	c.pending = make(map[string]chan acpRPCResult)
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- acpRPCResult{err: err}
	}
}

func (c *acpTestRPCClient) StartCall(method string, params any) (<-chan acpRPCResult, error) {
	idNum := c.nextID.Add(1)
	rawID := json.RawMessage(fmt.Sprintf("%d", idNum))
	key := normalizeRPCID(rawID)

	rawParams, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(acpsystem.RPCMessage{
		JSONRPC: "2.0",
		ID:      rawID,
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		return nil, err
	}

	ch := make(chan acpRPCResult, 1)
	c.mu.Lock()
	if c.readErr != nil {
		err := c.readErr
		c.mu.Unlock()
		return nil, err
	}
	c.pending[key] = ch
	c.mu.Unlock()

	c.writeMu.Lock()
	writeErr := c.conn.WriteFrame(payload)
	c.writeMu.Unlock()
	if writeErr != nil {
		c.mu.Lock()
		delete(c.pending, key)
		readErr := c.readErr
		c.mu.Unlock()
		if readErr != nil {
			return nil, readErr
		}
		return nil, writeErr
	}
	return ch, nil
}

func (c *acpTestRPCClient) Call(ctx context.Context, method string, params any, out any) error {
	ch, err := c.StartCall(method, params)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if out != nil && len(res.result) > 0 {
			return json.Unmarshal(res.result, out)
		}
		return nil
	}
}

func (c *acpTestRPCClient) Notify(method string, params any) error {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(acpsystem.RPCMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.WriteFrame(payload)
}

func (c *acpTestRPCClient) ClearNotifications() {
	c.mu.Lock()
	c.notifications = nil
	c.mu.Unlock()
}

func (c *acpTestRPCClient) Notifications() []acpsystem.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]acpsystem.SessionNotification, len(c.notifications))
	copy(out, c.notifications)
	return out
}

func (c *acpTestRPCClient) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()

	_ = c.conn.Close()
	select {
	case <-c.readerDone:
	case <-time.After(2 * time.Second):
	}
}

func normalizeRPCID(raw json.RawMessage) string {
	return string(bytes.TrimSpace(raw))
}

func writeACPTestServiceProfile(t *testing.T, dataDir string, port int, key string) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s) error = %v", dataDir, err)
	}
	payload, err := json.MarshalIndent(map[string]any{
		"port": port,
		"key":  key,
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal service-profile.json: %v", err)
	}
	profilePath := datapaths.ServiceProfileFile(dataDir)
	if err := os.WriteFile(profilePath, append(payload, '\n'), 0o600); err != nil {
		t.Fatalf("write %s: %v", profilePath, err)
	}
}

func mustACPDataLockPath(t *testing.T, dataDir string) string {
	t.Helper()
	path, err := localrun.DataLockPath(dataDir)
	if err != nil {
		t.Fatalf("DataLockPath(%s) error = %v", dataDir, err)
	}
	return path
}

func assertACPConfigOptionExists(t *testing.T, options []acpsystem.SessionConfigOption, id string) {
	t.Helper()
	for _, opt := range options {
		if opt.ID == id {
			return
		}
	}
	t.Fatalf("expected configOption %q in %+v", id, options)
}

func assertACPConfigOptionValue(t *testing.T, options []acpsystem.SessionConfigOption, id string, want string) {
	t.Helper()
	for _, opt := range options {
		if opt.ID == id {
			if fmt.Sprint(opt.CurrentValue) != want {
				t.Fatalf("configOption %q currentValue = %v, want %q", id, opt.CurrentValue, want)
			}
			return
		}
	}
	t.Fatalf("expected configOption %q=%q in %+v", id, want, options)
}

func collectACPSessionChunkTexts(notes []acpsystem.SessionNotification, sessionID string) (thought string, message string, user string) {
	var thoughtBuf, msgBuf, userBuf strings.Builder
	for _, note := range notes {
		if note.SessionID != sessionID || note.Update == nil {
			continue
		}
		kind, _ := note.Update["sessionUpdate"].(string)
		text := extractACPUpdateContentText(note.Update)
		switch kind {
		case "agent_thought_chunk":
			thoughtBuf.WriteString(text)
		case "agent_message_chunk":
			msgBuf.WriteString(text)
		case "user_message_chunk":
			userBuf.WriteString(text)
		}
	}
	return thoughtBuf.String(), msgBuf.String(), userBuf.String()
}

func extractACPUpdateContentText(update map[string]any) string {
	content, ok := update["content"].(map[string]any)
	if !ok {
		return ""
	}
	text, _ := content["text"].(string)
	return text
}

func containsACPSessionID(sessions []acpsystem.SessionInfo, sessionID string) bool {
	for _, s := range sessions {
		if s.SessionID == sessionID {
			return true
		}
	}
	return false
}

func findACPSessionTitle(sessions []acpsystem.SessionInfo, sessionID string) (string, bool) {
	for _, s := range sessions {
		if s.SessionID == sessionID {
			return s.Title, true
		}
	}
	return "", false
}

type acpLockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *acpLockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *acpLockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
