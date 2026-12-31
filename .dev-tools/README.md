> 归属：[仓库总入口](../README.md)

# .dev-tools：开发工具区

所有长期开发工具的统一位置（独立 Go 模块 `devtools`，由仓库根 `go.work` 纳入，配套独立 `.dev-tools/.golangci.yml`），与产品源码分离：

- 一个工具一个文件夹，各自自带独立 `README.md`；运行产物（本体、临时目录、缓存）一律落位于工具运行区，不进入 Git。
- `adapter.toml`（契约 4）：供 `eucli-cf` 在开分支时按 `launch/launch.example.json` 渲染生成本分支专用的 `launch/launch.local.json`。
- `cmd/run-actions`：跨平台纯 Go 动作执行器，直接读取仓库根 `eucli-run.json` 顺序运行任意原子或组合动作（`go -C .dev-tools run ./cmd/run-actions --root .. --list` / `verify-static` / `verify-fast`）。
- 与主仓共享的导出 API 为单一事实源，改动 `pkg/*` 时须双模块验证（见 [docs/development.md](../docs/development.md)）。

## 最常用本地联调三连（造数 + 假供应商开箱可聊）

```powershell
# 1. 一键起「预置造数 + 内置双协议假供应商」预览盒子（角色开箱即可发消息得回复）
go -C .dev-tools run ./dev-preview -root .. --with-mock-llm

# 2. 单独启动双协议假供应商（OpenAI /openai/v1 + Anthropic /anthropic/v1，发消息带 @mock:reasoning 等触发词）
go -C .dev-tools run ./eucli-mock-llm serve
go -C .dev-tools run ./eucli-mock-llm list

# 3. 单独灌入测试数据（可用预设：studio-showcase / dev-rich / minimal / stress / provider-plugins-ready）
go -C .dev-tools run ./eucli-testdata generate --out "$env:TEMP\eucli-box-demo" --preset studio-showcase --json
```

## 已入住工具导航

| 工具 / 专区 | 干嘛的 | 什么时候必读 |
| --- | --- | --- |
| [dev-box](dev-box/README.md) | 本地开发盒子：编译并启动当前源码业务端，输出连接信息 | 本地联调或手工测试业务端时 |
| [dev-preview](dev-preview/README.md) | 独立隔离预览启动器：自动编译、按预设灌入测试数据并输出就绪 JSON，退出自动回收 | 需要一键拉起零污染预览实例或供视窗联调时 |
| [eucli-testdata](eucli-testdata/README.md) | eucli-box 测试数据生成器：必备基底、主题原子与自由叠层封装 | 需要为真机验证或本地联调铺设受控测试数据时 |
| [eucli-mock-llm](eucli-mock-llm/README.md) | 剧本化双协议（OpenAI 兼容 + Anthropic Messages）仿真模型上游 | 需要可控的模型回复、流式节奏、推理/工具调用与故障演练时 |
| [eucli-version](eucli-version/README.md) | 检查与调整发布物三段式版本号及文档一致性 | 发版前核对或推进版本号时 |
| [pack-box](pack-box/README.md) | 业务端本体（`eucli-box`）轻量化原始打包工具（`go -C .dev-tools run ./pack-box -root ..`） | 制作 `eucli-box` 原始发布 ZIP 或排查打包产物时 |
| [cmd/run-actions](cmd/run-actions/README.md) | 跨平台读取 `eucli-run.json` 顺序编排薄封装动作 | 本地或云端 CI 触发组合验证入口时 |
| [cmd/ci-route](cmd/ci-route/README.md) | 重型验证默认云端 CI 路由器（核验分支已推送后自动接管/触发云端 CI，离线可用 `*-local`） | 理解 `verify-all` / `verify-instances` 默认走云端 CI 的逻辑时 |
| [cmd/verify-ssot](cmd/verify-ssot/README.md) | 单一事实源通用基线与跨边界一致性定制引导原子 | 校验多清单版本一致与跨边界一致性时 |
| [cmd/verify-lint-baseline](cmd/verify-lint-baseline/README.md) | 递归多栈（Rust/TS/Python）严格 Lint 配置基线（`LINT-09/10/11`）原子 | 核对多栈严格 Lint 配置与多子包扩展覆盖时 |
| [cmd/verify-timeout-baseline](cmd/verify-timeout-baseline/README.md) | 全仓 Go 与 JS/TS 一刀切硬编码超时基线（`AP-01`）原子 | 拦截裸写硬编码超时字面量与活性管理核查时 |
| [cmd/verify-test-system](cmd/verify-test-system/README.md) | 测试与治理体系合规元自检原子（含 `CI-01`/`CI-02`、`SIZE-01` 与 `TPL-01`） | 校验仓库测试体系自身是否遵守全部硬规范时 |
| [cmd/verify-repro-build](cmd/verify-repro-build/README.md) | 双目录独立缓存逐字节 SHA-256 可复现构建验收原子 | 校验 `eucli-box` 可复现构建与零污染时 |
| [cmd/verify-benchmark](cmd/verify-benchmark/README.md) | 预热多轮中位数/P95 与基线回归性能验收原子 | 验证耗时上限或防止性能静默退化时 |
| [common](common/README.md) | 工具族私有共享模块、隔离运行底座与跨平台支撑库 | 修改多工具共用的辅助代码或隔离底座时 |
| [general-verification-tools](general-verification-tools/README.md) | 长期业务端到端自动化验证工具专区 | 运行端到端专项验证或新增长期验证工具时 |

## 待补全专项验证占位入口

| 占位入口 | 对应场景 |
| --- | --- |
| [cmd/verify-subprocess-safety](cmd/verify-subprocess-safety/README.md) | 子进程限流与进程树安全终止 |
| [cmd/verify-security-policy](cmd/verify-security-policy/README.md) | 安全策略判定验证 |
| [cmd/verify-build-cache](cmd/verify-build-cache/README.md) | 云端构建缓存配置与同仓互通 |
| [cmd/verify-path-centralization](cmd/verify-path-centralization/README.md) | 路径与文件名函数化归口（去硬拼接） |

<!-- edm-dep: .dev-tools/adapter.toml @ 4dbd26ba4783 -->
<!-- edm-dep: .dev-tools/go.mod @ 57cb2bbfe526 -->
