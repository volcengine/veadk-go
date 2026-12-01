package observability

import (
	"context"
	"iter"

	"github.com/volcengine/veadk-go/v2/configs"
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
