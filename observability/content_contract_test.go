package observability

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/genai"
	"testing"
	"time"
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
	base := []trace.Event{{Name: EventGenAIChoice, Attributes: []attribute.KeyValue{attribute.String("message.content", "existing")}}}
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
