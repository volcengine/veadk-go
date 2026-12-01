package observability

import (
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestRequestDeclarationsWithoutContentCapture(t *testing.T) {
	t.Setenv(traceContentEnv, "false")
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer tp.Shutdown(t.Context())
	ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content configured")
	SetModelServerAddress(ctx, "https://model.example/api/v3")
	zero := float32(0)
	req := &model.LLMRequest{Model: "configured", Config: &genai.GenerateContentConfig{MaxOutputTokens: 128, Temperature: &zero, Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{
		{Name: "weather", Description: "lookup", ParametersJsonSchema: map[string]any{"type": "object", "properties": map[string]any{"userKey": map[string]any{"type": "string"}}}},
		{Name: "time", Parameters: &genai.Schema{Type: genai.TypeObject}},
	}}}}}
	responses := func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, nil)
	}
	for range TraceModelCall(ctx, req, "configured", "ark", false, responses) {
	}
	span.End()
	attrs := (&translatedSpan{ReadOnlySpan: recorder.Ended()[0]}).Attributes()
	require.Equal(t, "https://model.example/api/v3", getStringAttrFromList(attrs, "server.address", ""))
	require.Equal(t, "weather", getStringAttrFromList(attrs, "gen_ai.request.functions.0.name", ""))
	require.JSONEq(t, `{"type":"object","properties":{"userKey":{"type":"string"}}}`, getStringAttrFromList(attrs, "gen_ai.request.functions.0.parameters", ""))
	require.JSONEq(t, `{"type":"OBJECT"}`, getStringAttrFromList(attrs, "gen_ai.request.functions.1.parameters", ""))
	require.Equal(t, "<no_stop_reason_provided>", getStringAttrFromList(attrs, AttrGenAIResponseStopReason, ""))
	require.Equal(t, "<no_finish_reason_provided>", getStringAttrFromList(attrs, AttrGenAIResponseFinishReason, ""))
	require.Equal(t, int64(0), getIntAttrFromList(attrs, AttrGenAIUsageTotalTokens, -1))
}
