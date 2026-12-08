# 变更记录

记录关键变更；历史由人和 Agent 共同维护。

## Unreleased

- 修复知识库工具在 ADK v2.1.0 下生成 nullable 根参数 Schema 的兼容问题：将 `LoadKnowledgeBaseTool` 内部 handler 改为值类型参数，使根类型为 `object`；保留公共构造器、query 字段和检索接口。影响知识库工具注入的 Agent 及其模型请求；未调整通用 adapter、模型配置或依赖。新增 [真实模型 Agent 复验示例与执行说明](examples/knowledgebase/schema_repro/README.md)，以及 [Schema、实际本地检索和无效参数回归测试](tool/builtin_tools/load_knowledge_base_tool_test.go)。Go 1.26.5 下定向回归测试、`go vet ./...` 与本地模拟模型的四种 Agent 全链路场景通过；全量 `./tool/agent-verify` 已执行两次，均退出1：默认运行的 VOD missing-credential Mockey 用例失败，在还原原知识库源码后亦复现，关闭测试包编译优化后通过；附加该编译参数的全量重跑中知识库所在测试包通过，但服务停机、A2A cancel/complete 并发及 OTLP 黑盒用例失败。全量验证未通过，详见示例 README 的验证记录。首次真实调用受 VeAuth 401 阻塞；按用户指示用 `volc-sts` 刷新后，对 `deepseek-v4-1-flash-261017` 完成真实流式对照：原代码根 `[null, object]` 被首请求 HTTP 400 拒绝，错误明确要求 object；修复后纯文本及文本＋PNG 场景均完成两次 HTTP 200、一次知识库工具调用和结果回传，最终回答每月25日。随后对 `glm-5-4-261123`、`doubao-seed-2-1-pro-260915` 各执行真实流式纯文本知识库调用，均接受 object 根 Schema、完成两次 HTTP 200、一次工具调用及结果回传，并回答每月25日。PNG 为 DS4.1 的白色测试图片，未验证复杂视觉理解；其他两模型的图片输入及非流式真实端点尚未验证。未发布。修复依据见 [工具实现](tool/builtin_tools/load_knowledge_base_tool.go) 和示例说明，无新增公共 API 或工程对象 ID。
