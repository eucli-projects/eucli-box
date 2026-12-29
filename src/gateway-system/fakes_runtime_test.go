package gateway

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

type fakeGatewayRuntime struct {
	mu                        sync.Mutex
	started                   types.RunRequest
	startState                *types.RunState
	startErr                  error
	runs                      map[string]types.RunState
	subscribers               []chan types.RunEvent
	conversationImage         types.ConversationImageConfig
	toolAutoAsync             types.ToolAutoAsyncConfig
	toolParallelLimit         types.ToolParallelLimitConfig
	toolParallelLimitSet      bool
	interjectionSnapshot      types.RunInterjectionQueueSnapshot
	interjectionMutation      types.RunInterjectionMutationResult
	interjectionErr           error
	lastEnqueuedRunID         string
	lastEnqueuedReq           types.RunInterjectionRequest
	lastRemovedRunID          string
	lastRemovedInterjectionID string
	lastClearedRunID          string
}

func newFakeGatewayRuntime() *fakeGatewayRuntime {
	return &fakeGatewayRuntime{runs: map[string]types.RunState{"run-1": {ID: "run-1", Status: types.RunStatusRunning}}}
}

func (f *fakeGatewayRuntime) StartRun(ctx context.Context, request types.RunRequest) (types.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = request
	if f.startErr != nil {
		return types.RunState{}, f.startErr
	}
	if f.startState != nil {
		return *f.startState, nil
	}
	state := types.RunState{ID: "run-1", RoleID: request.RoleID, Status: types.RunStatusCreated}
	f.runs[state.ID] = state
	return state, nil
}

func (f *fakeGatewayRuntime) SubmitToolConfirmation(ctx context.Context, confirmation types.ToolConfirmation) error {
	return nil
}

func (f *fakeGatewayRuntime) CancelRun(ctx context.Context, runID string) error { return nil }

func (f *fakeGatewayRuntime) GetRun(ctx context.Context, runID string) (types.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	state, ok := f.runs[runID]
	if !ok {
		return types.RunState{}, errors.New("missing")
	}
	return state, nil
}

func (f *fakeGatewayRuntime) ListActiveRuns(ctx context.Context) ([]types.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs := make([]types.RunState, 0, len(f.runs))
	for _, state := range f.runs {
		if state.Status == types.RunStatusCreated || state.Status == types.RunStatusRunning || state.Status == types.RunStatusWaitingConfirmation {
			runs = append(runs, state)
		}
	}
	return runs, nil
}

func (f *fakeGatewayRuntime) EnqueueRunInterjection(ctx context.Context, runID string, request types.RunInterjectionRequest) (types.RunInterjectionMutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastEnqueuedRunID = runID
	f.lastEnqueuedReq = request
	if f.interjectionErr != nil {
		return types.RunInterjectionMutationResult{}, f.interjectionErr
	}
	return f.interjectionMutation, nil
}

func (f *fakeGatewayRuntime) ListRunInterjections(ctx context.Context, runID string) (types.RunInterjectionQueueSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.interjectionErr != nil {
		return types.RunInterjectionQueueSnapshot{}, f.interjectionErr
	}
	return f.interjectionSnapshot, nil
}

func (f *fakeGatewayRuntime) RemoveRunInterjection(ctx context.Context, runID string, interjectionID string) (types.RunInterjectionMutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRemovedRunID = runID
	f.lastRemovedInterjectionID = interjectionID
	if f.interjectionErr != nil {
		return types.RunInterjectionMutationResult{}, f.interjectionErr
	}
	return f.interjectionMutation, nil
}

func (f *fakeGatewayRuntime) ClearRunInterjections(ctx context.Context, runID string) (types.RunInterjectionMutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastClearedRunID = runID
	if f.interjectionErr != nil {
		return types.RunInterjectionMutationResult{}, f.interjectionErr
	}
	return f.interjectionMutation, nil
}

func (f *fakeGatewayRuntime) ListAsyncToolTasks(ctx context.Context, query types.AsyncToolTaskQuery) ([]types.AsyncToolTask, error) {
	return []types.AsyncToolTask{}, nil
}

func (f *fakeGatewayRuntime) LoadConversationImageConfig(ctx context.Context) (types.ConversationImageConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conversationImage == (types.ConversationImageConfig{}) {
		return types.DefaultConversationImageConfig(), nil
	}
	return f.conversationImage, nil
}

func (f *fakeGatewayRuntime) SaveConversationImageConfig(ctx context.Context, config types.ConversationImageConfig) (types.ConversationImageConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conversationImage = types.NormalizeConversationImageConfig(config)
	return f.conversationImage, nil
}

func (f *fakeGatewayRuntime) LoadToolAutoAsyncConfig(ctx context.Context) (types.ToolAutoAsyncConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.toolAutoAsync == (types.ToolAutoAsyncConfig{}) {
		return types.DefaultToolAutoAsyncConfig(), nil
	}
	return f.toolAutoAsync, nil
}

func (f *fakeGatewayRuntime) SaveToolAutoAsyncConfig(ctx context.Context, config types.ToolAutoAsyncConfig) (types.ToolAutoAsyncConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if config.TimeoutMs != 0 && !types.ToolAutoAsyncTimeoutMsValid(config.TimeoutMs) {
		return types.ToolAutoAsyncConfig{}, apperrors.New("agent-runtime-system", "runtime.invalid_request", "tool auto async timeout is out of range")
	}
	f.toolAutoAsync = types.NormalizeToolAutoAsyncConfig(config)
	return f.toolAutoAsync, nil
}

func (f *fakeGatewayRuntime) LoadToolParallelLimitConfig(ctx context.Context) (types.ToolParallelLimitConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.toolParallelLimitSet {
		return types.DefaultToolParallelLimitConfig(), nil
	}
	return f.toolParallelLimit, nil
}

func (f *fakeGatewayRuntime) SaveToolParallelLimitConfig(ctx context.Context, config types.ToolParallelLimitConfig) (types.ToolParallelLimitConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !types.ToolParallelLimitValid(config.MaxParallelTools) {
		return types.ToolParallelLimitConfig{}, apperrors.New("agent-runtime-system", "runtime.invalid_request", "max parallel tools must be at least 1")
	}
	f.toolParallelLimitSet = true
	f.toolParallelLimit = types.NormalizeToolParallelLimitConfig(config)
	f.toolParallelLimit.UpdatedAt = time.Now().UTC()
	return f.toolParallelLimit, nil
}

func (f *fakeGatewayRuntime) Subscribe(ctx context.Context) (<-chan types.RunEvent, func(), error) {
	ch := make(chan types.RunEvent, 16)
	f.mu.Lock()
	f.subscribers = append(f.subscribers, ch)
	f.mu.Unlock()
	unsubscribe := func() { close(ch) }
	return ch, unsubscribe, nil
}

func (f *fakeGatewayRuntime) waitSubscribers(t *testing.T, count int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		current := len(f.subscribers)
		f.mu.Unlock()
		if current >= count {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("runtime subscriber count did not reach %d", count)
}

func (f *fakeGatewayRuntime) publish(event types.RunEvent) {
	f.mu.Lock()
	subscribers := append([]chan types.RunEvent(nil), f.subscribers...)
	f.mu.Unlock()
	for _, ch := range subscribers {
		ch <- event
	}
}
