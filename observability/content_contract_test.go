package observability

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestLLMContentMatchesPythonJavaContract(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	input := `[{"role":"user","parts":[{"type":"text","content":"hello"}]},{"role":"assistant","parts":[{"type":"tool_call","id":"call-1","name":"weather","arguments":{"city":"Beijing"}}]},{"role":"tool","parts":[{"type":"tool_call_response","id":"call-1","name":"weather","response":{"temp":20}}]}]`
	output := `[{"role":"assistant","parts":[{"type":"text","content":"answer"}]}]`
	span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "generate_content model", Attributes: []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, input), attribute.String(AttrGenAIOutputMessages, output)}}.Snapshot()}
	attrs := span.Attributes()
	require.Equal(t, "user", getStringAttrFromList(attrs, "gen_ai.prompt.0.role", ""))
	require.Equal(t, "hello", getStringAttrFromList(attrs, "gen_ai.prompt.0.content", ""))
	require.Equal(t, "weather", getStringAttrFromList(attrs, "gen_ai.prompt.1.tool_calls.0.function.name", ""))
	require.JSONEq(t, `{"city":"Beijing"}`, getStringAttrFromList(attrs, "gen_ai.prompt.1.tool_calls.0.function.arguments", ""))
	require.Equal(t, "user", getStringAttrFromList(attrs, "gen_ai.prompt.2.role", ""))
	require.JSONEq(t, `{"temp":20}`, getStringAttrFromList(attrs, "gen_ai.prompt.2.content", ""))
	require.Equal(t, "model", getStringAttrFromList(attrs, "gen_ai.completion.0.role", ""))
	require.Equal(t, "answer", getStringAttrFromList(attrs, "gen_ai.completion.0.content", ""))
	events := span.Events()
	byName := map[string][]attribute.KeyValue{}
	for _, ev := range events {
		byName[ev.Name] = ev.Attributes
	}
	require.Equal(t, "hello", getStringAttrFromList(byName[EventGenAIUserMessage], "content", ""))
	require.Equal(t, "model", getStringAttrFromList(byName["gen_ai.assistant.message"], "role", ""))
	require.Equal(t, "call-1", getStringAttrFromList(byName["gen_ai.tool.message"], "id", ""))
	require.Equal(t, "model", getStringAttrFromList(byName[EventGenAIChoice], "message.role", ""))
	require.Equal(t, "answer", getStringAttrFromList(byName[EventGenAIChoice], "message.content", ""))
	require.False(t, hasAttrFromList(attrs, AttrInputValue))
	require.False(t, hasAttrFromList(attrs, AttrOutputValue))
}
func TestAgentOutputMatchesPythonContent(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	content := &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "thinking", Thought: true}, {Text: "answer"}}}
	raw := serializeAgentOutput(content)
	require.JSONEq(t, `{"messages":[{"role":"model","parts":[{"type":"reasoning","content":"thinking"},{"type":"text","content":"answer"}]}]}`, raw)
	require.JSONEq(t, `{"role":"user","parts":[{"text":"hello"}]}`, serializeAgentInput(genai.NewContentFromText("hello", "user")))
	toolContent := &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "weather", Args: map[string]any{"city": "Beijing"}}}}}
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(serializeAgentOutput(toolContent)), &decoded))
	require.Equal(t, "model", decoded["role"])
	require.NotContains(t, decoded, "messages")
}

func TestLLMProtocolMultipleMessagesAndExistingEvents(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	attrs := []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, `[{"role":"user","parts":[{"type":"text","content":"first"},{"type":"text","content":"second"}]},{"role":"user","parts":[{"type":"text","content":"third"}]}]`), attribute.String("gen_ai.system_instructions", `[{"type":"text","content":"system"}]`), attribute.String(AttrGenAIOutputMessages, `[{"role":"assistant","parts":[{"type":"reasoning","content":"thinking"},{"type":"text","content":"answer"},{"type":"tool_call","id":"call-2","name":"weather","arguments":{}}]}]`)}
	span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "call_llm", Attributes: attrs}.Snapshot()}
	userEvents := 0
	for _, ev := range span.Events() {
		switch ev.Name {
		case EventGenAIUserMessage:
			userEvents++
		case "gen_ai.system.message":
			require.Equal(t, "system", getStringAttrFromList(ev.Attributes, "content", ""))
		case EventGenAIChoice:
			require.Equal(t, "thinking", getStringAttrFromList(ev.Attributes, "message.parts.0.text", ""))
			require.Equal(t, "answer", getStringAttrFromList(ev.Attributes, "message.parts.1.text", ""))
			require.Equal(t, "weather", getStringAttrFromList(ev.Attributes, "message.tool_calls.0.function.name", ""))
		}
	}
	require.Equal(t, 2, userEvents)
	require.Equal(t, "third", getStringAttrFromList(span.Attributes(), "gen_ai.prompt.2.content", ""))
	require.Equal(t, "model", getStringAttrFromList(span.Attributes(), "gen_ai.completion.2.role", ""))
	base := []sdktrace.Event{{Name: EventGenAIChoice, Attributes: []attribute.KeyValue{attribute.String("message.content", "existing")}}}
	events := appendLLMProtocolEvents(attrs, base, time.Time{})
	choiceCount := 0
	for _, ev := range events {
		if ev.Name == EventGenAIChoice {
			choiceCount++
			if choiceCount == 1 {
				require.Equal(t, "existing", getStringAttrFromList(ev.Attributes, "message.content", ""))
			}
		}
	}
	require.Equal(t, 2, choiceCount)
}
func TestLLMProtocolMalformedMessagesPreserveNativeAttributes(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "call_llm", Attributes: []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, "invalid JSON"), attribute.String(AttrGenAIOutputMessages, "null")}}.Snapshot()}
	require.Equal(t, "invalid JSON", getStringAttrFromList(span.Attributes(), AttrGenAIInputMessages, ""))
	require.False(t, hasAttrFromList(span.Attributes(), AttrInputValue))
	require.Empty(t, getStringAttrFromList(span.Attributes(), "gen_ai.prompt.0.content", ""))
	require.NotPanics(t, func() { span.Events() })
}

func TestReviewMultiToolMessageIndexes(t *testing.T) {
	content := &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "before"}, {FunctionCall: &genai.FunctionCall{ID: "a", Name: "first", Args: map[string]any{"x": 1}}}, {Text: "between"}, {FunctionCall: &genai.FunctionCall{ID: "b", Name: "second", Args: map[string]any{"y": 2}}}}}
	source := sourceMessage(content)
	nativeRaw := `[{"role":"assistant","parts":[{"type":"text","content":"before"},{"type":"tool_call","id":"a","name":"first","arguments":{"x":1}},{"type":"text","content":"between"},{"type":"tool_call","id":"b","name":"second","arguments":{"y":2}}]}]`
	native := readContentMessages([]attribute.KeyValue{attribute.String(AttrGenAIInputMessages, nativeRaw)}, AttrGenAIInputMessages)
	require.Len(t, native, 1)
	for _, message := range []contentMessage{source, native[0]} {
		for _, output := range []bool{false, true} {
			event := messageEvent(message, output, time.Time{})
			prefix := "tool_calls"
			textPrefix := "parts"
			if output {
				prefix = "message.tool_calls"
				textPrefix = "message.parts"
			}
			keys := map[string]bool{}
			for _, kv := range event.Attributes {
				require.False(t, keys[string(kv.Key)], "duplicate event key %s", kv.Key)
				keys[string(kv.Key)] = true
			}
			require.Equal(t, "first", getStringAttrFromList(event.Attributes, prefix+".0.function.name", ""))
			require.Equal(t, "second", getStringAttrFromList(event.Attributes, prefix+".1.function.name", ""))
			require.Equal(t, "between", getStringAttrFromList(event.Attributes, textPrefix+".2.text", ""))
		}
	}
}

func TestSourceContentPreservesImagesAndStreamChoices(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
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
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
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
