package agentruntime

import (
	"context"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

func TestStartRunPropagatesSessionIDToModelRequest(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/sess-cache-anchor-42"] = types.Session{
		ID:         "sess-cache-anchor-42",
		RoleID:     "developer",
		Title:      "Cache Anchor",
		Status:     string(types.RunStatusCompleted),
		CreatedAt:  now,
		UpdatedAt:  now,
		LastActive: now,
	}
	fakes.provider.responses = []types.ModelResponse{{ID: "resp-1", Content: "ok"}}
	sys := newTestRuntime(t, fakes, Config{})

	if _, err := sys.StartRun(context.Background(), types.RunRequest{
		RoleID:    "developer",
		SessionID: "sess-cache-anchor-42",
		Stream:    types.BoolPtr(false),
		Message:   "hello",
	}); err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 3*time.Second)

	req := fakes.provider.lastRequest()
	if req.SessionID != "sess-cache-anchor-42" {
		t.Fatalf("ModelRequest.SessionID = %q, want %q", req.SessionID, "sess-cache-anchor-42")
	}
}
