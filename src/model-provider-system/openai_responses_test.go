package modelprovider

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"eucli-box/pkg/types"
)

func TestOpenAIResponsesProtocolOptionAndAdapter(t *testing.T) {
	found := false
	for _, option := range ProtocolOptions() {
		if option.Value == string(types.ProviderProtocolOpenAIResponses) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ProtocolOptions() missing %q", types.ProviderProtocolOpenAIResponses)
	}
	adapter, err := adapterFor(types.ProviderProtocolOpenAIResponses)
	if err != nil || adapter == nil {
		t.Fatalf("adapterFor(openai_responses) = (%v, %v)", adapter, err)
	}
}

func TestOpenAIResponsesBuildCompleteRequestPrefixCacheAndDeveloperRole(t *testing.T) {
	adapter := openAIResponsesAdapter{}
	provider := types.Provider{
		BaseURL: "https://api.openai.com/v1",
		Key:     "sk-test",
	}
	temp := 0.7
	maxTokens := 2048
	req := types.ModelRequest{
		SessionID:       "session-abc-123",
		Coordinate:      types.ModelCoordinate{ModelID: "gpt-6.3-astra"},
		Temperature:     &temp,
		MaxTokens:       &maxTokens,
		ReasoningEffort: types.ReasoningEffortMax,
		Stream:          true,
		Messages: []types.PromptMessage{
			{Role: "system", Content: "你是晶晶，请严格遵守系统规则。"},
			{
				Role:    "user",
				Content: "看看这张图",
				Images:  []types.PromptImage{{DataURL: "data:image/png;base64,AAAA"}},
			},
			{
				Role:    "assistant",
				Content: "先查一下工具",
				Parts: []types.MessagePart{
					{Type: "reasoning", Source: types.ReasoningSourceOpenAIResponses, Text: "内部推理摘要", Data: "enc_reasoning_xyz"},
					{Type: "reasoning", Source: types.ReasoningSourceAnthropic, Text: "其他协议推理不应泄露", Data: "enc_anthropic_other"},
					{
						Type:     "tool",
						CallID:   "call_1",
						ToolName: "read_file",
						Input:    map[string]any{"path": "a.txt"},
						Result:   &types.ToolPartResult{Status: types.ToolStatusSuccess, Content: "file ok"},
					},
				},
			},
			{Role: "user", Content: "继续"},
		},
		Tools: []types.ToolDefinition{
			{Name: "read_file", Description: "Read a file", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}},
		},
		ToolChoice: &types.ModelToolChoice{Mode: types.ModelToolChoiceTool, ToolName: "read_file"},
	}

	httpReq, err := adapter.BuildCompleteRequest(provider, req, 30_000)
	if err != nil {
		t.Fatalf("BuildCompleteRequest() error = %v", err)
	}
	if httpReq.Method != http.MethodPost || httpReq.URL != "https://api.openai.com/v1/responses" {
		t.Fatalf("unexpected method/url: %s %s", httpReq.Method, httpReq.URL)
	}
	if httpReq.Headers["Accept"] != "text/event-stream" {
		t.Fatalf("expected Accept: text/event-stream on streaming request, got %q", httpReq.Headers["Accept"])
	}

	var body map[string]any
	if err := json.Unmarshal(httpReq.Body, &body); err != nil {
		t.Fatalf("unmarshal request body: %v", err)
	}
	if _, hasTopInstructions := body["instructions"]; hasTopInstructions {
		t.Fatalf("system prompt must be placed as leading developer message in input, NOT top-level instructions (GPT-6.2/6.3 appends instructions uncached)")
	}
	cacheKey, _ := body["prompt_cache_key"].(string)
	if !isCanonicalUUIDForTest(cacheKey) {
		t.Fatalf("prompt_cache_key = %q, want canonical 36-char RFC 4122 UUID derived from SessionID", cacheKey)
	}
	if httpReq.Headers["Session-Id"] != cacheKey || httpReq.Headers["Thread-Id"] != cacheKey {
		t.Fatalf("expected Session-Id and Thread-Id headers equal to prompt_cache_key %q, got headers=%v", cacheKey, httpReq.Headers)
	}
	// 同一个非 UUID SessionID 跨轮必须稳定映射到完全相同的 UUID；不同 SessionID 映射结果必须不同。
	sameSessionReq, err := adapter.BuildCompleteRequest(provider, req, 30_000)
	if err != nil {
		t.Fatalf("sameSessionReq BuildCompleteRequest: %v", err)
	}
	if sameSessionReq.Headers["Session-Id"] != cacheKey {
		t.Fatalf("expected deterministic Session-Id for same SessionID, got %q vs %q", sameSessionReq.Headers["Session-Id"], cacheKey)
	}
	otherSession := req
	otherSession.SessionID = "session-other-999"
	otherSessionReq, err := adapter.BuildCompleteRequest(provider, otherSession, 30_000)
	if err != nil {
		t.Fatalf("otherSessionReq BuildCompleteRequest: %v", err)
	}
	if otherSessionReq.Headers["Session-Id"] == cacheKey || !isCanonicalUUIDForTest(otherSessionReq.Headers["Session-Id"]) {
		t.Fatalf("expected distinct UUID for different SessionID, got %q vs %q", otherSessionReq.Headers["Session-Id"], cacheKey)
	}
	// 本身已是合法 UUID 的 SessionID 原样保留。
	uuidSession := req
	uuidSession.SessionID = "00000000-0000-4000-8000-000000000001"
	uuidSessionReq, err := adapter.BuildCompleteRequest(provider, uuidSession, 30_000)
	if err != nil {
		t.Fatalf("uuidSessionReq BuildCompleteRequest: %v", err)
	}
	var uuidBody map[string]any
	_ = json.Unmarshal(uuidSessionReq.Body, &uuidBody)
	if uuidBody["prompt_cache_key"] != uuidSession.SessionID ||
		uuidSessionReq.Headers["Session-Id"] != uuidSession.SessionID ||
		uuidSessionReq.Headers["Thread-Id"] != uuidSession.SessionID {
		t.Fatalf("expected valid UUID SessionID preserved verbatim, got body=%v headers=%v", uuidBody["prompt_cache_key"], uuidSessionReq.Headers)
	}
	if body["store"] != false || body["stream"] != true {
		t.Fatalf("store/stream = (%v, %v), want (false, true)", body["store"], body["stream"])
	}
	if _, hasTemp := body["temperature"]; hasTemp {
		t.Fatalf("temperature must be omitted when reasoning effort is active")
	}
	if body["max_output_tokens"] != float64(2048) {
		t.Fatalf("max_output_tokens = %v, want 2048", body["max_output_tokens"])
	}
	reasoningObj, _ := body["reasoning"].(map[string]any)
	if reasoningObj["effort"] != "xhigh" || reasoningObj["summary"] != "auto" {
		t.Fatalf("reasoning = %#v, want effort=xhigh summary=auto", body["reasoning"])
	}
	includeList, _ := body["include"].([]any)
	if len(includeList) != 1 || includeList[0] != "reasoning.encrypted_content" {
		t.Fatalf("include = %#v", body["include"])
	}
	toolChoice, _ := body["tool_choice"].(map[string]any)
	if toolChoice["type"] != "function" || toolChoice["name"] != "read_file" {
		t.Fatalf("tool_choice = %#v", body["tool_choice"])
	}

	input, _ := body["input"].([]any)
	if len(input) < 6 {
		t.Fatalf("expected >= 6 input items (developer, user, reasoning, assistant, function_call, function_call_output, user), got %d: %#v", len(input), input)
	}
	firstItem, _ := input[0].(map[string]any)
	if firstItem["role"] != "developer" {
		t.Fatalf("first input item must be leading developer message, got %#v", firstItem)
	}
	// 确认思维链按 source="op" 严格隔离，未带入 source="an"
	rawBodyStr := string(httpReq.Body)
	if !strings.Contains(rawBodyStr, "enc_reasoning_xyz") || strings.Contains(rawBodyStr, "enc_anthropic_other") {
		t.Fatalf("reasoning source isolation failed: %s", rawBodyStr)
	}

	// 无 SessionID 时，基于会话开头前缀派生出跨轮稳定的 prompt_cache_key。
	turn1 := req
	turn1.SessionID = ""
	turn1.Messages = req.Messages[:2]
	turn2 := req
	turn2.SessionID = ""
	httpReq1, err := adapter.BuildCompleteRequest(provider, turn1, 30_000)
	if err != nil {
		t.Fatalf("turn1 BuildCompleteRequest: %v", err)
	}
	httpReq2, err := adapter.BuildCompleteRequest(provider, turn2, 30_000)
	if err != nil {
		t.Fatalf("turn2 BuildCompleteRequest: %v", err)
	}
	var b1, b2 map[string]any
	_ = json.Unmarshal(httpReq1.Body, &b1)
	_ = json.Unmarshal(httpReq2.Body, &b2)
	k1, _ := b1["prompt_cache_key"].(string)
	k2, _ := b2["prompt_cache_key"].(string)
	if !isCanonicalUUIDForTest(k1) || k1 != k2 {
		t.Fatalf("expected identical derived UUID prompt_cache_key across turns, got %q vs %q", k1, k2)
	}
	if httpReq1.Headers["Session-Id"] != k1 || httpReq1.Headers["Thread-Id"] != k1 ||
		httpReq2.Headers["Session-Id"] != k2 || httpReq2.Headers["Thread-Id"] != k2 {
		t.Fatalf("expected sessionless turns to carry matching Session-Id/Thread-Id headers, got h1=%v h2=%v", httpReq1.Headers, httpReq2.Headers)
	}
}

func isCanonicalUUIDForTest(v string) bool {
	if len(v) != 36 {
		return false
	}
	for i, ch := range v {
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			isLowerHex := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')
			if !isLowerHex {
				return false
			}
		}
	}
	return true
}

func TestOpenAIResponsesStreamParserAndCacheRate(t *testing.T) {
	adapter := openAIResponsesAdapter{}
	var events []types.ModelStreamEvent
	parser := adapter.NewCompleteStreamParser(func(event types.ModelStreamEvent) error {
		events = append(events, event)
		return nil
	})

	sse := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_stream_1","model":"gpt-6.3-astra"}}`,
		``,
		`event: response.reasoning_summary_text.delta`,
		`data: {"type":"response.reasoning_summary_text.delta","delta":"分析中..."}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","encrypted_content":"enc_stream_99"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"你好"}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"世界"}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_w1","name":"get_weather"}}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"city\":\"Tokyo\"}"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_stream_1","model":"gpt-6.3-astra","usage":{"input_tokens":10000,"output_tokens":200,"total_tokens":10200,"input_tokens_details":{"cached_tokens":9500}}}}`,
		``,
	}, "\n") + "\n"

	if err := parser.Accept([]byte(sse)); err != nil {
		t.Fatalf("Accept() error = %v", err)
	}
	res, err := parser.Finish(types.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(sse)})
	if err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if res.ID != "resp_stream_1" || res.Content != "你好世界" || res.Reasoning != "分析中..." || res.ReasoningData != "enc_stream_99" || res.ReasoningSource != types.ReasoningSourceOpenAIResponses {
		t.Fatalf("unexpected parsed response: %+v", res)
	}
	if len(res.ToolIntents) != 1 || res.ToolIntents[0].ID != "call_w1" || res.ToolIntents[0].ToolName != "get_weather" || res.ToolIntents[0].Arguments["city"] != "Tokyo" {
		t.Fatalf("unexpected tool intents: %+v", res.ToolIntents)
	}
	if res.CacheRate == nil || *res.CacheRate < 0.949 || *res.CacheRate > 0.951 {
		t.Fatalf("CacheRate = %v, want 0.95", res.CacheRate)
	}
	if res.ContextTokens == nil || *res.ContextTokens != 10000 || res.ContextTotalTokens == nil || *res.ContextTotalTokens != 10200 {
		t.Fatalf("context tokens = (%v, %v), want (10000, 10200)", res.ContextTokens, res.ContextTotalTokens)
	}
	if len(events) < 4 {
		t.Fatalf("expected streaming callbacks, got %d", len(events))
	}

	// 流内失败事件必须立即报错，绝不静默当成功结束。
	errParser := adapter.NewCompleteStreamParser(nil)
	failSSE := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"limit reached\"}}}\n\n"
	if err := errParser.Accept([]byte(failSSE)); err == nil || !strings.Contains(err.Error(), "limit reached") {
		t.Fatalf("expected stream failure error, got %v", err)
	}
}

func TestOpenAIResponsesParseCompleteResponseAndListModels(t *testing.T) {
	adapter := openAIResponsesAdapter{}
	rawResp := `{
		"id": "resp_sync_1",
		"object": "response",
		"output": [
			{"type": "reasoning", "encrypted_content": "enc_sync_77", "summary": [{"type": "summary_text", "text": "同步思考"}]},
			{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "最终回答"}]},
			{"type": "function_call", "call_id": "call_sync_1", "name": "ping", "arguments": "{\"host\":\"example.com\"}"}
		],
		"usage": {
			"input_tokens": 2000,
			"output_tokens": 100,
			"total_tokens": 2100,
			"input_tokens_details": {"cached_tokens": 1500}
		}
	}`
	res, err := adapter.ParseCompleteResponse(types.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(rawResp)})
	if err != nil {
		t.Fatalf("ParseCompleteResponse() error = %v", err)
	}
	if res.ID != "resp_sync_1" || res.Content != "最终回答" || res.Reasoning != "同步思考" || res.ReasoningData != "enc_sync_77" || res.ReasoningSource != types.ReasoningSourceOpenAIResponses {
		t.Fatalf("unexpected sync response: %+v", res)
	}
	if len(res.ToolIntents) != 1 || res.ToolIntents[0].ID != "call_sync_1" || res.ToolIntents[0].ToolName != "ping" {
		t.Fatalf("unexpected sync tool intents: %+v", res.ToolIntents)
	}
	if res.CacheRate == nil || *res.CacheRate != 0.75 {
		t.Fatalf("CacheRate = %v, want 0.75", res.CacheRate)
	}

	// ListModels 同时兼容 models[]（SIWC）和 data[]（标准 OpenAI）。
	models, err := adapter.ParseListModelsResponse(types.HTTPResponse{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"models":[{"slug":"gpt-6.3-astra","display_name":"GPT-6.3 Astra","visibility":"list"},{"slug":"hidden-x","visibility":"hide"}]}`),
	})
	if err != nil {
		t.Fatalf("ParseListModelsResponse() error = %v", err)
	}
	if len(models) != 1 || models[0].ID != "gpt-6.3-astra" || models[0].Protocol != types.ProviderProtocolOpenAIResponses {
		t.Fatalf("unexpected models: %+v", models)
	}
}
