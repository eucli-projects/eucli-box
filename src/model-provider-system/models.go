package modelprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"eucli-box/pkg/types"
)

func (s *system) RefreshModels(ctx context.Context, providerID string) ([]types.ModelInfo, error) {
	provider, err := s.LoadProvider(ctx, providerID)
	if err != nil {
		return nil, err
	}
	requestConfig, err := s.modelRequestConfig(ctx)
	if err != nil {
		return nil, err
	}
	timeout := timeoutFromMs(requestConfig.ListModelsTimeoutMs)

	var models []types.ModelInfo
	switch provider.ConnectionMode {
	case types.ProviderConnectionModeAPI:
		requestProvider, err := s.providerWithSelectedKey(provider)
		if err != nil {
			return nil, err
		}
		adapter, err := adapterFor(provider.Protocol)
		if err != nil {
			return nil, err
		}
		req, err := adapter.BuildListModelsRequest(requestProvider, int64(timeout))
		if err != nil {
			return nil, err
		}
		response, err := s.network.Do(ctx, req)
		if err != nil {
			return nil, providerNetworkFailed("failed to request provider model list", err)
		}
		models, err = adapter.ParseListModelsResponse(response)
		if err != nil {
			return nil, err
		}
	case types.ProviderConnectionModePlugin:
		if s.plugins == nil {
			return nil, providerInvalid("provider plugin system is not configured", nil)
		}
		startedAt := time.Now()
		models, err = s.plugins.ListModels(ctx, provider.PluginID, provider.ID, provider.PluginConfig, timeout)
		s.recordPluginListModelsExchange(ctx, provider.PluginID, provider.ID, models, time.Since(startedAt), err)
		if err != nil {
			return nil, providerNetworkFailed("failed to request provider plugin model list", err)
		}
		provider = s.syncPluginProviderProtocols(ctx, provider, models)
	default:
		return nil, providerInvalid("provider connectionMode must be api or provider_plugin", nil)
	}

	provider.Models = models
	provider.UpdatedAt = time.Now().UTC()
	if err := s.storage.SaveProvider(ctx, provider); err != nil {
		return nil, providerStorageFailed("failed to save refreshed model list", err)
	}
	return models, nil
}

func (s *system) recordPluginListModelsExchange(ctx context.Context, pluginID string, providerID string, models []types.ModelInfo, duration time.Duration, callErr error) {
	recorder, ok := s.network.(requestExchangeRecorder)
	if !ok {
		return
	}
	req := types.HTTPRequest{
		Method: http.MethodGet,
		URL:    pluginRecordURL(pluginID, providerID, "/models"),
		Headers: map[string]string{
			"X-Eucli-Provider-Plugin": strings.TrimSpace(pluginID),
			"X-Eucli-Provider-Id":     strings.TrimSpace(providerID),
		},
	}
	resp := types.HTTPResponse{Duration: duration}
	if callErr == nil {
		resp.StatusCode = http.StatusOK
		resp.Headers = map[string][]string{"Content-Type": {"application/json; charset=utf-8"}}
		if body, err := json.Marshal(map[string]any{"models": models}); err == nil {
			resp.Body = body
		}
	}
	recorder.RecordExchange(ctx, req, resp, callErr)
}

func (s *system) syncPluginProviderProtocols(ctx context.Context, provider types.Provider, models []types.ModelInfo) types.Provider {
	if s.plugins == nil || strings.TrimSpace(provider.PluginID) == "" {
		return provider
	}
	pluginView, err := s.plugins.LoadPlugin(ctx, provider.PluginID)
	if err != nil {
		return provider
	}
	if pluginView.DefaultProtocol != "" && !protocolAllowedByPlugin(provider.Protocol, pluginView) {
		provider.Protocol = pluginView.DefaultProtocol
	}
	if len(pluginView.Protocols) == 0 {
		return provider
	}
	modelProtoByID := make(map[string]types.ProviderProtocol, len(models))
	for _, m := range models {
		if m.ID != "" && m.Protocol != "" {
			modelProtoByID[strings.TrimSpace(m.ID)] = m.Protocol
		}
	}
	for i := range provider.RegisteredModels {
		reg := &provider.RegisteredModels[i]
		if reg.Protocol == "" || protocolAllowedByPlugin(reg.Protocol, pluginView) {
			continue
		}
		if refreshedProto, ok := modelProtoByID[strings.TrimSpace(reg.SourceModelID)]; ok {
			reg.Protocol = refreshedProto
		} else if pluginView.DefaultProtocol != "" {
			reg.Protocol = pluginView.DefaultProtocol
		}
	}
	return provider
}
