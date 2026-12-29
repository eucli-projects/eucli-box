package agentruntime

import (
	"context"
	"testing"

	"eucli-box/pkg/types"
)

// TestRuntimeMessageToPromptPropagatesOriginRequestModel 钉住运行时组装历史提示词时
// 把每条消息已持久化的 RequestModel 透传为只读 Origin 副本，供协议层执行同源思维链隔离。
func TestRuntimeMessageToPromptPropagatesOriginRequestModel(t *testing.T) {
	fakes := newRuntimeFakes()
	sys := newTestRuntime(t, fakes, Config{}).(*system)

	origin := &types.RequestModel{
		ProviderID:   "chatgpt-sub",
		ProviderName: "ChatGPT 订阅",
		ModelID:      "gpt-6.3-astra",
	}
	msg := types.Message{
		ID:           "msg-1",
		Type:         "assistant",
		Content:      "上一轮回答",
		RequestModel: origin,
		Parts: []types.MessagePart{{
			Type:   "reasoning",
			Source: types.ReasoningSourceOpenAIResponses,
			Text:   "内部摘要",
			Data:   "enc_blob",
		}},
	}

	prompt, err := sys.runtimeMessageToPrompt(context.Background(), msg, 0, &conversationImagePlan{})
	if err != nil {
		t.Fatalf("runtimeMessageToPrompt() error = %v", err)
	}
	if prompt.Origin == nil {
		t.Fatal("expected prompt.Origin to be populated from message.RequestModel")
	}
	if prompt.Origin.ProviderID != "chatgpt-sub" || prompt.Origin.ModelID != "gpt-6.3-astra" {
		t.Fatalf("prompt.Origin = %#v", prompt.Origin)
	}
	// 确认深拷贝隔离：修改视图不污染原消息。
	prompt.Origin.ProviderID = "mutated"
	if msg.RequestModel.ProviderID != "chatgpt-sub" {
		t.Fatalf("mutating prompt.Origin leaked into message.RequestModel: %#v", msg.RequestModel)
	}
}
