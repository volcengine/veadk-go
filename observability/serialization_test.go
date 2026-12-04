package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/genai"
)

func TestAgentInputImageEvents(t *testing.T) {
	t.Setenv(captureContentEnv, "SPAN_ONLY")
	t.Setenv(traceContentEnv, "")
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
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
	require.Equal(t, "chart.png", getStringAttrFromList(events[2].Attributes, "parts.2.image_url.url", ""))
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

func TestReviewSDKJSONPreservesBusinessNumbers(t *testing.T) {
	content := &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "lookup", Args: map[string]any{
		"recordId": int64(9007199254740993), "nestedData": map[string]any{"unsignedId": uint64(18446744073709551615), "negativeId": int64(-9007199254740993)}, "decimalValue": json.Number("1234567890.123456789"),
	}}}}}
	encoded, err := marshalPythonSDK(content)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var parsed map[string]any
	require.NoError(t, decoder.Decode(&parsed))
	args := parsed["parts"].([]any)[0].(map[string]any)["function_call"].(map[string]any)["args"].(map[string]any)
	require.Equal(t, "9007199254740993", args["recordId"].(json.Number).String())
	nested := args["nestedData"].(map[string]any)
	require.Equal(t, "18446744073709551615", nested["unsignedId"].(json.Number).String())
	require.Equal(t, "-9007199254740993", nested["negativeId"].(json.Number).String())
	require.Equal(t, "1234567890.123456789", args["decimalValue"].(json.Number).String())
}
