package observability

import (
	"context"
	"encoding/json"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/genai"
	"strings"
	"testing"
)

func TestAgentInputImageEvents(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer tp.Shutdown(context.Background())
	_, span := tp.Tracer("test").Start(context.Background(), "invocation")
	content := &genai.Content{Role: "user", Parts: []*genai.Part{
		{Text: "hello"}, {FileData: &genai.FileData{FileURI: "https://example.com/cat.jpg", MIMEType: "image/jpeg", DisplayName: "cat.jpg"}},
		{InlineData: &genai.Blob{MIMEType: "image/png", DisplayName: "chart.png", Data: []byte("png-bytes")}},
	}}
	setAgentInputContent(span, content)
	span.End()
	recorded := recorder.Ended()[0]
	require.False(t, hasAttrFromList(recorded.Attributes(), AttrInputValue))
	require.Len(t, recorded.Events(), 3)
	events := recorded.Events()
	require.Equal(t, "hello", getStringAttrFromList(events[0].Attributes, "parts.0.content", ""))
	require.Equal(t, "https://example.com/cat.jpg", getStringAttrFromList(events[1].Attributes, "parts.1.image_url.url", ""))
	require.True(t, strings.HasPrefix(getStringAttrFromList(events[2].Attributes, "parts.2.image_url.url", ""), "data:image/png;base64,"))
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(getStringAttrFromList(recorded.Attributes(), AttrGenAIInput, "")), &decoded))
	require.Equal(t, "user", decoded["role"])
}
func TestSerializeAgentContentNil(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	require.Empty(t, serializeAgentInput(nil))
	require.Empty(t, serializeAgentOutput(nil))
}
