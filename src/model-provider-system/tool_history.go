package modelprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"eucli-box/pkg/types"
)

const (
	openAIChatToolCallIDMaxLen      = 40
	openAIResponsesToolCallIDMaxLen = 64
	anthropicToolCallIDMaxLen       = 64
)

// toolCallIDNormalizer 为单次请求的跨协议工具调用标识提供确定性 1:1 规范化：
// 已经满足目标协议长度与字符集约束的标识原样透传（零扰动、保缓存），
// 仅对跨协议切线后不合规的标识（如超长或含非法字符）映射为合法且配对一致的新标识。
type toolCallIDNormalizer struct {
	maxLen         int
	strictAlphaNum bool
	mapped         map[string]string
	used           map[string]string
}

func newToolCallIDNormalizer(protocol types.ProviderProtocol) *toolCallIDNormalizer {
	switch protocol {
	case types.ProviderProtocolAnthropicLatest, types.ProviderProtocolAnthropicLegacy:
		return &toolCallIDNormalizer{maxLen: anthropicToolCallIDMaxLen, strictAlphaNum: true, mapped: map[string]string{}, used: map[string]string{}}
	case types.ProviderProtocolOpenAIResponses:
		return &toolCallIDNormalizer{maxLen: openAIResponsesToolCallIDMaxLen, mapped: map[string]string{}, used: map[string]string{}}
	default:
		return &toolCallIDNormalizer{maxLen: openAIChatToolCallIDMaxLen, mapped: map[string]string{}, used: map[string]string{}}
	}
}

func (n *toolCallIDNormalizer) Normalize(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return ""
	}
	if n == nil {
		return id
	}
	if existing, ok := n.mapped[id]; ok {
		return existing
	}
	if n.isValid(id) {
		n.mapped[id] = id
		n.used[id] = id
		return id
	}
	sum := sha256.Sum256([]byte("eucli-box:tool-call-id:" + id))
	base := "call_" + hex.EncodeToString(sum[:12])
	candidate := base
	for suffix := 1; ; suffix++ {
		if owner, taken := n.used[candidate]; !taken || owner == id {
			break
		}
		candidate = base + "_" + strconv.Itoa(suffix)
	}
	n.mapped[id] = candidate
	n.used[candidate] = id
	return candidate
}

func (n *toolCallIDNormalizer) isValid(id string) bool {
	if len(id) == 0 || (n.maxLen > 0 && len(id) > n.maxLen) {
		return false
	}
	if !n.strictAlphaNum {
		return true
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
		if !isAlphaNum && ch != '_' && ch != '-' {
			return false
		}
	}
	return true
}

func promptToolParts(message types.PromptMessage) []types.MessagePart {
	parts := make([]types.MessagePart, 0, len(message.Parts))
	for _, part := range message.Parts {
		if part.Type != "tool" || strings.TrimSpace(part.CallID) == "" || strings.TrimSpace(part.ToolName) == "" {
			continue
		}
		parts = append(parts, part)
	}
	return parts
}

func toolArgumentsJSON(part types.MessagePart) (string, error) {
	if part.Input == nil {
		return "{}", nil
	}
	payload, err := json.Marshal(part.Input)
	if err != nil {
		return "", providerInvalid("failed to encode tool call arguments", err)
	}
	return string(payload), nil
}

func requireToolResults(parts []types.MessagePart) error {
	for _, part := range parts {
		if part.Result == nil {
			return providerInvalid("assistant tool history is missing tool result", nil)
		}
	}
	return nil
}

func toolResultText(part types.MessagePart) string {
	if part.Result == nil {
		return ""
	}
	if part.Result.RawContent {
		return part.Result.Content
	}
	payload := map[string]any{
		"status": part.Result.Status,
	}
	if strings.TrimSpace(part.Result.Content) != "" {
		payload["content"] = part.Result.Content
	}
	if strings.TrimSpace(part.Result.Error) != "" {
		payload["error"] = part.Result.Error
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return string(part.Result.Status)
	}
	return string(data)
}

// toolImageAnchorText 是工具产物图片的统一锚点文字：让模型明确这张图
// 是哪个工具哪次调用返回的，不会误认成用户发来的素材。
func toolImageAnchorText(toolName string, callID string, attachmentID string) string {
	name := strings.TrimSpace(toolName)
	if name == "" {
		name = "tool"
	}
	return fmt.Sprintf("工具 %s（调用 %s）返回的图片附件 %s：", name, strings.TrimSpace(callID), strings.TrimSpace(attachmentID))
}

// toolNameForCall 取某次工具调用的工具名，用于锚点文字。
func toolNameForCall(parts []types.MessagePart, callID string) string {
	target := strings.TrimSpace(callID)
	for _, part := range parts {
		if strings.TrimSpace(part.CallID) == target {
			return part.ToolName
		}
	}
	return ""
}
