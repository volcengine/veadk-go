package observability

import (
	"context"
	"fmt"
	"iter"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/model"
)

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
