package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ----- 双协议响应与流式事件解码 -----

// openAICompletion 是 OpenAI Chat Completions 非流式响应。
type openAICompletion struct {
	ID      string           `json:"id"`
	Object  string           `json:"object"`
	Model   string           `json:"model"`
	Choices []openAIChoice   `json:"choices"`
	Usage   *openAIUsageInfo `json:"usage"`
}

// openAIChoice 是 OpenAI 响应中的单条选择。
type openAIChoice struct {
	Index        int           `json:"index"`
	Message      openAIMessage `json:"message"`
	FinishReason string        `json:"finish_reason"`
}

// openAIMessage 是 OpenAI 助手消息。
type openAIMessage struct {
	Role             string           `json:"role"`
	Content          *string          `json:"content"`
	ReasoningContent string           `json:"reasoning_content"`
	ToolCalls        []openAIToolCall `json:"tool_calls"`
}

// openAIToolCall 是 OpenAI 工具调用。
type openAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIToolFunction `json:"function"`
}

// openAIToolFunction 是 OpenAI 工具调用的函数名与参数文本。
type openAIToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// openAIUsageInfo 是 OpenAI 用量字段。
type openAIUsageInfo struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// anthropicMessage 是 Anthropic Messages 非流式响应。
type anthropicMessage struct {
	ID         string           `json:"id"`
	Type       string           `json:"type"`
	Role       string           `json:"role"`
	Model      string           `json:"model"`
	Content    []map[string]any `json:"content"`
	StopReason string           `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// anthropicToolUse 是从响应中提取的工具调用。
type anthropicToolUse struct {
	ID    string
	Name  string
	Input map[string]any
}

// openAIToolCallState 是流式响应中累积出的工具调用。
type openAIToolCallState struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

// openAIStreamResult 是 OpenAI SSE 流的解码结果。
type openAIStreamResult struct {
	Content             string
	Reasoning           string
	FinishReason        string
	Done                bool
	ContentChunks       int
	ContentEventIndexes []int
	ToolCalls           []openAIToolCallState
	Usage               *openAIUsageInfo
	ErrorPayloads       []json.RawMessage
	ErrorIndexes        []int
}

// anthropicStreamResult 是 Anthropic SSE 流的解码结果。
type anthropicStreamResult struct {
	EventNames       []string
	Started          bool
	Stopped          bool
	StopReason       string
	Thinking         string
	Text             string
	ThinkingDeltas   int
	TextDeltas       int
	TextEventIndexes []int
	ToolUses         []anthropicToolUse
	Errors           []json.RawMessage
	ErrorIndexes     []int
}

// decodeOpenAICompletion 解码一次 OpenAI 非流式响应。
func decodeOpenAICompletion(result httpResult) (openAICompletion, error) {
	var completion openAICompletion
	if err := json.Unmarshal(result.Body, &completion); err != nil {
		return completion, fmt.Errorf("解析 OpenAI 响应失败：%w（%s）", err, result.excerpt())
	}
	return completion, nil
}

// decodeAnthropicMessage 解码一次 Anthropic 非流式响应。
func decodeAnthropicMessage(result httpResult) (anthropicMessage, error) {
	var message anthropicMessage
	if err := json.Unmarshal(result.Body, &message); err != nil {
		return message, fmt.Errorf("解析 Anthropic 响应失败：%w（%s）", err, result.excerpt())
	}
	return message, nil
}

// decodeOpenAIStream 解码 OpenAI SSE 事件列表。
func decodeOpenAIStream(events []sseEvent) (openAIStreamResult, error) {
	result := openAIStreamResult{}
	toolCalls := map[int]*openAIToolCallState{}
	for index, event := range events {
		if event.Data == "" {
			continue
		}
		if event.Data == "[DONE]" {
			result.Done = true
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(event.Data), &raw); err != nil {
			return result, fmt.Errorf("解析 OpenAI SSE 数据帧失败：%w（%s）", err, event.Data)
		}
		if errorRaw, ok := raw["error"]; ok {
			result.ErrorPayloads = append(result.ErrorPayloads, errorRaw)
			result.ErrorIndexes = append(result.ErrorIndexes, index)
			continue
		}
		if err := decodeOpenAIStreamChunk(event.Data, index, &result, toolCalls); err != nil {
			return result, err
		}
	}
	for _, index := range sortedToolIndexes(toolCalls) {
		result.ToolCalls = append(result.ToolCalls, *toolCalls[index])
	}
	return result, nil
}

// decodeOpenAIStreamChunk 解析一条普通 OpenAI 增量数据帧。
func decodeOpenAIStreamChunk(data string, eventIndex int, result *openAIStreamResult, toolCalls map[int]*openAIToolCallState) error {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content          *string `json:"content"`
				ReasoningContent *string `json:"reasoning_content"`
				ToolCalls        []struct {
					Index    *int   `json:"index"`
					ID       string `json:"id"`
					Function *struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage *openAIUsageInfo `json:"usage"`
	}
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return fmt.Errorf("解析 OpenAI SSE 增量失败：%w（%s）", err, data)
	}
	if chunk.Usage != nil {
		result.Usage = chunk.Usage
	}
	for _, choice := range chunk.Choices {
		if choice.Delta.Content != nil && *choice.Delta.Content != "" {
			result.Content += *choice.Delta.Content
			result.ContentChunks++
			result.ContentEventIndexes = append(result.ContentEventIndexes, eventIndex)
		}
		if choice.Delta.ReasoningContent != nil {
			result.Reasoning += *choice.Delta.ReasoningContent
		}
		for _, call := range choice.Delta.ToolCalls {
			if call.Index == nil {
				continue
			}
			state := toolCalls[*call.Index]
			if state == nil {
				state = &openAIToolCallState{Index: *call.Index}
				toolCalls[*call.Index] = state
			}
			if call.ID != "" {
				state.ID = call.ID
			}
			if call.Function != nil {
				if call.Function.Name != "" {
					state.Name = call.Function.Name
				}
				state.Arguments += call.Function.Arguments
			}
		}
		if choice.FinishReason != nil {
			result.FinishReason = *choice.FinishReason
		}
	}
	return nil
}

// decodeAnthropicStream 解码 Anthropic SSE 事件列表。
func decodeAnthropicStream(events []sseEvent) (anthropicStreamResult, error) {
	result := anthropicStreamResult{}
	blockTypes := map[int]string{}
	toolBuilders := map[int]*anthropicToolUse{}
	toolRaw := map[int]*strings.Builder{}
	for index, event := range events {
		result.EventNames = append(result.EventNames, event.Name)
		if event.Data == "" {
			continue
		}
		if event.Name == "error" {
			result.Errors = append(result.Errors, json.RawMessage(event.Data))
			result.ErrorIndexes = append(result.ErrorIndexes, index)
			continue
		}
		if err := decodeAnthropicStreamEvent(event, index, &result, blockTypes, toolBuilders, toolRaw); err != nil {
			return result, err
		}
	}
	for _, blockIndex := range sortedToolIndexes(toolBuilders) {
		use := toolBuilders[blockIndex]
		if builder := toolRaw[blockIndex]; builder != nil && builder.Len() > 0 {
			input := map[string]any{}
			if err := json.Unmarshal([]byte(builder.String()), &input); err != nil {
				return result, fmt.Errorf("解析 Anthropic 流式工具参数失败：%w（%s）", err, builder.String())
			}
			use.Input = input
		}
		if use.Input == nil {
			use.Input = map[string]any{}
		}
		result.ToolUses = append(result.ToolUses, *use)
	}
	return result, nil
}

// decodeAnthropicStreamEvent 解析一条具名 Anthropic SSE 事件。
func decodeAnthropicStreamEvent(
	event sseEvent,
	eventIndex int,
	result *anthropicStreamResult,
	blockTypes map[int]string,
	toolBuilders map[int]*anthropicToolUse,
	toolRaw map[int]*strings.Builder,
) error {
	var payload struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Content struct {
			Type      string         `json:"type"`
			Text      string         `json:"text"`
			Thinking  string         `json:"thinking"`
			Signature string         `json:"signature"`
			Data      string         `json:"data"`
			ID        string         `json:"id"`
			Name      string         `json:"name"`
			Input     map[string]any `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			Signature   string `json:"signature"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
	}
	if err := json.Unmarshal([]byte(event.Data), &payload); err != nil {
		return fmt.Errorf("解析 Anthropic SSE 事件失败：%w（%s）", err, event.Data)
	}
	switch event.Name {
	case "message_start":
		result.Started = true
	case "content_block_start":
		result.startContentBlock(payload.Index, payload.Content.Type, payload.Content.ID, payload.Content.Name, payload.Content.Input, blockTypes, toolBuilders, toolRaw)
	case "content_block_delta":
		result.applyContentDelta(eventIndex, payload.Index, payload.Delta.Type, payload.Delta.Text, payload.Delta.Thinking, payload.Delta.PartialJSON, blockTypes, toolRaw)
	case "message_delta":
		result.StopReason = payload.Delta.StopReason
	case "message_stop":
		result.Stopped = true
	case "error":
		result.Errors = append(result.Errors, json.RawMessage(event.Data))
		result.ErrorIndexes = append(result.ErrorIndexes, eventIndex)
	}
	return nil
}

// startContentBlock 登记一个流式内容块。
func (r *anthropicStreamResult) startContentBlock(
	index int,
	kind string,
	id string,
	name string,
	input map[string]any,
	blockTypes map[int]string,
	toolBuilders map[int]*anthropicToolUse,
	toolRaw map[int]*strings.Builder,
) {
	blockTypes[index] = kind
	if kind == "tool_use" {
		toolBuilders[index] = &anthropicToolUse{ID: id, Name: name, Input: input}
		toolRaw[index] = &strings.Builder{}
	}
}

// applyContentDelta 应用一个流式内容块增量。
func (r *anthropicStreamResult) applyContentDelta(
	eventIndex int,
	index int,
	kind string,
	text string,
	thinking string,
	partialJSON string,
	blockTypes map[int]string,
	toolRaw map[int]*strings.Builder,
) {
	switch kind {
	case "text_delta":
		r.Text += text
		r.TextDeltas++
		r.TextEventIndexes = append(r.TextEventIndexes, eventIndex)
	case "thinking_delta":
		r.Thinking += thinking
		r.ThinkingDeltas++
	case "input_json_delta":
		if blockTypes[index] == "tool_use" {
			if builder := toolRaw[index]; builder != nil {
				builder.WriteString(partialJSON)
			}
		}
	}
}

// sortedToolIndexes 返回有序的工具索引。
func sortedToolIndexes[T any](values map[int]T) []int {
	indexes := make([]int, 0, len(values))
	for index := range values {
		indexes = append(indexes, index)
	}
	for i := 1; i < len(indexes); i++ {
		for j := i - 1; j >= 0 && indexes[j] > indexes[j+1]; j-- {
			indexes[j], indexes[j+1] = indexes[j+1], indexes[j]
		}
	}
	return indexes
}
