# 变更记录

记录关键变更；历史由人和 Agent 共同维护。

## Unreleased

- 修复知识库工具参数 Schema 的模型兼容问题：将 `LoadKnowledgeBaseTool`
  内部 handler 入参从 `*QueryKnowledgeReq` 改为值类型，根 Schema 为 `object`，
  保留工具名、必填 query、检索接口和返回结果；未修改通用 adapter 或新增依赖。
  ADK v2.1 与当前 v2.3 的原指针参数均生成 `[null, object]`；原 Schema 被真实
  DS4.1 首请求400拒绝，修复后可完成工具调用、知识库检索和最终回答。
  新增 [真实 Agent 示例及验证记录](examples/knowledgebase/schema_repro/README.md) 和
  [Schema、检索及参数校验回归](tool/builtin_tools/load_knowledge_base_tool_test.go)。
  同步官方 main 的 Go 1.26.6 / ADK v2.3 后，依赖一致性、readonly 构建、
  定向回归、全量 shuffled race / coverage 测试和 `go vet ./...` 均通过；
  Mockey 使用 `-gcflags='all=-N -l'`。golangci-lint v2.15.0 的变更检查为0告警，
  其全量默认检查仍有官方其他路径的35条既有告警，未宣称全量 lint 通过。
  真实 `deepseek-v4-1-flash-261017` 的纯文本及文本＋PNG、
  `glm-5-4-261123` 和 `doubao-seed-2-1-pro-260915` 的纯文本流式调用均完成
  两次 HTTP 200、一次工具调用和结果回传，最终回答每月25日。
  原 Go 1.26.5 基线的完整测试失败保留在示例记录中；当前复验范围独立记录。
  PNG 为白色测试图片，复杂视觉理解、其他两模型的图片输入及真实非流式尚未验证。
  不新增公共 API 或数据迁移；修复依据为上述实现和测试入口，未发布部署。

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
