package acpsystem

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testEventTimeout = 3 * time.Second

// ============================================================================
// In-Memory Full-Duplex Transport & JSON-RPC 2.0 ACP Test Client Harness
// ============================================================================

type memPipeTransport struct {
	readCh      <-chan []byte
	writeCh     chan<- []byte
	peerClosed  <-chan struct{}
	localClosed chan struct{}
	closeOnce   sync.Once
}

func newMemPipeTransportPair() (*memPipeTransport, *memPipeTransport) {
	c2s := make(chan []byte, 256)
	s2c := make(chan []byte, 256)
	serverClosed := make(chan struct{})
	clientClosed := make(chan struct{})
	server := &memPipeTransport{
		readCh:      c2s,
		writeCh:     s2c,
		peerClosed:  clientClosed,
		localClosed: serverClosed,
	}
	client := &memPipeTransport{
		readCh:      s2c,
		writeCh:     c2s,
		peerClosed:  serverClosed,
		localClosed: clientClosed,
	}
	return server, client
}

func (p *memPipeTransport) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case msg := <-p.readCh:
		return append([]byte(nil), msg...), nil
	default:
	}
	select {
	case msg := <-p.readCh:
		return append([]byte(nil), msg...), nil
	case <-p.peerClosed:
		select {
		case msg := <-p.readCh:
			return append([]byte(nil), msg...), nil
		default:
			return nil, io.EOF
		}
	case <-p.localClosed:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *memPipeTransport) WriteMessage(ctx context.Context, payload []byte) error {
	select {
	case <-p.localClosed:
		return io.ErrClosedPipe
	case <-p.peerClosed:
		return io.ErrClosedPipe
	default:
	}
	cp := append([]byte(nil), payload...)
	select {
	case p.writeCh <- cp:
		return nil
	case <-p.localClosed:
		return io.ErrClosedPipe
	case <-p.peerClosed:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *memPipeTransport) Close() error {
	p.closeOnce.Do(func() {
		close(p.localClosed)
	})
	return nil
}

type recordedNotification struct {
	WireSeq int64
	Message RPCMessage
}

type recordedSessionUpdate struct {
	WireSeq      int64
	Notification SessionNotification
}

type rpcResponseEntry struct {
	WireSeq int64
	Message RPCMessage
}

type permissionRequestHandler func(ctx context.Context, reqID json.RawMessage, req RequestPermissionRequest) (*RequestPermissionResponse, *RPCError)

type testACPClient struct {
	t               *testing.T
	ctx             context.Context
	cancel          context.CancelFunc
	serverTransport *memPipeTransport
	clientTransport *memPipeTransport

	nextID atomic.Int64

	mu                 sync.Mutex
	wireSeq            int64
	pending            map[string]chan rpcResponseEntry
	notifications      []recordedNotification
	sessionUpdates     []recordedSessionUpdate
	permissionRequests []RequestPermissionRequest
	unmatchedResponses []RPCMessage
	permHandler        permissionRequestHandler
	notifySignal       chan struct{}

	readDone  chan struct{}
	serveDone chan struct{}
	serveMu   sync.Mutex
	serveErr  error
}

func newTestACPClient(t *testing.T, sys System) *testACPClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	serverTransport, clientTransport := newMemPipeTransportPair()
	c := &testACPClient{
		t:               t,
		ctx:             ctx,
		cancel:          cancel,
		serverTransport: serverTransport,
		clientTransport: clientTransport,
		pending:         make(map[string]chan rpcResponseEntry),
		notifySignal:    make(chan struct{}, 1),
		readDone:        make(chan struct{}),
		serveDone:       make(chan struct{}),
	}

	go func() {
		defer close(c.serveDone)
		defer func() { _ = serverTransport.Close() }()
		err := sys.ServeTransport(ctx, serverTransport)
		c.serveMu.Lock()
		c.serveErr = err
		c.serveMu.Unlock()
	}()

	go c.readLoop()

	t.Cleanup(func() {
		cancel()
		_ = clientTransport.Close()
		_ = serverTransport.Close()
		<-c.readDone
		<-c.serveDone
	})

	return c
}

func (c *testACPClient) setPermissionHandler(handler permissionRequestHandler) {
	c.mu.Lock()
	c.permHandler = handler
	c.mu.Unlock()
}

func (c *testACPClient) readLoop() {
	defer close(c.readDone)
	defer c.failAllPending()
	for {
		raw, err := c.clientTransport.ReadMessage(c.ctx)
		if err != nil {
			return
		}
		var msg RPCMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			c.t.Errorf("testACPClient: invalid JSON-RPC frame from agent: %v (%s)", err, string(raw))
			return
		}

		hasID := hasRPCID(msg.ID)
		c.mu.Lock()
		c.wireSeq++
		seq := c.wireSeq
		switch {
		case msg.Method != "" && !hasID:
			c.notifications = append(c.notifications, recordedNotification{WireSeq: seq, Message: msg})
			if msg.Method == MethodSessionUpdate && len(msg.Params) > 0 {
				var notif SessionNotification
				if err := json.Unmarshal(msg.Params, &notif); err == nil {
					c.sessionUpdates = append(c.sessionUpdates, recordedSessionUpdate{
						WireSeq:      seq,
						Notification: notif,
					})
				}
			}
			c.signalNotifyLocked()
			c.mu.Unlock()
		case msg.Method != "" && hasID:
			handler := c.permHandler
			c.mu.Unlock()
			go c.handleAgentRequest(msg, handler)
		default:
			key := canonicalRPCID(msg.ID)
			ch, ok := c.pending[key]
			if ok {
				delete(c.pending, key)
			} else {
				c.unmatchedResponses = append(c.unmatchedResponses, msg)
			}
			c.mu.Unlock()
			if ok {
				ch <- rpcResponseEntry{WireSeq: seq, Message: msg}
				close(ch)
			}
		}
	}
}

func (c *testACPClient) handleAgentRequest(msg RPCMessage, handler permissionRequestHandler) {
	if msg.Method == MethodSessionRequestPerm {
		var req RequestPermissionRequest
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			_ = c.sendRawResponse(msg.ID, nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()})
			return
		}
		c.mu.Lock()
		c.permissionRequests = append(c.permissionRequests, req)
		c.signalNotifyLocked()
		c.mu.Unlock()
		if handler == nil {
			_ = c.sendRawResponse(msg.ID, nil, &RPCError{Code: ErrCodeInternalError, Message: "no permission handler configured"})
			return
		}
		resp, rpcErr := handler(c.ctx, msg.ID, req)
		if resp == nil && rpcErr == nil {
			// Intentionally withhold response (used by multi-client race test).
			return
		}
		_ = c.sendRawResponse(msg.ID, resp, rpcErr)
		return
	}
	_ = c.sendRawResponse(msg.ID, nil, &RPCError{Code: ErrCodeMethodNotFound, Message: "unsupported client method: " + msg.Method})
}

func (c *testACPClient) sendRawResponse(id json.RawMessage, result any, rpcErr *RPCError) error {
	env := RPCMessage{
		JSONRPC: "2.0",
		ID:      id,
		Error:   rpcErr,
	}
	if rpcErr == nil {
		raw, err := json.Marshal(result)
		if err != nil {
			return err
		}
		env.Result = raw
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return c.clientTransport.WriteMessage(c.ctx, payload)
}

func (c *testACPClient) failAllPending() {
	c.mu.Lock()
	pending := c.pending
	c.pending = make(map[string]chan rpcResponseEntry)
	c.mu.Unlock()
	for _, ch := range pending {
		close(ch)
	}
}

func (c *testACPClient) signalNotifyLocked() {
	select {
	case c.notifySignal <- struct{}{}:
	default:
	}
}

func (c *testACPClient) getServeErr() error {
	c.serveMu.Lock()
	defer c.serveMu.Unlock()
	return c.serveErr
}

func (c *testACPClient) callAsync(method string, params any) (json.RawMessage, <-chan rpcResponseEntry, error) {
	idNum := c.nextID.Add(1)
	idRaw := json.RawMessage(strconv.FormatInt(idNum, 10))
	key := canonicalRPCID(idRaw)

	var paramsRaw json.RawMessage
	if params != nil {
		var err error
		paramsRaw, err = json.Marshal(params)
		if err != nil {
			return nil, nil, err
		}
	}
	env := RPCMessage{
		JSONRPC: "2.0",
		ID:      idRaw,
		Method:  method,
		Params:  paramsRaw,
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return nil, nil, err
	}

	respCh := make(chan rpcResponseEntry, 1)
	c.mu.Lock()
	c.pending[key] = respCh
	c.mu.Unlock()

	if err := c.clientTransport.WriteMessage(c.ctx, payload); err != nil {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
		return idRaw, nil, err
	}
	return idRaw, respCh, nil
}

func (c *testACPClient) waitResponse(t *testing.T, method string, respCh <-chan rpcResponseEntry, timeout time.Duration) rpcResponseEntry {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case entry, ok := <-respCh:
		if !ok {
			<-c.serveDone
			t.Fatalf("RPC %s aborted because transport closed (ServeTransport err = %v)", method, c.getServeErr())
		}
		return entry
	case <-timer.C:
		t.Fatalf("timed out after %v waiting for RPC response to %s", timeout, method)
		return rpcResponseEntry{}
	}
}

func (c *testACPClient) callRaw(t *testing.T, method string, params any) rpcResponseEntry {
	t.Helper()
	_, respCh, err := c.callAsync(method, params)
	if err != nil {
		<-c.serveDone
		t.Fatalf("RPC %s write failed: %v (ServeTransport err = %v)", method, err, c.getServeErr())
	}
	return c.waitResponse(t, method, respCh, testEventTimeout)
}

func (c *testACPClient) call(t *testing.T, method string, params any, out any) rpcResponseEntry {
	t.Helper()
	entry := c.callRaw(t, method, params)
	if entry.Message.Error != nil {
		t.Fatalf("RPC %s returned unexpected error: code=%d message=%q data=%#v",
			method, entry.Message.Error.Code, entry.Message.Error.Message, entry.Message.Error.Data)
	}
	if out != nil && len(entry.Message.Result) > 0 {
		if err := json.Unmarshal(entry.Message.Result, out); err != nil {
			t.Fatalf("RPC %s unmarshal result into %T failed: %v (raw=%s)", method, out, err, string(entry.Message.Result))
		}
	}
	return entry
}

func (c *testACPClient) callExpectError(t *testing.T, method string, params any) *RPCError {
	t.Helper()
	entry := c.callRaw(t, method, params)
	if entry.Message.Error == nil {
		t.Fatalf("RPC %s expected error, got success result: %s", method, string(entry.Message.Result))
	}
	return entry.Message.Error
}

func (c *testACPClient) notify(t *testing.T, method string, params any) {
	t.Helper()
	var paramsRaw json.RawMessage
	if params != nil {
		var err error
		paramsRaw, err = json.Marshal(params)
		if err != nil {
			t.Fatalf("marshal notification %s params: %v", method, err)
		}
	}
	env := RPCMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  paramsRaw,
	}
	payload, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal notification %s envelope: %v", method, err)
	}
	if err := c.clientTransport.WriteMessage(c.ctx, payload); err != nil {
		t.Fatalf("send notification %s: %v", method, err)
	}
}

func (c *testACPClient) initialize(t *testing.T, caps ClientCapabilities) InitializeResponse {
	t.Helper()
	var resp InitializeResponse
	c.call(t, MethodInitialize, InitializeRequest{
		ProtocolVersion:    ProtocolVersionV1,
		ClientCapabilities: caps,
		ClientInfo: &Implementation{
			Name:    "acp-tdd-client",
			Version: "1.0.0",
		},
	}, &resp)
	return resp
}

func (c *testACPClient) sessionUpdatesSnapshot() []recordedSessionUpdate {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]recordedSessionUpdate, len(c.sessionUpdates))
	copy(out, c.sessionUpdates)
	return out
}

func (c *testACPClient) notificationsSnapshot() []recordedNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]recordedNotification, len(c.notifications))
	copy(out, c.notifications)
	return out
}

func (c *testACPClient) unmatchedResponsesSnapshot() []RPCMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]RPCMessage, len(c.unmatchedResponses))
	copy(out, c.unmatchedResponses)
	return out
}

func (c *testACPClient) waitSessionUpdate(t *testing.T, timeout time.Duration, pred func(SessionNotification) bool) recordedSessionUpdate {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		for _, item := range c.sessionUpdatesSnapshot() {
			if pred(item.Notification) {
				return item
			}
		}
		select {
		case <-c.notifySignal:
		case <-c.readDone:
			for _, item := range c.sessionUpdatesSnapshot() {
				if pred(item.Notification) {
					return item
				}
			}
			t.Fatalf("transport closed while waiting for matching session/update (ServeTransport err = %v)", c.getServeErr())
			return recordedSessionUpdate{}
		case <-timer.C:
			t.Fatalf("timed out after %v waiting for matching session/update (received %d updates)", timeout, len(c.sessionUpdatesSnapshot()))
			return recordedSessionUpdate{}
		}
	}
}

func (c *testACPClient) waitNotification(t *testing.T, timeout time.Duration, pred func(RPCMessage) bool) recordedNotification {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		for _, item := range c.notificationsSnapshot() {
			if pred(item.Message) {
				return item
			}
		}
		select {
		case <-c.notifySignal:
		case <-c.readDone:
			for _, item := range c.notificationsSnapshot() {
				if pred(item.Message) {
					return item
				}
			}
			t.Fatalf("transport closed while waiting for matching notification (ServeTransport err = %v)", c.getServeErr())
			return recordedNotification{}
		case <-timer.C:
			t.Fatalf("timed out after %v waiting for matching notification", timeout)
			return recordedNotification{}
		}
	}
}

func (c *testACPClient) closeClientTransport() {
	_ = c.clientTransport.Close()
}

func (c *testACPClient) waitServeDone(t *testing.T, timeout time.Duration) error {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.serveDone:
		return c.getServeErr()
	case <-timer.C:
		t.Fatalf("timed out after %v waiting for ServeTransport to exit", timeout)
		return nil
	}
}

func hasRPCID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func canonicalRPCID(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return strings.TrimSpace(string(raw))
	}
	return buf.String()
}
