package observability

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestSourceContentPreservesImagesAndStreamChoices(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer tp.Shutdown(t.Context())
	ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content model")
	req := &model.LLMRequest{Model: "model", Contents: []*genai.Content{
		genai.NewContentFromText("repeat", "user"), genai.NewContentFromText("repeat", "user"),
		{Role: "user", Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", DisplayName: "https://images.example/chart.png", Data: []byte("image")}}}},
	}}
	responses := func(yield func(*model.LLMResponse, error) bool) {
		if !yield(&model.LLMResponse{Partial: true, Content: genai.NewContentFromText("part", "model")}, nil) {
			return
		}
		if !yield(&model.LLMResponse{Partial: true, Content: genai.NewContentFromText("answer", "model")}, nil) {
			return
		}
		yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{}, {Text: "partanswer"}}}}, nil)
	}
	for response, err := range TraceModelCall(ctx, req, "model", "fixture", true, responses) {
		require.NoError(t, err)
		if !response.Partial {
			// Native ADK has lost image display_name and compacted unsupported parts.
			span.SetAttributes(attribute.String(AttrGenAIInputMessages, `[{"role":"user","parts":[{"type":"blob","modality":"image","content":"encoded","mime_type":"image/png"}]}]`), attribute.String(AttrGenAIOutputMessages, `[{"role":"assistant","parts":[{"type":"text","content":"partanswer"}]}]`))
			span.End()
		}
	}
	translated := &translatedSpan{ReadOnlySpan: rec.Ended()[0]}
	attrs := translated.Attributes()
	require.Equal(t, "https://images.example/chart.png", getStringAttrFromList(attrs, "gen_ai.prompt.2.image_url.url", ""))
	require.Equal(t, "chart.png", getStringAttrFromList(attrs, "gen_ai.prompt.2.image_url.name", ""))
	require.Equal(t, "partanswer", getStringAttrFromList(attrs, "gen_ai.completion.1.content", ""))
	require.False(t, hasAttrFromList(attrs, "gen_ai.completion.0.content"))
	require.False(t, hasAttrFromList(attrs, requestContentRecorded))
	users, choices := 0, 0
	for _, event := range translated.Events() {
		if event.Name == EventGenAIUserMessage {
			users++
		}
		if event.Name == EventGenAIChoice {
			choices++
		}
	}
	require.Equal(t, 3, users)
	require.Equal(t, 3, choices)
}

func TestSDKFallbackKeepsBusinessKeys(t *testing.T) {
	content := &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "weather", Args: map[string]any{"userKey": map[string]any{"nestedKey": "value"}}}}, {InlineData: &genai.Blob{MIMEType: "image/png", DisplayName: "chart.png", Data: []byte("image")}}}}
	require.JSONEq(t, `{"role":"model","parts":[{"function_call":{"name":"weather","args":{"userKey":{"nestedKey":"value"}}}},{"inline_data":{"mime_type":"image/png","display_name":"chart.png","data":"<not serializable>"}}]}`, serializeAgentOutput(content))
}

func TestEmptyToolCallPythonPlaceholders(t *testing.T) {
	attrs := toolCallAttributes("tool_calls.0", contentPart{})
	require.Equal(t, "<unkown_function_call_id>", getStringAttrFromList(attrs, "tool_calls.0.id", ""))
	require.Equal(t, "<unknown_function_name>", getStringAttrFromList(attrs, "tool_calls.0.function.name", ""))
}

func TestUnknownToolPayloadRespectsContentPolicy(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "execute_tool weather", Attributes: []attribute.KeyValue{attribute.String(AttrGenAIToolName, "weather"), attribute.String(ADKAttrToolCallArgsName, `{}`), attribute.String(ADKAttrToolResponseName, "<not specified>"), attribute.String(AttrGenAIToolCallID, "call-1")}}.Snapshot()}
	require.Equal(t, "<unknown_tool_output>", getStringAttrFromList(span.Attributes(), AttrGenAIToolOutput, ""))
	t.Setenv(traceContentEnv, "false")
	require.False(t, hasAttrFromList(span.Attributes(), AttrGenAIToolOutput))
	require.False(t, hasAttrFromList(span.Attributes(), AttrOutputValue))
}
