# VeADK Go Observability Package

Standard OpenTelemetry Collector export (HTTP protobuf/gRPC), OTEL configuration and bounded shutdown: [OTLP guide](OTLP.md).

This package provides comprehensive observability features for the VeADK Go SDK, fully aligned with the [VeADK Python SDK](https://volcengine.github.io/veadk-python/observation/span-attributes/) and [OpenTelemetry GenAI Semantic Conventions](https://opentelemetry.io/docs/specs/semconv/gen-ai/).

## Features

- **Python ADK Alignment**: Implements the same span attributes, event structures, and naming conventions as the Python ADK
- **Multi-Platform Support**: Simultaneously export traces to APMPlus, CozeLoop, Volcano TLS, or local files/stdout
- **Automatic Attribute Enrichment**: Automatically captures and propagates `SessionID`, `UserID`, `AppName`, `InvocationID` from context, config, or environment
- **Span Hierarchy Support**: Properly tracks invocation → agent → LLM/tool execution hierarchies
- **Metrics Support**: Automated recording of token usage, operation latencies, and first token latency

## Span Attribute Specification

VeADK Go implements the following span attribute categories as documented in [Python ADK Span Attributes](https://volcengine.github.io/veadk-python/observation/span-attributes/):

### Common Attributes (All Spans)
- `gen_ai.system` - Model provider (e.g., "openai", "ark")
- `gen_ai.system.version` - VeADK version
- `gen_ai.agent.name` - Agent name
- `gen_ai.app.name` / `app_name` / `app.name` - Application name
- `gen_ai.user.id` / `user.id` - User identifier
- `gen_ai.session.id` / `session.id` - Session identifier
- `gen_ai.invocation.id` / `invocation.id` - Invocation identifier
- `cozeloop.report.source` - Fixed value "veadk"
- `cozeloop.call_type` - Call type for CozeLoop
- `openinference.instrumentation.veadk` - Instrumentation version

### LLM Span Attributes
- `gen_ai.span.kind` - "llm"
- `gen_ai.operation.name` - "chat"
- `gen_ai.request.model` - Model name
- `gen_ai.request.type` - Request type
- `gen_ai.request.max_tokens` - Max output tokens
- `gen_ai.request.temperature` - Sampling temperature
- `gen_ai.request.top_p` - Top-p parameter
- `gen_ai.usage.input_tokens` - Input token count
- `gen_ai.usage.output_tokens` - Output token count
- `gen_ai.usage.total_tokens` - Total token count
- `gen_ai.usage.cache_read_input_tokens` - Cached input tokens (Python field name)
- `gen_ai.prompt` - Input messages
- `gen_ai.completion` - Output messages
- `gen_ai.messages` - Complete message events
- `gen_ai.choice` - Model choices

### Tool Span Attributes
- `gen_ai.span.kind` - "tool"
- `gen_ai.operation.name` - "execute_tool"
- `gen_ai.tool.name` - Tool name
- `gen_ai.tool.input` / `cozeloop.input` / `gen_ai.input` - Tool input
- `gen_ai.tool.output` / `cozeloop.output` / `gen_ai.output` - Tool output

### Workflow Span Attributes
- `gen_ai.span.kind` - "workflow"
- `gen_ai.operation.name` - "invocation"

## Configuration

### YAML Configuration

Add an `observability` section to your `config.yaml`:

```yaml
observability:
  opentelemetry:
    apmplus:
      endpoint: "https://apmplus-cn-beijing.volces.com:4318"
      api_key: "YOUR_APMPLUS_API_KEY"
      service_name: "YOUR_SERVICE_NAME"
```

### Environment Variables

All settings can be overridden via environment variables:

- `OBSERVABILITY_OPENTELEMETRY_COZELOOP_API_KEY`
- `OBSERVABILITY_OPENTELEMETRY_APMPLUS_API_KEY`
- `VEADK_MODEL_PROVIDER` - Set model provider

LLM message content is opt-in. With ADK v2.3, set this before starting
the process to include request and response messages in traces:

```bash
export OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT=SPAN_ONLY
```

The exporter preserves `gen_ai.input.messages` / `gen_ai.output.messages`.
`SPAN_AND_EVENT` additionally captures content in ADK log records; `true` or
`EVENT_ONLY` captures log records only, without span content.
When unset and `trace_content` is unspecified, span message content is omitted
at every layer. ADK omits native JSON content attributes exceeding 60 KiB.

`observability.opentelemetry.trace_content` (or
`OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT`) provides the Python-compatible
switch. Explicit `false` disables span content at every layer and ADK message
logging when initialized before the first model call. Explicit `true` defaults
to `SPAN_ONLY` when no standard capture mode is supplied. A supplied mode keeps
its span/log destination semantics. The Go default remains opt-in. Configure
this at startup; changing ADK's cached capture mode at runtime is unsupported.
The span policy covers Invocation, Agent, LLM and tools, including existing tool
payload aliases, while model, identity, usage and function declarations remain.

For Python/Java consumer compatibility, LLM messages also populate indexed
`gen_ai.prompt.N.*` / `gen_ai.completion.N.*` attributes and role-based
system/user/assistant/tool events. The compatibility fields use `model` for the
assistant role; the native ADK messages retain `assistant`. Choice events use
`message.role`, `message.content` or `message.parts.*`, and tool calls use
`tool_calls.0.function.arguments`. LLM and Agent spans do not synthesize
`input.value` / `output.value` aliases.

Invocation and Agent spans expose `gen_ai.input` as the SDK Content JSON object.
Text/reasoning output uses `gen_ai.output` with a `messages` array whose parts
contain `type` and `content`, following veadk-python. Tool and multimodal output
falls back to the SDK Content object with Python snake_case field names. Only
SDK fields are renamed; business keys in tool arguments and results remain
unchanged. SDK binary data uses Python's `<not serializable>` placeholder.
Agent outputs are scoped by invocation,
branch and agent so parallel sub-agents do not share their final content.

Model telemetry lives in `observability.WrapModel`, outside the Ark/OpenAI
adapters and VeADK Agent construction. Enabling exporters or registering
`NewPlugin` does not replace an Agent's LLM or add identity callbacks.
Applications explicitly create their base model and opt into telemetry through
existing `Config.Model` and `Config.BeforeAgentCallbacks` before creating the Agent.
The observability OTLP example demonstrates this setup.

`ModelTracingConfigured()` checks trace exporter selection without initializing
exporters. Applications can use it to skip wrapping when no trace exporter is
configured, `OTEL_TRACES_EXPORTER=none`, or `OTEL_SDK_DISABLED=true`. For external
tracer providers or plugin-specific exporter options, explicitly opt in instead.
A wrapper directly forwards calls when the current span is not recording,
without serializing content or creating another span.
Wrapping preserves ADK v2.3 optional `Client()` and `GetGoogleLLMVariant()`
capabilities only when the underlying LLM provides them, including Gemini Live
and Vertex backend detection.

Supply `ModelTelemetryConfig` with `Provider` and `ServerAddress`; these cannot
be inferred from ADK's LLM interface. `RequestModel` specifies the actual fixed
model for adapters which ignore `LLMRequest.Model`; leave it empty for models
which honor request overrides. Set the same provider on the explicit
`AgentTelemetryCallback` to record Agent and entry Invocation identity.
Unknown metadata is recorded as unknown instead of guessing private configuration.

The wrapper records request/response model, request type (`chat`), streaming,
sampling parameters and usage before ADK ends its existing model span. Identity
callbacks record each Agent's provider; only the entry Agent updates invocation
identity. Both model fields describe the actual request model. The built-in
Ark/OpenAI adapters keep their original fixed configured model behavior; telemetry
never rewrites the request to change model behavior. Original adapter response
metadata is passed through unchanged.
Usage follows Python: input is `PromptTokenCount`, output is
`CandidatesTokenCount`, total is `TotalTokenCount`, and cache reads are
`CachedContentTokenCount`. The exporter maps ADK's cache-read key and removes
separately reported reasoning tokens from its output count. Without an explicit
total, it derives one only when both native input and output counts are known.
Absent usage remains absent; explicit zero values are preserved, including on
the Invocation span. The wrapper preserves zero totals supplied by the LLM. The built-in adapters
retain their existing fallback: a raw service total of zero with nonzero input
or output is converted to input plus output before the wrapper receives it;
telemetry cannot recover that original zero. Cache reads
do not imply cache creation usage. These fields do not require message capture.
The OTLP example uses provider `fixture` and synthetic counts (20 input, 8
output, 28 total, 5 cached); it makes no external model request.

The wrapper also records the supplied complete model API base as `server.address` and
`gen_ai.request.functions.N.name/description/parameters` from the final request
declarations. Schema and JSON Schema are supported. Actual finish reasons are
preserved; missing finish/stop reasons use the Python placeholders.
`max_tokens=0` remains omitted because the Go adapters do not send that value;
explicit zero temperature/top-p values are recorded.

Message projections use the original request/response before ADK ends the span,
preserving image display names, completion part indexes and one choice per
streamed response, with request events recorded once per call. Original ADK
messages are retained. System content and tool-result text use recoverable JSON
instead of Python-specific object repr strings. Go/Python SDK differences in
unset scalar values remain documented; the public SDK types are unchanged.

Trace exporting is enabled automatically when at least one trace exporter is configured.


## Usage

### Observability Plugin

To enable automatic trace capture (including the root `invocation` span), register the observability plugin:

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

## Metrics (Aligned with Python ADK)

This package automatically records standard GenAI metrics when **APMPlus** is configured. The metrics are fully aligned with the Python ADK implementation.

### Standard GenAI Metrics
- `gen_ai.chat.count`: Counter for number of LLM invocations.
- `gen_ai.client.token.usage`: Histogram for input/output token usage.
- `gen_ai.client.operation.duration`: Histogram for LLM operation latency.
- `gen_ai.chat_completions.exceptions`: Counter for exceptions during chat completions.

### LLM exception counting and plugin order

`gen_ai.chat_completions.exceptions` counts each model invocation that returns
an error to ADK, including a stream that emits content before failing and a
failure recovered by a fallback. It counts exceptions, not Agent Run failures or
a failure rate. Provider SDK retries that recover internally are not counted
separately. `WithEnableMetrics(false)` disables recording as before; the metric
name and existing labels are unchanged.

VeADK app assembly places observability before business plugins and preserves
business plugin order. If you configure a Runner or launcher plugin list yourself,
put `observability.NewPlugin()` before any plugin that returns a fallback response
or an error from `OnModelErrorCallback`: ADK stops at that plugin and will skip
later observers. The observability callback only records the original error and
returns `nil, nil`, preserving ADK error propagation and fallback behavior.

Until a fixed version is deployed, sampled `call_llm` spans with `status=ERROR`
can indicate collected LLM failures. Count spans, not traces; sampling makes this
an incomplete count. AgentKit Run error metrics use a different denominator.
An increase after upgrading may reflect corrected reporting rather than more
model failures. This fix is validated against ADK Go v2.3.0; V1 backport behavior
requires separate verification.

Run the deterministic end-to-end regression through SDK app plugin assembly,
ADK Runner, fixture models and an in-memory metric reader:

```sh
go test ./observability ./apps -run 'TestLLMExceptionMetricsRunner|TestAppendObservabilityOrder' -v
```

For an optional live ARK success/error smoke test, supply existing Role credentials
and run `VEADK_LIVE_ARK=1 go test ./observability -run TestLLMExceptionMetricsLiveArk -v`.
`VEADK_LIVE_ARK_MODEL` selects a model; the default is the SDK's default agent model.
The test makes one success request and one request with a nonexistent model,
uses bounded timeouts, and does not log credentials or provider error bodies.

### Streaming Metrics
- `gen_ai.chat_completions.streaming_time_to_first_token`: Time to first token.
- `gen_ai.chat_completions.streaming_time_to_generate`: Total generation time.
- `gen_ai.chat_completions.streaming_time_per_output_token`: Average time per output token.

### APMPlus Custom Metrics
- `apmplus_span_latency`: Latency for both LLM and Tool spans.
- `apmplus_tool_token_usage`: Estimated token usage for tool inputs (type=input) and outputs (type=output), calculated as `char_len / 4`.

> **Note**: Metrics collection is automatically enabled when APMPlus configuration involves an API Key.
