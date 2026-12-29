package modelprovider

import (
	"reflect"
	"testing"

	"eucli-box/pkg/types"
)

// 守卫「按协议 + 产出来源双层隔离思维链」：
//   - an      -> Anthropic Messages（独立 redacted_thinking + 必须带签名的 thinking 块）
//   - op      -> OpenAI Chat Completions（仅明文 reasoning_content，绝不发 object 形态 reasoning）
//   - op_resp -> OpenAI Responses（原生 reasoning.encrypted_content 项）
// 别家的思考不会被并进当前协议载体，也不会伪造无来源或无签名的非法块。

func reasoningPart(source string, text string, signature string, data string) types.MessagePart {
	return types.MessagePart{Type: "reasoning", Source: source, Text: text, Signature: signature, Data: data}
}

func assistantPromptMessage(content string, parts ...types.MessagePart) types.PromptMessage {
	return types.PromptMessage{Role: "assistant", Content: content, Parts: parts}
}

func anthropicTextContent(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text}}
}

func anthropicBlocksByType(t *testing.T, content any, blockType string) []map[string]any {
	t.Helper()
	blocks, ok := content.([]map[string]any)
	if !ok {
		t.Fatalf("Anthropic content 不是内容块列表: %#v", content)
	}
	matched := make([]map[string]any, 0, len(blocks))
	for _, block := range blocks {
		if block["type"] == blockType {
			matched = append(matched, block)
		}
	}
	return matched
}

func TestAnthropicReasoningContentDropsOtherSourceText(t *testing.T) {
	// 从 OpenAI / OpenAI Responses 切到 Claude：别家明文与密文都不进 thinking 块。
	for _, src := range []string{types.ReasoningSourceOpenAIChat, types.ReasoningSourceOpenAIResponses} {
		message := assistantPromptMessage("正式回答", reasoningPart(src, "OpenAI 的思路", "", "op-cipher"))
		content := anthropicTextContent("正式回答")
		got := appendAnthropicReasoningContent(content, message, reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest})

		if blocks := anthropicBlocksByType(t, got, "thinking"); len(blocks) != 0 {
			t.Fatalf("source=%s 无 an 来源记录时不应生成 thinking 块: %#v", src, blocks)
		}
		if blocks := anthropicBlocksByType(t, got, "redacted_thinking"); len(blocks) != 0 {
			t.Fatalf("source=%s 无 an 来源记录时不应生成 redacted_thinking 块: %#v", src, blocks)
		}
		if !reflect.DeepEqual(got, anthropicTextContent("正式回答")) {
			t.Fatalf("source=%s 正文应原样保留: %#v", src, got)
		}
	}
}

func TestAnthropicReasoningContentWithoutAnyRecordKeepsContent(t *testing.T) {
	message := assistantPromptMessage("正式回答")
	target := reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest}

	if got := appendAnthropicReasoningContent("正式回答", message, target); got != "正式回答" {
		t.Fatalf("无任何思维链记录时应原样返回正文, got %#v", got)
	}
	if got := appendAnthropicReasoningContent(anthropicTextContent("正式回答"), message, target); !reflect.DeepEqual(got, anthropicTextContent("正式回答")) {
		t.Fatalf("无任何思维链记录时不应新增内容块: %#v", got)
	}
}

func TestAnthropicReasoningContentCarriesAnSourceAsSeparateRedactedAndSignedThinking(t *testing.T) {
	message := assistantPromptMessage("正式回答", reasoningPart(types.ReasoningSourceAnthropic, "Claude 的思路", "an-signature", "an-cipher"))
	target := reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest}

	got := appendAnthropicReasoningContent(anthropicTextContent("正式回答"), message, target)

	redacted := anthropicBlocksByType(t, got, "redacted_thinking")
	if len(redacted) != 1 || redacted[0]["data"] != "an-cipher" {
		t.Fatalf("redacted_thinking = %#v", redacted)
	}
	thinking := anthropicBlocksByType(t, got, "thinking")
	if len(thinking) != 1 {
		t.Fatalf("thinking 块数量 = %d, want 1: %#v", len(thinking), got)
	}
	if thinking[0]["thinking"] != "Claude 的思路" || thinking[0]["signature"] != "an-signature" {
		t.Fatalf("thinking = %#v", thinking[0])
	}
	if _, hasData := thinking[0]["data"]; hasData {
		t.Fatalf("thinking 块绝不能携带非法 data 字段: %#v", thinking[0])
	}
}

func TestOpenAIAssistantMessageDropsOtherSourceText(t *testing.T) {
	// 对称守卫：Anthropic 与 OpenAI Responses 的思考都不进 OpenAI Chat Completions。
	target := reasoningReplayTarget{Protocol: types.ProviderProtocolOpenAI}
	for _, src := range []string{types.ReasoningSourceAnthropic, types.ReasoningSourceOpenAIResponses} {
		message := assistantPromptMessage("正式回答", reasoningPart(src, "别家的思路", "sig", "cipher"))
		assistant, ok := openAIAssistantMessage(message, target, false)
		if !ok {
			t.Fatalf("source=%s 有正文时不该跳过消息", src)
		}
		if reasoning, exists := assistant["reasoning_content"]; exists {
			t.Fatalf("source=%s 不应发 reasoning_content: %#v", src, reasoning)
		}
		if reasoning, exists := assistant["reasoning"]; exists {
			t.Fatalf("source=%s 不应发 reasoning 载体: %#v", src, reasoning)
		}
	}
}

func TestOpenAIAssistantMessageWithoutAnyRecordSendsNoReasoning(t *testing.T) {
	message := assistantPromptMessage("正式回答")
	assistant, ok := openAIAssistantMessage(message, reasoningReplayTarget{Protocol: types.ProviderProtocolOpenAI}, false)
	if !ok {
		t.Fatal("expected assistant message")
	}
	if _, exists := assistant["reasoning_content"]; exists {
		t.Fatalf("无任何思维链记录时不应发 reasoning_content: %#v", assistant)
	}
	if _, exists := assistant["reasoning"]; exists {
		t.Fatalf("无任何思维链记录时不应发 reasoning 载体: %#v", assistant)
	}
}

func TestOpenAIAssistantMessageCarriesOpTextAndNeverEmitsReasoningObject(t *testing.T) {
	message := assistantPromptMessage("正式回答", reasoningPart(types.ReasoningSourceOpenAIChat, "OpenAI Chat 的思路", "", "legacy-cipher"))
	assistant, ok := openAIAssistantMessage(message, reasoningReplayTarget{Protocol: types.ProviderProtocolOpenAI}, false)
	if !ok {
		t.Fatal("expected assistant message")
	}
	if got := assistant["reasoning_content"]; got != "OpenAI Chat 的思路" {
		t.Fatalf("reasoning_content = %#v", got)
	}
	if got, exists := assistant["reasoning"]; exists {
		t.Fatalf("Chat Completions 绝不能发送 object 形态 reasoning 字段: %#v", got)
	}
}

func TestReasoningSourceIsolationSplitsMixedMessage(t *testing.T) {
	// 同一消息里同时含 op / op_resp / an：各自只取自己协议那份，绝不互相串味。
	message := assistantPromptMessage(
		"正式回答",
		reasoningPart(types.ReasoningSourceOpenAIChat, "Chat 的思路", "", "chat-ignored-cipher"),
		reasoningPart(types.ReasoningSourceOpenAIResponses, "Responses 的摘要", "", "resp-cipher"),
		reasoningPart(types.ReasoningSourceAnthropic, "Claude 的第一段", "an-sig-1", "an-cipher"),
		reasoningPart(types.ReasoningSourceAnthropic, "Claude 的第二段", "an-sig-2", ""),
	)

	anGot := appendAnthropicReasoningContent(anthropicTextContent("正式回答"), message, reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest})
	if redacted := anthropicBlocksByType(t, anGot, "redacted_thinking"); len(redacted) != 1 || redacted[0]["data"] != "an-cipher" {
		t.Fatalf("an redacted = %#v", redacted)
	}
	anThinking := anthropicBlocksByType(t, anGot, "thinking")
	if len(anThinking) != 2 || anThinking[0]["thinking"] != "Claude 的第一段" || anThinking[0]["signature"] != "an-sig-1" || anThinking[1]["thinking"] != "Claude 的第二段" || anThinking[1]["signature"] != "an-sig-2" {
		t.Fatalf("an thinking = %#v", anThinking)
	}

	chatGot, ok := openAIAssistantMessage(message, reasoningReplayTarget{Protocol: types.ProviderProtocolOpenAI}, false)
	if !ok || chatGot["reasoning_content"] != "Chat 的思路" {
		t.Fatalf("chat = %#v", chatGot)
	}
	if _, exists := chatGot["reasoning"]; exists {
		t.Fatalf("chat must not emit reasoning object: %#v", chatGot)
	}

	respItem, ok := openAIResponsesReasoningItemForReplay(message, reasoningReplayTarget{Protocol: types.ProviderProtocolOpenAIResponses})
	if !ok || respItem["encrypted_content"] != "resp-cipher" {
		t.Fatalf("responses reasoning item = %#v ok=%v", respItem, ok)
	}
	summary, _ := respItem["summary"].([]map[string]any)
	if len(summary) != 1 || summary[0]["text"] != "Responses 的摘要" {
		t.Fatalf("responses summary = %#v", respItem["summary"])
	}
}
