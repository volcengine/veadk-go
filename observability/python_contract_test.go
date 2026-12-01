package observability

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestPythonContractFixture(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	t.Setenv(EnvCallType, "")
	var fixture struct {
		Registries map[string][]string `json:"registries"`
		Expected   map[string]any      `json:"expected"`
	}
	data, err := os.ReadFile("testdata/python_contract.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &fixture))
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(NewVeADKSpanProcessor()), sdktrace.WithSpanProcessor(rec))
	defer tp.Shutdown(t.Context())
	ctx, span := tp.Tracer("test").Start(context.WithValue(t.Context(), ContextKeyModelProvider, "ark"), "generate_content fixture-model")
	SetModelServerAddress(ctx, "https://fixtures.example/api/v3")
	zero, half := float32(0), float32(0.5)
	req := &model.LLMRequest{Model: "fixture-model", Config: &genai.GenerateContentConfig{MaxOutputTokens: 128, Temperature: &zero, TopP: &half, Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: "weather", ParametersJsonSchema: map[string]any{"type": "object"}}}}}}, Contents: []*genai.Content{genai.NewContentFromText("hello", "user"), {Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "weather", Args: map[string]any{"city": "Beijing"}}}}}, {Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "call-1", Name: "weather", Response: map[string]any{"temp": 20}}}}}}}
	responses := func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: genai.NewContentFromText("world", "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 20, CandidatesTokenCount: 8, TotalTokenCount: 28, CachedContentTokenCount: 5}}, nil)
	}
	for range TraceModelCall(ctx, req, "fixture-model", "ark", false, responses) {
	}
	span.End()
	translated := &translatedSpan{ReadOnlySpan: rec.Ended()[0]}
	attrs := translated.Attributes()
	values := map[string]attribute.Value{}
	for _, kv := range attrs {
		values[string(kv.Key)] = kv.Value
	}
	for key, want := range fixture.Expected {
		require.Contains(t, values, key)
		switch v := want.(type) {
		case string:
			require.Equal(t, v, values[key].AsString(), key)
		case bool:
			require.Equal(t, v, values[key].AsBool(), key)
		case float64:
			if values[key].Type() == attribute.FLOAT64 {
				require.Equal(t, v, values[key].AsFloat64(), key)
			} else {
				require.Equal(t, int64(v), values[key].AsInt64(), key)
			}
		}
	}
	count := 0
	for _, key := range fixture.Registries["COMMON_ATTRIBUTES"] {
		require.Contains(t, values, key)
		count++
	}
	for _, key := range fixture.Registries["LLM_ATTRIBUTES"] {
		count++
		switch key {
		case AttrGenAIUsageCacheCreationInputTokens:
			require.NotContains(t, values, key)
		case AttrGenAIPrompt, AttrGenAICompletion, AttrGenAIRequestFunctions:
			found := false
			for attr := range values {
				if strings.HasPrefix(attr, key+".") {
					found = true
				}
			}
			require.True(t, found, key)
		case AttrGenAIMessages, AttrGenAIChoice:
			found := false
			for _, event := range translated.Events() {
				if key == AttrGenAIChoice && event.Name == EventGenAIChoice || key == AttrGenAIMessages && event.Name == EventGenAIUserMessage {
					found = true
				}
			}
			require.True(t, found, key)
		default:
			require.Contains(t, values, key)
		}
	}
	tool := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "execute_tool weather", Attributes: []attribute.KeyValue{attribute.String(AttrGenAIOperationName, OperationNameExecuteTool), attribute.String(AttrGenAIToolName, "weather"), attribute.String(ADKAttrToolCallArgsName, `{"city":"Beijing"}`), attribute.String(ADKAttrToolResponseName, `{"temp":20}`), attribute.String(AttrGenAIToolCallID, "call-1")}}.Snapshot()}
	for _, key := range fixture.Registries["TOOL_ATTRIBUTES"] {
		require.True(t, hasAttrFromList(tool.Attributes(), key), key)
		count++
	}
	require.Equal(t, 47, count)
}
