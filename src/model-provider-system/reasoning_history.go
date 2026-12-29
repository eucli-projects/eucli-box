package modelprovider

import (
	"strings"

	"eucli-box/pkg/types"
)

// 历史思维链回传采用统一的双层隔离模型（单一入口）：
//  1. 协议源隔离：按 types.ReasoningSource*（"an" / "op" / "op_resp"）严格区分各线缆协议，
//     绝不把一种协议的专有载体或加密结构塞进另一种协议。
//  2. 产出来源隔离：当历史消息携带 Origin（供应商 + 模型）且本次请求指定目标坐标时，
//     只有供应商与模型同时一致才回传该轮思维链与加密签名/密文；跨供应商、跨模型或模型组
//     兜底切线时自动剥离异源思维链载体，保留正文与工具历史完整无缝续聊。

type reasoningReplayTarget struct {
	Protocol   types.ProviderProtocol
	ProviderID string
	ModelID    string
}

func reasoningTargetForRequest(protocol types.ProviderProtocol, request types.ModelRequest) reasoningReplayTarget {
	return reasoningReplayTarget{
		Protocol:   protocol,
		ProviderID: strings.TrimSpace(request.Coordinate.ProviderID),
		ModelID:    strings.TrimSpace(request.Coordinate.ModelID),
	}
}

// reasoningOriginMatches 判断历史消息的产出来源是否与目标供应商/模型兼容：
//   - Origin 为空（如外部 API 中转调用方自行维护历史，或更早未记录 RequestModel 的会话）：
//     交由协议源隔离把关；
//   - Target 未指定供应商与模型（如无坐标纯协议单测）：交由协议源隔离把关；
//   - 两者均非空：必须供应商 ID 与模型 ID 同时一致。
func reasoningOriginMatches(origin *types.RequestModel, target reasoningReplayTarget) bool {
	if origin == nil {
		return true
	}
	if target.ProviderID == "" && target.ModelID == "" {
		return true
	}
	if target.ProviderID != "" && strings.TrimSpace(origin.ProviderID) != target.ProviderID {
		return false
	}
	if target.ModelID != "" && strings.TrimSpace(origin.ModelID) != target.ModelID {
		return false
	}
	return true
}

// reasoningOriginStrictlyMatches 仅在历史消息显式带有 Origin 且与目标供应商和模型完全一致时返回 true。
// 专用于旧版已落盘会话的读时兼容（v0.1.44–0.1.46 曾将 openai_responses 标记为旧 source "op"）：
// 只有确凿证明来自同一个 openai_responses 供应商+模型时才承接旧加密体，绝不误收 Chat Completions 的 "op"。
func reasoningOriginStrictlyMatches(origin *types.RequestModel, target reasoningReplayTarget) bool {
	if origin == nil || target.ProviderID == "" || target.ModelID == "" {
		return false
	}
	return strings.TrimSpace(origin.ProviderID) == target.ProviderID &&
		strings.TrimSpace(origin.ModelID) == target.ModelID
}

func promptReasoningParts(message types.PromptMessage) []types.MessagePart {
	parts := make([]types.MessagePart, 0, len(message.Parts))
	for _, part := range message.Parts {
		if strings.TrimSpace(part.Type) != "reasoning" {
			continue
		}
		if strings.TrimSpace(part.Text) == "" && strings.TrimSpace(part.Signature) == "" && strings.TrimSpace(part.Data) == "" {
			continue
		}
		parts = append(parts, part)
	}
	return parts
}

// promptReasoningPartsForSource 只保留 source 精确匹配的思维链片段。
// source 为空表示按"未标记来源"匹配，不做任何跨来源兜底。
func promptReasoningPartsForSource(message types.PromptMessage, source string) []types.MessagePart {
	trimmedSource := strings.TrimSpace(source)
	matched := make([]types.MessagePart, 0, len(message.Parts))
	for _, part := range promptReasoningParts(message) {
		if strings.TrimSpace(part.Source) != trimmedSource {
			continue
		}
		matched = append(matched, part)
	}
	return matched
}

// openAIChatReasoningForReplay 提取可安全回传给 OpenAI Chat Completions 的明文 reasoning_content。
// Chat Completions 协议规范不存在 object 形态的 reasoning.encrypted_content，
// 因此无论历史记录是否带有加密体，此协议只回传同源的纯文本 reasoning_content。
func openAIChatReasoningForReplay(message types.PromptMessage, target reasoningReplayTarget) string {
	if !reasoningOriginMatches(message.Origin, target) {
		return ""
	}
	blocks := make([]string, 0, len(message.Parts))
	for _, part := range promptReasoningPartsForSource(message, types.ReasoningSourceOpenAIChat) {
		if text := strings.TrimSpace(part.Text); text != "" {
			blocks = append(blocks, text)
		}
	}
	return strings.Join(blocks, "\n\n")
}

// openAIResponsesReasoningItemForReplay 构造 OpenAI Responses 的原生 reasoning 输入项。
// 优先匹配 op_resp；对于旧版已落盘会话（同一供应商+同一模型且曾标记为 op 且含 encrypted_content），
// 做受控读时兼容，跨供应商或无溯源时绝不承接 op。
func openAIResponsesReasoningItemForReplay(message types.PromptMessage, target reasoningReplayTarget) (map[string]any, bool) {
	if !reasoningOriginMatches(message.Origin, target) {
		return nil, false
	}
	parts := promptReasoningPartsForSource(message, types.ReasoningSourceOpenAIResponses)
	if len(parts) == 0 && reasoningOriginStrictlyMatches(message.Origin, target) {
		parts = promptReasoningPartsForSource(message, types.ReasoningSourceOpenAIChat)
	}
	if len(parts) == 0 {
		return nil, false
	}
	encrypted := ""
	summaries := make([]string, 0, len(parts))
	for _, part := range parts {
		if encrypted == "" {
			encrypted = strings.TrimSpace(part.Data)
		}
		if text := strings.TrimSpace(part.Text); text != "" {
			summaries = append(summaries, text)
		}
	}
	if encrypted == "" {
		return nil, false
	}
	item := map[string]any{
		"type":              "reasoning",
		"encrypted_content": encrypted,
		"summary":           []any{},
	}
	if joined := strings.Join(summaries, "\n\n"); joined != "" {
		item["summary"] = []map[string]any{
			{"type": "summary_text", "text": joined},
		}
	}
	return item, true
}

// anthropicReasoningBlocksForReplay 按 Anthropic Messages 严格线缆契约构造历史思考块：
//   - redacted_thinking 必须作为独立块 {"type":"redacted_thinking","data":...} 发出，绝不把 data 塞进 thinking 块；
//   - thinking 块必须携带有效 signature 才发出，绝不向 Anthropic 发无签名 thinking 块；
//   - 支持单 part（合并保存）与多 part（如 API 中转传入多个独立块）并保持各块原序与签名完整性。
func anthropicReasoningBlocksForReplay(message types.PromptMessage, target reasoningReplayTarget) []map[string]any {
	if !reasoningOriginMatches(message.Origin, target) {
		return nil
	}
	parts := promptReasoningPartsForSource(message, types.ReasoningSourceAnthropic)
	if len(parts) == 0 {
		return nil
	}
	blocks := make([]map[string]any, 0, len(parts)*2)
	seenRedacted := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		data := strings.TrimSpace(part.Data)
		if data != "" {
			if _, dup := seenRedacted[data]; !dup {
				seenRedacted[data] = struct{}{}
				blocks = append(blocks, map[string]any{
					"type": "redacted_thinking",
					"data": data,
				})
			}
		}
		signature := strings.TrimSpace(part.Signature)
		if signature != "" {
			blocks = append(blocks, map[string]any{
				"type":      "thinking",
				"thinking":  part.Text,
				"signature": signature,
			})
		}
	}
	return blocks
}
