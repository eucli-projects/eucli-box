package modelprovider

import (
	"context"
	"strings"

	"eucli-box/pkg/types"
)

// requestExchangeRecorder 是 model-provider-system 对请求记录子系统的窄依赖：
// 当注入的 NetworkSystem 具备 RecordExchange 能力（即 request-record-system）时，
// 供应商插件通道的出站调用自动复用同一套正统请求记录与脱敏机制，不引入包耦合。
type requestExchangeRecorder interface {
	RecordExchange(ctx context.Context, req types.HTTPRequest, response types.HTTPResponse, doErr error)
}

func pluginRecordURL(pluginID string, providerID string, path string) string {
	pid := strings.TrimSpace(pluginID)
	if pid == "" {
		pid = "unknown"
	}
	inst := strings.TrimSpace(providerID)
	if inst == "" {
		inst = "default"
	}
	cleanPath := "/" + strings.TrimLeft(strings.TrimSpace(path), "/")
	return "provider-plugin://" + pid + "/" + inst + cleanPath
}

func (s *system) recordPluginHTTPExchange(ctx context.Context, pluginID string, providerID string, pluginReq types.ProviderPluginHTTPRequest, resp types.HTTPResponse, callErr error) {
	recorder, ok := s.network.(requestExchangeRecorder)
	if !ok {
		return
	}
	headers := make(map[string]string, len(pluginReq.Headers)+3)
	for k, v := range pluginReq.Headers {
		headers[k] = v
	}
	headers["X-Eucli-Provider-Plugin"] = strings.TrimSpace(pluginID)
	headers["X-Eucli-Provider-Id"] = strings.TrimSpace(providerID)
	if strings.TrimSpace(string(pluginReq.Protocol)) != "" {
		headers["X-Eucli-Protocol"] = string(pluginReq.Protocol)
	}
	req := types.HTTPRequest{
		Method:  pluginReq.Method,
		URL:     pluginRecordURL(pluginID, providerID, pluginReq.Path),
		Headers: headers,
		Body:    pluginReq.Body,
		Timeout: pluginReq.Timeout,
	}
	recorder.RecordExchange(ctx, req, resp, callErr)
}

func protocolAllowedByPlugin(protocol types.ProviderProtocol, plugin types.ProviderPluginView) bool {
	if protocol == "" {
		return false
	}
	if len(plugin.Protocols) == 0 {
		return true
	}
	for _, allowed := range plugin.Protocols {
		if allowed == protocol {
			return true
		}
	}
	return false
}

// alignPluginEffectiveProtocol 在供应商插件显式声明了受支持协议集合（manifest.protocols）时，
// 若既有持久化供应商或模型仍携带插件升级前的旧协议（例如插件从 openai 升格为 openai_responses），
// 读时自动对齐到插件当前默认协议，保证旧实例零破坏平滑升级。
func (s *system) alignPluginEffectiveProtocol(ctx context.Context, pluginID string, current types.ProviderProtocol) types.ProviderProtocol {
	if s.plugins == nil || strings.TrimSpace(pluginID) == "" {
		return current
	}
	pluginView, err := s.plugins.LoadPlugin(ctx, pluginID)
	if err != nil {
		return current
	}
	if current == "" {
		return pluginView.DefaultProtocol
	}
	if !protocolAllowedByPlugin(current, pluginView) && pluginView.DefaultProtocol != "" {
		return pluginView.DefaultProtocol
	}
	return current
}
