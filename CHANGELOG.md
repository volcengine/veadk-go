# 变更记录

记录关键变更；历史由人和 Agent 共同维护。

## Unreleased

- 修复 LLM 异常指标漏报：在 `OnModelErrorCallback` 复用原计数器，移除
  `AfterModelCallback` 的异常计数；默认把观测插件放在业务插件之前，保留业务顺序、
  自定义观测选项和 Metrics 开关。影响 `observability/`、`apps/`，不新增接口、
  依赖或标签，原始错误与兜底响应保持不变。真实 Runner 的七个端到端场景、
  插件顺序检查、真实 Ark 成功/错误调用、格式检查、
  `go mod tidy -diff`、readonly 构建、`go vet ./...` 和全量 shuffled race 测试
  已通过。本次变更 lint 为 0 告警；全量 lint 仍有官方基线既有的 39 条告警。V1 未回补，未发布部署。
  CI 跟进：将观测模块四个测试文件中十处 TracerProvider 清理改为 `t.Cleanup` 并检查 `Shutdown` 返回值，使用未取消的清理上下文，
  修复 PR #117 的 errcheck 失败；相关包与全量 race 测试、依赖检查、
  构建和变更 lint 已通过；按 CI 实际使用的 golangci-lint v1.64.8 执行全量 lint
  已通过。
  依据和实际验证见 [LLM exception metrics regression](observability/LLM_EXCEPTION_METRICS.md)、
  [Runner 测试](observability/llm_exceptions_test.go) 和
  [插件顺序测试](apps/observability_order_test.go)。
