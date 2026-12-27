package acpsystem

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

// ============================================================================
// In-Memory Box System Test Doubles
// ============================================================================

type fakeACPRoles struct {
	mu    sync.RWMutex
	order []string
	roles map[string]types.Role
}

func newFakeACPRoles(roles ...types.Role) *fakeACPRoles {
	f := &fakeACPRoles{roles: make(map[string]types.Role, len(roles))}
	for _, r := range roles {
		f.add(r)
	}
	return f
}

func (f *fakeACPRoles) add(role types.Role) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.roles[role.ID]; !exists {
		f.order = append(f.order, role.ID)
	}
	f.roles[role.ID] = role
}

func (f *fakeACPRoles) ListRoles(ctx context.Context) ([]types.RoleSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]types.RoleSummary, 0, len(f.order))
	for _, id := range f.order {
		r := f.roles[id]
		out = append(out, types.RoleSummary{
			ID:        r.ID,
			Name:      r.Name,
			UpdatedAt: r.UpdatedAt,
		})
	}
	return out, nil
}

func (f *fakeACPRoles) LoadRole(ctx context.Context, roleID string) (types.Role, error) {
	if err := ctx.Err(); err != nil {
		return types.Role{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	r, ok := f.roles[roleID]
	if !ok {
		return types.Role{}, apperrors.Wrap("role-prompt-system", "role.not_found", "role not found: "+roleID, os.ErrNotExist)
	}
	return r, nil
}

type fakeACPWorkspaces struct {
	mu         sync.RWMutex
	order      []string
	workspaces map[string]types.Workspace
}

func newFakeACPWorkspaces(workspaces ...types.Workspace) *fakeACPWorkspaces {
	f := &fakeACPWorkspaces{workspaces: make(map[string]types.Workspace, len(workspaces))}
	for _, w := range workspaces {
		f.add(w)
	}
	return f
}

func (f *fakeACPWorkspaces) add(ws types.Workspace) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.workspaces[ws.ID]; !exists {
		f.order = append(f.order, ws.ID)
	}
	f.workspaces[ws.ID] = ws
}

func (f *fakeACPWorkspaces) ListWorkspaces(ctx context.Context) ([]types.WorkspaceSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]types.WorkspaceSummary, 0, len(f.order))
	for _, id := range f.order {
		w := f.workspaces[id]
		out = append(out, types.WorkspaceSummary{
			ID:        w.ID,
			Name:      w.Name,
			UpdatedAt: w.UpdatedAt,
		})
	}
	return out, nil
}

func (f *fakeACPWorkspaces) LoadWorkspace(ctx context.Context, workspaceID string) (types.Workspace, error) {
	if err := ctx.Err(); err != nil {
		return types.Workspace{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	w, ok := f.workspaces[workspaceID]
	if !ok {
		return types.Workspace{}, apperrors.Wrap("data-storage-system", "storage.not_found", "workspace not found: "+workspaceID, os.ErrNotExist)
	}
	return w, nil
}

type fakeACPProviders struct {
	mu           sync.RWMutex
	order        []string
	providers    map[string]types.Provider
	modelGroups  []types.ModelGroup
	capabilities types.Capabilities
}

func newFakeACPProviders(providers []types.Provider, groups []types.ModelGroup) *fakeACPProviders {
	f := &fakeACPProviders{
		providers:   make(map[string]types.Provider, len(providers)),
		modelGroups: append([]types.ModelGroup(nil), groups...),
		capabilities: types.Capabilities{
			Protocols: []types.CapabilityOption{
				{Value: string(types.ProviderProtocolOpenAI), Label: "OpenAI", Description: "OpenAI compatible"},
				{Value: string(types.ProviderProtocolAnthropicLatest), Label: "Anthropic", Description: "Anthropic latest"},
			},
			ReasoningEfforts: []types.CapabilityOption{
				{Value: string(types.ReasoningEffortAuto), Label: "Auto", Description: "Model default"},
				{Value: string(types.ReasoningEffortLow), Label: "Low", Description: "Light reasoning"},
				{Value: string(types.ReasoningEffortMedium), Label: "Medium", Description: "Balanced reasoning"},
				{Value: string(types.ReasoningEffortHigh), Label: "High", Description: "Deep reasoning"},
				{Value: string(types.ReasoningEffortXHigh), Label: "X High", Description: "Extended reasoning"},
				{Value: string(types.ReasoningEffortMax), Label: "Max", Description: "Maximum reasoning"},
			},
		},
	}
	for _, p := range providers {
		f.order = append(f.order, p.ID)
		f.providers[p.ID] = p
	}
	return f
}

func (f *fakeACPProviders) ListProviders(ctx context.Context) ([]types.ProviderSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]types.ProviderSummary, 0, len(f.order))
	for _, id := range f.order {
		p := f.providers[id]
		out = append(out, types.ProviderSummary{
			ID:                   p.ID,
			Name:                 p.Name,
			Protocol:             p.Protocol,
			RegisteredModelCount: len(p.RegisteredModels),
			UpdatedAt:            p.UpdatedAt,
		})
	}
	return out, nil
}

func (f *fakeACPProviders) LoadProvider(ctx context.Context, providerID string) (types.Provider, error) {
	if err := ctx.Err(); err != nil {
		return types.Provider{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	p, ok := f.providers[providerID]
	if !ok {
		return types.Provider{}, apperrors.Wrap("data-storage-system", "storage.not_found", "provider not found: "+providerID, os.ErrNotExist)
	}
	return p, nil
}

func (f *fakeACPProviders) LoadModelGroups(ctx context.Context) ([]types.ModelGroup, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return append([]types.ModelGroup(nil), f.modelGroups...), nil
}

func (f *fakeACPProviders) Capabilities() types.Capabilities {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.capabilities
}

type fakeSessionKey struct {
	workspaceID string
	roleID      string
	sessionID   string
}

type fakeACPSessions struct {
	mu       sync.RWMutex
	seq      int
	created  int
	sessions map[fakeSessionKey]types.Session
}

func newFakeACPSessions() *fakeACPSessions {
	return &fakeACPSessions{
		sessions: make(map[fakeSessionKey]types.Session),
	}
}

func cloneTestSession(s types.Session) types.Session {
	cp := s
	if len(s.Messages) > 0 {
		cp.Messages = make([]types.Message, len(s.Messages))
		for i, m := range s.Messages {
			mc := m
			if len(m.Parts) > 0 {
				mc.Parts = append([]types.MessagePart(nil), m.Parts...)
			}
			if m.Control != nil {
				ctrl := *m.Control
				mc.Control = &ctrl
			}
			if m.ContextTokens != nil {
				v := *m.ContextTokens
				mc.ContextTokens = &v
			}
			cp.Messages[i] = mc
		}
	}
	if len(s.Metadata) > 0 {
		cp.Metadata = make(map[string]string, len(s.Metadata))
		for k, v := range s.Metadata {
			cp.Metadata[k] = v
		}
	}
	return cp
}

func (f *fakeACPSessions) create(ctx context.Context, workspaceID string, roleID string, title string) (types.Session, error) {
	if err := ctx.Err(); err != nil {
		return types.Session{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.created++
	now := time.Now().UTC()
	sess := types.Session{
		ID:          fmt.Sprintf("sess-%d", f.seq),
		RoleID:      roleID,
		WorkspaceID: workspaceID,
		Title:       types.NormalizeSessionTitle(title),
		Status:      "active",
		Version:     1,
		CreatedAt:   now,
		UpdatedAt:   now,
		LastActive:  now,
	}
	f.sessions[fakeSessionKey{workspaceID: workspaceID, roleID: roleID, sessionID: sess.ID}] = sess
	return cloneTestSession(sess), nil
}

func (f *fakeACPSessions) CreateSession(ctx context.Context, roleID string, title string) (types.Session, error) {
	return f.create(ctx, "", roleID, title)
}

func (f *fakeACPSessions) CreateWorkspaceSession(ctx context.Context, workspaceID string, roleID string, title string) (types.Session, error) {
	return f.create(ctx, workspaceID, roleID, title)
}

func (f *fakeACPSessions) load(ctx context.Context, workspaceID string, roleID string, sessionID string) (types.Session, error) {
	if err := ctx.Err(); err != nil {
		return types.Session{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	sess, ok := f.sessions[fakeSessionKey{workspaceID: workspaceID, roleID: roleID, sessionID: sessionID}]
	if !ok {
		return types.Session{}, apperrors.Wrap("data-storage-system", "storage.not_found", "session not found: "+sessionID, os.ErrNotExist)
	}
	return cloneTestSession(sess), nil
}

func (f *fakeACPSessions) LoadSession(ctx context.Context, roleID string, sessionID string) (types.Session, error) {
	return f.load(ctx, "", roleID, sessionID)
}

func (f *fakeACPSessions) LoadWorkspaceSession(ctx context.Context, workspaceID string, roleID string, sessionID string) (types.Session, error) {
	return f.load(ctx, workspaceID, roleID, sessionID)
}

func (f *fakeACPSessions) list(ctx context.Context, workspaceID string, roleID string) ([]types.SessionSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]types.SessionSummary, 0)
	for key, sess := range f.sessions {
		if key.workspaceID != workspaceID || key.roleID != roleID {
			continue
		}
		out = append(out, types.SessionSummary{
			ID:           sess.ID,
			RoleID:       sess.RoleID,
			WorkspaceID:  sess.WorkspaceID,
			Title:        sess.Title,
			Status:       sess.Status,
			Version:      sess.Version,
			CreatedAt:    sess.CreatedAt,
			UpdatedAt:    sess.UpdatedAt,
			LastActive:   sess.LastActive,
			MessageCount: len(sess.Messages),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (f *fakeACPSessions) ListSessions(ctx context.Context, roleID string) ([]types.SessionSummary, error) {
	return f.list(ctx, "", roleID)
}

func (f *fakeACPSessions) ListWorkspaceSessions(ctx context.Context, workspaceID string, roleID string) ([]types.SessionSummary, error) {
	return f.list(ctx, workspaceID, roleID)
}

func (f *fakeACPSessions) deleteSess(ctx context.Context, workspaceID string, roleID string, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fakeSessionKey{workspaceID: workspaceID, roleID: roleID, sessionID: sessionID}
	if _, ok := f.sessions[key]; !ok {
		return apperrors.Wrap("data-storage-system", "storage.not_found", "session not found: "+sessionID, os.ErrNotExist)
	}
	delete(f.sessions, key)
	return nil
}

func (f *fakeACPSessions) DeleteSession(ctx context.Context, roleID string, sessionID string) error {
	return f.deleteSess(ctx, "", roleID, sessionID)
}

func (f *fakeACPSessions) DeleteWorkspaceSession(ctx context.Context, workspaceID string, roleID string, sessionID string) error {
	return f.deleteSess(ctx, workspaceID, roleID, sessionID)
}

func (f *fakeACPSessions) updateTitle(ctx context.Context, workspaceID string, roleID string, sessionID string, title string) (types.Session, error) {
	if err := ctx.Err(); err != nil {
		return types.Session{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fakeSessionKey{workspaceID: workspaceID, roleID: roleID, sessionID: sessionID}
	sess, ok := f.sessions[key]
	if !ok {
		return types.Session{}, apperrors.Wrap("data-storage-system", "storage.not_found", "session not found: "+sessionID, os.ErrNotExist)
	}
	sess.Title = types.NormalizeSessionTitle(title)
	sess.UpdatedAt = time.Now().UTC()
	sess.Version++
	f.sessions[key] = sess
	return cloneTestSession(sess), nil
}

func (f *fakeACPSessions) UpdateSessionTitle(ctx context.Context, roleID string, sessionID string, title string) (types.Session, error) {
	return f.updateTitle(ctx, "", roleID, sessionID, title)
}

func (f *fakeACPSessions) UpdateWorkspaceSessionTitle(ctx context.Context, workspaceID string, roleID string, sessionID string, title string) (types.Session, error) {
	return f.updateTitle(ctx, workspaceID, roleID, sessionID, title)
}

func (f *fakeACPSessions) updateSettings(ctx context.Context, workspaceID string, roleID string, sessionID string, patch types.SessionSettingsPatch) (types.Session, error) {
	if err := ctx.Err(); err != nil {
		return types.Session{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fakeSessionKey{workspaceID: workspaceID, roleID: roleID, sessionID: sessionID}
	sess, ok := f.sessions[key]
	if !ok {
		return types.Session{}, apperrors.Wrap("data-storage-system", "storage.not_found", "session not found: "+sessionID, os.ErrNotExist)
	}
	if patch.StreamEnabled != nil {
		sess.Metadata = types.PutStreamEnabledSessionMetadata(sess.Metadata, *patch.StreamEnabled)
	}
	if patch.ReasoningEffort != nil {
		raw := strings.TrimSpace(*patch.ReasoningEffort)
		effort := types.CanonicalReasoningEffort(types.ReasoningEffort(raw))
		if raw != "" && effort == "" {
			return types.Session{}, apperrors.New("data-storage-system", "storage.invalid_request", "reasoning effort is invalid")
		}
		if len(sess.Metadata) == 0 {
			sess.Metadata = map[string]string{}
		}
		delete(sess.Metadata, types.SessionMetadataReasoningEffort)
		if effort != "" {
			sess.Metadata[types.SessionMetadataReasoningEffort] = string(effort)
		}
	}
	if patch.ModelOverride != nil {
		if strings.TrimSpace(patch.ModelOverride.ModelID) == "" {
			sess.Metadata = types.ClearModelOverrideSessionMetadata(sess.Metadata)
		} else {
			normalized, ok := types.NormalizeModelOverrideCoordinate(*patch.ModelOverride)
			if !ok {
				return types.Session{}, apperrors.New("data-storage-system", "storage.invalid_request", "session model override is incomplete")
			}
			sess.Metadata = types.PutModelOverrideSessionMetadata(sess.Metadata, normalized)
		}
	}
	sess.UpdatedAt = time.Now().UTC()
	sess.Version++
	f.sessions[key] = sess
	return cloneTestSession(sess), nil
}

func (f *fakeACPSessions) UpdateSessionSettings(ctx context.Context, roleID string, sessionID string, patch types.SessionSettingsPatch) (types.Session, error) {
	return f.updateSettings(ctx, "", roleID, sessionID, patch)
}

func (f *fakeACPSessions) UpdateWorkspaceSessionSettings(ctx context.Context, workspaceID string, roleID string, sessionID string, patch types.SessionSettingsPatch) (types.Session, error) {
	return f.updateSettings(ctx, workspaceID, roleID, sessionID, patch)
}

func (f *fakeACPSessions) createdCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.created
}

func (f *fakeACPSessions) totalSessionCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.sessions)
}

func (f *fakeACPSessions) sessionsInScope(workspaceID string, roleID string) []types.Session {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]types.Session, 0)
	for key, sess := range f.sessions {
		if key.workspaceID == workspaceID && key.roleID == roleID {
			out = append(out, cloneTestSession(sess))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (f *fakeACPSessions) onlySessionInScope(t *testing.T, workspaceID string, roleID string) types.Session {
	t.Helper()
	list := f.sessionsInScope(workspaceID, roleID)
	if len(list) != 1 {
		t.Fatalf("expected exactly 1 session in scope (workspace=%q, role=%q), got %d", workspaceID, roleID, len(list))
	}
	return list[0]
}

func (f *fakeACPSessions) appendMessages(workspaceID string, roleID string, sessionID string, msgs ...types.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fakeSessionKey{workspaceID: workspaceID, roleID: roleID, sessionID: sessionID}
	sess, ok := f.sessions[key]
	if !ok {
		return
	}
	sess.Messages = append(sess.Messages, msgs...)
	sess.UpdatedAt = time.Now().UTC()
	sess.Version++
	f.sessions[key] = sess
}

type fakeRuntimeSub struct {
	mu     sync.RWMutex
	ch     chan types.RunEvent
	closed chan struct{}
	isDone bool
	once   sync.Once
}

func newFakeRuntimeSub() *fakeRuntimeSub {
	return &fakeRuntimeSub{
		ch:     make(chan types.RunEvent, 256),
		closed: make(chan struct{}),
	}
}

func (s *fakeRuntimeSub) send(ev types.RunEvent) {
	s.mu.RLock()
	if s.isDone {
		s.mu.RUnlock()
		return
	}
	select {
	case s.ch <- ev:
	case <-s.closed:
	}
	s.mu.RUnlock()
}

func (s *fakeRuntimeSub) close() {
	s.once.Do(func() {
		close(s.closed)
		s.mu.Lock()
		s.isDone = true
		close(s.ch)
		s.mu.Unlock()
	})
}

type fakeACPRuntime struct {
	mu   sync.Mutex
	seq  int
	runs map[string]types.RunState
	subs map[*fakeRuntimeSub]struct{}

	startRequests []types.RunRequest
	confirmations []types.ToolConfirmation
	cancelledRuns []string

	startCh   chan types.RunRequest
	confirmCh chan types.ToolConfirmation
	cancelCh  chan string

	onStartRun           func(ctx context.Context, rt *fakeACPRuntime, req types.RunRequest) (types.RunState, error)
	onSubmitConfirmation func(ctx context.Context, rt *fakeACPRuntime, conf types.ToolConfirmation) error
	onCancelRun          func(ctx context.Context, rt *fakeACPRuntime, runID string) error
}

func newFakeACPRuntime() *fakeACPRuntime {
	return &fakeACPRuntime{
		runs:      make(map[string]types.RunState),
		subs:      make(map[*fakeRuntimeSub]struct{}),
		startCh:   make(chan types.RunRequest, 32),
		confirmCh: make(chan types.ToolConfirmation, 32),
		cancelCh:  make(chan string, 32),
	}
}

func (rt *fakeACPRuntime) nextRunID() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.seq++
	return fmt.Sprintf("run-%d", rt.seq)
}

func (rt *fakeACPRuntime) setRunState(state types.RunState) {
	rt.mu.Lock()
	rt.runs[state.ID] = state
	rt.mu.Unlock()
}

func (rt *fakeACPRuntime) publish(ev types.RunEvent) {
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("evt-%d", time.Now().UnixNano())
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	rt.mu.Lock()
	subs := make([]*fakeRuntimeSub, 0, len(rt.subs))
	for sub := range rt.subs {
		subs = append(subs, sub)
	}
	rt.mu.Unlock()
	for _, sub := range subs {
		sub.send(ev)
	}
}

func (rt *fakeACPRuntime) StartRun(ctx context.Context, request types.RunRequest) (types.RunState, error) {
	rt.mu.Lock()
	rt.startRequests = append(rt.startRequests, request)
	handler := rt.onStartRun
	rt.mu.Unlock()
	select {
	case rt.startCh <- request:
	default:
	}
	if handler != nil {
		return handler(ctx, rt, request)
	}
	runID := rt.nextRunID()
	now := time.Now().UTC()
	state := types.RunState{
		ID:          runID,
		RoleID:      request.RoleID,
		WorkspaceID: request.WorkspaceID,
		SessionID:   request.SessionID,
		Stream:      request.Stream == nil || *request.Stream,
		Status:      types.RunStatusRunning,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	rt.setRunState(state)
	go func() {
		rt.publish(types.RunEvent{RunID: runID, WorkspaceID: request.WorkspaceID, Type: "run_started", Payload: state})
		done := state
		done.Status = types.RunStatusCompleted
		rt.setRunState(done)
		rt.publish(types.RunEvent{RunID: runID, WorkspaceID: request.WorkspaceID, Type: "run_completed", Payload: done})
	}()
	return state, nil
}

func (rt *fakeACPRuntime) SubmitToolConfirmation(ctx context.Context, confirmation types.ToolConfirmation) error {
	rt.mu.Lock()
	rt.confirmations = append(rt.confirmations, confirmation)
	handler := rt.onSubmitConfirmation
	rt.mu.Unlock()
	select {
	case rt.confirmCh <- confirmation:
	default:
	}
	if handler != nil {
		return handler(ctx, rt, confirmation)
	}
	return nil
}

func (rt *fakeACPRuntime) CancelRun(ctx context.Context, runID string) error {
	rt.mu.Lock()
	rt.cancelledRuns = append(rt.cancelledRuns, runID)
	handler := rt.onCancelRun
	rt.mu.Unlock()
	select {
	case rt.cancelCh <- runID:
	default:
	}
	if handler != nil {
		return handler(ctx, rt, runID)
	}
	rt.mu.Lock()
	state, ok := rt.runs[runID]
	if ok {
		state.Status = types.RunStatusCancelled
		state.UpdatedAt = time.Now().UTC()
		rt.runs[runID] = state
	}
	rt.mu.Unlock()
	if ok {
		rt.publish(types.RunEvent{RunID: runID, WorkspaceID: state.WorkspaceID, Type: "run_cancelled", Payload: state})
	}
	return nil
}

func (rt *fakeACPRuntime) GetRun(ctx context.Context, runID string) (types.RunState, error) {
	if err := ctx.Err(); err != nil {
		return types.RunState{}, err
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	state, ok := rt.runs[runID]
	if !ok {
		return types.RunState{}, apperrors.Wrap("agent-runtime-system", "runtime.not_found", "run not found: "+runID, os.ErrNotExist)
	}
	return state, nil
}

func (rt *fakeACPRuntime) Subscribe(ctx context.Context) (<-chan types.RunEvent, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	sub := newFakeRuntimeSub()
	rt.mu.Lock()
	rt.subs[sub] = struct{}{}
	rt.mu.Unlock()
	unsubscribe := func() {
		rt.mu.Lock()
		delete(rt.subs, sub)
		rt.mu.Unlock()
		sub.close()
	}
	go func() {
		<-ctx.Done()
		unsubscribe()
	}()
	return sub.ch, unsubscribe, nil
}

func (rt *fakeACPRuntime) confirmationsSnapshot() []types.ToolConfirmation {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]types.ToolConfirmation(nil), rt.confirmations...)
}

func (rt *fakeACPRuntime) cancelledRunsSnapshot() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.cancelledRuns...)
}

// ============================================================================
// Common Fixture & Assertion Helpers
// ============================================================================

type testACPFixture struct {
	runtime    *fakeACPRuntime
	sessions   *fakeACPSessions
	roles      *fakeACPRoles
	workspaces *fakeACPWorkspaces
	providers  *fakeACPProviders
	system     System
}

func newDefaultACPFixture(t *testing.T) *testACPFixture {
	t.Helper()
	now := time.Now().UTC()
	roles := newFakeACPRoles(
		types.Role{ID: "role-default", Name: "Default Assistant", Description: "Default general role", CreatedAt: now, UpdatedAt: now},
		types.Role{ID: "role-repo", Name: "Repo Engineer", Description: "Repository engineer role", CreatedAt: now, UpdatedAt: now},
		types.Role{ID: "role-sub", Name: "Submodule Specialist", Description: "Submodule specialist role", CreatedAt: now, UpdatedAt: now},
	)
	workspaces := newFakeACPWorkspaces(
		types.Workspace{
			ID:                "ws-repo",
			Name:              "Repo Root",
			Directories:       []types.WorkspaceDirectory{{Path: "/repo", Alias: "repo"}},
			RegisteredRoleIDs: []string{"role-repo"},
			CreatedAt:         now,
			UpdatedAt:         now,
		},
		types.Workspace{
			ID:                "ws-sub",
			Name:              "Repo Submodule",
			Directories:       []types.WorkspaceDirectory{{Path: "/repo/sub", Alias: "sub"}},
			RegisteredRoleIDs: []string{"role-sub"},
			CreatedAt:         now,
			UpdatedAt:         now,
		},
	)
	providers := newFakeACPProviders(
		[]types.Provider{
			{
				ID:       "prov-1",
				Name:     "OpenAI",
				Protocol: types.ProviderProtocolOpenAI,
				RegisteredModels: []types.ProviderRegisteredModel{
					{
						ID:                     "gpt-5",
						SourceModelID:          "gpt-5",
						SupportsReasoning:      true,
						DefaultReasoningEffort: types.ReasoningEffortMedium,
					},
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
		[]types.ModelGroup{
			{
				ID:   "grp-1",
				Name: "Core Group",
				Models: []types.ModelGroupModel{
					{
						ID:                     "smart",
						Strategy:               types.RotationStrategyFallback,
						SupportsReasoning:      true,
						DefaultReasoningEffort: types.ReasoningEffortHigh,
						Members: []types.ModelGroupMember{
							{ProviderID: "prov-1", ModelID: "gpt-5", Weight: 1},
						},
					},
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
	)
	sessions := newFakeACPSessions()
	runtime := newFakeACPRuntime()
	sys, err := NewSystem(Config{
		AgentName:    "eucli-box",
		AgentTitle:   "Eucli Box",
		AgentVersion: "0.1.36",
	}, runtime, sessions, roles, workspaces, providers)
	if err != nil {
		t.Fatalf("NewSystem failed: %v", err)
	}
	return &testACPFixture{
		runtime:    runtime,
		sessions:   sessions,
		roles:      roles,
		workspaces: workspaces,
		providers:  providers,
		system:     sys,
	}
}

func intPtr(v int) *int { return &v }

func mustRawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%#v): %v", v, err)
	}
	return raw
}

func findConfigOption(opts []SessionConfigOption, id string) (SessionConfigOption, bool) {
	for _, opt := range opts {
		if opt.ID == id {
			return opt, true
		}
	}
	return SessionConfigOption{}, false
}

func hasSelectOptionValue(opts []SessionConfigSelectOption, value string) bool {
	for _, o := range opts {
		if o.Value == value {
			return true
		}
	}
	return false
}

func findSelectOptionMatching(opts []SessionConfigSelectOption, pred func(SessionConfigSelectOption) bool) (SessionConfigSelectOption, bool) {
	for _, o := range opts {
		if pred(o) {
			return o, true
		}
	}
	return SessionConfigSelectOption{}, false
}

func hasSessionMode(modes []SessionMode, id string) bool {
	for _, m := range modes {
		if m.ID == id {
			return true
		}
	}
	return false
}

func updateTypeOf(update map[string]any) string {
	s, _ := update["sessionUpdate"].(string)
	return s
}

func updateContentText(update map[string]any) string {
	content, ok := update["content"].(map[string]any)
	if !ok {
		return ""
	}
	text, _ := content["text"].(string)
	return text
}

func extractToolCallContentText(update map[string]any) string {
	items, ok := update["content"].([]any)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if inner, ok := item["content"].(map[string]any); ok {
			if txt, ok := inner["text"].(string); ok {
				sb.WriteString(txt)
			}
		} else if txt, ok := item["text"].(string); ok {
			sb.WriteString(txt)
		}
	}
	return sb.String()
}

func extractTerminalOutputDeltaData(update map[string]any) (string, bool) {
	meta, ok := update["_meta"].(map[string]any)
	if !ok {
		return "", false
	}
	tod, ok := meta["terminal_output_delta"].(map[string]any)
	if !ok {
		return "", false
	}
	data, ok := tod["data"].(string)
	return data, ok
}

func extractCompactionSummary(update map[string]any) string {
	if s, ok := update["summary"].(string); ok && s != "" {
		return s
	}
	if s, ok := update["text"].(string); ok && s != "" {
		return s
	}
	if s, ok := update["content"].(string); ok && s != "" {
		return s
	}
	if m, ok := update["content"].(map[string]any); ok {
		if s, ok := m["text"].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func hasAvailableCommand(update map[string]any, commandName string) bool {
	if updateTypeOf(update) != "available_commands_update" {
		return false
	}
	cmds, ok := update["availableCommands"].([]any)
	if !ok {
		return false
	}
	for _, raw := range cmds {
		cmd, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := cmd["name"].(string); name == commandName {
			return true
		}
	}
	return false
}

func waitChan[T any](t *testing.T, ch <-chan T, label string, timeout time.Duration) T {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		var zero T
		t.Fatalf("timed out after %v waiting for %s", timeout, label)
		return zero
	}
}
