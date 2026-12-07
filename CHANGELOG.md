# 变更记录

记录关键变更；历史由人和 Agent 共同维护。

## Unreleased

- 更新 [PR #114](https://github.com/volcengine/veadk-go/pull/114) 到当前 `main`，
  解决 Ark 流式响应 ID 与 TPOT 统计的冲突；响应 ID 仍记录到原模型 span，
  流式耗时仍记录到请求子 span，保留响应、重试和关闭语义。
  影响 `model/`、观测集成测试和 Responses 测试的传递依赖；沿用主分支
  Go 1.26.6 / ADK v2.3，不新增公共接口。将观测适配器集成测试移到外部测试包，
  消除循环依赖；Ark 请求显式传递 provider，避免并发读取父 span 属性的竞争。
  依赖一致性、readonly 构建、全量 shuffled race / coverage 测试、
  `go vet ./...` 和全量 golangci-lint v1.64.8 均通过；Mockey 测试使用
  `-gcflags='all=-N -l'`。组合回归见
  [响应 ID 测试](model/response_id_test.go)、
  [并发流式测试](model/streaming_tpot_test.go) 和
  [适配器观测测试](observability/model_adapter_test.go)。
  原需求关联 Python PR #1230；Gemini 原始 ID 传播和真实 Ark 服务关联验证
  仍不在本次冲突修复范围，未发布部署。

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
