package main

import (
	"context"
	"fmt"
	"net"
	"strconv"

	mockengine "devtools/eucli-mock-llm/engine"
	"devtools/eucli-mock-llm/scenarios"
	mockserver "devtools/eucli-mock-llm/server"
	"eucli-box/pkg/types"
	datastorage "eucli-box/src/data-storage-system"
)

// startEmbeddedMockLLM 在隔离回环地址上拉起内置双协议仿真模型上游（含全部内置模型与 18 套剧本）。
func startEmbeddedMockLLM(port int) (*mockserver.RunningServer, error) {
	eng, err := mockengine.New(scenarios.DefaultModels(), scenarios.Builtin())
	if err != nil {
		return nil, fmt.Errorf("初始化内置仿真模型引擎失败：%w", err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	running, err := mockserver.Start(addr, mockserver.Config{Engine: eng})
	if err != nil {
		return nil, fmt.Errorf("启动内置仿真模型上游失败：%w", err)
	}
	return running, nil
}

// rewireAPIProvidersToMockLLM 通过真实存储层把隔离数据目录内的全部 API 供应商改写指向内置仿真上游，
// 使所有预置角色开箱即可发消息并获得真实回复；插件模式（provider_plugin）供应商保持原样不动。
func rewireAPIProvidersToMockLLM(
	ctx context.Context,
	dataDir string,
	openAIBaseURL string,
	anthropicBaseURL string,
) (int, error) {
	storage, err := datastorage.NewSystem(datastorage.Config{RootDir: dataDir})
	if err != nil {
		return 0, fmt.Errorf("打开预览数据目录存储失败：%w", err)
	}
	summaries, err := storage.ListProviders(ctx)
	if err != nil {
		return 0, fmt.Errorf("读取预览供应商列表失败：%w", err)
	}
	rewired := 0
	for _, summary := range summaries {
		provider, err := storage.LoadProvider(ctx, summary.ID)
		if err != nil {
			return 0, fmt.Errorf("读取供应商 %s 失败：%w", summary.ID, err)
		}
		if provider.ConnectionMode != "" && provider.ConnectionMode != types.ProviderConnectionModeAPI {
			continue
		}
		targetURL := mockBaseURLForProtocol(provider.Protocol, openAIBaseURL, anthropicBaseURL)
		if provider.BaseURL == targetURL {
			rewired++
			continue
		}
		provider.BaseURL = targetURL
		if err := storage.SaveProvider(ctx, provider); err != nil {
			return 0, fmt.Errorf("改写供应商 %s 仿真上游地址失败：%w", provider.ID, err)
		}
		rewired++
	}
	return rewired, nil
}

func mockBaseURLForProtocol(
	protocol types.ProviderProtocol,
	openAIBaseURL string,
	anthropicBaseURL string,
) string {
	switch protocol {
	case types.ProviderProtocolAnthropicLatest, types.ProviderProtocolAnthropicLegacy:
		return anthropicBaseURL
	default:
		return openAIBaseURL
	}
}
