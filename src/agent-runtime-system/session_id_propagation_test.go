package agentruntime

import (
	"context"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

func TestStartRunPropagatesSessionIDToModelRequest(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{{ID: "resp-1", Content: "ok"}}
	sys := newTestRuntime(t, fakes, Config{})

	state, err := sys.StartRun(context.Background(), types.RunRequest{
		RoleID:    "developer",
		SessionID: "sess-cache-anchor-42",
		Stream:    types.BoolPtr(false),
		Message:   "hello",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		current, gErr := sys.GetRun(context.Background(), state.ID)
		if gErr == nil && current.Status == types.RunStatusCompleted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	req := fakes.provider.lastRequest()
	if req.SessionID != "sess-cache-anchor-42" {
		t.Fatalf("ModelRequest.SessionID = %q, want %q", req.SessionID, "sess-cache-anchor-42")
	}
}
