package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ----- 同协议转发验收 -----

// checkOpenAIBasic 核验 OpenAI→OpenAI 非流式基础响应。
func (v *verifier) checkOpenAIBasic() (string, error) {
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/chat/completions",
		credentialBearer, false, openAIChatRequest("provider/mock-openai/"+mockOpenAIModel, "@mock:basic"))
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusOK {
		return "", statusError("OpenAI→OpenAI 基础请求", result)
	}
	completion, err := decodeOpenAICompletion(result)
	if err != nil {
		return "", err
	}
	message, err := completionMessage(completion)
	if err != nil {
		return "", err
	}
	if !strings.Contains(openAIMessageText(message), "基础仿真响应正常") {
		return "", fmt.Errorf("基础响应正文 = %q", openAIMessageText(message))
	}
	if completion.Usage == nil {
		return "", errors.New("基础响应缺少 usage")
	}
	return "正文与 usage 均符合预期", nil
}

// completionMessage 取出非流式响应的唯一助手消息。
func completionMessage(completion openAICompletion) (openAIMessage, error) {
	if len(completion.Choices) != 1 {
		return openAIMessage{}, fmt.Errorf("choices 数量 = %d，期望 1", len(completion.Choices))
	}
	message := completion.Choices[0].Message
	if message.Content == nil {
		return openAIMessage{}, errors.New("助手消息缺少 content")
	}
	return message, nil
}

// openAIMessageText 安全读取助手消息正文。
func openAIMessageText(message openAIMessage) string {
	if message.Content == nil {
		return ""
	}
	return *message.Content
}

// checkOpenAIStreamFast 核验 OpenAI→OpenAI 高频流式增量与 [DONE] 收尾。
func (v *verifier) checkOpenAIStreamFast() (string, error) {
	body := openAIChatRequest("provider/mock-openai/"+mockOpenAIModel, "@mock:stream-fast")
	body["stream"] = true
	body["stream_options"] = map[string]any{"include_usage": true}
	stream, err := v.readRelayStream(v.longTerm, "/v1/chat/completions", credentialBearer, false, body)
	if err != nil {
		return "", err
	}
	if stream.Status != http.StatusOK {
		return "", fmt.Errorf("流式请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	decoded, err := decodeOpenAIStream(stream.Events)
	if err != nil {
		return "", err
	}
	if !decoded.Done {
		return "", errors.New("流式响应缺少 [DONE] 收尾")
	}
	if decoded.ContentChunks < 50 {
		return "", fmt.Errorf("正文增量帧数 = %d，期望大量连续增量", decoded.ContentChunks)
	}
	if !strings.Contains(decoded.Content, "高频流式性能测试") || !strings.Contains(decoded.Content, "流式数据段落") {
		return "", fmt.Errorf("拼接正文不完整（%d 字符）", len(decoded.Content))
	}
	if decoded.Usage == nil {
		return "", errors.New("流式响应缺少 usage 分片")
	}
	return fmt.Sprintf("收到 %d 个正文增量并以 [DONE] 收尾", decoded.ContentChunks), nil
}

// streamBody 把事件列表还原为可读的错误片段。
func streamBody(stream streamResult) []byte {
	parts := make([]string, 0, len(stream.Events))
	for _, event := range stream.Events {
		parts = append(parts, event.Name+event.Data)
	}
	return []byte(strings.Join(parts, "\n"))
}

// checkOpenAIReasoning 核验 OpenAI→OpenAI 推理内容的非流式与流式输出。
func (v *verifier) checkOpenAIReasoning() (string, error) {
	nonStream, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/chat/completions",
		credentialBearer, false, openAIChatRequest("provider/mock-openai/"+mockOpenAIModel, "@mock:reasoning"))
	if err != nil {
		return "", err
	}
	if nonStream.Status != http.StatusOK {
		return "", statusError("OpenAI→OpenAI 推理非流式", nonStream)
	}
	completion, err := decodeOpenAICompletion(nonStream)
	if err != nil {
		return "", err
	}
	message, err := completionMessage(completion)
	if err != nil {
		return "", err
	}
	if !strings.Contains(message.ReasoningContent, "第一步") || !strings.Contains(openAIMessageText(message), "完整推理过程") {
		return "", fmt.Errorf("非流式推理输出 reasoning=%q content=%q", message.ReasoningContent, openAIMessageText(message))
	}
	body := openAIChatRequest("provider/mock-openai/"+mockOpenAIModel, "@mock:reasoning")
	body["stream"] = true
	stream, err := v.readRelayStream(v.longTerm, "/v1/chat/completions", credentialBearer, false, body)
	if err != nil {
		return "", err
	}
	if stream.Status != http.StatusOK {
		return "", fmt.Errorf("推理流式请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	decoded, err := decodeOpenAIStream(stream.Events)
	if err != nil {
		return "", err
	}
	if !strings.Contains(decoded.Reasoning, "第一步") || !strings.Contains(decoded.Content, "完整推理过程") {
		return "", fmt.Errorf("流式推理输出 reasoning=%q content=%q", decoded.Reasoning, decoded.Content)
	}
	if !decoded.Done {
		return "", errors.New("流式推理缺少 [DONE]")
	}
	return "非流式与流式均带出 reasoning_content 与 content", nil
}

// checkAnthropicBasic 核验 Anthropic→Anthropic 非流式基础响应。
func (v *verifier) checkAnthropicBasic() (string, error) {
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/messages", credentialAPIKey, true,
		anthropicMessagesRequest("provider/mock-anthropic/"+mockAnthropicModel, "@mock:basic"))
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusOK {
		return "", statusError("Anthropic→Anthropic 基础请求", result)
	}
	message, err := decodeAnthropicMessage(result)
	if err != nil {
		return "", err
	}
	if message.Type != "message" {
		return "", fmt.Errorf("响应 type = %q，期望 message", message.Type)
	}
	if !strings.Contains(anthropicText(message), "基础仿真响应正常") {
		return "", fmt.Errorf("text 块内容 = %q", anthropicText(message))
	}
	return "type=message 且 text 块内容正确", nil
}

// anthropicText 拼接响应中的全部 text 块。
func anthropicText(message anthropicMessage) string {
	var builder strings.Builder
	for _, block := range message.Content {
		if blockType(block) == "text" {
			builder.WriteString(blockText(block))
		}
	}
	return builder.String()
}

// anthropicBlockTypes 返回响应内容块类型列表。
func anthropicBlockTypes(message anthropicMessage) []string {
	types := make([]string, 0, len(message.Content))
	for _, block := range message.Content {
		types = append(types, blockType(block))
	}
	return types
}

// blockType 读取内容块的 type 字段。
func blockType(block map[string]any) string {
	value, _ := block["type"].(string)
	return value
}

// blockText 读取内容块的 text 字段。
func blockText(block map[string]any) string {
	value, _ := block["text"].(string)
	return value
}

// anthropicToolUses 从非流式响应中提取工具调用。
func anthropicToolUses(message anthropicMessage) []anthropicToolUse {
	uses := make([]anthropicToolUse, 0)
	for _, block := range message.Content {
		if blockType(block) != "tool_use" {
			continue
		}
		use := anthropicToolUse{}
		use.ID, _ = block["id"].(string)
		use.Name, _ = block["name"].(string)
		use.Input, _ = block["input"].(map[string]any)
		uses = append(uses, use)
	}
	return uses
}

// checkAnthropicStreamFast 核验 Anthropic→Anthropic 完整流式事件序列。
func (v *verifier) checkAnthropicStreamFast() (string, error) {
	body := anthropicMessagesRequest("provider/mock-anthropic/"+mockAnthropicModel, "@mock:stream-fast")
	body["stream"] = true
	stream, err := v.readRelayStream(v.longTerm, "/v1/messages", credentialAPIKey, true, body)
	if err != nil {
		return "", err
	}
	if stream.Status != http.StatusOK {
		return "", fmt.Errorf("流式请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	decoded, err := decodeAnthropicStream(stream.Events)
	if err != nil {
		return "", err
	}
	if err := requireAnthropicStreamLifecycle(decoded); err != nil {
		return "", err
	}
	if !strings.Contains(decoded.Text, "高频流式性能测试") {
		return "", fmt.Errorf("流式正文 = %q", decoded.Text)
	}
	return "message_start→content_block_*→message_delta→message_stop 完整", nil
}

// requireAnthropicStreamLifecycle 核验 Anthropic 流式事件顺序与终止。
func requireAnthropicStreamLifecycle(decoded anthropicStreamResult) error {
	if !decoded.Started || !decoded.Stopped {
		return fmt.Errorf("流式生命周期 started=%v stopped=%v", decoded.Started, decoded.Stopped)
	}
	startIndex := eventNameIndex(decoded.EventNames, "message_start")
	blockIndex := eventNameIndex(decoded.EventNames, "content_block_start")
	deltaIndex := eventNameIndex(decoded.EventNames, "message_delta")
	stopIndex := eventNameIndex(decoded.EventNames, "message_stop")
	if startIndex < 0 || blockIndex < 0 || deltaIndex < 0 || stopIndex < 0 {
		return fmt.Errorf("流式事件顺序不完整：%v", decoded.EventNames)
	}
	if startIndex >= blockIndex || blockIndex >= deltaIndex || deltaIndex >= stopIndex {
		return fmt.Errorf("流式事件顺序不完整：%v", decoded.EventNames)
	}
	return nil
}

// eventNameIndex 返回事件名首次出现的下标。
func eventNameIndex(names []string, target string) int {
	for index, name := range names {
		if name == target {
			return index
		}
	}
	return -1
}

// checkAnthropicRedactedThinking 核验加密思考块、可见思考块与正文块同时返回。
func (v *verifier) checkAnthropicRedactedThinking() (string, error) {
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/messages", credentialAPIKey, true,
		anthropicMessagesRequest("provider/mock-anthropic/"+mockAnthropicModel, "@mock:redacted-thinking"))
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusOK {
		return "", statusError("Anthropic→Anthropic 加密思考块", result)
	}
	message, err := decodeAnthropicMessage(result)
	if err != nil {
		return "", err
	}
	types := anthropicBlockTypes(message)
	if !containsString(types, "redacted_thinking") || !containsString(types, "thinking") || !containsString(types, "text") {
		return "", fmt.Errorf("内容块类型 = %v，期望同时包含 redacted_thinking、thinking 与 text", types)
	}
	return "redacted_thinking、thinking 与 text 块齐全", nil
}

// containsString 判断字符串切片是否包含目标值。
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// ----- 跨协议双向转换验收 -----

// checkOpenAIToAnthropicMultimodal 核验 OpenAI 客户端向 Anthropic 上游传递图片。
func (v *verifier) checkOpenAIToAnthropicMultimodal() (string, error) {
	body := map[string]any{
		"model": "group/" + routingGroupName + "/" + routingModelName,
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "@mock:multimodal 请识别图片"},
				{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + mockImageBase64}},
			},
		}},
	}
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/chat/completions", credentialBearer, false, body)
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusOK {
		return "", statusError("OpenAI→Anthropic 多模态", result)
	}
	completion, err := decodeOpenAICompletion(result)
	if err != nil {
		return "", err
	}
	message, err := completionMessage(completion)
	if err != nil {
		return "", err
	}
	if !strings.Contains(openAIMessageText(message), "1 张图片") {
		return "", fmt.Errorf("多模态响应正文 = %q", openAIMessageText(message))
	}
	return "Anthropic 上游正确识别 1 张图片", nil
}

// checkOpenAIToAnthropicReasoning 核验 OpenAI 客户端接收 Anthropic 上游推理增量。
func (v *verifier) checkOpenAIToAnthropicReasoning() (string, error) {
	body := openAIChatRequest("group/"+routingGroupName+"/"+routingModelName, "@mock:reasoning")
	body["stream"] = true
	stream, err := v.readRelayStream(v.longTerm, "/v1/chat/completions", credentialBearer, false, body)
	if err != nil {
		return "", err
	}
	if stream.Status != http.StatusOK {
		return "", fmt.Errorf("推理流式请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	decoded, err := decodeOpenAIStream(stream.Events)
	if err != nil {
		return "", err
	}
	if decoded.Reasoning == "" || decoded.Content == "" {
		return "", fmt.Errorf("推理流式输出 reasoning=%q content=%q", decoded.Reasoning, decoded.Content)
	}
	if !decoded.Done {
		return "", errors.New("推理流式响应缺少 [DONE]")
	}
	return "收到 reasoning_content 与正文增量并以 [DONE] 收尾", nil
}

// toolCallMessage 把工具调用还原为 OpenAI 历史助手消息。
func toolCallMessage(call openAIToolCallState) map[string]any {
	return map[string]any{
		"role":    "assistant",
		"content": nil,
		"tool_calls": []map[string]any{{
			"id":   call.ID,
			"type": "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": call.Arguments,
			},
		}},
	}
}

// toolResultMessage 构造 OpenAI 工具结果消息。
func toolResultMessage(callID string, content string) map[string]any {
	return map[string]any{"role": "tool", "tool_call_id": callID, "content": content}
}

// inspectTools 是 OpenAI 客户端多轮工具闭环使用的工具定义。
func inspectTools() []map[string]any {
	return []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "inspect_env",
			"description": "检查运行环境",
			"parameters": map[string]any{
				"type":       "object",
				"properties": map[string]any{"stage": map[string]any{"type": "integer"}},
			},
		},
	}}
}

// checkOpenAIToAnthropicToolChain 核验 OpenAI 客户端经 Anthropic 上游完成 3 轮工具闭环。
func (v *verifier) checkOpenAIToAnthropicToolChain() (string, error) {
	model := "group/" + routingGroupName + "/" + routingModelName
	messages := []map[string]any{{"role": "user", "content": "@mock:tool-chain 开始检查"}}
	firstCall, err := v.runOpenAIToolRound(model, messages)
	if err != nil {
		return "", fmt.Errorf("第 1 轮：%w", err)
	}
	if len(firstCall) != 1 || firstCall[0].Name != "inspect_env" || firstCall[0].ID == "" {
		return "", fmt.Errorf("第 1 轮工具调用 = %#v", firstCall)
	}
	messages = append(messages, toolCallMessage(firstCall[0]), toolResultMessage(firstCall[0].ID, "stage1-ok"))
	secondCall, err := v.runOpenAIToolRound(model, messages)
	if err != nil {
		return "", fmt.Errorf("第 2 轮：%w", err)
	}
	if len(secondCall) != 1 || secondCall[0].Name != "inspect_env" || secondCall[0].ID == "" {
		return "", fmt.Errorf("第 2 轮工具调用 = %#v", secondCall)
	}
	messages = append(messages, toolCallMessage(secondCall[0]), toolResultMessage(secondCall[0].ID, "stage2-ok"))
	final, err := v.runOpenAIToolFinalRound(model, messages)
	if err != nil {
		return "", fmt.Errorf("第 3 轮：%w", err)
	}
	if !strings.Contains(final.Content, "stage1-ok") || !strings.Contains(final.Content, "stage2-ok") {
		return "", fmt.Errorf("最终正文未包含两轮工具结果：%q", final.Content)
	}
	return "3 轮工具闭环完整，最终正文包含两轮结果", nil
}

// runOpenAIToolRound 执行一轮要求工具调用的流式请求。
func (v *verifier) runOpenAIToolRound(model string, messages []map[string]any) ([]openAIToolCallState, error) {
	body := map[string]any{
		"model":    model,
		"stream":   true,
		"messages": messages,
		"tools":    inspectTools(),
	}
	decoded, err := v.readOpenAIStreamBody(body)
	if err != nil {
		return nil, err
	}
	if decoded.FinishReason != "tool_calls" {
		return nil, fmt.Errorf("finish_reason = %q，期望 tool_calls", decoded.FinishReason)
	}
	if len(decoded.ToolCalls) != 1 {
		return nil, fmt.Errorf("工具调用数量 = %d，期望 1", len(decoded.ToolCalls))
	}
	return decoded.ToolCalls, nil
}

// runOpenAIToolFinalRound 执行工具闭环最后一轮并返回最终文本。
func (v *verifier) runOpenAIToolFinalRound(model string, messages []map[string]any) (openAIStreamResult, error) {
	body := map[string]any{
		"model":    model,
		"stream":   true,
		"messages": messages,
		"tools":    inspectTools(),
	}
	decoded, err := v.readOpenAIStreamBody(body)
	if err != nil {
		return decoded, err
	}
	if decoded.FinishReason != "stop" || !decoded.Done {
		return decoded, fmt.Errorf("最终轮 finish_reason=%q done=%v", decoded.FinishReason, decoded.Done)
	}
	return decoded, nil
}

// readOpenAIStreamBody 发起 OpenAI 流式请求并解码。
func (v *verifier) readOpenAIStreamBody(body map[string]any) (openAIStreamResult, error) {
	stream, err := v.readRelayStream(v.longTerm, "/v1/chat/completions", credentialBearer, false, body)
	if err != nil {
		return openAIStreamResult{}, err
	}
	if stream.Status != http.StatusOK {
		return openAIStreamResult{}, fmt.Errorf("流式请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	return decodeOpenAIStream(stream.Events)
}
