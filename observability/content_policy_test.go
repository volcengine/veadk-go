package observability

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestContentPolicyAtExporterBoundary(t *testing.T) {
	for _, tc := range []struct {
		mode, override string
		want           bool
	}{
		{"", "", false}, {"SPAN_ONLY", "", true}, {"SPAN_AND_EVENT", "", true},
		{"EVENT_ONLY", "", false}, {"true", "", false}, {"SPAN_ONLY", "false", false}, {"", "true", true},
	} {
		t.Run(tc.mode+"/"+tc.override, func(t *testing.T) {
			t.Setenv(captureContentEnv, tc.mode)
			t.Setenv(traceContentEnv, tc.override)
			for _, name := range []string{"invocation", "invoke_agent test", "call_llm", "execute_tool test"} {
				span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: name, Attributes: []attribute.KeyValue{
					attribute.String(AttrGenAIInput, "private input"), attribute.String(AttrInputValue, "private alias"),
					attribute.String(AttrGenAIInputMessages, `[{"role":"user","parts":[{"type":"text","content":"private"}]}]`),
					attribute.Int64(AttrGenAIUsageTotalTokens, 0), attribute.String(AttrGenAIRequestModel, "model"),
				}, Events: []sdktrace.Event{{Name: EventGenAIUserMessage}, {Name: "exception"}}}.Snapshot()}
				attrs := span.Attributes()
				require.Equal(t, tc.want, hasAttrFromList(attrs, AttrGenAIInput), name)
				require.Equal(t, tc.want, hasAttrFromList(attrs, AttrInputValue), name)
				require.Equal(t, int64(0), getIntAttrFromList(attrs, AttrGenAIUsageTotalTokens, -1))
				require.Equal(t, "model", getStringAttrFromList(attrs, AttrGenAIRequestModel, ""))
				if !tc.want {
					require.Equal(t, []sdktrace.Event{{Name: "exception"}}, span.Events())
				}
			}
		})
	}
}
