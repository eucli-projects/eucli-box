package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// checkAnthropicToOpenAIMultimodal 核验 Anthropic 客户端向 OpenAI 上游传递图片。
func (v *verifier) checkAnthropicToOpenAIMultimodal() (string, error) {
	body := map[string]any{
		"model":      "provider/mock-openai/" + mockOpenAIModel,
		"max_tokens": 256,
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "@mock:multimodal 请识别图片"},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": mockImageBase64}},
			},
		}},
	}
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/messages", credentialAPIKey, true, body)
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusOK {
		return "", statusError("Anthropic→OpenAI 多模态", result)
	}
	message, err := decodeAnthropicMessage(result)
	if err != nil {
		return "", err
	}
	if !strings.Contains(anthropicText(message), "1 张图片") {
		return "", fmt.Errorf("多模态响应正文 = %q", anthropicText(message))
	}
	return "OpenAI 上游正确识别 1 张图片", nil
}

// checkAnthropicToOpenAIReasoning 核验 Anthropic 客户端接收 OpenAI 上游推理增量。
func (v *verifier) checkAnthropicToOpenAIReasoning() (string, error) {
	body := anthropicMessagesRequest("provider/mock-openai/"+mockOpenAIModel, "@mock:reasoning")
	body["stream"] = true
	stream, err := v.readRelayStream(v.longTerm, "/v1/messages", credentialAPIKey, true, body)
	if err != nil {
		return "", err
	}
	if stream.Status != http.StatusOK {
		return "", fmt.Errorf("推理流式请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	decoded, err := decodeAnthropicStream(stream.Events)
	if err != nil {
		return "", err
	}
	if decoded.ThinkingDeltas == 0 || decoded.TextDeltas == 0 || !decoded.Stopped {
		return "", fmt.Errorf("thinking_delta=%d text_delta=%d stopped=%v", decoded.ThinkingDeltas, decoded.TextDeltas, decoded.Stopped)
	}
	if !strings.Contains(decoded.Thinking, "第一步") || !strings.Contains(decoded.Text, "完整推理过程") {
		return "", fmt.Errorf("流式推理输出 thinking=%q text=%q", decoded.Thinking, decoded.Text)
	}
	return "收到 thinking_delta、text_delta 与 message_stop", nil
}

// parallelTools 是 Anthropic 客户端并行工具调用使用的工具定义。
func parallelTools() []map[string]any {
	return []map[string]any{
		{
			"name":         "get_weather",
			"description":  "查询天气",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
		},
		{
			"name":         "get_clock",
			"description":  "查询时间",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"timezone": map[string]any{"type": "string"}}},
		},
	}
}

// anthropicAssistantToolMessage 把工具调用还原为 Anthropic 历史助手消息。
func anthropicAssistantToolMessage(uses []anthropicToolUse) map[string]any {
	blocks := make([]map[string]any, 0, len(uses))
	for _, use := range uses {
		input := use.Input
		if input == nil {
			input = map[string]any{}
		}
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": use.ID, "name": use.Name, "input": input})
	}
	return map[string]any{"role": "assistant", "content": blocks}
}

// anthropicToolResultMessage 构造 Anthropic 工具结果用户消息。
func anthropicToolResultMessage(uses []anthropicToolUse, results []string) map[string]any {
	blocks := make([]map[string]any, 0, len(uses))
	for index, use := range uses {
		content := ""
		if index < len(results) {
			content = results[index]
		}
		blocks = append(blocks, map[string]any{"type": "tool_result", "tool_use_id": use.ID, "content": content})
	}
	return map[string]any{"role": "user", "content": blocks}
}

// checkAnthropicToOpenAIToolParallel 核验非流式 2 轮并行工具闭环。
func (v *verifier) checkAnthropicToOpenAIToolParallel() (string, error) {
	model := "provider/mock-openai/" + mockOpenAIModel
	messages := []map[string]any{{"role": "user", "content": "@mock:tool-parallel 开始并行调用"}}
	result, err := v.callAnthropicTools(model, messages, false)
	if err != nil {
		return "", fmt.Errorf("第 1 轮：%w", err)
	}
	if result.stopReason != "tool_use" {
		return "", fmt.Errorf("首轮 stop_reason = %q，期望 tool_use", result.stopReason)
	}
	if err := requireParallelToolUses(result.uses); err != nil {
		return "", err
	}
	messages = append(messages,
		anthropicAssistantToolMessage(result.uses),
		anthropicToolResultMessage(result.uses, []string{"sunny-25c", "12:30"}))
	final, err := v.callAnthropicTools(model, messages, false)
	if err != nil {
		return "", fmt.Errorf("第 2 轮：%w", err)
	}
	if err := requireParallelToolFinal(final); err != nil {
		return "", err
	}
	return "2 轮并行工具闭环完整，最终正文包含两个工具结果", nil
}

// anthropicToolRound 是一轮 Anthropic 工具请求的结果。
type anthropicToolRound struct {
	stopReason string
	text       string
	uses       []anthropicToolUse
}

// callAnthropicTools 发起一次带并行工具定义的 Anthropic 请求。
func (v *verifier) callAnthropicTools(model string, messages []map[string]any, stream bool) (anthropicToolRound, error) {
	body := map[string]any{
		"model":      model,
		"max_tokens": 256,
		"messages":   messages,
		"tools":      parallelTools(),
	}
	if stream {
		body["stream"] = true
		decoded, err := v.readAnthropicStreamBody(body)
		if err != nil {
			return anthropicToolRound{}, err
		}
		return anthropicToolRound{stopReason: decoded.StopReason, text: decoded.Text, uses: decoded.ToolUses}, nil
	}
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/messages", credentialAPIKey, true, body)
	if err != nil {
		return anthropicToolRound{}, err
	}
	if result.Status != http.StatusOK {
		return anthropicToolRound{}, statusError("Anthropic→OpenAI 并行工具", result)
	}
	message, err := decodeAnthropicMessage(result)
	if err != nil {
		return anthropicToolRound{}, err
	}
	return anthropicToolRound{stopReason: message.StopReason, text: anthropicText(message), uses: anthropicToolUses(message)}, nil
}

// readAnthropicStreamBody 发起 Anthropic 流式请求并解码。
func (v *verifier) readAnthropicStreamBody(body map[string]any) (anthropicStreamResult, error) {
	stream, err := v.readRelayStream(v.longTerm, "/v1/messages", credentialAPIKey, true, body)
	if err != nil {
		return anthropicStreamResult{}, err
	}
	if stream.Status != http.StatusOK {
		return anthropicStreamResult{}, fmt.Errorf("流式请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	return decodeAnthropicStream(stream.Events)
}

// requireParallelToolUses 核验首轮返回 2 个匹配入参工具的 tool_use 块。
func requireParallelToolUses(uses []anthropicToolUse) error {
	if len(uses) != 2 {
		return fmt.Errorf("tool_use 数量 = %d，期望 2", len(uses))
	}
	if uses[0].Name != "get_weather" || uses[1].Name != "get_clock" {
		return fmt.Errorf("tool_use 名称 = [%s %s]，期望 [get_weather get_clock]", uses[0].Name, uses[1].Name)
	}
	if uses[0].ID == "" || uses[1].ID == "" {
		return errors.New("tool_use 缺少 id")
	}
	return nil
}

// requireParallelToolFinal 核验第二轮最终文本同时包含两个工具结果。
func requireParallelToolFinal(round anthropicToolRound) error {
	if round.stopReason != "end_turn" {
		return fmt.Errorf("stop_reason = %q，期望 end_turn", round.stopReason)
	}
	if !strings.Contains(round.text, "sunny-25c") || !strings.Contains(round.text, "12:30") {
		return fmt.Errorf("最终正文未包含两个工具结果：%q", round.text)
	}
	return nil
}

// checkAnthropicToOpenAIToolParallelStream 核验流式 2 轮并行工具闭环。
func (v *verifier) checkAnthropicToOpenAIToolParallelStream() (string, error) {
	model := "provider/mock-openai/" + mockOpenAIModel
	messages := []map[string]any{{"role": "user", "content": "@mock:tool-parallel 开始并行调用"}}
	first, err := v.callAnthropicTools(model, messages, true)
	if err != nil {
		return "", fmt.Errorf("第 1 轮：%w", err)
	}
	if first.stopReason != "tool_use" {
		return "", fmt.Errorf("首轮流式 stop_reason = %q，期望 tool_use", first.stopReason)
	}
	if err := requireParallelToolUses(first.uses); err != nil {
		return "", err
	}
	messages = append(messages,
		anthropicAssistantToolMessage(first.uses),
		anthropicToolResultMessage(first.uses, []string{"sunny-25c", "12:30"}))
	second, err := v.callAnthropicTools(model, messages, true)
	if err != nil {
		return "", fmt.Errorf("第 2 轮：%w", err)
	}
	if err := requireParallelToolFinal(second); err != nil {
		return "", err
	}
	return "流式 2 轮并行工具闭环完整", nil
}

// ----- 故障兜底与错误验收 -----

// checkModelGroupFallback 核验模型组按成员顺序自动切换故障节点。
func (v *verifier) checkModelGroupFallback() (string, error) {
	v.mock.Server.Observer().Reset()
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/chat/completions", credentialBearer, false,
		openAIChatRequest("group/"+fallbackGroupName+"/"+fallbackModelName, "@mock:basic"))
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusOK {
		return "", statusError("模型组故障兜底", result)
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
		return "", fmt.Errorf("兜底后响应正文 = %q", openAIMessageText(message))
	}
	records := v.mock.Server.Observer().Recent(0)
	failIndex, goodIndex := -1, -1
	for index, record := range records {
		if record.Model == mockFailSourceModel && record.StatusCode == http.StatusServiceUnavailable {
			failIndex = index
		}
		if record.Model == mockOpenAIModel && record.StatusCode == http.StatusOK {
			goodIndex = index
		}
	}
	if failIndex < 0 || goodIndex < 0 {
		return "", fmt.Errorf("上游观测记录缺少故障或兜底调用：%+v", records)
	}
	if failIndex > goodIndex {
		return "", errors.New("上游观测顺序不是先故障后兜底")
	}
	return "故障节点 503 后自动切换 mock-gpt 成功", nil
}

// checkUpstream429OpenAI 核验 OpenAI 端点流式请求的前置 429 透传。
func (v *verifier) checkUpstream429OpenAI() (string, error) {
	body := openAIChatRequest("provider/mock-openai/"+mockOpenAIModel, "@mock:error-429")
	body["stream"] = true
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/chat/completions", credentialBearer, false, body)
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusTooManyRequests {
		return "", fmt.Errorf("OpenAI 前置错误返回 %d，期望 429（不能是假 200 SSE）：%s", result.Status, result.excerpt())
	}
	if contentType := result.Header.Get("Content-Type"); strings.Contains(contentType, "text/event-stream") {
		return "", fmt.Errorf("OpenAI 前置错误被渲染成 SSE：%s", contentType)
	}
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(result.Body, &payload); err != nil {
		return "", fmt.Errorf("解析 OpenAI 429 错误失败：%w（%s）", err, result.excerpt())
	}
	if payload.Error.Type != "rate_limit_error" || payload.Error.Message == "" {
		return "", fmt.Errorf("OpenAI 429 错误结构 = %s", result.excerpt())
	}
	return "返回 HTTP 429 与 OpenAI 原生 rate_limit_error", nil
}

// checkUpstream429Anthropic 核验 Anthropic 端点流式请求的前置 429 透传。
func (v *verifier) checkUpstream429Anthropic() (string, error) {
	body := anthropicMessagesRequest("provider/mock-anthropic/"+mockAnthropicModel, "@mock:error-429")
	body["stream"] = true
	result, err := v.relayCall(v.longTerm, http.MethodPost, "/v1/messages", credentialAPIKey, true, body)
	if err != nil {
		return "", err
	}
	if result.Status != http.StatusTooManyRequests {
		return "", fmt.Errorf("Anthropic 前置错误返回 %d，期望 429（不能是假 200 SSE）：%s", result.Status, result.excerpt())
	}
	if contentType := result.Header.Get("Content-Type"); strings.Contains(contentType, "text/event-stream") {
		return "", fmt.Errorf("Anthropic 前置错误被渲染成 SSE：%s", contentType)
	}
	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(result.Body, &payload); err != nil {
		return "", fmt.Errorf("解析 Anthropic 429 错误失败：%w（%s）", err, result.excerpt())
	}
	if payload.Type != "error" || payload.Error.Type != "rate_limit_error" || payload.Error.Message == "" {
		return "", fmt.Errorf("Anthropic 429 错误结构 = %s", result.excerpt())
	}
	return "返回 HTTP 429 与 Anthropic 原生 rate_limit_error", nil
}

// checkMidStreamErrorOpenAI 核验 OpenAI 流式请求在上游中途错误后收到流内错误事件。
func (v *verifier) checkMidStreamErrorOpenAI() (string, error) {
	body := openAIChatRequest("provider/mock-openai/"+mockOpenAIModel, "@mock:stream-error-mid")
	body["stream"] = true
	stream, err := v.readRelayStream(v.longTerm, "/v1/chat/completions", credentialBearer, false, body)
	if err != nil {
		return "", err
	}
	if stream.Status != http.StatusOK {
		return "", fmt.Errorf("流式中途错误请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	decoded, err := decodeOpenAIStream(stream.Events)
	if err != nil {
		return "", err
	}
	if decoded.Content == "" || len(decoded.ContentEventIndexes) == 0 {
		return "", errors.New("中途错误前没有收到部分正常正文增量")
	}
	if len(decoded.ErrorIndexes) == 0 {
		return "", fmt.Errorf("未收到协议流内错误事件：上游注入中途错误后，客户端收到正常终止（done=%v finish=%q）", decoded.Done, decoded.FinishReason)
	}
	if decoded.ErrorIndexes[0] < decoded.ContentEventIndexes[0] {
		return "", errors.New("流内错误事件出现在正文增量之前")
	}
	if decoded.Done {
		return "", errors.New("流内错误事件之后仍收到 [DONE] 正常结束标记")
	}
	return "先收到部分正文增量，随后收到 OpenAI 流内错误事件并干净结束", nil
}

// checkMidStreamErrorAnthropic 核验 Anthropic 流式请求在上游中途错误后收到流内错误事件。
func (v *verifier) checkMidStreamErrorAnthropic() (string, error) {
	body := anthropicMessagesRequest("provider/mock-anthropic/"+mockAnthropicModel, "@mock:stream-error-mid")
	body["stream"] = true
	stream, err := v.readRelayStream(v.longTerm, "/v1/messages", credentialAPIKey, true, body)
	if err != nil {
		return "", err
	}
	if stream.Status != http.StatusOK {
		return "", fmt.Errorf("流式中途错误请求返回 %d：%s", stream.Status, excerptText(streamBody(stream)))
	}
	decoded, err := decodeAnthropicStream(stream.Events)
	if err != nil {
		return "", err
	}
	if decoded.Text == "" || len(decoded.TextEventIndexes) == 0 {
		return "", errors.New("中途错误前没有收到部分正常正文增量")
	}
	if len(decoded.ErrorIndexes) == 0 {
		return "", fmt.Errorf("未收到协议流内错误事件：上游注入中途错误后，客户端收到正常终止（stopped=%v stop_reason=%q）", decoded.Stopped, decoded.StopReason)
	}
	if decoded.ErrorIndexes[0] < decoded.TextEventIndexes[0] {
		return "", errors.New("流内错误事件出现在正文增量之前")
	}
	if decoded.Stopped {
		return "", errors.New("流内错误事件之后仍收到 message_stop 正常结束事件")
	}
	return "先收到部分正文增量，随后收到 Anthropic 流内错误事件并干净结束", nil
}
