# VeADK Go 可观测性包

标准 OpenTelemetry Collector 导出（HTTP protobuf/gRPC）、OTEL 配置及有界关闭见 [OTLP 使用说明](OTLP.md)。

本包为 VeADK Go SDK 提供全面的可观测性功能插件，与 [VeADK Python SDK](https://volcengine.github.io/veadk-python/observation/span-attributes/) 和 [OpenTelemetry GenAI 语义约定](https://opentelemetry.io/docs/specs/semconv/gen-ai/) 对齐。

## 功能特性

- **对齐 Python ADK**：实现了与 Python ADK 相同的 Span 属性、事件结构和命名约定
- **多平台支持**：支持同时将 Trace 导出到APMPlus、以及本地文件或标准输出
- **自动属性丰富**：自动从 Context、配置或环境变量中捕获并传播 `SessionID`、`UserID`、`AppName`、`InvocationID`
- **Span 层级支持**：正确跟踪 Invocation → Agent → LLM/Tool 执行的层级关系
- **指标支持**：自动记录 Token 使用量、操作延迟和首 Token 延迟等指标

## Span 属性规范

VeADK Go 实现了以下 Span 属性类别，详见 [Python ADK Span 属性文档](https://volcengine.github.io/veadk-python/observation/span-attributes/)：

### 通用属性 (所有 Span)
- `gen_ai.system` - 模型提供商 (例如 "openai", "ark")
- `gen_ai.system.version` - VeADK 版本
- `gen_ai.agent.name` - Agent 名称
- `gen_ai.app.name` / `app_name` / `app.name` - 应用名称
- `gen_ai.user.id` / `user.id` - 用户 ID
- `gen_ai.session.id` / `session.id` - 会话 ID
- `gen_ai.invocation.id` / `invocation.id` - 调用 ID
- `cozeloop.report.source` - 固定值 "veadk"
- `cozeloop.call_type` - CozeLoop 调用类型
- `openinference.instrumentation.veadk` - 插桩版本

### LLM Span 属性
- `gen_ai.span.kind` - "llm"
- `gen_ai.operation.name` - "chat"
- `gen_ai.request.model` - 模型名称
- `gen_ai.request.type` - 请求类型
- `gen_ai.request.max_tokens` - 最大输出 Token 数
- `gen_ai.request.temperature` - 采样温度
- `gen_ai.request.top_p` - Top-p 参数
- `gen_ai.usage.input_tokens` - 输入 Token 数
- `gen_ai.usage.output_tokens` - 输出 Token 数
- `gen_ai.usage.total_tokens` - 总 Token 数
- `gen_ai.usage.cache_read_input_tokens` - 缓存命中 Input Token 数（Python 字段名）
- `gen_ai.prompt` - 输入消息
- `gen_ai.completion` - 输出消息
- `gen_ai.messages` - 完整消息事件
- `gen_ai.choice` - 模型选择

### Tool Span 属性
- `gen_ai.span.kind` - "tool"
- `gen_ai.operation.name` - "execute_tool"
- `gen_ai.tool.name` - 工具名称
- `gen_ai.tool.input` / `cozeloop.input` / `gen_ai.input` - 工具输入
- `gen_ai.tool.output` / `cozeloop.output` / `gen_ai.output` - 工具输出

`execute_tool` 优先使用非空的 `ContextKeyModelProvider`。未设置或值为空时，
工具继承直接父级 SDK Span 的 `gen_ai.system`，即使父级已经结束。
两者都没有提供值时，工具使用 `<unknown_model_provider>`。
`gen_ai.client.operation.duration` 和 `apmplus_span_latency` 都按工具 Span 上的提供方分组。

### Workflow Span 属性
- `gen_ai.span.kind` - "workflow"
- `gen_ai.operation.name` - "invocation"

## 知识库检索

| 观测范围 | Span | 耗时直方图（秒） |
| --- | --- | --- |
| 一次完整检索，包含客户端耗时 | `retrieval`（INTERNAL） | `gen_ai.retrieval.duration` |
| 一次 Viking 搜索请求 | `knowledge_search_knowledge`（CLIENT） | `knowledge.client.operation.duration` |

使用 `kb.Search(ctx, query, opts...)` 将检索挂到调用方的 Span 下。
`LoadKnowledgeBaseTool` 已使用该入口。本地、Redis、OpenSearch 和 Viking
后端的具体类型也提供 `SearchWithContext`。本地检索会在扫描前、评分期间和排序前后检查取消状态。
Redis 的网络读写遵循调用方的截止时间，并丢弃迟到的结果。如果只取消而未设置截止时间，可能仍需等待网络读写结束。
使用 `context.WithTimeout` 等方式派生上下文时，可从上下文中的值或当前父 Span 继承调用方标识。

Viking 客户端 Span 启动时会逐字段检查直接父级 VeADK `retrieval` Span 上的调用方标识。
与检索启动时相比，可见值有变化的字段优先采用新值，包括 `anon` 等匿名值。
请同时更新同一字段的所有别名（例如 `gen_ai.user.id` 和 `user.id`）。
字段未变化或父 Span 被采样器丢弃时，客户端沿用检索启动时的已知值，
缺失字段从调用方的 ADK 上下文或上下文键中补齐。

请在启动客户端或结束检索前完成改写。可以在 VeADK 处理器之后注册同步 `OnStart`
处理器来改写身份。VeADK 会协调子调用启动与检索或 Viking 客户端 Span 的收尾，
包括把同一个尚未结束的 Span 挂到其他上下文的情况。将仍在记录的检索 Span 挂到新上下文时，
已清空的身份字段仍保留空字符串，缺失的字段可以回退到调用方身份。
请传递原方法返回的上下文，以便在检索结束后保留 Viking 调用方信息和最终身份快照。
仅将已结束的 Span 挂到新上下文无法恢复该快照。外部代码若并发访问
尚未结束的 Span 属性，需要自行同步。

如果 SDK 截断后新旧值显示相同，客户端无法仅凭 Span 属性识别这次改写。
后续改写也不会追溯更新已启动的客户端 Span。为保护调用方身份，请在导出时统一脱敏
`retrieval` 和 `knowledge_search_knowledge` 两层 Span 上的全部身份字段及其别名。

`kb.Backend.Search(query, opts...)` 已标记为弃用，仍可调用。内置后端仍会记录检索遥测，
Viking 请求也会记录客户端遥测。旧方法会另起一条链路，无法继承调用方的取消信号。
自定义后端仍需实现原有的 `Search` 方法。通过 `kb.Search` 调用时会记录一次 `custom` 检索。
如果包装器又调用内置后端不带上下文的 `Search`，内层会另起一条链路，并按内置后端再记一次耗时。
只需要一次观测时，请直接把内置后端传给 `NewKnowledgeBase`。保留包装器时，可按
`veadk.knowledge.backend` 筛选后统计。

成功时记录 `veadk.retrieval.result_count`，包括零命中。失败时记录 `error.type`，省略命中数和预览。
Viking 保持 `Metadata` 的 `[]map[string]any` 类型，根据 `point_id` 和原始分数补入缺失的 `id` 和
`score`，包括零分。已有的同名键和 Viking `field_name` 条目优先。如果原列表全部由
`field_name` 和 `field_value` 键值对组成，补充字段也沿用该格式。无效的文档 ID 不会补入。

Viking 客户端的 `SearchKnowledgeWithContext` 遇到 JSON `null`、尾随垃圾或第二个根值等异常响应时会返回错误，允许尾随空白。
读取数据前仍需检查业务码。原有 `SearchKnowledge` 的返回行为保持不变。
对原始命中过滤或排序后，`Score(i)` 返回当前位置命中的原始分数，包括显式零分。
分数缺失时返回 `(0, false)`。

下文的 Span 正文开关控制两层预览，默认关闭。开启后，`gen_ai.retrieval.query.text` 最多保留 1,024 个字符，
`gen_ai.retrieval.documents` 为 JSON 字符串，最多包含 20 条命中，正文合计最多 1,024 个字符。
预览会省略超过 256 个字符的标识符和超过 256 字节的 `json.Number` 分数，返回的元数据不受影响。
`veadk.knowledge.viking.request` 和 `veadk.knowledge.viking.response`
记录有长度限制的 JSON 摘要。

### 保护 Viking 集合名

请使用不含敏感信息的集合名。关闭预览后，客户端 Span 和直方图仍包含集合名（`gen_ai.knowledge.collection`）。
仅配置 `ResourceID` 时，集合名使用 `<unknown_collection>`，不会导出原始资源 ID。

如需隐藏集合名，请在导出前完成以下三步。

1. 在所有匹配 `knowledge.client.operation.duration` 的指标视图（View）中过滤掉 `gen_ai.knowledge.collection`。
   VeADK 初始化指标时可能替换全局 `MeterProvider`，请确保这些视图配置在初始化后检索实际使用的提供方上。
2. 为每个相关的 `MeterProvider` 禁用 exemplar。创建前设置 `OTEL_METRICS_EXEMPLAR_FILTER=always_off`，
   或在创建时传入 `sdkmetric.WithExemplarFilter(exemplar.AlwaysOffFilter)`。
   Go SDK 默认可能在已采样 Span 对应的 exemplar 的 `FilteredAttributes` 中保留 View 过滤掉的属性。
   使用 `always_on` 时，即使 Span 未被采样也可能保留。
3. 单独移除或脱敏 `knowledge_search_knowledge` Span 上的集合名属性。指标设置不会影响 Span 属性。

## 配置

### YAML 配置

在你的 `config.yaml` 中添加 `observability` 部分：

```yaml
observability:
  opentelemetry:
    apmplus:
      endpoint: "https://apmplus-cn-beijing.volces.com:4318"
      api_key: "YOUR_APMPLUS_API_KEY"
      service_name: "YOUR_SERVICE_NAME"
```

### 环境变量

所有设置均可通过环境变量覆盖：

- `OBSERVABILITY_OPENTELEMETRY_COZELOOP_API_KEY`
- `OBSERVABILITY_OPENTELEMETRY_APMPLUS_API_KEY`
- `VEADK_MODEL_PROVIDER` - 设置模型提供商

LLM 消息正文需要显式开启。使用 ADK v2.3 时，在进程启动前设置：

```bash
export OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT=SPAN_ONLY
```

导出器保留 `gen_ai.input.messages` / `gen_ai.output.messages`。
`SPAN_AND_EVENT` 还会在 ADK 日志记录中采集正文；`true` 或 `EVENT_ONLY` 仅采集日志正文，
不写入 span。未设置时 ADK 不采集 LLM 正文。
ADK 会省略 JSON 编码超过 60 KiB 的正文属性。

统一正文开关为 `observability.opentelemetry.trace_content`，对应环境变量
`OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT`。显式 false 在 ADK 首次调用前
关闭各层 span 正文及 ADK 消息日志；true 未指定标准 capture mode 时采用
SPAN_ONLY，已指定时保留其 span/log 目的地语义。Go 默认仍为 opt-in，配置在
启动时生效，不支持运行时切换 ADK 缓存的模式。Invocation、Agent、LLM、工具
及工具已有别名均遵守该策略；模型、身份、用量和函数声明元数据继续保留。

为兼容 Python/Java 的消费协议，LLM 消息还会生成索引属性
`gen_ai.prompt.N.*` / `gen_ai.completion.N.*`，以及按角色拆分的
system/user/assistant/tool 事件。兼容字段中的输出角色为 `model`，原始 ADK
消息仍保留 `assistant`。Choice 事件使用 `message.role`、`message.content` 或
`message.parts.*`，工具调用使用 `tool_calls.0.function.arguments`。LLM 和 Agent span 不额外生成 `input.value` / `output.value` 别名。

Invocation 和 Agent span 的 `gen_ai.input` 使用 SDK Content JSON 对象。
纯文本/思考输出的 `gen_ai.output` 按 veadk-python 使用 `messages` 数组，parts
包含 `type` 与 `content`；工具和多模态输出回退到 SDK Content 对象。
Agent 输出按 invocation、branch
和 agent 隔离，避免并行子 Agent 的最终内容相互覆盖。

SDK Content 回退使用 Python snake_case，仅转换 SDK 字段，不改写工具参数和
结果中的业务 key；二进制 SDK 数据采用 Python 的 `<not serializable>` 占位值。
provider 从当前 Agent 配置传入，各子 Agent 分别记录，只有入口 Agent 更新
Invocation provider；无来源时使用 unknown，不使用全局默认猜测真实 provider。

模型观测位于 `observability.WrapModel`，Ark/OpenAI 适配器及 VeADK Agent 构造
均不依赖观测包。配置 exporter 或注册 NewPlugin 不会自动替换模型或安装身份回调。
启用观测的调用方先创建原模型，在构造 Agent 前显式包装 Config.Model，并通过
现有 BeforeAgentCallbacks 接入 AgentTelemetryCallback；OTLP 示例展示了完整接入。

ModelTracingConfigured() 仅检查 trace exporter 配置，不初始化 exporter。调用方可用它
在无 exporter、OTEL_TRACES_EXPORTER=none、OTEL_SDK_DISABLED=true 时跳过接入。
通过插件特有选项或外部 TracerProvider 启用观测时可显式接入，不依赖自动判断。
包装器在当前 Span 不记录时直接透传，不序列化正文，也不创建新的模型 Span。
包装保留底层模型已有的 ADK v2.3 可选 Client()/GetGoogleLLMVariant() 能力，
支持 Gemini Live 和 Vertex 后端识别；不会给原模型添加其没有的能力。

通过 ModelTelemetryConfig 传入 Provider、ServerAddress；ADK LLM 接口不暴露这些信息。
RequestModel 用于指定忽略 LLMRequest.Model 的适配器实际发送的固定模型；支持请求
覆盖的自定义模型可留空。身份回调传入相同 provider，记录 Agent 及入口 Invocation。
无法获取的元数据使用 unknown，不猜测私有配置。

包装器在 ADK 结束已有模型 Span 前写入请求/响应模型、请求类型（chat）、
流式标志、采样参数和用量。身份回调记录各 Agent provider，仅入口 Agent 更新
Invocation 身份。两种模型字段均描述实际请求模型；内置 Ark/OpenAI 保留原有的
固定配置模型行为，观测不改写实际请求或模型响应元数据。
用量与 Python 对齐：Input 使用 `PromptTokenCount`，Output 使用
`CandidatesTokenCount`，Total 使用 `TotalTokenCount`，缓存命中使用
`CachedContentTokenCount`。导出器转换 ADK 的缓存字段名，并从 ADK Output
中扣除单独上报的 reasoning token；缺少显式 Total 时，仅在原始 Input 和
Output 都已知的情况下计算。未知 usage 不补零，明确返回的零值会保留。
缓存命中不作为缓存创建用量。这些字段不依赖正文采集开关。
OTLP 示例的 provider 为 `fixture`，用量为模拟值（Input 20、Output 8、Total 28、
缓存命中 5），不会请求外部模型。

包装器根据传入配置补充完整模型 API base 的 `server.address`，以及最终请求中的
`gen_ai.request.functions.N.name/description/parameters`，支持 Schema 和
ParametersJsonSchema。实际 finish reason 保留，缺失 finish/stop reason 使用
Python 占位值；包装器保留 LLM 返回的 Total=0，Invocation 的已知零用量也会保留。
内置适配器保留原行为：原始 Total=0 且 Input/Output 非零时先推导为两者之和，
观测层无法恢复该原始零值。
max_tokens=0 因 Go 适配器不实际发送而省略，temperature/top_p 的显式 0 保留。
原始请求/响应在 ADK 结束模型 span 前生成消息投影，保留图片 display_name、
响应 part 索引及每次流式响应的 choice，请求事件每次模型调用只记录一次。
系统正文与工具结果文本使用可还原 JSON，保留与 Python 对象 repr 的表示差异；
SDK 未设置标量与零值的表达差异不通过修改公开 SDK 类型解决。

只要配置了至少一个 trace exporter，就会自动启用 trace 导出。

## 使用方法


### 可观测性插件

要启用自动 Trace 捕获（包括根 `invocation` Span），请注册可观测性插件：

```go
import (
    "github.com/volcengine/veadk-go/v2/observability"
    "google.golang.org/adk/v2/cmd/launcher/full"
    "google.golang.org/adk/v2/runner"
    "google.golang.org/adk/v2/plugin"
)

func main() {
    ctx := context.Background()

    config := &launcher.Config{
        AgentLoader:    agent.NewSingleLoader(a),
        PluginConfig: runner.PluginConfig{
            Plugins: []*plugin.Plugin{observability.NewPlugin()},
        },
    }
    
    l := full.NewLauncher()
    if err := l.Execute(ctx, config, os.Args[1:]); err != nil {
        log.Fatal(err)
    }
}
```

### LLM 异常统计与插件顺序

`gen_ai.chat_completions.exceptions` 按进入 ADK 的模型调用返回错误计数，
包括流式输出部分内容后报错，以及报错后兜底使 Run 成功的情况。它统计异常次数，
不是 Agent Run 失败次数或失败率，不单独统计 provider SDK 内部重试。
`WithEnableMetrics(false)` 仍关闭计数；指标名与现有标签保持不变。

VeADK app 默认把观测插件放在业务插件之前，并保留业务插件之间的相对顺序。
手动配置 Runner 或 launcher 插件列表时，必须把 `observability.NewPlugin()`
放在会从 `OnModelErrorCallback` 返回兜底响应或错误的插件之前，否则 ADK 会提前
结束回调链，后面的观测插件仍会漏计。观测回调只记录原始错误并返回 `nil, nil`，
原始错误传播和兜底行为由 ADK 保持。

部署修复前，可按 `call_llm` Span 的 `status=ERROR` 统计已采集的失败，
应按 Span 而不是 Trace 计数；开启采样时无法得到完整总数。AgentKit Run 错误指标
不是逐次 LLM 调用口径。升级后异常曲线上升可能来自漏报补齐。本次验证依赖
ADK Go v2.3.0，V1 回补仍需单独验证。

端到端回归经过 SDK app 插件装配、真实 ADK Runner、可控模型和内存指标读取器：

```sh
go test ./observability ./apps -run 'TestLLMExceptionMetricsRunner|TestAppendObservabilityOrder' -v
```

可选的真实 Ark 验证使用已有 Role 凭证，执行：
`VEADK_LIVE_ARK=1 go test ./observability -run TestLLMExceptionMetricsLiveArk -v`。
可通过 `VEADK_LIVE_ARK_MODEL` 指定模型，默认使用 SDK 的 Agent 模型。
测试各调用一次成功模型和不存在的模型，使用有界超时，不输出凭证或 provider 错误正文。
