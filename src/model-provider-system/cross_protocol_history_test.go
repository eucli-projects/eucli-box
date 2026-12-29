package modelprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"eucli-box/pkg/types"
)

// TestReproduceResponsesToOpenAIChatReasoningObjectError 精确覆盖用户报障：
// 1) 新版 openai_responses（source="op_resp"）-> 严格 OpenAI 兼容 Chat Completions；
// 2) 旧版已落盘会话（v0.1.44–0.1.46 曾标记 source="op" + encrypted_content + Origin=chatgpt-sub）-> 严格 OpenAI 兼容 Chat Completions；
// 3) 即使 Origin 缺失且 source="op" 携带 Data，Chat Completions 仍绝不发出 object 形态 reasoning 字段。
func TestReproduceResponsesToOpenAIChatReasoningObjectError(t *testing.T) {
	var capturedBodies []map[string]any
	strictChatServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		capturedBodies = append(capturedBodies, body)
		msgs, _ := body["messages"].([]any)
		for idx, raw := range msgs {
			msg, _ := raw.(map[string]any)
			if reasoning, exists := msg["reasoning"]; exists && reasoning != nil {
				if _, isStr := reasoning.(string); !isStr {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error": map[string]any{
							"message": "Invalid input: expected string, received object",
							"type":    "invalid_request_error",
							"param":   fmt.Sprintf("messages.%d.reasoning", idx),
						},
					})
					return
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-ok","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer strictChatServer.Close()

	responsesResp := types.HTTPResponse{
		StatusCode: http.StatusOK,
		Body: []byte(`{
			"id": "resp_1",
			"output": [
				{"type": "reasoning", "encrypted_content": "gAAAAAB_responses_cipher", "summary": [{"type": "summary_text", "text": "内部推理摘要"}]},
				{"type": "message", "content": [{"type": "output_text", "text": "第一轮 GPT 回答"}]}
			]
		}`),
	}
	parsed, err := (openAIResponsesAdapter{}).ParseCompleteResponse(responsesResp)
	if err != nil {
		t.Fatalf("ParseCompleteResponse() error = %v", err)
	}
	if parsed.ReasoningSource != types.ReasoningSourceOpenAIResponses {
		t.Fatalf("ReasoningSource = %q, want %q", parsed.ReasoningSource, types.ReasoningSourceOpenAIResponses)
	}

	storage := newFakeProviderStorage()
	storage.providers["api-openai"] = types.Provider{
		ID:             "api-openai",
		Name:           "Strict OpenAI Compat",
		ConnectionMode: types.ProviderConnectionModeAPI,
		Protocol:       types.ProviderProtocolOpenAI,
		BaseURL:        strictChatServer.URL,
		Key:            "sk-test",
		RegisteredModels: []types.ProviderRegisteredModel{
			{ID: "deepseek-chat", SourceModelID: "deepseek-chat"},
		},
	}
	sys := newTestProviderSystem(t, &liveTestNetwork{client: strictChatServer.Client()}, storage)

	cases := []struct {
		name               string
		assistant          types.PromptMessage
		wantReasoningField bool
	}{
		{
			name: "new openai_responses turn switched to openai chat",
			assistant: types.PromptMessage{
				Role:    "assistant",
				Content: parsed.Content,
				Origin:  &types.RequestModel{ProviderID: "chatgpt-sub", ModelID: "gpt-6.3-astra"},
				Parts: []types.MessagePart{{
					Type:   "reasoning",
					Source: parsed.ReasoningSource,
					Text:   parsed.Reasoning,
					Data:   parsed.ReasoningData,
				}},
			},
			wantReasoningField: false,
		},
		{
			name: "legacy persisted v0.1.44-0.1.46 responses turn (source=op) switched to openai chat",
			assistant: types.PromptMessage{
				Role:    "assistant",
				Content: "旧会话 GPT 回答",
				Origin:  &types.RequestModel{ProviderID: "chatgpt-sub", ModelID: "gpt-6.3-astra"},
				Parts: []types.MessagePart{{
					Type:   "reasoning",
					Source: types.ReasoningSourceOpenAIChat,
					Text:   "旧会话推理摘要",
					Data:   "gAAAAAB_legacy_responses_cipher",
				}},
			},
			wantReasoningField: false,
		},
		{
			name: "unknown origin legacy op part with encrypted data never sends reasoning object",
			assistant: types.PromptMessage{
				Role:    "assistant",
				Content: "无溯源旧回答",
				Parts: []types.MessagePart{{
					Type:   "reasoning",
					Source: types.ReasoningSourceOpenAIChat,
					Text:   "无溯源思考",
					Data:   "gAAAAAB_unknown_origin",
				}},
			},
			wantReasoningField: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(capturedBodies)
			_, callErr := sys.Complete(context.Background(), types.ModelRequest{
				Coordinate: types.ModelCoordinate{ProviderID: "api-openai", ModelID: "deepseek-chat"},
				Messages: []types.PromptMessage{
					{Role: "user", Content: "第一轮问题"},
					tc.assistant,
					{Role: "user", Content: "切到 API 继续聊"},
				},
			})
			if callErr != nil {
				t.Fatalf("Complete() error = %v", callErr)
			}
			body := capturedBodies[before]
			assistantMsg := body["messages"].([]any)[1].(map[string]any)
			if _, hasReasoningObj := assistantMsg["reasoning"]; hasReasoningObj {
				t.Fatalf("assistant message must never contain reasoning object: %#v", assistantMsg)
			}
			_, hasRC := assistantMsg["reasoning_content"]
			if hasRC != tc.wantReasoningField {
				t.Fatalf("has reasoning_content = %v, want %v (msg=%#v)", hasRC, tc.wantReasoningField, assistantMsg)
			}
		})
	}
}

// TestLegacyResponsesHistoryContinuesOnSameProviderOnly 验证旧版已落盘的 Responses 加密思考（source="op"）
// 读时兼容边界：
//   - 仍在同一个 openai_responses 供应商+模型继续聊 -> 无缝续传 encrypted_content；
//   - 换到另一个 openai_responses 供应商、换模型、或来自无溯源 Chat Completions -> 严格剥离，绝不跨源串用。
func TestLegacyResponsesHistoryContinuesOnSameProviderOnly(t *testing.T) {
	adapter := openAIResponsesAdapter{}
	provider := types.Provider{ID: "chatgpt-sub", Protocol: types.ProviderProtocolOpenAIResponses, BaseURL: "https://api.openai.com/v1", Key: "k"}

	legacyTurn := types.PromptMessage{
		Role:    "assistant",
		Content: "旧会话回答",
		Origin:  &types.RequestModel{ProviderID: "chatgpt-sub", ModelID: "gpt-6.3-astra"},
		Parts: []types.MessagePart{{
			Type:   "reasoning",
			Source: types.ReasoningSourceOpenAIChat,
			Text:   "旧摘要",
			Data:   "enc_legacy_same_provider",
		}},
	}

	buildInput := func(coord types.ModelCoordinate, msg types.PromptMessage) string {
		req := types.ModelRequest{
			Coordinate: coord,
			Messages:   []types.PromptMessage{{Role: "user", Content: "hi"}, msg, {Role: "user", Content: "next"}},
		}
		httpReq, err := adapter.BuildCompleteRequest(provider, req, 30_000)
		if err != nil {
			t.Fatalf("BuildCompleteRequest: %v", err)
		}
		return string(httpReq.Body)
	}

	// 同供应商 + 同模型：无缝承接旧加密思考
	sameBody := buildInput(types.ModelCoordinate{ProviderID: "chatgpt-sub", ModelID: "gpt-6.3-astra"}, legacyTurn)
	if !strings.Contains(sameBody, `"encrypted_content":"enc_legacy_same_provider"`) {
		t.Fatalf("same provider+model should keep legacy responses encrypted_content: %s", sameBody)
	}
	// 不同供应商（即使同为 openai_responses）：严禁串用异源密文
	otherProviderBody := buildInput(types.ModelCoordinate{ProviderID: "official-responses", ModelID: "gpt-6.3-astra"}, legacyTurn)
	if strings.Contains(otherProviderBody, "enc_legacy_same_provider") {
		t.Fatalf("different responses provider must strip foreign encrypted_content: %s", otherProviderBody)
	}
	// 同供应商但换模型：严禁串用异模型密文
	otherModelBody := buildInput(types.ModelCoordinate{ProviderID: "chatgpt-sub", ModelID: "gpt-6.4-mini"}, legacyTurn)
	if strings.Contains(otherModelBody, "enc_legacy_same_provider") {
		t.Fatalf("different model must strip foreign encrypted_content: %s", otherModelBody)
	}
	// 无 Origin 的 Chat Completions "op" 消息绝不漏进 openai_responses
	noOriginOp := legacyTurn
	noOriginOp.Origin = nil
	noOriginBody := buildInput(types.ModelCoordinate{ProviderID: "chatgpt-sub", ModelID: "gpt-6.3-astra"}, noOriginOp)
	if strings.Contains(noOriginBody, "enc_legacy_same_provider") {
		t.Fatalf("originless op part must not leak into openai_responses: %s", noOriginBody)
	}
}

// TestSameProtocolCrossProviderAndModelGroupFallbackIsolatesReasoning 验证同协议跨供应商、
// 跨模型、以及模型组兜底切换成员时，异源签名/密文/推理文本均自动隔离，同源则完整保留。
func TestSameProtocolCrossProviderAndModelGroupFallbackIsolatesReasoning(t *testing.T) {
	t.Run("Anthropic cross-provider and cross-model strip signature while same origin keeps it", func(t *testing.T) {
		msg := types.PromptMessage{
			Role:    "assistant",
			Content: "回答",
			Origin:  &types.RequestModel{ProviderID: "anthropic-a", ModelID: "claude-sonnet"},
			Parts: []types.MessagePart{{
				Type:      "reasoning",
				Source:    types.ReasoningSourceAnthropic,
				Text:      "思考内容",
				Signature: "sig-provider-a",
				Data:      "redacted-provider-a",
			}},
		}
		sameMsgs, _, err := anthropicMessages([]types.PromptMessage{msg}, reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest, ProviderID: "anthropic-a", ModelID: "claude-sonnet"})
		if err != nil {
			t.Fatalf("same origin err = %v", err)
		}
		sameRaw, _ := json.Marshal(sameMsgs)
		if !strings.Contains(string(sameRaw), "sig-provider-a") || !strings.Contains(string(sameRaw), "redacted-provider-a") {
			t.Fatalf("same origin should keep signature and redacted data: %s", string(sameRaw))
		}

		diffProviderMsgs, _, err := anthropicMessages([]types.PromptMessage{msg}, reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest, ProviderID: "anthropic-b", ModelID: "claude-sonnet"})
		if err != nil {
			t.Fatalf("diff provider err = %v", err)
		}
		diffProviderRaw, _ := json.Marshal(diffProviderMsgs)
		if strings.Contains(string(diffProviderRaw), "sig-provider-a") || strings.Contains(string(diffProviderRaw), "redacted-provider-a") || strings.Contains(string(diffProviderRaw), `"thinking"`) {
			t.Fatalf("different Anthropic provider must strip foreign signature/redacted blocks: %s", string(diffProviderRaw))
		}

		diffModelMsgs, _, err := anthropicMessages([]types.PromptMessage{msg}, reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest, ProviderID: "anthropic-a", ModelID: "claude-opus"})
		if err != nil {
			t.Fatalf("diff model err = %v", err)
		}
		diffModelRaw, _ := json.Marshal(diffModelMsgs)
		if strings.Contains(string(diffModelRaw), "sig-provider-a") || strings.Contains(string(diffModelRaw), `"thinking"`) {
			t.Fatalf("different Anthropic model must strip foreign signature: %s", string(diffModelRaw))
		}
	})

	t.Run("Model group fallback from Anthropic member A to member B strips member A signature", func(t *testing.T) {
		var calls atomic.Int32
		var secondReqBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			raw := make([]byte, 0, 1024)
			buf := make([]byte, 1024)
			for {
				nr, rErr := r.Body.Read(buf)
				if nr > 0 {
					raw = append(raw, buf[:nr]...)
				}
				if rErr != nil {
					break
				}
			}
			if n == 1 {
				// 成员 A 挂掉（503），触发模型组兜底切成员 B
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"overloaded_error","message":"busy"}}`))
				return
			}
			secondReqBody = string(raw)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg-b","stop_reason":"end_turn","content":[{"type":"text","text":"fallback ok"}]}`))
		}))
		defer srv.Close()

		storage := newFakeProviderStorage()
		storage.providers["an-a"] = types.Provider{
			ID: "an-a", Name: "Anthropic A", ConnectionMode: types.ProviderConnectionModeAPI,
			Protocol: types.ProviderProtocolAnthropicLatest, BaseURL: srv.URL, Key: "k-a",
			RegisteredModels: []types.ProviderRegisteredModel{{ID: "claude-sonnet", SourceModelID: "claude-sonnet", SupportsReasoning: true}},
		}
		storage.providers["an-b"] = types.Provider{
			ID: "an-b", Name: "Anthropic B", ConnectionMode: types.ProviderConnectionModeAPI,
			Protocol: types.ProviderProtocolAnthropicLatest, BaseURL: srv.URL, Key: "k-b",
			RegisteredModels: []types.ProviderRegisteredModel{{ID: "claude-sonnet", SourceModelID: "claude-sonnet", SupportsReasoning: true}},
		}
		storage.modelGroups = append(storage.modelGroups, types.ModelGroup{
			ID: "grp-claude", Name: "Claude Group",
			Models: []types.ModelGroupModel{{
				ID:       "auto-claude",
				Strategy: types.RotationStrategyFallback,
				Members: []types.ModelGroupMember{
					{ProviderID: "an-a", ModelID: "claude-sonnet", Weight: 1},
					{ProviderID: "an-b", ModelID: "claude-sonnet", Weight: 1},
				},
			}},
		})

		sys := newTestProviderSystem(t, &liveTestNetwork{client: srv.Client()}, storage)
		resp, err := sys.Complete(context.Background(), types.ModelRequest{
			Coordinate: types.ModelCoordinate{Kind: types.ModelCoordinateKindGroup, GroupID: "grp-claude", ModelID: "auto-claude"},
			Messages: []types.PromptMessage{
				{Role: "user", Content: "第一轮"},
				{
					Role:    "assistant",
					Content: "成员 A 的回答",
					Origin:  &types.RequestModel{ProviderID: "an-a", ModelID: "claude-sonnet"},
					Parts: []types.MessagePart{{
						Type:      "reasoning",
						Source:    types.ReasoningSourceAnthropic,
						Text:      "成员 A 的思考",
						Signature: "sig-only-valid-for-an-a",
					}},
				},
				{Role: "user", Content: "第二轮"},
			},
		})
		if err != nil {
			t.Fatalf("model group fallback error = %v", err)
		}
		if resp.Content != "fallback ok" || calls.Load() != 2 {
			t.Fatalf("expected fallback to member B, calls=%d resp=%#v", calls.Load(), resp)
		}
		if strings.Contains(secondReqBody, "sig-only-valid-for-an-a") || strings.Contains(secondReqBody, `"type":"thinking"`) {
			t.Fatalf("fallback member B must NOT receive member A signature: %s", secondReqBody)
		}
	})
}

// TestReproduceAnthropicWireSchemaViolations 验证 Anthropic 历史思考块的所有线缆契约不变量：
// 1) 无 signature 的 thinking 块不发出；
// 2) thinking 与 redacted_thinking 共存时（单 part 或双 part 或倒序双 part）拆成独立块，thinking 绝不带 data；
// 3) 跨协议剥离异源思考后若助手消息变为空壳（无正文无工具），直接跳过不发空内容消息。
func TestReproduceAnthropicWireSchemaViolations(t *testing.T) {
	target := reasoningReplayTarget{Protocol: types.ProviderProtocolAnthropicLatest}

	t.Run("unsigned thinking must not be emitted", func(t *testing.T) {
		msg := types.PromptMessage{
			Role:    "assistant",
			Content: "正式回复",
			Parts: []types.MessagePart{
				{Type: "reasoning", Source: types.ReasoningSourceAnthropic, Text: "没有签名的思考"},
			},
		}
		msgs, _, err := anthropicMessages([]types.PromptMessage{msg}, target)
		if err != nil {
			t.Fatalf("anthropicMessages() error = %v", err)
		}
		raw, _ := json.Marshal(msgs)
		if strings.Contains(string(raw), `"type":"thinking"`) {
			t.Fatalf("unsigned thinking block violates Anthropic API spec: %s", string(raw))
		}
	})

	t.Run("redacted_thinking and thinking must be separate blocks without data inside thinking", func(t *testing.T) {
		cases := map[string]types.PromptMessage{
			"singlePart": {
				Role: "assistant", Content: "正式回复",
				Parts: []types.MessagePart{
					{Type: "reasoning", Source: types.ReasoningSourceAnthropic, Text: "可见思考", Signature: "sig-1", Data: "redacted-blob"},
				},
			},
			"multiPartThinkingFirst": {
				Role: "assistant", Content: "正式回复",
				Parts: []types.MessagePart{
					{Type: "reasoning", Source: types.ReasoningSourceAnthropic, Text: "可见思考", Signature: "sig-1"},
					{Type: "reasoning", Source: types.ReasoningSourceAnthropic, Data: "redacted-blob"},
				},
			},
			"multiPartRedactedFirst": {
				Role: "assistant", Content: "正式回复",
				Parts: []types.MessagePart{
					{Type: "reasoning", Source: types.ReasoningSourceAnthropic, Data: "redacted-blob"},
					{Type: "reasoning", Source: types.ReasoningSourceAnthropic, Text: "可见思考", Signature: "sig-1"},
				},
			},
		}
		for name, msg := range cases {
			msgs, _, err := anthropicMessages([]types.PromptMessage{msg}, target)
			if err != nil {
				t.Fatalf("%s: anthropicMessages() error = %v", name, err)
			}
			blocks, ok := msgs[0]["content"].([]map[string]any)
			if !ok {
				t.Fatalf("%s: content = %#v", name, msgs[0]["content"])
			}
			var hasRedacted, hasThinking bool
			for _, b := range blocks {
				switch b["type"] {
				case "redacted_thinking":
					if b["data"] == "redacted-blob" {
						hasRedacted = true
					}
				case "thinking":
					if _, badData := b["data"]; badData {
						t.Fatalf("%s: thinking block must NOT carry illegal 'data' field: %#v", name, b)
					}
					if b["thinking"] == "可见思考" && b["signature"] == "sig-1" {
						hasThinking = true
					}
				}
			}
			if !hasRedacted || !hasThinking {
				t.Fatalf("%s: expected separate redacted_thinking and signed thinking blocks, got %#v", name, blocks)
			}
		}
	})

	t.Run("empty assistant turn after stripping foreign reasoning is omitted", func(t *testing.T) {
		msgs, _, err := anthropicMessages([]types.PromptMessage{
			{Role: "user", Content: "问"},
			{
				Role:    "assistant",
				Content: "",
				Origin:  &types.RequestModel{ProviderID: "chatgpt-sub", ModelID: "gpt-6.3"},
				Parts:   []types.MessagePart{{Type: "reasoning", Source: types.ReasoningSourceOpenAIResponses, Text: "只思考了", Data: "enc"}},
			},
			{Role: "user", Content: "继续"},
		}, target)
		if err != nil {
			t.Fatalf("anthropicMessages() error = %v", err)
		}
		if len(msgs) != 2 {
			t.Fatalf("expected empty foreign-reasoning-only assistant turn to be omitted, got %#v", msgs)
		}
	})
}

// TestFullCrossProtocolSwitchingMatrixWithToolsAndRoles 遍历全部 4×4 = 16 种协议切换组合：
// 验证 system/developer 角色、异源思维链隔离、含非法字符且超长（>40）的工具调用 ID 在各目标协议下
// 全部产出严格合规、调用与结果 1:1 配对的线缆请求体。
func TestFullCrossProtocolSwitchingMatrixWithToolsAndRoles(t *testing.T) {
	protocols := []types.ProviderProtocol{
		types.ProviderProtocolOpenAI,
		types.ProviderProtocolOpenAIResponses,
		types.ProviderProtocolAnthropicLatest,
		types.ProviderProtocolAnthropicLegacy,
	}
	sourceTagFor := func(p types.ProviderProtocol) string {
		switch p {
		case types.ProviderProtocolOpenAIResponses:
			return types.ReasoningSourceOpenAIResponses
		case types.ProviderProtocolAnthropicLatest, types.ProviderProtocolAnthropicLegacy:
			return types.ReasoningSourceAnthropic
		default:
			return types.ReasoningSourceOpenAIChat
		}
	}

	weirdCallID := "call:weird|pipe.dot/exceeds_forty_characters_length_limit_0123456789"
	for _, srcProto := range protocols {
		for _, dstProto := range protocols {
			name := fmt.Sprintf("%s->%s", srcProto, dstProto)
			t.Run(name, func(t *testing.T) {
				adapter, err := adapterFor(dstProto)
				if err != nil {
					t.Fatalf("adapterFor(%s): %v", dstProto, err)
				}
				history := []types.PromptMessage{
					{Role: "system", Content: "系统规则"},
					{Role: "developer", Content: "开发者补充规则"},
					{Role: "user", Content: "帮我查文件"},
					{
						Role:    "assistant",
						Content: "好的，我来查",
						Origin:  &types.RequestModel{ProviderID: "src-" + string(srcProto), ModelID: "src-model"},
						Parts: []types.MessagePart{
							{
								Type:      "reasoning",
								Source:    sourceTagFor(srcProto),
								Text:      "源协议思维链文本",
								Signature: "src-sig-xyz",
								Data:      "src-enc-xyz",
							},
							{
								Type:     "tool",
								CallID:   weirdCallID,
								ToolName: "read_file",
								Input:    map[string]any{"path": "README.md"},
								Result:   &types.ToolPartResult{Status: types.ToolStatusSuccess, Content: "hello"},
							},
						},
					},
					{Role: "user", Content: "切协议继续总结"},
				}
				provider := types.Provider{ID: "dst-" + string(dstProto), Protocol: dstProto, BaseURL: "https://example.invalid/v1", Key: "k"}
				httpReq, err := adapter.BuildCompleteRequest(provider, types.ModelRequest{
					Coordinate: types.ModelCoordinate{ProviderID: provider.ID, ModelID: "dst-model"},
					Messages:   history,
				}, 30_000)
				if err != nil {
					t.Fatalf("BuildCompleteRequest(%s) error = %v", name, err)
				}
				bodyStr := string(httpReq.Body)
				// 不同供应商切换：源协议的思维链文本、签名与密文绝不泄露到目标请求
				for _, leaked := range []string{"源协议思维链文本", "src-sig-xyz", "src-enc-xyz"} {
					if strings.Contains(bodyStr, leaked) {
						t.Fatalf("%s leaked foreign reasoning %q into body: %s", name, leaked, bodyStr)
					}
				}
				var decoded map[string]any
				if err := json.Unmarshal(httpReq.Body, &decoded); err != nil {
					t.Fatalf("%s invalid json: %v", name, err)
				}

				switch dstProto {
				case types.ProviderProtocolOpenAI:
					msgs := decoded["messages"].([]any)
					var callID, resultID string
					for _, raw := range msgs {
						m := raw.(map[string]any)
						if m["role"] == "developer" {
							t.Fatalf("openai chat should normalize developer role to system: %#v", m)
						}
						if _, hasObj := m["reasoning"]; hasObj {
							t.Fatalf("openai chat must never send reasoning field: %#v", m)
						}
						if tcs, ok := m["tool_calls"].([]any); ok && len(tcs) == 1 {
							callID = tcs[0].(map[string]any)["id"].(string)
						}
						if m["role"] == "tool" {
							resultID = m["tool_call_id"].(string)
						}
					}
					if callID == "" || callID != resultID || len(callID) > openAIChatToolCallIDMaxLen {
						t.Fatalf("openai chat normalized tool call id invalid: call=%q result=%q", callID, resultID)
					}
				case types.ProviderProtocolOpenAIResponses:
					items := decoded["input"].([]any)
					var callID, outID string
					for _, raw := range items {
						it := raw.(map[string]any)
						if it["type"] == "function_call" {
							callID = it["call_id"].(string)
						}
						if it["type"] == "function_call_output" {
							outID = it["call_id"].(string)
						}
					}
					if callID == "" || callID != outID || len(callID) > openAIResponsesToolCallIDMaxLen {
						t.Fatalf("responses normalized call_id invalid: call=%q out=%q", callID, outID)
					}
				case types.ProviderProtocolAnthropicLatest, types.ProviderProtocolAnthropicLegacy:
					sysBlocks := decoded["system"].([]any)
					if len(sysBlocks) == 0 || !strings.Contains(sysBlocks[0].(map[string]any)["text"].(string), "开发者补充规则") {
						t.Fatalf("anthropic should fold developer role into system: %#v", decoded["system"])
					}
					msgs := decoded["messages"].([]any)
					var useID, resID string
					for _, raw := range msgs {
						m := raw.(map[string]any)
						blocks, ok := m["content"].([]any)
						if !ok {
							continue
						}
						for _, bRaw := range blocks {
							b := bRaw.(map[string]any)
							if b["type"] == "tool_use" {
								useID = b["id"].(string)
							}
							if b["type"] == "tool_result" {
								resID = b["tool_use_id"].(string)
							}
						}
					}
					if useID == "" || useID != resID || len(useID) > anthropicToolCallIDMaxLen || !newToolCallIDNormalizer(dstProto).isValid(useID) {
						t.Fatalf("anthropic normalized tool id invalid: use=%q res=%q", useID, resID)
					}
				}
			})
		}
	}
}

type liveTestNetwork struct {
	client *http.Client
}

func (n *liveTestNetwork) Do(ctx context.Context, request types.HTTPRequest) (types.HTTPResponse, error) {
	req, err := http.NewRequestWithContext(ctx, request.Method, request.URL, strings.NewReader(string(request.Body)))
	if err != nil {
		return types.HTTPResponse{}, err
	}
	for k, v := range request.Headers {
		req.Header.Set(k, v)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return types.HTTPResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var buf strings.Builder
	tmp := make([]byte, 4096)
	for {
		nr, rErr := resp.Body.Read(tmp)
		if nr > 0 {
			buf.Write(tmp[:nr])
		}
		if rErr != nil {
			break
		}
	}
	return types.HTTPResponse{StatusCode: resp.StatusCode, Headers: resp.Header, Body: []byte(buf.String())}, nil
}

func (n *liveTestNetwork) DoStream(ctx context.Context, request types.HTTPRequest, onChunk types.HTTPStreamHandler) (types.HTTPResponse, error) {
	return n.Do(ctx, request)
}
