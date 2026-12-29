package modelprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"eucli-box/pkg/types"
)

type openAIResponsesAdapter struct{}

type openAIResponsesModelListPayload struct {
	Models []struct {
		Slug                     string `json:"slug"`
		DisplayName              string `json:"display_name"`
		Visibility               string `json:"visibility"`
		DefaultReasoningLevel    string `json:"default_reasoning_level"`
		SupportedReasoningLevels []struct {
			Effort string `json:"effort"`
		} `json:"supported_reasoning_levels"`
	} `json:"models"`
	Data []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"data"`
}

type openAIResponsesUsagePayload struct {
	InputTokens        *int `json:"input_tokens"`
	OutputTokens       *int `json:"output_tokens"`
	TotalTokens        *int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

type openAIResponsesCompletePayload struct {
	ID     string                       `json:"id"`
	Output []openAIResponsesOutputItem  `json:"output"`
	Usage  *openAIResponsesUsagePayload `json:"usage"`
}

type openAIResponsesOutputItem struct {
	Type             string `json:"type"`
	ID               string `json:"id"`
	CallID           string `json:"call_id"`
	Name             string `json:"name"`
	Arguments        string `json:"arguments"`
	EncryptedContent string `json:"encrypted_content"`
	Content          []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Summary []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"summary"`
}

func (openAIResponsesAdapter) BuildListModelsRequest(provider types.Provider, timeout int64) (types.HTTPRequest, error) {
	return types.HTTPRequest{
		Method:  "GET",
		URL:     joinURL(provider.BaseURL, "/models"),
		Headers: map[string]string{"Authorization": "Bearer " + provider.Key, "Accept": "application/json"},
		Timeout: time.Duration(timeout),
	}, nil
}

func (openAIResponsesAdapter) ParseListModelsResponse(response types.HTTPResponse) ([]types.ModelInfo, error) {
	if err := requireSuccess(response); err != nil {
		return nil, err
	}
	var payload openAIResponsesModelListPayload
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return nil, providerParseFailed("failed to parse OpenAI Responses model list", err)
	}
	models := make([]types.ModelInfo, 0, len(payload.Models)+len(payload.Data))
	seen := make(map[string]struct{})
	for _, item := range payload.Models {
		id := strings.TrimSpace(item.Slug)
		if id == "" {
			continue
		}
		vis := strings.ToLower(strings.TrimSpace(item.Visibility))
		if vis != "" && vis != "list" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		name := strings.TrimSpace(item.DisplayName)
		if name == "" {
			name = id
		}
		supportsReasoning := len(item.SupportedReasoningLevels) > 0 || strings.TrimSpace(item.DefaultReasoningLevel) != ""
		models = append(models, types.ModelInfo{
			ID:                     id,
			Name:                   name,
			Protocol:               types.ProviderProtocolOpenAIResponses,
			SupportsReasoning:      supportsReasoning,
			DefaultReasoningEffort: normalizeResponsesDefaultEffort(item.DefaultReasoningLevel),
		})
	}
	if len(models) == 0 {
		for _, item := range payload.Data {
			id := strings.TrimSpace(item.ID)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			name := strings.TrimSpace(item.Name)
			if name == "" {
				name = id
			}
			models = append(models, types.ModelInfo{
				ID:       id,
				Name:     name,
				Protocol: types.ProviderProtocolOpenAIResponses,
			})
		}
	}
	return models, nil
}

func normalizeResponsesDefaultEffort(raw string) types.ReasoningEffort {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "low":
		return types.ReasoningEffortLow
	case "medium":
		return types.ReasoningEffortMedium
	case "high":
		return types.ReasoningEffortHigh
	case "xhigh":
		return types.ReasoningEffortXHigh
	case "max":
		return types.ReasoningEffortMax
	default:
		return ""
	}
}

func (openAIResponsesAdapter) BuildCompleteRequest(provider types.Provider, request types.ModelRequest, timeout int64) (types.HTTPRequest, error) {
	input, err := openAIResponsesInput(request.Messages, reasoningTargetForRequest(types.ProviderProtocolOpenAIResponses, request))
	if err != nil {
		return types.HTTPRequest{}, err
	}
	body := map[string]any{
		"model":   request.Coordinate.ModelID,
		"input":   input,
		"store":   false,
		"stream":  request.Stream,
		"include": []string{"reasoning.encrypted_content"},
	}
	cacheKey := resolveResponsesPromptCacheKey(request.SessionID, input)
	if cacheKey != "" {
		body["prompt_cache_key"] = cacheKey
	}
	if request.MaxTokens != nil && *request.MaxTokens > 0 {
		body["max_output_tokens"] = *request.MaxTokens
	}
	if effort := openAIResponsesReasoningEffort(request.ReasoningEffort); effort != "" {
		body["reasoning"] = map[string]any{
			"effort":  effort,
			"summary": "auto",
		}
	} else {
		if request.Temperature != nil {
			body["temperature"] = *request.Temperature
		}
		if request.TopP != nil {
			body["top_p"] = *request.TopP
		}
	}
	if len(request.Tools) > 0 {
		body["tools"] = openAIResponsesTools(request.Tools, request.RawTools)
	}
	if request.ToolChoice != nil && len(request.Tools) > 0 {
		choice, err := openAIResponsesToolChoice(*request.ToolChoice)
		if err != nil {
			return types.HTTPRequest{}, err
		}
		body["tool_choice"] = choice
	}
	payload, err := encodeJSONBody(body)
	if err != nil {
		return types.HTTPRequest{}, err
	}
	headers := map[string]string{
		"Authorization": "Bearer " + provider.Key,
		"Content-Type":  "application/json",
	}
	if cacheKey != "" {
		headers["Session-Id"] = cacheKey
		headers["Thread-Id"] = cacheKey
	}
	if request.Stream {
		headers["Accept"] = "text/event-stream"
	} else {
		headers["Accept"] = "application/json"
	}
	return types.HTTPRequest{
		Method:   "POST",
		URL:      joinURL(provider.BaseURL, "/responses"),
		Headers:  headers,
		BodyKind: types.HTTPBodyJSON,
		Body:     payload,
		Timeout:  time.Duration(timeout),
	}, nil
}

// resolveResponsesPromptCacheKey 为 OpenAI Responses 构造跨轮稳定的 RFC 4122 UUID 缓存路由键：
// 优先基于内核透传的真实 SessionID（已是合法 UUID 则原样保留，非 UUID 则确定性映射为 UUIDv5）；
// 无会话上下文时，按开场前缀（开发者指令至首条用户消息）确定性派生 UUID 指纹，
// 同时写入请求体 prompt_cache_key 与 Session-Id / Thread-Id 请求头，兼顾官方直连、订阅通道与中转站缓存亲和。
func resolveResponsesPromptCacheKey(sessionID string, input []any) string {
	if normalized := normalizeResponsesCacheKey(sessionID); normalized != "" {
		return normalized
	}
	h := sha256.New()
	hasUser := false
	for _, item := range input {
		encoded, err := json.Marshal(item)
		if err == nil {
			_, _ = h.Write(encoded)
		}
		if obj, ok := item.(map[string]any); ok && obj["role"] == "user" {
			hasUser = true
			break
		}
	}
	if !hasUser {
		return ""
	}
	return formatDeterministicUUID(h.Sum(nil))
}

func normalizeResponsesCacheKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if isCanonicalUUID(trimmed) {
		return strings.ToLower(trimmed)
	}
	sum := sha256.Sum256([]byte("eucli-box:openai-responses:session:" + trimmed))
	return formatDeterministicUUID(sum[:])
}

func isCanonicalUUID(raw string) bool {
	if len(raw) != 36 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			isHex := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}

func formatDeterministicUUID(digest []byte) string {
	var b [16]byte
	copy(b[:], digest)
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32]
}

// openAIResponsesInput 将规范化 PromptMessage 序列映射为 OpenAI Responses 的 input 列表。
// 系统/开发者提示词直接留在 input 前置位作为 developer 消息（而非顶层 instructions），
// 以适配 GPT-6.2/6.3+ 顶层 instructions 后置不进缓存的官方机制。
func openAIResponsesInput(messages []types.PromptMessage, target reasoningReplayTarget) ([]any, error) {
	items := make([]any, 0, len(messages))
	idNorm := newToolCallIDNormalizer(types.ProviderProtocolOpenAIResponses)
	for _, message := range messages {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		switch role {
		case "system", "developer":
			if strings.TrimSpace(message.Content) != "" {
				items = append(items, map[string]any{
					"type": "message",
					"role": "developer",
					"content": []map[string]any{
						{"type": "input_text", "text": message.Content},
					},
				})
			}
		case "assistant":
			assistantItems, err := openAIResponsesAssistantItems(message, target, idNorm)
			if err != nil {
				return nil, err
			}
			items = append(items, assistantItems...)
		default:
			parts := openAIResponsesUserParts(message)
			if len(parts) > 0 {
				items = append(items, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": parts,
				})
			}
		}
	}
	return items, nil
}

func openAIResponsesAssistantItems(message types.PromptMessage, target reasoningReplayTarget, idNorm *toolCallIDNormalizer) ([]any, error) {
	toolParts := promptToolParts(message)
	if len(toolParts) > 0 {
		if err := requireToolResults(toolParts); err != nil {
			return nil, err
		}
	}
	items := make([]any, 0, 2+len(toolParts)*2)
	if reasoningItem, ok := openAIResponsesReasoningItemForReplay(message, target); ok {
		items = append(items, reasoningItem)
	}
	if strings.TrimSpace(message.Content) != "" {
		items = append(items, map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []map[string]any{
				{"type": "output_text", "text": message.Content},
			},
		})
	}
	for _, part := range toolParts {
		args, err := toolArgumentsJSON(part)
		if err != nil {
			return nil, err
		}
		items = append(items, map[string]any{
			"type":      "function_call",
			"call_id":   idNorm.Normalize(part.CallID),
			"name":      part.ToolName,
			"arguments": args,
		})
	}
	for _, part := range toolParts {
		if part.Result == nil {
			continue
		}
		items = append(items, map[string]any{
			"type":    "function_call_output",
			"call_id": idNorm.Normalize(part.CallID),
			"output":  toolResultText(part),
		})
	}
	if len(message.ToolImages) > 0 {
		items = append(items, openAIResponsesToolImagesItem(toolParts, message.ToolImages, idNorm))
	}
	return items, nil
}

func openAIResponsesUserParts(message types.PromptMessage) []map[string]any {
	parts := make([]map[string]any, 0, 1+len(message.Images))
	if strings.TrimSpace(message.Content) != "" {
		parts = append(parts, map[string]any{"type": "input_text", "text": message.Content})
	}
	for _, image := range message.Images {
		if placeholder := strings.TrimSpace(image.Placeholder); placeholder != "" {
			parts = append(parts, map[string]any{"type": "input_text", "text": placeholder})
			continue
		}
		dataURL := strings.TrimSpace(image.DataURL)
		if dataURL == "" {
			continue
		}
		parts = append(parts, map[string]any{"type": "input_image", "image_url": dataURL})
	}
	return parts
}

func openAIResponsesToolImagesItem(toolParts []types.MessagePart, images []types.PromptToolImage, idNorm *toolCallIDNormalizer) map[string]any {
	parts := make([]map[string]any, 0, len(images)*2)
	for _, image := range images {
		parts = append(parts, map[string]any{
			"type": "input_text",
			"text": toolImageAnchorText(toolNameForCall(toolParts, image.CallID), idNorm.Normalize(image.CallID), image.AttachmentID),
		})
		if placeholder := strings.TrimSpace(image.Placeholder); placeholder != "" {
			parts = append(parts, map[string]any{"type": "input_text", "text": placeholder})
			continue
		}
		if dataURL := strings.TrimSpace(image.DataURL); dataURL != "" {
			parts = append(parts, map[string]any{"type": "input_image", "image_url": dataURL})
		}
	}
	return map[string]any{"type": "message", "role": "user", "content": parts}
}

func openAIResponsesTools(tools []types.ToolDefinition, raw bool) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		entry := map[string]any{
			"type":       "function",
			"name":       tool.Name,
			"parameters": toolSchemaForRequest(tool.InputSchema, raw),
		}
		if desc := modelToolDescriptionForRequest(tool, raw); desc != "" {
			entry["description"] = desc
		}
		out = append(out, entry)
	}
	return out
}

func openAIResponsesToolChoice(choice types.ModelToolChoice) (any, error) {
	switch strings.TrimSpace(choice.Mode) {
	case types.ModelToolChoiceAuto:
		return "auto", nil
	case types.ModelToolChoiceNone:
		return "none", nil
	case types.ModelToolChoiceAny:
		return "required", nil
	case types.ModelToolChoiceTool:
		name := strings.TrimSpace(choice.ToolName)
		if name == "" {
			return nil, providerInvalid("tool choice tool name is required", nil)
		}
		return map[string]any{"type": "function", "name": name}, nil
	default:
		return nil, providerInvalid("tool choice mode is invalid", nil)
	}
}

func openAIResponsesReasoningEffort(effort types.ReasoningEffort) string {
	if types.TrimReasoningEffort(effort) == "" {
		return ""
	}
	normalized := types.NormalizeReasoningEffort(effort, types.DefaultReasoningEffort)
	switch normalized {
	case types.ReasoningEffortAuto:
		return ""
	case types.ReasoningEffortMax:
		return "xhigh"
	default:
		return string(normalized)
	}
}

func responsesToOpenAIUsage(payload *openAIResponsesUsagePayload) *openAIUsagePayload {
	if payload == nil {
		return nil
	}
	if payload.InputTokens == nil && payload.OutputTokens == nil && payload.TotalTokens == nil {
		return nil
	}
	converted := &openAIUsagePayload{
		PromptTokens:     payload.InputTokens,
		CompletionTokens: payload.OutputTokens,
		TotalTokens:      payload.TotalTokens,
	}
	if payload.InputTokensDetails != nil && payload.InputTokensDetails.CachedTokens != nil {
		converted.PromptTokensDetails = &openAIPromptTokensDetails{
			CachedTokens: payload.InputTokensDetails.CachedTokens,
		}
	}
	return converted
}

func (openAIResponsesAdapter) ParseCompleteResponse(response types.HTTPResponse) (types.ModelResponse, error) {
	if err := requireSuccess(response); err != nil {
		return types.ModelResponse{}, err
	}
	var payload openAIResponsesCompletePayload
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return types.ModelResponse{}, providerParseFailed("failed to parse OpenAI Responses completion", err)
	}
	usage := responsesToOpenAIUsage(payload.Usage)
	result := types.ModelResponse{
		ID:                 strings.TrimSpace(payload.ID),
		Usage:              openAITokenUsage(usage),
		CacheRate:          openAICacheRate(usage),
		ContextTokens:      openAIContextTokens(usage),
		ContextTotalTokens: openAIContextTotalTokens(usage),
		Raw:                response.Body,
		CreatedAt:          time.Now().UTC(),
	}
	var contentBuf, reasoningBuf strings.Builder
	for idx, item := range payload.Output {
		switch item.Type {
		case "reasoning":
			if enc := strings.TrimSpace(item.EncryptedContent); enc != "" {
				result.ReasoningData = enc
			}
			for _, part := range item.Summary {
				if part.Text != "" {
					reasoningBuf.WriteString(part.Text)
				}
			}
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" || part.Type == "text" {
					contentBuf.WriteString(part.Text)
				}
			}
		case "function_call":
			name := strings.TrimSpace(item.Name)
			if name == "" {
				continue
			}
			id := strings.TrimSpace(item.CallID)
			if id == "" {
				id = strings.TrimSpace(item.ID)
			}
			if id == "" {
				id = "tool-call-" + strconv.Itoa(idx)
			}
			args, argErr := toolIntentArguments(item.Arguments)
			result.ToolIntents = append(result.ToolIntents, types.ToolIntent{
				ID:            id,
				ToolName:      name,
				Arguments:     args,
				Raw:           item.Arguments,
				ArgumentError: argErr,
				CreatedAt:     result.CreatedAt,
			})
		}
	}
	result.Content = contentBuf.String()
	result.Reasoning = reasoningBuf.String()
	if strings.TrimSpace(result.Reasoning) != "" || strings.TrimSpace(result.ReasoningData) != "" {
		result.ReasoningSource = types.ReasoningSourceOpenAIResponses
	}
	return result, nil
}

type responsesToolBuilder struct {
	index     int
	id        string
	name      string
	arguments strings.Builder
}

type openAIResponsesStreamParser struct {
	sse           *sseParser
	onEvent       types.ModelStreamHandler
	id            string
	content       strings.Builder
	reasoning     strings.Builder
	reasoningData string
	nextToolIdx   int
	toolByItemID  map[string]*responsesToolBuilder
	toolByOutIdx  map[int]*responsesToolBuilder
	toolOrder     []*responsesToolBuilder
	usage         *openAIUsagePayload
	createdAt     time.Time
}

func (openAIResponsesAdapter) NewCompleteStreamParser(onEvent types.ModelStreamHandler) completeStreamParser {
	parser := &openAIResponsesStreamParser{
		onEvent:      onEvent,
		toolByItemID: map[string]*responsesToolBuilder{},
		toolByOutIdx: map[int]*responsesToolBuilder{},
		createdAt:    time.Now().UTC(),
	}
	parser.sse = newSSEParser(parser.acceptEvent)
	return parser
}

func (p *openAIResponsesStreamParser) Accept(data []byte) error {
	return p.sse.Accept(data)
}

func (p *openAIResponsesStreamParser) Finish(response types.HTTPResponse) (types.ModelResponse, error) {
	if err := requireSuccess(response); err != nil {
		return types.ModelResponse{}, err
	}
	if err := p.sse.Finish(); err != nil {
		return types.ModelResponse{}, err
	}
	result := types.ModelResponse{
		ID:                 p.id,
		Content:            p.content.String(),
		Reasoning:          p.reasoning.String(),
		ReasoningData:      p.reasoningData,
		Usage:              openAITokenUsage(p.usage),
		CacheRate:          openAICacheRate(p.usage),
		ContextTokens:      openAIContextTokens(p.usage),
		ContextTotalTokens: openAIContextTotalTokens(p.usage),
		Raw:                response.Body,
		CreatedAt:          p.createdAt,
	}
	if strings.TrimSpace(result.Reasoning) != "" || strings.TrimSpace(result.ReasoningData) != "" {
		result.ReasoningSource = types.ReasoningSourceOpenAIResponses
	}
	for _, builder := range p.toolOrder {
		if builder == nil || strings.TrimSpace(builder.name) == "" {
			continue
		}
		rawArgs := builder.arguments.String()
		args, argErr := toolIntentArguments(rawArgs)
		id := strings.TrimSpace(builder.id)
		if id == "" {
			id = "tool-call-" + strconv.Itoa(builder.index)
		}
		result.ToolIntents = append(result.ToolIntents, types.ToolIntent{
			ID:            id,
			ToolName:      builder.name,
			Arguments:     args,
			Raw:           rawArgs,
			ArgumentError: argErr,
			CreatedAt:     result.CreatedAt,
		})
	}
	return result, nil
}

func (p *openAIResponsesStreamParser) acceptEvent(event sseEvent) error {
	trimmed := strings.TrimSpace(event.Data)
	if trimmed == "" || trimmed == "[DONE]" {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return providerParseFailed("failed to parse OpenAI Responses stream event", err)
	}
	evtType := strings.TrimSpace(responsesStr(payload["type"]))
	if evtType == "" {
		evtType = strings.TrimSpace(event.Event)
	}
	switch evtType {
	case "response.created", "response.in_progress":
		p.captureResponseMeta(payload)
		return nil
	case "response.output_text.delta":
		return p.acceptTextDelta(payload)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		return p.acceptReasoningTextDelta(payload)
	case "response.output_item.added":
		return p.acceptOutputItemAdded(payload)
	case "response.function_call_arguments.delta":
		return p.acceptFunctionArgsDelta(payload)
	case "response.output_item.done":
		return p.acceptOutputItemDone(payload)
	case "response.completed":
		p.captureResponseMeta(payload)
		p.captureCompletedUsage(payload)
		return nil
	case "response.failed":
		return p.acceptResponseFailed(event, payload)
	case "response.incomplete":
		return p.acceptResponseIncomplete(event, payload)
	case "error":
		return p.acceptErrorEvent(event, payload)
	default:
		return nil
	}
}

func (p *openAIResponsesStreamParser) captureResponseMeta(payload map[string]any) {
	respObj, ok := payload["response"].(map[string]any)
	if !ok {
		return
	}
	if p.id == "" {
		p.id = strings.TrimSpace(responsesStr(respObj["id"]))
	}
}

func (p *openAIResponsesStreamParser) captureCompletedUsage(payload map[string]any) {
	respObj, ok := payload["response"].(map[string]any)
	if !ok || respObj["usage"] == nil {
		return
	}
	raw, err := json.Marshal(respObj["usage"])
	if err != nil {
		return
	}
	var parsed openAIResponsesUsagePayload
	if json.Unmarshal(raw, &parsed) != nil {
		return
	}
	if converted := responsesToOpenAIUsage(&parsed); converted != nil {
		p.usage = converted
	}
}

func (p *openAIResponsesStreamParser) acceptTextDelta(payload map[string]any) error {
	delta, _ := payload["delta"].(string)
	if delta == "" {
		return nil
	}
	p.content.WriteString(delta)
	if p.onEvent == nil {
		return nil
	}
	return p.onEvent(types.ModelStreamEvent{
		Type:         types.ModelStreamEventContentDelta,
		ContentDelta: delta,
		Content:      p.content.String(),
		CreatedAt:    time.Now().UTC(),
	})
}

func (p *openAIResponsesStreamParser) acceptReasoningTextDelta(payload map[string]any) error {
	delta, _ := payload["delta"].(string)
	if delta == "" {
		return nil
	}
	p.reasoning.WriteString(delta)
	if p.onEvent == nil {
		return nil
	}
	return p.onEvent(types.ModelStreamEvent{
		Type:            types.ModelStreamEventReasoningDelta,
		ReasoningDelta:  delta,
		Reasoning:       p.reasoning.String(),
		ReasoningSource: types.ReasoningSourceOpenAIResponses,
		ReasoningData:   p.reasoningData,
		CreatedAt:       time.Now().UTC(),
	})
}

func (p *openAIResponsesStreamParser) acceptOutputItemAdded(payload map[string]any) error {
	item, ok := payload["item"].(map[string]any)
	if !ok || responsesStr(item["type"]) != "function_call" {
		return nil
	}
	builder := p.ensureToolBuilder(responsesStr(item["id"]), responsesInt(payload["output_index"]), responsesStr(item["call_id"]), responsesStr(item["name"]))
	if p.onEvent == nil {
		return nil
	}
	return p.onEvent(types.ModelStreamEvent{
		Type:          types.ModelStreamEventToolCallDelta,
		ToolCallIndex: builder.index,
		ToolCallID:    builder.id,
		ToolName:      builder.name,
		CreatedAt:     time.Now().UTC(),
	})
}

func (p *openAIResponsesStreamParser) acceptFunctionArgsDelta(payload map[string]any) error {
	delta, _ := payload["delta"].(string)
	if delta == "" {
		return nil
	}
	builder := p.ensureToolBuilder(responsesStr(payload["item_id"]), responsesInt(payload["output_index"]), "", "")
	builder.arguments.WriteString(delta)
	if p.onEvent == nil {
		return nil
	}
	return p.onEvent(types.ModelStreamEvent{
		Type:               types.ModelStreamEventToolCallDelta,
		ToolCallIndex:      builder.index,
		ToolCallID:         builder.id,
		ToolName:           builder.name,
		ToolArgumentsDelta: delta,
		CreatedAt:          time.Now().UTC(),
	})
}

func (p *openAIResponsesStreamParser) acceptOutputItemDone(payload map[string]any) error {
	item, ok := payload["item"].(map[string]any)
	if !ok {
		return nil
	}
	switch responsesStr(item["type"]) {
	case "reasoning":
		enc := strings.TrimSpace(responsesStr(item["encrypted_content"]))
		if enc == "" {
			return nil
		}
		p.reasoningData = enc
		if p.onEvent == nil {
			return nil
		}
		return p.onEvent(types.ModelStreamEvent{
			Type:            types.ModelStreamEventReasoningDelta,
			Reasoning:       p.reasoning.String(),
			ReasoningSource: types.ReasoningSourceOpenAIResponses,
			ReasoningData:   p.reasoningData,
			CreatedAt:       time.Now().UTC(),
		})
	case "function_call":
		builder := p.ensureToolBuilder(responsesStr(item["id"]), responsesInt(payload["output_index"]), responsesStr(item["call_id"]), responsesStr(item["name"]))
		args, _ := item["arguments"].(string)
		if args != "" && builder.arguments.Len() == 0 {
			builder.arguments.WriteString(args)
			if p.onEvent != nil {
				return p.onEvent(types.ModelStreamEvent{
					Type:               types.ModelStreamEventToolCallDelta,
					ToolCallIndex:      builder.index,
					ToolCallID:         builder.id,
					ToolName:           builder.name,
					ToolArgumentsDelta: args,
					CreatedAt:          time.Now().UTC(),
				})
			}
		}
	}
	return nil
}

func (p *openAIResponsesStreamParser) acceptResponseFailed(event sseEvent, payload map[string]any) error {
	msg, errType := "", ""
	if respObj, ok := payload["response"].(map[string]any); ok {
		if errObj, ok := respObj["error"].(map[string]any); ok {
			msg = responsesStr(errObj["message"])
			errType = responsesStr(errObj["code"])
			if errType == "" {
				errType = responsesStr(errObj["type"])
			}
		}
	}
	return providerStreamFailure(event, msg, errType)
}

func (p *openAIResponsesStreamParser) acceptResponseIncomplete(event sseEvent, payload map[string]any) error {
	reason := ""
	if respObj, ok := payload["response"].(map[string]any); ok {
		if inc, ok := respObj["incomplete_details"].(map[string]any); ok {
			reason = responsesStr(inc["reason"])
		}
		p.captureCompletedUsage(payload)
	}
	if reason == "max_output_tokens" {
		return nil
	}
	msg := "OpenAI Responses stream ended incomplete"
	if reason != "" {
		msg = fmt.Sprintf("OpenAI Responses stream ended incomplete (%s)", reason)
	}
	return providerStreamFailure(event, msg, reason)
}

func (p *openAIResponsesStreamParser) acceptErrorEvent(event sseEvent, payload map[string]any) error {
	msg := responsesStr(payload["message"])
	errType := responsesStr(payload["code"])
	if errType == "" {
		errType = responsesStr(payload["type"])
	}
	if errObj, ok := payload["error"].(map[string]any); ok {
		if m := responsesStr(errObj["message"]); m != "" {
			msg = m
		}
		if c := responsesStr(errObj["code"]); c != "" {
			errType = c
		} else if t := responsesStr(errObj["type"]); t != "" {
			errType = t
		}
	}
	return providerStreamFailure(event, msg, errType)
}

func (p *openAIResponsesStreamParser) ensureToolBuilder(itemID string, outIdx int, callID string, name string) *responsesToolBuilder {
	var builder *responsesToolBuilder
	if itemID != "" {
		builder = p.toolByItemID[itemID]
	}
	if builder == nil && outIdx >= 0 {
		builder = p.toolByOutIdx[outIdx]
	}
	if builder == nil {
		builder = &responsesToolBuilder{index: p.nextToolIdx}
		p.nextToolIdx++
		p.toolOrder = append(p.toolOrder, builder)
	}
	if itemID != "" {
		p.toolByItemID[itemID] = builder
	}
	if outIdx >= 0 {
		p.toolByOutIdx[outIdx] = builder
	}
	if callID != "" {
		builder.id = callID
	}
	if builder.id == "" {
		if itemID != "" {
			builder.id = itemID
		} else {
			builder.id = "tool-call-" + strconv.Itoa(builder.index)
		}
	}
	if name != "" {
		builder.name = name
	}
	return builder
}

func responsesStr(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func responsesInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
	}
	return -1
}
