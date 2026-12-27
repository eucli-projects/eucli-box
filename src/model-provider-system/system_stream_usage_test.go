package modelprovider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

func TestCompleteStreamOpenAIEmitsDeltasAndAssemblesResponse(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["openai-main"] = testOpenAIProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"id":"chatcmpl-stream","choices":[{"delta":{"reasoning_content":"先分析问题"}}]}

data: {"id":"chatcmpl-stream","choices":[{"delta":{"content":"he"}}]}

data: {"id":"chatcmpl-stream","choices":[{"delta":{"content":"llo"}}]}

data: {"id":"chatcmpl-stream","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-1","function":{"name":"file-reader","arguments":"{\"path\":"}}]}}]}

data: {"id":"chatcmpl-stream","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"README.md\"}"}}]}}]}

data: [DONE]

`)}}
	system := newTestProviderSystem(t, network, storage)

	events := []string{}
	reasoningEvents := []string{}
	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}, Tools: []types.ToolDefinition{{Name: "file-reader", Description: "Read file", InputSchema: map[string]any{"type": "object"}}}}, func(event types.ModelStreamEvent) error {
		if event.Type == types.ModelStreamEventContentDelta {
			events = append(events, event.Content)
		}
		if event.Type == types.ModelStreamEventReasoningDelta {
			reasoningEvents = append(reasoningEvents, event.Reasoning)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	if response.ID != "chatcmpl-stream" || response.Content != "hello" || response.Reasoning != "先分析问题" {
		t.Fatalf("response = %#v", response)
	}
	if len(events) != 2 || events[0] != "he" || events[1] != "hello" {
		t.Fatalf("events = %#v", events)
	}
	if len(reasoningEvents) != 1 || reasoningEvents[0] != "先分析问题" {
		t.Fatalf("reasoning events = %#v", reasoningEvents)
	}
	if len(response.ToolIntents) != 1 || response.ToolIntents[0].ToolName != "file-reader" || response.ToolIntents[0].Arguments["path"] != "README.md" {
		t.Fatalf("tool intents = %#v", response.ToolIntents)
	}
	var body map[string]any
	if err := json.Unmarshal(network.lastRequest.Body, &body); err != nil {
		t.Fatalf("request body is invalid json: %v", err)
	}
	if body["stream"] != true {
		t.Fatalf("stream flag = %#v body=%s", body["stream"], string(network.lastRequest.Body))
	}
}

func TestCompleteStreamOpenAIKeepsUnparseableToolArgumentsAsIntentError(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["openai-main"] = testOpenAIProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"id":"chatcmpl-stream","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-1","function":{"name":"file-reader","arguments":"{not json"}}]}}]}

data: [DONE]

`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	if len(response.ToolIntents) != 1 || response.ToolIntents[0].ToolName != "file-reader" {
		t.Fatalf("tool intents = %#v", response.ToolIntents)
	}
	if strings.TrimSpace(response.ToolIntents[0].ArgumentError) == "" || response.ToolIntents[0].Arguments != nil {
		t.Fatalf("tool intent = %#v", response.ToolIntents[0])
	}
}

func TestCompleteStreamAnthropicCarriesSignatureOnlyReasoningState(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["anthropic-main"] = testAnthropicProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"type":"message_start","message":{"id":"msg-stream"}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-final"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"done"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null}}

data: {"type":"message_stop"}

`)}}
	system := newTestProviderSystem(t, network, storage)

	reasoningStates := []types.ModelStreamEvent{}
	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "anthropic-main", ModelID: "claude-3-5-sonnet"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, func(event types.ModelStreamEvent) error {
		if event.Type == types.ModelStreamEventReasoningDelta {
			reasoningStates = append(reasoningStates, event)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	if response.ReasoningSignature != "sig-final" {
		t.Fatalf("response reasoning signature = %q", response.ReasoningSignature)
	}
	if len(reasoningStates) == 0 {
		t.Fatalf("reasoning states = %#v", reasoningStates)
	}
	if reasoningStates[len(reasoningStates)-1].ReasoningSignature != "sig-final" {
		t.Fatalf("last reasoning state = %#v", reasoningStates[len(reasoningStates)-1])
	}
}

func TestCompleteStreamUsesConfiguredIdleTimeout(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.modelRequestConfig = types.ModelRequestConfig{ListModelsTimeoutMs: types.ModelRequestListModelsTimeoutDefaultMs, CompletionTimeoutMs: types.ModelRequestCompletionTimeoutDefaultMs, StreamIdleTimeoutMs: 90_000}
	storage.providers["openai-main"] = testOpenAIProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte("data: {\"id\":\"chatcmpl-stream\",\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")}}
	system := newTestProviderSystem(t, network, storage)

	_, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	if network.lastRequest.Timeout != 90*time.Second {
		t.Fatalf("timeout = %s", network.lastRequest.Timeout)
	}
}

func TestSaveModelRequestConfigRejectsOutOfRangeTimeout(t *testing.T) {
	system := newTestProviderSystem(t, &fakeNetwork{}, newFakeProviderStorage())
	_, err := system.SaveModelRequestConfig(context.Background(), types.ModelRequestConfig{ListModelsTimeoutMs: 1, CompletionTimeoutMs: types.ModelRequestCompletionTimeoutDefaultMs, StreamIdleTimeoutMs: types.ModelRequestStreamIdleTimeoutDefaultMs})
	assertAppErrorCode(t, err, "provider.invalid_request")
}

func TestCompleteStreamAnthropicEmitsDeltas(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["anthropic-main"] = testAnthropicProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"type":"message_start","message":{"id":"msg-stream"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先看上下文"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"he"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"llo"}}

`)}}
	system := newTestProviderSystem(t, network, storage)

	events := []string{}
	reasoningEvents := []string{}
	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "anthropic-main", ModelID: "claude-3-5-sonnet"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, func(event types.ModelStreamEvent) error {
		if event.Type == types.ModelStreamEventContentDelta {
			events = append(events, event.Content)
		}
		if event.Type == types.ModelStreamEventReasoningDelta {
			reasoningEvents = append(reasoningEvents, event.Reasoning)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	if response.ID != "msg-stream" || response.Content != "hello" || response.Reasoning != "先看上下文" {
		t.Fatalf("response = %#v", response)
	}
	if len(events) != 2 || events[0] != "he" || events[1] != "hello" {
		t.Fatalf("events = %#v", events)
	}
	if len(reasoningEvents) != 1 || reasoningEvents[0] != "先看上下文" {
		t.Fatalf("reasoning events = %#v", reasoningEvents)
	}
	var body map[string]any
	if err := json.Unmarshal(network.lastRequest.Body, &body); err != nil {
		t.Fatalf("request body is invalid json: %v", err)
	}
	if body["stream"] != true {
		t.Fatalf("stream flag = %#v body=%s", body["stream"], string(network.lastRequest.Body))
	}
}

func TestCompleteOpenAIParsesUsage(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["openai-main"] = testOpenAIProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`{"id":"chatcmpl-1","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.Complete(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if response.Usage == nil || response.Usage.InputTokens == nil || *response.Usage.InputTokens != 11 || response.Usage.OutputTokens == nil || *response.Usage.OutputTokens != 7 || response.Usage.TotalTokens == nil || *response.Usage.TotalTokens != 18 {
		t.Fatalf("usage = %#v", response.Usage)
	}
	if response.CacheRate != nil {
		t.Fatalf("cache rate should be absent without upstream cache data: %#v", response.CacheRate)
	}
	assertContextTokens(t, response.ContextTokens, 11)
	assertContextTotalTokens(t, response.ContextTotalTokens, 18)
}

func TestCompleteOpenAIParsesCacheRate(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["openai-main"] = testOpenAIProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`{"id":"chatcmpl-cache","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107,"prompt_tokens_details":{"cached_tokens":80}}}`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.Complete(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	assertCacheRate(t, response.CacheRate, 0.8)
	assertContextTokens(t, response.ContextTokens, 100)
	assertContextTotalTokens(t, response.ContextTotalTokens, 107)
	if response.RequestModel == nil || response.RequestModel.ProviderID != "openai-main" || response.RequestModel.ModelID != "gpt-4.1" {
		t.Fatalf("request model = %#v", response.RequestModel)
	}
}

func TestCompleteStreamOpenAIRequestsUsageAndParsesIt(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["openai-main"] = testOpenAIProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"id":"chatcmpl-stream","choices":[{"delta":{"content":"hi"}}]}

data: {"id":"chatcmpl-stream","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}

data: [DONE]

`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	if response.Usage == nil || response.Usage.InputTokens == nil || *response.Usage.InputTokens != 11 || response.Usage.OutputTokens == nil || *response.Usage.OutputTokens != 7 || response.Usage.TotalTokens == nil || *response.Usage.TotalTokens != 18 {
		t.Fatalf("usage = %#v", response.Usage)
	}
	if response.CacheRate != nil {
		t.Fatalf("cache rate should be absent without upstream cache data: %#v", response.CacheRate)
	}
	var body map[string]any
	if err := json.Unmarshal(network.lastRequest.Body, &body); err != nil {
		t.Fatalf("request body is invalid json: %v", err)
	}
	options, _ := body["stream_options"].(map[string]any)
	if options == nil || options["include_usage"] != true {
		t.Fatalf("stream_options = %#v body=%s", body["stream_options"], string(network.lastRequest.Body))
	}
}

func TestCompleteStreamOpenAIParsesCacheRate(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["openai-main"] = testOpenAIProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"id":"chatcmpl-stream","choices":[{"delta":{"content":"hi"}}]}

data: {"id":"chatcmpl-stream","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107,"prompt_tokens_details":{"cached_tokens":80}}}

data: [DONE]

`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	assertCacheRate(t, response.CacheRate, 0.8)
	assertContextTokens(t, response.ContextTokens, 100)
	assertContextTotalTokens(t, response.ContextTotalTokens, 107)
}

func TestCompleteAnthropicParsesUsage(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["anthropic-main"] = testAnthropicProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`{"id":"msg-1","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":21,"output_tokens":9}}`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.Complete(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "anthropic-main", ModelID: "claude-3-5-sonnet"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if response.Usage == nil || response.Usage.InputTokens == nil || *response.Usage.InputTokens != 21 || response.Usage.OutputTokens == nil || *response.Usage.OutputTokens != 9 || response.Usage.TotalTokens != nil {
		t.Fatalf("usage = %#v", response.Usage)
	}
	if response.CacheRate != nil {
		t.Fatalf("cache rate should be absent without upstream cache data: %#v", response.CacheRate)
	}
	assertContextTokens(t, response.ContextTokens, 21)
	assertContextTotalTokens(t, response.ContextTotalTokens, 30)
}

func TestCompleteAnthropicParsesCacheRate(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["anthropic-main"] = testAnthropicProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`{"id":"msg-cache","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":20,"output_tokens":9,"cache_creation_input_tokens":20,"cache_read_input_tokens":60}}`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.Complete(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "anthropic-main", ModelID: "claude-3-5-sonnet"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	assertCacheRate(t, response.CacheRate, 0.6)
	assertContextTokens(t, response.ContextTokens, 100)
	assertContextTotalTokens(t, response.ContextTotalTokens, 109)
}

func TestCompleteStreamAnthropicParsesUsage(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["anthropic-main"] = testAnthropicProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"type":"message_start","message":{"id":"msg-stream","usage":{"input_tokens":21,"output_tokens":1}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}

data: {"type":"message_stop"}

`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "anthropic-main", ModelID: "claude-3-5-sonnet"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	if response.Usage == nil || response.Usage.InputTokens == nil || *response.Usage.InputTokens != 21 || response.Usage.OutputTokens == nil || *response.Usage.OutputTokens != 9 {
		t.Fatalf("usage = %#v", response.Usage)
	}
	if response.CacheRate != nil {
		t.Fatalf("cache rate should be absent without upstream cache data: %#v", response.CacheRate)
	}
}

func TestCompleteStreamAnthropicParsesCacheRate(t *testing.T) {
	storage := newFakeProviderStorage()
	storage.providers["anthropic-main"] = testAnthropicProvider()
	network := &fakeNetwork{response: types.HTTPResponse{StatusCode: 200, Body: []byte(`data: {"type":"message_start","message":{"id":"msg-stream","usage":{"input_tokens":20,"output_tokens":1,"cache_creation_input_tokens":20,"cache_read_input_tokens":60}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}

data: {"type":"message_stop"}

`)}}
	system := newTestProviderSystem(t, network, storage)

	response, err := system.CompleteStream(context.Background(), types.ModelRequest{Coordinate: types.ModelCoordinate{ProviderID: "anthropic-main", ModelID: "claude-3-5-sonnet"}, Messages: []types.PromptMessage{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream() error = %v", err)
	}
	assertCacheRate(t, response.CacheRate, 0.6)
	assertContextTokens(t, response.ContextTokens, 100)
	assertContextTotalTokens(t, response.ContextTotalTokens, 109)
}
