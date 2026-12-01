package observability

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestTranslatedLLMContent(t *testing.T) {
	input := `[{"role":"user","parts":[{"type":"text","content":"hello"}]}]`
	output := `[{"role":"assistant","parts":[{"type":"text","content":"hi"}],"finish_reason":"stop"}]`
	for _, tc := range []struct {
		name                  string
		attrs                 []attribute.KeyValue
		wantInput, wantOutput string
	}{
		{
			name:      "ADK v2.3 messages",
			attrs:     []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, input), attribute.String(AttrGenAIOutputMessages, output)},
			wantInput: input, wantOutput: output,
		},
		{
			name:      "explicit canonical values take precedence",
			attrs:     []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, input), attribute.String(AttrGenAIOutputMessages, output), attribute.String(ADKAttrLLMRequestName, "legacy-input"), attribute.String(ADKAttrLLMResponseName, "legacy-output"), attribute.String(AttrInputValue, "explicit-input"), attribute.String(AttrOutputValue, "explicit-output")},
			wantInput: "explicit-input", wantOutput: "explicit-output",
		},
		{
			name:      "legacy attributes remain supported",
			attrs:     []attribute.KeyValue{attribute.String(ADKAttrLLMRequestName, "legacy-input"), attribute.String(ADKAttrLLMResponseName, "legacy-output")},
			wantInput: "legacy-input", wantOutput: "legacy-output",
		},
		{
			name:      "missing response",
			attrs:     []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, input)},
			wantInput: input,
		},
		{
			name: "capture disabled",
		},
		{
			name:  "empty messages",
			attrs: []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, ""), attribute.String(AttrGenAIOutputMessages, "")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "generate_content test", Attributes: tc.attrs, StartTime: time.Unix(1700000000, 0)}.Snapshot()}
			attrs := span.Attributes()
			assert.Equal(t, tc.wantInput, getStringAttrFromList(attrs, AttrInputValue, ""))
			assert.Equal(t, tc.wantOutput, getStringAttrFromList(attrs, AttrOutputValue, ""))
			// The native messages remain available to consumers of GenAI semconv.
			for _, key := range []string{AttrGenAIInputMessages, AttrGenAIOutputMessages} {
				assert.Equal(t, getStringAttrFromList(tc.attrs, key, ""), getStringAttrFromList(attrs, key, ""))
			}
			for _, key := range []string{AttrInputValue, AttrOutputValue} {
				count := 0
				for _, kv := range attrs {
					if string(kv.Key) == key {
						count++
					}
				}
				assert.LessOrEqual(t, count, 1, "duplicate %s", key)
			}
			wantEvents := 0
			if tc.wantInput != "" {
				wantEvents += 2
			}
			if tc.wantOutput != "" {
				wantEvents += 2
			}
			events := span.Events()
			assert.Len(t, events, wantEvents)
			for _, event := range events {
				switch event.Name {
				case EventGenAIContentPrompt:
					assert.Equal(t, tc.wantInput, getStringAttrFromList(event.Attributes, AttrInputValue, ""))
				case EventGenAIContentCompletion:
					assert.Equal(t, tc.wantOutput, getStringAttrFromList(event.Attributes, AttrOutputValue, ""))
				}
			}
		})
	}
}

func TestTranslatedNonLLMDoesNotMapMessages(t *testing.T) {
	span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{
		Name:       "invoke_agent test",
		Attributes: []attribute.KeyValue{attribute.String(AttrGenAIInputMessages, "input"), attribute.String(AttrGenAIOutputMessages, "output")},
	}.Snapshot()}
	assert.False(t, hasAttrFromList(span.Attributes(), AttrInputValue))
	assert.False(t, hasAttrFromList(span.Attributes(), AttrOutputValue))
	assert.Empty(t, span.Events())
}

func TestAppendLLMEventsFromAttributes_BuildsPromptAndCompletionEvents(t *testing.T) {
	attrs := []attribute.KeyValue{
		attribute.String(ADKAttrLLMRequestName, `{"role":"user","parts":[{"text":"hello"}]}`),
		attribute.String(ADKAttrLLMResponseName, `{"role":"model","parts":[{"text":"hi"}]}`),
	}

	out := appendLLMEventsFromAttributes(attrs, nil, time.Unix(1700000000, 0))
	assert.Len(t, out, 4)
	assert.Equal(t, EventGenAIUserMessage, out[0].Name)
	assert.Equal(t, EventGenAIContentPrompt, out[1].Name)
	assert.Equal(t, EventGenAIChoice, out[2].Name)
	assert.Equal(t, EventGenAIContentCompletion, out[3].Name)
}

func TestAppendLLMEventsFromAttributes_DeduplicatesExistingEvents(t *testing.T) {
	attrs := []attribute.KeyValue{
		attribute.String(AttrInputValue, `{"parts":[{"text":"hello"}]}`),
		attribute.String(AttrOutputValue, `{"parts":[{"text":"hi"}]}`),
	}
	base := []trace.Event{
		{Name: EventGenAIUserMessage},
		{Name: EventGenAIChoice},
	}

	out := appendLLMEventsFromAttributes(attrs, base, time.Unix(1700000000, 0))
	assert.Len(t, out, 4)
	assert.Equal(t, EventGenAIUserMessage, out[0].Name)
	assert.Equal(t, EventGenAIChoice, out[1].Name)
	assert.Equal(t, EventGenAIContentPrompt, out[2].Name)
	assert.Equal(t, EventGenAIContentCompletion, out[3].Name)
}
