package modelprovider

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

func float64Ptr(value float64) *float64 {
	return &value
}

func newTestProviderSystem(t *testing.T, network NetworkSystem, storage StorageSystem) System {
	t.Helper()
	system, err := NewSystem(Config{RequestTimeout: time.Second}, network, storage)
	if err != nil {
		t.Fatalf("NewSystem() error = %v", err)
	}
	return system
}

func testOpenAIProvider() types.Provider {
	return types.Provider{
		ID:             "openai-main",
		Name:           "OpenAI",
		ConnectionMode: types.ProviderConnectionModeAPI,
		BaseURL:        "https://api.example.test/v1",
		Key:            "secret",
		Protocol:       types.ProviderProtocolOpenAI,
		Models:         []types.ModelInfo{{ID: "gpt-4.1", Name: "gpt-4.1"}},
		RegisteredModels: []types.ProviderRegisteredModel{{
			ID:            "gpt-4.1",
			SourceModelID: "gpt-4.1",
		}},
	}
}

func testAnthropicProvider() types.Provider {
	return types.Provider{
		ID:             "anthropic-main",
		Name:           "Anthropic",
		ConnectionMode: types.ProviderConnectionModeAPI,
		BaseURL:        "https://api.anthropic.test/v1",
		Key:            "secret",
		Protocol:       types.ProviderProtocolAnthropicLegacy,
		Models:         []types.ModelInfo{{ID: "claude-3-5-sonnet", Name: "claude-3-5-sonnet"}},
		RegisteredModels: []types.ProviderRegisteredModel{{
			ID:            "claude-3-5-sonnet",
			SourceModelID: "claude-3-5-sonnet",
		}},
	}
}

type fakeNetwork struct {
	lastRequest types.HTTPRequest
	response    types.HTTPResponse
	err         error
	// byHost 按请求 URL 的主机名分流响应，命中时优先于 response/err；
	// 用于让不同供应商成员各自返回不同结果。
	byHost map[string]fakeNetworkReply
	// calls 按顺序记录所有出站请求，便于断言打了几次、打到了谁。
	calls []types.HTTPRequest
}

func (f *fakeNetwork) Do(ctx context.Context, req types.HTTPRequest) (types.HTTPResponse, error) {
	reply := f.record(req)
	if reply.err != nil {
		return types.HTTPResponse{}, reply.err
	}
	return reply.response, nil
}

func (f *fakeNetwork) DoStream(ctx context.Context, req types.HTTPRequest, onChunk types.HTTPStreamHandler) (types.HTTPResponse, error) {
	reply := f.record(req)
	if reply.err != nil {
		return types.HTTPResponse{}, reply.err
	}
	chunks := reply.streamChunks
	if len(chunks) == 0 && len(reply.response.Body) > 0 {
		chunks = []string{string(reply.response.Body)}
	}
	for _, chunk := range chunks {
		if onChunk == nil {
			continue
		}
		if err := onChunk(types.HTTPStreamChunk{Data: []byte(chunk)}); err != nil {
			return types.HTTPResponse{}, err
		}
	}
	if reply.streamErr != nil {
		return types.HTTPResponse{}, reply.streamErr
	}
	return reply.response, nil
}

// record 记下这次请求并给出它该拿到的响应。
func (f *fakeNetwork) record(req types.HTTPRequest) fakeNetworkReply {
	f.lastRequest = req
	f.calls = append(f.calls, req)
	if reply, ok := f.byHost[hostOfURL(req.URL)]; ok {
		return reply
	}
	return fakeNetworkReply{response: f.response, err: f.err}
}

// fakeNetworkReply 是某个主机名下的一次响应安排。
type fakeNetworkReply struct {
	response types.HTTPResponse
	err      error
	// streamChunks 是流式请求依次回放的块；为空时回放 response.Body。
	streamChunks []string
	// streamErr 在回放完所有块之后交出的错误，用来模拟"已经吐了内容再断"。
	streamErr error
}

func hostOfURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

type fakeProviderStorage struct {
	providers          map[string]types.Provider
	modelGroups        []types.ModelGroup
	modelRequestConfig types.ModelRequestConfig
}

func newFakeProviderStorage() *fakeProviderStorage {
	return &fakeProviderStorage{providers: map[string]types.Provider{}}
}

func (f *fakeProviderStorage) SaveProvider(ctx context.Context, provider types.Provider) error {
	f.providers[provider.ID] = provider
	return nil
}

func (f *fakeProviderStorage) LoadProvider(ctx context.Context, providerID string) (types.Provider, error) {
	provider, ok := f.providers[providerID]
	if !ok {
		return types.Provider{}, errors.New("provider missing")
	}
	return provider, nil
}

func (f *fakeProviderStorage) ListProviders(ctx context.Context) ([]types.ProviderSummary, error) {
	summaries := make([]types.ProviderSummary, 0, len(f.providers))
	for _, provider := range f.providers {
		provider = normalizeProvider(provider)
		enabledKeyCount := 0
		for _, key := range provider.APIKeys {
			if key.Enabled {
				enabledKeyCount++
			}
		}
		summaries = append(summaries, types.ProviderSummary{ID: provider.ID, Name: provider.Name, Protocol: provider.Protocol, APIKeyCount: len(provider.APIKeys), EnabledAPIKeyCount: enabledKeyCount, RegisteredModelCount: len(provider.RegisteredModels), UpdatedAt: provider.UpdatedAt})
	}
	return summaries, nil
}

func (f *fakeProviderStorage) DeleteProvider(ctx context.Context, providerID string) error {
	delete(f.providers, providerID)
	return nil
}

func (f *fakeProviderStorage) ReorderProviders(ctx context.Context, providerIDs []string) error {
	return nil
}

func (f *fakeProviderStorage) LoadModelRequestConfig(ctx context.Context) (types.ModelRequestConfig, error) {
	return f.modelRequestConfig, nil
}

func (f *fakeProviderStorage) SaveModelRequestConfig(ctx context.Context, config types.ModelRequestConfig) (types.ModelRequestConfig, error) {
	f.modelRequestConfig = config
	return f.modelRequestConfig, nil
}

func (f *fakeProviderStorage) LoadModelGroups(ctx context.Context) ([]types.ModelGroup, error) {
	return f.modelGroups, nil
}

func (f *fakeProviderStorage) SaveModelGroups(ctx context.Context, groups []types.ModelGroup) ([]types.ModelGroup, error) {
	f.modelGroups = groups
	return f.modelGroups, nil
}

func assertCacheRate(t *testing.T, rate *float64, want float64) {
	t.Helper()
	if rate == nil {
		t.Fatalf("cache rate = nil, want %v", want)
	}
	if diff := *rate - want; diff < -1e-9 || diff > 1e-9 {
		t.Fatalf("cache rate = %v, want %v", *rate, want)
	}
}

func assertAppErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var appErr *apperrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("error %v is not AppError", err)
	}
	if appErr.Code != code {
		t.Fatalf("code = %s, want %s", appErr.Code, code)
	}
}

func assertContextTokens(t *testing.T, tokens *int, want int) {
	t.Helper()
	if tokens == nil {
		t.Fatalf("context tokens = nil, want %v", want)
	}
	if *tokens != want {
		t.Fatalf("context tokens = %v, want %v", *tokens, want)
	}
}

func assertContextTotalTokens(t *testing.T, tokens *int, want int) {
	t.Helper()
	if tokens == nil {
		t.Fatalf("context total tokens = nil, want %v", want)
	}
	if *tokens != want {
		t.Fatalf("context total tokens = %v, want %v", *tokens, want)
	}
}
