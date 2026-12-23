package observability

import (
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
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

// Queuing must retain tool-specific identity/parent precedence and still admit
// mappings that first become available after a span has already ended.
func TestQueuedSpanBridge(t *testing.T) {
	makeSC := func(traceByte, spanByte byte) oteltrace.SpanContext {
		return oteltrace.NewSpanContext(oteltrace.SpanContextConfig{
			TraceID: oteltrace.TraceID{traceByte}, SpanID: oteltrace.SpanID{spanByte}, TraceFlags: oteltrace.FlagsSampled,
		})
	}
	registry := GetRegistry()
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool mapping expires", true: "mapping arrives while queued"}[late], func(t *testing.T) {
			raw, root, toolParent := makeSC(123, 1), makeSC(124, 2), makeSC(125, 3)
			t.Cleanup(func() { registry.cleanupByTraceID(raw.TraceID(), oteltrace.SpanID{}) })
			stub := tracetest.SpanStub{Name: "execute_tool lookup", SpanContext: raw, Parent: makeSC(123, 2),
				Attributes: []attribute.KeyValue{attribute.String(AttrGenAIToolCallID, "queue-test-call")}}
			register := func() {
				registry.RegisterTraceMapping(raw.TraceID(), root.TraceID())
				registry.RegisterToolCallMapping("queue-test-call", raw.TraceID(), toolParent)
			}
			if !late {
				register()
			}
			queue := tracetest.NewSpanRecorder()
			spanQueueBridge{queue}.OnEnd(stub.Snapshot())
			if late {
				register()
			} else {
				registry.cleanupByTraceID(raw.TraceID(), oteltrace.SpanID{})
			}
			mem := tracetest.NewInMemoryExporter()
			exporter := &VeADKTranslatedExporter{SpanExporter: mem}
			require.NoError(t, exporter.ExportSpans(t.Context(), queue.Ended()))
			spans := mem.GetSpans()
			require.Len(t, spans, 1)
			require.Equal(t, raw.WithTraceID(toolParent.TraceID()), spans[0].SpanContext)
			require.Equal(t, toolParent, spans[0].Parent)
		})
	}
}
