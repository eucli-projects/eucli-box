package agentruntime

import (
	"context"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

// TestModelRetryDecisionSkipsExhaustedModelGroup 钉住运行时不叠加兜底：
// 模型组已经把成员逐个试完，运行时再重试只会把上游调用量成倍放大。
func TestModelRetryDecisionSkipsExhaustedModelGroup(t *testing.T) {
	upstream := apperrors.WrapWithDetails("model-provider-system", apperrors.CodeProviderServiceFailed, "boom", nil, map[string]any{"statusCode": 503})
	err := apperrors.WrapWithCauses("model-provider-system", apperrors.CodeProviderModelGroupExhausted, "fallback exhausted", []error{upstream})

	if decision := modelRetryDecisionForError(err, 1); decision.Retryable {
		t.Fatalf("decision = %#v, want 不可重试", decision)
	}
}

// TestModelRetryDecisionKeepsUpstreamStatusRetry 钉住原有重试判定没有被改坏。
func TestModelRetryDecisionKeepsUpstreamStatusRetry(t *testing.T) {
	rateLimited := apperrors.WrapWithDetails("model-provider-system", apperrors.CodeProviderServiceFailed, "rate limited", nil, map[string]any{"statusCode": 429})
	decision := modelRetryDecisionForError(rateLimited, 1)
	if !decision.Retryable || decision.Message != modelRetryStatusRateLimited {
		t.Fatalf("429 decision = %#v", decision)
	}

	badRequest := apperrors.WrapWithDetails("model-provider-system", apperrors.CodeProviderServiceFailed, "bad request", nil, map[string]any{"statusCode": 400})
	if decision := modelRetryDecisionForError(badRequest, 1); decision.Retryable {
		t.Fatalf("400 decision = %#v, want 不可重试", decision)
	}

	canceled := apperrors.Wrap("model-provider-system", "provider.network_failed", "canceled", context.Canceled)
	if decision := modelRetryDecisionForError(canceled, 1); decision.Retryable {
		t.Fatalf("取消 decision = %#v, want 不可重试", decision)
	}
}

// TestModelRetryDecisionHandlesInStreamTransientErrors 钉住流式传输中途收到服务端偶发错误
// （即使未携带 HTTP statusCode，但 details.type 为 server_error/overloaded_error/rate_limit_exceeded）
// 也会被判定为可重试，从而触发运行时回滚半成品并自动重发；而客户端参数类错误保持不可重试。
func TestModelRetryDecisionHandlesInStreamTransientErrors(t *testing.T) {
	cases := []struct {
		name          string
		errType       string
		wantRetryable bool
		wantMessage   string
	}{
		{"OpenAI server_error", "server_error", true, modelRetryStatusServiceBusy},
		{"Anthropic overloaded_error", "overloaded_error", true, modelRetryStatusServiceBusy},
		{"OpenAI api_error", "api_error", true, modelRetryStatusServiceBusy},
		{"流内 rate_limit_exceeded", "rate_limit_exceeded", true, modelRetryStatusRateLimited},
		{"流内 request_timeout", "request_timeout", true, modelRetryStatusServiceBusy},
		{"客户端参数错误不重试", "invalid_request_error", false, ""},
		{"上下文超长不重试", "context_length_exceeded", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := apperrors.WrapWithDetails("model-provider-system", apperrors.CodeProviderServiceFailed, "stream boom", nil, map[string]any{
				"type": tc.errType,
				"body": `{"error":{"type":"` + tc.errType + `"}}`,
			})
			wrapped := runtimeProviderFailed("failed to stream model request", upstream)
			decision := modelRetryDecisionForError(wrapped, 1)
			if decision.Retryable != tc.wantRetryable {
				t.Fatalf("Retryable = %v, want %v (decision=%#v)", decision.Retryable, tc.wantRetryable, decision)
			}
			if tc.wantRetryable && decision.Message != tc.wantMessage {
				t.Fatalf("Message = %q, want %q", decision.Message, tc.wantMessage)
			}
		})
	}
}

// TestModelRetryBeforeFirstTokenDoesNotRepublishPreviousAssistant 钉住跨轮重试广播边界：
// 工具回合收口后进入下一轮模型请求，在新一轮尚未创建助手消息（首字前）触发自动重试时，
// 只能发布 run_retrying，绝不能回退到 messageParent 重新把上一轮已完成的助手消息带 retry 广播出去。
func TestModelRetryBeforeFirstTokenDoesNotRepublishPreviousAssistant(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", ToolIntents: []types.ToolIntent{{ID: "call-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{},
		{ID: "m3", Content: "all done"},
	}
	fakes.provider.errors = []error{
		nil,
		retryableProviderServiceError("upstream temporarily busy", "1"),
		nil,
	}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()

	state, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "check readme",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}

	var sawRetrying bool
	var retryUpdates []types.RunAssistantMessageUpdate
	deadline := time.After(5 * time.Second)
	for {
		select {
		case evt := <-events:
			if evt.RunID != state.ID {
				continue
			}
			switch evt.Type {
			case "run_retrying":
				sawRetrying = true
			case "assistant_message_update":
				if payload, ok := evt.Payload.(types.RunAssistantMessageUpdate); ok && payload.Retry != nil {
					retryUpdates = append(retryUpdates, payload)
				}
			case "run_completed", "run_failed", "run_cancelled":
				if evt.Type != "run_completed" {
					t.Fatalf("terminal event = %s, want run_completed", evt.Type)
				}
				if !sawRetrying {
					t.Fatalf("expected run_retrying event before completion")
				}
				if len(retryUpdates) != 0 {
					t.Fatalf("unexpected assistant_message_update with retry targeting previous assistant: %#v", retryUpdates)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for run %s completion", state.ID)
		}
	}
}

// TestStreamRetryAfterPartialOutputPublishesRolledBackActiveAssistant 钉住同轮流式回滚广播：
// 当本轮已经吐出部分流式内容（存在 activeAssistantID）再遭遇可重试失败时，
// 回滚清空后仍应广播本轮助手消息更新，让客户端立刻清掉半成品并保持重试态。
func TestStreamRetryAfterPartialOutputPublishesRolledBackActiveAssistant(t *testing.T) {
	fakes := newRuntimeFakes()
	fakes.provider.streamEventsBatches = [][]types.ModelStreamEvent{
		{{Type: types.ModelStreamEventContentDelta, ContentDelta: "stale partial", Content: "stale partial", CreatedAt: time.Now().UTC()}},
		{{Type: types.ModelStreamEventContentDelta, ContentDelta: "clean answer", Content: "clean answer", CreatedAt: time.Now().UTC()}},
	}
	fakes.provider.streamPostErrors = []error{
		retryableProviderServiceError("upstream temporarily busy", "1"),
		nil,
	}
	fakes.provider.streamResponses = []types.ModelResponse{
		{ID: "m1"},
		{ID: "m2", Content: "clean answer"},
	}
	system := newTestRuntime(t, fakes, Config{})
	events, unsubscribe, err := system.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer unsubscribe()

	state, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(true),
		Message: "stream please",
	})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}

	var rolledBackRetryUpdate *types.RunAssistantMessageUpdate
	deadline := time.After(5 * time.Second)
	for {
		select {
		case evt := <-events:
			if evt.RunID != state.ID {
				continue
			}
			switch evt.Type {
			case "assistant_message_update":
				if payload, ok := evt.Payload.(types.RunAssistantMessageUpdate); ok && payload.Retry != nil {
					copied := payload
					rolledBackRetryUpdate = &copied
				}
			case "run_completed", "run_failed", "run_cancelled":
				if evt.Type != "run_completed" {
					t.Fatalf("terminal event = %s, want run_completed", evt.Type)
				}
				if rolledBackRetryUpdate == nil {
					t.Fatalf("expected rolled-back active assistant update with retry")
				}
				if rolledBackRetryUpdate.Message.Content != "" {
					t.Fatalf("rolled-back retry message content = %q, want empty", rolledBackRetryUpdate.Message.Content)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for run %s completion", state.ID)
		}
	}
}
