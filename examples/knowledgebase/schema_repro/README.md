# 用真实 Agent 验证知识库工具 Schema

这个示例创建一个 VeADK `expense_assistant` Agent，自动挂载 `expense_knowledge` 工具，调用真实 Ark 模型。知识库使用 VeADK 本地后端，不需要配置云端索引或 embedding 服务。

测试知识为“员工报销申请截止日期为每月25日”。用户问“员工报销申请截止日期是哪天？”，Agent 必须先检索知识库，再根据返回内容回答。

## 运行

当前官方主分支要求 Go 1.26.6。请在仓库根目录运行：

```bash
GOTOOLCHAIN=go1.26.6 go run ./examples/knowledgebase/schema_repro -schema-only
```

这条命令只构造真实 Agent 并输出它自动挂载的工具 Schema，不调用模型。修复后应看到根 `"type":"object"`，`query` 仍是必填字符串。

真实模型调用复用 VeADK 的现有 `config.yaml` / 环境变量鉴权配置；没有 API key 时沿用 SDK 的 VeAuth 提供器。请在本机配置 `MODEL_AGENT_API_KEY`，不要将密钥写进示例、命令行参数或聊天记录。本次实际验证的 DS4.1 模型 ID 为 `deepseek-v4-1-flash-261017`：

```bash
GOTOOLCHAIN=go1.26.6 go run ./examples/knowledgebase/schema_repro -model deepseek-v4-1-flash-261017
```

也可以通过 `MODEL_AGENT_NAME` 或 `config.yaml` 指定模型后，省略 `-model`。示例会输出最终采用的模型 ID；仓库默认模型 `deepseek-v4-flash-ga-260731` 不能当作已验证 DS4.1 的证据。

非流式调用和图片输入：

```bash
GOTOOLCHAIN=go1.26.6 go run ./examples/knowledgebase/schema_repro -model deepseek-v4-1-flash-261017 -stream=false
GOTOOLCHAIN=go1.26.6 go run ./examples/knowledgebase/schema_repro -model deepseek-v4-1-flash-261017 -image /path/to/receipt.png
```

图片用例仍询问测试知识库的制度，不检验真实票据内容识别质量。最多发送4次模型请求，Agent 运行超时为60秒；示例不启动模拟模型服务器。

## 怎么看问题

输出按一次用户请求串起如下信息：

1. Agent 名称、实际模型 ID 和工具 Schema。
2. 发给模型的工具参数根类型，以及模型返回的 HTTP 状态。
3. 模型发起的工具调用、知识库返回结果。
4. 最终答案，以及模型请求/工具调用/工具结果次数。

原代码的 `LoadKnowledgeBaseTool` handler 使用 `*QueryKnowledgeReq`，ADK v2.1.0 推导出根 `type: ["null","object"]`。Ark adapter 保留这个 Schema。要求工具参数根类型为 `object` 的服务端会在接收工具声明时拒绝请求，尚未进入知识库检索。

修复将内部 handler 参数改成 `QueryKnowledgeReq` 值类型，ADK 推导为根 `type: "object"`。公共构造器、query 字段、工具名、后端检索接口和 adapter 未改变。

真实调用成功时应看到工具调用、知识库结果和最终答案；退出0要求实际产生工具调用、工具结果与非空最终回答。请检查答案是否引用每月25日。若出现 `resolve API key` / 401，而且 `model_requests=0`，这是鉴权失败，模型没有收到请求，不能归因为 Schema。

## 本次执行证据（2026-12-08）

首次执行这个示例的原代码和修复后代码时，两次运行都成功构造 Agent，但在 VeAuth 获取 Ark API key 阶段返回401，退出1；模型请求、工具调用、工具结果次数均为0。随后按用户指示刷新凭证并完成真实 DS4.1 对照，结果见下文。

原代码输出的 Schema：

```json
{"type":["null","object"],"properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}
```

修复后输出的 Schema：

```json
{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}
```

上面精简了 query.description；根类型、必填字段和额外字段约束来自实际输出。两次真实执行的错误均为：

```text
ark: resolve API key: failed to fetch ARK API key after 1 attempt(s): list ARK API keys: request failed with status 401
```

回归测试检查实际 ADK Declaration、真实本地知识库检索，以及缺少 query、错误类型、额外字段在检索前被拒绝。原代码根类型断言失败，修复后全部通过：

```bash
GOTOOLCHAIN=go1.26.6 go test ./tool/builtin_tools -run '^TestLoadKnowledgeBaseTool' -count=1 -v
```

另执行了本地严格 Schema 模拟服务的 Agent 全链路对照：纯文本/带图片 × 流式/非流式，原代码均在首请求被拒绝、检索0次；修复后均完成2次模型HTTP请求、1次知识库检索、1次工具调用和1次工具结果回传。该模拟验证不能替代真实 DS4.1 的模型选择、图片理解或服务端兼容验证。


## 刷新凭证后的真实 DS4.1 对照（2026-12-08）

按用户指示执行 `volc-sts` 刷新凭证，随后在同一 shell 中启动 Agent，避免刷新导出的环境变量在不同 shell 间丢失。刷新命令的输出被重定向到 `/dev/null`，没有记录凭证内容。

```bash
volc-sts >/dev/null 2>&1 || exit $?
GOTOOLCHAIN=go1.26.6 go run ./examples/knowledgebase/schema_repro -model deepseek-v4-1-flash-261017
```

同一个真实 Agent、同一问题、同一模型 ID 的执行结果：

| 代码与输入 | 工具根类型 | HTTP 结果 | 工具调用/结果 | 退出码 |
| --- | --- | --- | --- | --- |
| 原指针参数，纯文本 | `[null, object]` | 首请求400 | 0 / 0 | 1 |
| 修复后的值类型参数，纯文本 | `object` | 两次请求均200 | 1 / 1 | 0 |
| 修复后的值类型参数，文本＋PNG | `object` | 两次请求均200 | 1 / 1 | 0 |

原代码通过 Go overlay 临时编译仓库 HEAD 中的原工具实现进行对照，没有将修复后的工作区文件改回旧代码。真实 DS4.1 返回的关键错误（省略请求ID）：

```text
ark: stream creation failed: Error code: 400
InvalidParameter: tools.0.function.parameters must be a JSON Schema of type object
```

修复后的真实执行输出节选：

```text
Model request #1: tool=expense_knowledge root_type=object
Model response #1: HTTP 200
Tool call: expense_knowledge args=map[query:报销]
Model request #2: tool=expense_knowledge root_type=object
Model response #2: HTTP 200
Summary: model_requests=2 tool_calls=1 tool_results=1
```

实际工具返回了本地知识库条目“报销：测试公司员工报销申请截止日期为每月25日。”；纯文本最终答案为“员工报销申请截止日期为每月25日”。带 PNG 的最终答案为“员工报销申请截止日期：每月 25 日”。两种场景均实际经过模型选择工具、知识库检索、结果回传与最终回答。

PNG 是本地生成的256×256白色测试图片，只验证图片请求与知识库工具能在同一真实模型调用链路中共存，不用于宣称票据识别或复杂图片理解正确。本次真实对照均使用默认流式模式；非流式的真实端点尚未执行。先前的模拟场景与全量验证结果保持各自范围。

## 其他模型的真实兼容验证（2026-12-08）

在修复后的同一 `expense_assistant` Agent 上，使用默认流式模式、纯文本问题分别执行以下两个真实模型。每次先在同一 shell 中通过 `volc-sts` 刷新凭证，凭证输出不记录。

| 模型 ID | HTTP 请求 | 知识库工具调用/结果 | 最终回答 | 退出码 |
| --- | --- | --- | --- | --- |
| `glm-5-4-261123` | 两次均200 | 1 / 1 | 员工报销申请截止日期为每月25日 | 0 |
| `doubao-seed-2-1-pro-260915` | 两次均200 | 1 / 1 | 测试公司员工报销申请截止日期为每月25日 | 0 |

两者均接受根 `type: object`，实际请求 `expense_knowledge` 的参数为 `query: 报销`，工具返回本地知识库制度，第二次模型请求生成引用25日的最终答案。本次验证覆盖这两个模型的真实流式纯文本知识库调用；未对它们执行图片输入、非流式调用或全部模型参数组合。

## 原基线的仓库验证记录（Go 1.26.5 / ADK 2.1）

原基线 Go 1.26.5 / ADK v2.1.0 下执行结果（保留历史，当前官方基线复验结果见下节）：

- `go vet ./...`：退出0。
- 知识库定向回归：原代码根类型断言失败；修复后全部通过。
- `./tool/agent-verify`：默认参数执行退出1，VOD missing-credential Mockey 用例失败、OTLP batch 服务就绪超时。
- VOD 用例在临时恢复原知识库源码且移除本次新增测试后仍失败；对 `tool/builtin_tools` 关闭编译优化后通过。没有修改 VOD 实现或它的测试。
- OTLP batch 单独按相同 race 参数复跑退出0；其全量运行仍出现黑盒用例失败。
- 附加以下编译参数重跑完整验证入口仍退出1：知识库所在 `tool/builtin_tools` 测试包通过，但 `TestRunHandlesRepeatedSIGTERMInRealProcess`、`TestCancelCompleteRaceAlwaysLeavesATerminalTask`、`TestOTLPServerBlackbox` 失败。没有修改这些路径，也没有将全量验证表述为通过。

```bash
GOFLAGS="'-gcflags=github.com/volcengine/veadk-go/v2/tool/builtin_tools=-N -l'" GOTOOLCHAIN=go1.26.6 ./tool/agent-verify
```

关键失败输出：

```text
原默认验证：
TestNewVodToolsetMissingCredential: An error is expected but got nil.
TestOTLPServerBlackbox/batch: server did not become ready

附加编译参数重跑：
TestRunHandlesRepeatedSIGTERMInRealProcess: server process error = signal: terminated
TestCancelCompleteRaceAlwaysLeavesATerminalTask/6: cancel race error = failed to cancel: cancelation failed: queue is closed
TestOTLPServerBlackbox/batch、shutdown: server did not become ready
```

完整日志保存在本次执行机器的临时文件 `/tmp/veadk-knowledge-schema-verify.log` 和 `/tmp/veadk-knowledge-schema-verify-gcflags.log`。临时文件可能被系统清理。这些历史失败不代表同步官方主分支后的复验结果。未发布部署。


## 同步官方 main 后的复验（Go 1.26.6 / ADK 2.3）

为提交官方 PR，同步了官方主分支 `15b22ccd05e5e3f09f982a40cbde349a8da6294b`。
唯一合并冲突位于 CHANGELOG 的双方新增记录，已保留官方原有条目并合并本次记录。
没有自行修改官方依赖版本；当前要求 Go 1.26.6 / ADK v2.3.0。

在这个基线上重新执行：

- `go mod tidy -diff`、`go build -mod=readonly ./...`、`go vet ./...`：退出0。
- 知识库定向回归：原官方指针实现通过临时 overlay 构造时仍生成 `[null, object]`，根类型断言失败；修复后所有知识库回归通过。
- 与当前 CI 参数一致的全量 shuffled race / coverage 测试：退出0。Mockey 使用 `-gcflags='all=-N -l'`。
- 本机 golangci-lint v2.15.0：`--new-from-rev upstream/main` 为0告警；其全量默认检查退出1，列出其他官方路径的35条告警（26条 errcheck、9条 staticcheck），未宣称全量 lint 通过。该版本与官方 CI 安装的 linter 版本分开报告。

全量测试命令：

```bash
GOTOOLCHAIN=go1.26.6 go test -mod=readonly -v -race -count=1 -shuffle=on   -gcflags='all=-N -l' -coverprofile=coverage.out -covermode=atomic ./...
```

三个真实模型在当前新基线下重新调用；默认流式、同一报销问题：

| 场景 | 实际结果 |
| --- | --- |
| 原官方指针参数＋DS4.1纯文本 | 根 `[null, object]`，首请求400，工具调用0次，错误明确要求 object |
| 修复后＋DS4.1纯文本 | 两次HTTP 200，工具调用/结果各1次，答案每月25日 |
| 修复后＋DS4.1文本＋PNG | 两次HTTP 200，工具调用/结果各1次，答案每月25日 |
| 修复后＋GLM 5.4纯文本 | 两次HTTP 200，工具调用/结果各1次，答案每月25日 |
| 修复后＋Doubao Seed 2.1 Pro纯文本 | 两次HTTP 200，工具调用/结果各1次，答案每月25日 |

模型 ID 分别为 `deepseek-v4-1-flash-261017`、`glm-5-4-261123`、
`doubao-seed-2-1-pro-260915`。PNG 为同一256×256白色测试图片，复杂视觉理解和真实非流式仍未验证。

当前复验日志保存在执行机器的 `/tmp/veadk-ds41-sync-targeted.log`、
`/tmp/veadk-ds41-sync-full-tests.log`、`/tmp/veadk-ds41-sync-full-lint.log`；
临时文件可能被系统清理。原基线失败保留为历史，不能用来替代当前验证结果；
本地检查通过不等于已合并或已发布。
