package agentruntime

import (
	"context"
	"testing"

	apperrors "eucli-box/pkg/errors"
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
