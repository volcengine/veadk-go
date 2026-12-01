package observability

import (
	"context"
	"fmt"
	"iter"

	"github.com/volcengine/veadk-go/v2/configs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// ModelTelemetryConfig supplies metadata unavailable through ADK's LLM interface.
type ModelTelemetryConfig struct {
	Provider      string
	ServerAddress string
	// RequestModel is the actual model sent by adapters with a fixed configured
	// model. Leave empty for models which honor LLMRequest.Model.
	RequestModel string
}

type tracedModel struct {
	model.LLM
	metadata ModelTelemetryConfig
}

// ADK v2.3 checks these optional capabilities for live connections and Google
// backend-specific request processing. Expose only methods the base LLM has.
type modelClient interface{ Client() *genai.Client }
type googleVariant interface{ GetGoogleLLMVariant() genai.Backend }
type tracedClientModel struct {
	*tracedModel
	modelClient
}
type tracedGoogleModel struct {
	*tracedModel
	googleVariant
}
type tracedClientGoogleModel struct {
	*tracedModel
	modelClient
	googleVariant
}

func (*tracedModel) tracedLLM() {}

// WrapModel opts an LLM into metadata and content capture on ADK's existing
// model span. It does not initialize exporters or create spans.
func WrapModel(llm model.LLM, metadata ModelTelemetryConfig) model.LLM {
	if llm == nil {
		return nil
	}
	if _, ok := llm.(interface{ tracedLLM() }); ok {
		return llm
	}
	if metadata.Provider == "" {
		metadata.Provider = FallbackModelProvider
	}
	wrapped := &tracedModel{LLM: llm, metadata: metadata}
	client, hasClient := llm.(modelClient)
	variant, hasVariant := llm.(googleVariant)
	switch {
	case hasClient && hasVariant:
		return &tracedClientGoogleModel{wrapped, client, variant}
	case hasClient:
		return &tracedClientModel{wrapped, client}
	case hasVariant:
		return &tracedGoogleModel{wrapped, variant}
	default:
		return wrapped
	}
}

func (m *tracedModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	if !trace.SpanFromContext(ctx).IsRecording() {
		return m.LLM.GenerateContent(ctx, req, stream)
	}
	// Construct the underlying sequence first, allowing adapters to prepare the
	// request as usual. Never rewrite the request supplied to the actual model.
	responses := m.LLM.GenerateContent(ctx, req, stream)
	telemetryRequest := req
	if m.metadata.RequestModel != "" {
		copy := model.LLMRequest{}
		if req != nil {
			copy = *req
		}
		copy.Model = m.metadata.RequestModel
		telemetryRequest = &copy
	}
	SetModelServerAddress(ctx, m.metadata.ServerAddress)
	return TraceModelCall(ctx, telemetryRequest, m.Name(), m.metadata.Provider, stream, responses)
}

// ModelTracingConfigured checks the same trace exporter selection as Init,
// without initializing exporters. Applications can use this to opt into model
// telemetry before constructing Agents. Explicit WrapModel also supports
// externally managed tracer providers.
func ModelTracingConfigured() bool {
	cfg := configs.GetGlobalConfig().Observability.Clone()
	if cfg == nil {
		cfg = &configs.ObservabilityConfig{}
	}
	cfg.MapEnvToConfig()
	otlp, console, explicit, disabled, err := traceExportSelection(cfg.OpenTelemetry)
	if err != nil || disabled {
		return false
	}
	if otlp || console {
		return true
	}
	if explicit || cfg.OpenTelemetry == nil {
		return false
	}
	ot := cfg.OpenTelemetry
	return ot.Stdout != nil && ot.Stdout.Enable || ot.File != nil && ot.File.Path != "" ||
		ot.ApmPlus != nil || ot.CozeLoop != nil || ot.TLS != nil
}

// TraceModelCall enriches ADK's owning model span before ADK ends it. Model
// callbacks run outside that span, so response-only metadata must be recorded
// here, before yielding the response to ADK. It does not create another span.
func TraceModelCall(ctx context.Context, req *model.LLMRequest, modelName, provider string, stream bool, responses iter.Seq2[*model.LLMResponse, error]) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		callProvider := provider
		// Python and Java attribute both request and response model to the
		// final LLM request, rather than a server-resolved response alias.
		requestModel := modelName
		if req != nil && req.Model != "" {
			requestModel = req.Model
		}
		if requestModel == "" {
			requestModel = "<unknown_model_name>"
		}
		span := trace.SpanFromContext(ctx)
		if recorded, ok := span.(interface{ Attributes() []attribute.KeyValue }); ok {
			if inherited := getStringAttribute(recorded.Attributes(), AttrGenAISystem, ""); inherited != "" && inherited != FallbackModelProvider {
				callProvider = inherited
			}
		}
		if span.IsRecording() {
			span.SetAttributes(
				attribute.String(AttrGenAIRequestModel, requestModel),
				attribute.String(AttrGenAIRequestType, OperationNameChat),
				attribute.String(AttrGenAISystem, callProvider),
				attribute.Bool(AttrGenAIIsStreaming, stream),
				attribute.String(AttrGenAIResponseStopReason, "<no_stop_reason_provided>"),
				attribute.String(AttrGenAIResponseFinishReason, "<no_finish_reason_provided>"),
			)
			if recorded, ok := span.(interface{ Attributes() []attribute.KeyValue }); !ok || !hasAttrFromList(recorded.Attributes(), "server.address") {
				span.SetAttributes(attribute.String("server.address", "unknown"))
			}
			if req != nil && req.Config != nil {
				cfg := req.Config
				if cfg.MaxOutputTokens > 0 {
					span.SetAttributes(attribute.Int(AttrGenAIRequestMaxTokens, int(cfg.MaxOutputTokens)))
				}
				if cfg.Temperature != nil {
					span.SetAttributes(attribute.Float64(AttrGenAIRequestTemperature, float64(*cfg.Temperature)))
				}
				if cfg.TopP != nil {
					span.SetAttributes(attribute.Float64(AttrGenAIRequestTopP, float64(*cfg.TopP)))
				}
				index := 0
				for _, group := range cfg.Tools {
					if group == nil {
						continue
					}
					for _, fn := range group.FunctionDeclarations {
						if fn == nil {
							continue
						}
						var params any = fn.ParametersJsonSchema
						if fn.Parameters != nil {
							params = fn.Parameters
						}
						if params == nil {
							params = map[string]any{}
						}
						encoded, err := marshalPythonSDK(params)
						if err != nil {
							encoded = []byte("{}")
						}
						prefix := fmt.Sprintf("%s.%d", AttrGenAIRequestFunctions, index)
						span.SetAttributes(attribute.String(prefix+".name", fn.Name), attribute.String(prefix+".description", fn.Description), attribute.String(prefix+".parameters", string(encoded)))
						index++
					}
				}
			}
		}
		recordRequestContent(span, req)
		for resp, err := range responses {
			if span.IsRecording() && resp != nil && err == nil {
				recordResponseContent(span, resp)
				span.SetAttributes(attribute.String(AttrGenAIResponseModel, requestModel))
				if resp.FinishReason != "" {
					span.SetAttributes(attribute.String(AttrGenAIResponseFinishReason, string(resp.FinishReason)))
				}
				if usage := resp.UsageMetadata; usage != nil {
					span.SetAttributes(
						attribute.Int64(AttrGenAIUsageInputTokens, int64(usage.PromptTokenCount)),
						attribute.Int64(AttrGenAIUsageOutputTokens, int64(usage.CandidatesTokenCount)),
						attribute.Int64(AttrGenAIUsageTotalTokens, int64(usage.TotalTokenCount)),
						attribute.Int64(AttrGenAIUsageCacheReadInputTokens, int64(usage.CachedContentTokenCount)),
					)
				}
			}
			if !yield(resp, err) {
				return
			}
		}
	}
}

// SetModelServerAddress records the actual model API base, not the collector.
func SetModelServerAddress(ctx context.Context, address string) {
	if address == "" {
		address = "unknown"
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("server.address", address))
}
