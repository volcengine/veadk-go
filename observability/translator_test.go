package observability

import (
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"testing"
	"time"
)

func TestTranslatedLLMNativeContent(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	for _, tc := range []struct {
		name, input, output string
		wantEvents          int
	}{
		{"input and output", `[{"role":"user","parts":[{"type":"text","content":"hello"}]}]`, `[{"role":"assistant","parts":[{"type":"text","content":"hi"}]}]`, 2},
		{"missing response", `[{"role":"user","parts":[{"type":"text","content":"hello"}]}]`, "", 1},
		{"capture disabled", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attrs := []attribute.KeyValue{}
			if tc.input != "" {
				attrs = append(attrs, attribute.String(AttrGenAIInputMessages, tc.input))
			}
			if tc.output != "" {
				attrs = append(attrs, attribute.String(AttrGenAIOutputMessages, tc.output))
			}
			span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "generate_content test", Attributes: attrs, StartTime: time.Unix(1700000000, 0)}.Snapshot()}
			out := span.Attributes()
			require.Equal(t, tc.input, getStringAttrFromList(out, AttrGenAIInputMessages, ""))
			require.Equal(t, tc.output, getStringAttrFromList(out, AttrGenAIOutputMessages, ""))
			require.False(t, hasAttrFromList(out, AttrInputValue))
			require.False(t, hasAttrFromList(out, AttrOutputValue))
			require.Len(t, span.Events(), tc.wantEvents)
			if tc.input != "" {
				require.Equal(t, "hello", getStringAttrFromList(out, "gen_ai.prompt.0.content", ""))
			}
			if tc.output != "" {
				require.Equal(t, "hi", getStringAttrFromList(out, "gen_ai.completion.0.content", ""))
			}
		})
	}
}
func TestTranslatedProtocolPreservesExistingAttributesAndEvents(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	base := trace.Event{Name: EventGenAIChoice, Attributes: []attribute.KeyValue{attribute.String("message.content", "existing choice")}}
	span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "call_llm", Attributes: []attribute.KeyValue{
		attribute.String(AttrGenAIOutputMessages, `[{"role":"assistant","parts":[{"type":"text","content":"native"}]}]`), attribute.String("gen_ai.completion.0.content", "existing content"),
	}, Events: []trace.Event{base}}.Snapshot()}
	require.Equal(t, "existing content", getStringAttrFromList(span.Attributes(), "gen_ai.completion.0.content", ""))
	require.Len(t, span.Events(), 2)
	require.Equal(t, base, span.Events()[0])
	require.Equal(t, "native", getStringAttrFromList(span.Events()[1].Attributes, "message.content", ""))
}
func TestTranslatedNonLLMDoesNotProjectMessages(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "invoke_agent test", Attributes: []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, `[{"role":"user","parts":[{"type":"text","content":"hello"}]}]`)}}.Snapshot()}
	require.False(t, hasAttrFromList(span.Attributes(), "gen_ai.prompt.0.content"))
	require.Empty(t, span.Events())
}
