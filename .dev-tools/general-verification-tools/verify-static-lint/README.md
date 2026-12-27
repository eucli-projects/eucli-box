> 归属：[长期验证工具区](../README.md)

# verify-static-lint：统一静态检查原子

递归发现仓库内全部 Go 模块（主仓与 `.dev-tools`），按各模块自带的版本化 `.golangci.yml`（仓库根 `.golangci.yml` 与 `.dev-tools/.golangci.yml`）依次执行 `gofmt`、`go build`、`go vet`、`golangci-lint config verify` 与 `golangci-lint run`，任一步失败立即中止。

## 运行方式

```bash
# 在仓库根目录运行（Windows / Linux 通用）
go -C .dev-tools run ./general-verification-tools/verify-static-lint -root ..

# 或使用平台脚本入口
.dev-tools\general-verification-tools\verify-static-lint\verify-static-lint.cmd
./.dev-tools/general-verification-tools/verify-static-lint/verify-static-lint.sh
```

## 参数与可执行文件定位

- `-root <dir>` / `--root <dir>`：仓库根目录，默认 `.`；
- `-golangci-lint-bin <path>` / `--golangci-lint-bin <path>`：显式指定 `golangci-lint` 路径；缺省按「CLI 参数 > 环境变量 `GOLANGCI_LINT_BIN` > `PATH`」顺序查找。

## 检查步骤（逐模块）

1. 校验该模块目录存在版本化 `.golangci.yml`（禁止静默回退）；
2. `gofmt -l` 校验全部 Go 源码格式；
3. `go build ./...` 与 `go vet ./...` 校验编译与基础缺陷；
4. `golangci-lint config verify --config <mod>/.golangci.yml` 校验配置合法性；
5. `golangci-lint run --allow-serial-runners --config <mod>/.golangci.yml --max-issues-per-linter=0 --max-same-issues=0 ./...` 执行全量静态检查。

全部通过退出码为 `0`，任一步失败为 `1`。

<!-- edm-dep: .dev-tools/general-verification-tools/verify-static-lint/main.go @ ec088d9fd4de -->
