package observability

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"
)

type reviewClientOnly struct {
	model.LLM
	client *genai.Client
}

func (m reviewClientOnly) Client() *genai.Client { return m.client }

type reviewVariantOnly struct{ model.LLM }

func (reviewVariantOnly) GetGoogleLLMVariant() genai.Backend { return genai.BackendVertexAI }

func TestReviewWrapperDoesNotInventCapabilities(t *testing.T) {
	base := &wrapperTestModel{}
	client := &genai.Client{}
	for _, tc := range []struct {
		name            string
		llm             model.LLM
		client, variant bool
	}{
		{"plain", base, false, false},
		{"client-only", reviewClientOnly{base, client}, true, false},
		{"variant-only", reviewVariantOnly{base}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := WrapModel(tc.llm, ModelTelemetryConfig{})
			cp, hasClient := wrapped.(interface{ Client() *genai.Client })
			vp, hasVariant := wrapped.(interface{ GetGoogleLLMVariant() genai.Backend })
			require.Equal(t, tc.client, hasClient)
			require.Equal(t, tc.variant, hasVariant)
			if hasClient {
				require.Same(t, client, cp.Client())
			}
			if hasVariant {
				require.Equal(t, genai.BackendVertexAI, vp.GetGoogleLLMVariant())
			}
			require.Equal(t, base.Name(), wrapped.Name())
			require.Same(t, wrapped, WrapModel(wrapped, ModelTelemetryConfig{}))
		})
	}
}

func TestReviewWrapperPreservesGeminiCapabilities(t *testing.T) {
	for _, backend := range []genai.Backend{genai.BackendGeminiAPI, genai.BackendVertexAI} {
		t.Run(fmt.Sprint(backend), func(t *testing.T) {
			base, err := gemini.NewModel(t.Context(), "gemini-test", &genai.ClientConfig{APIKey: "synthetic", Backend: backend})
			require.NoError(t, err)
			originalClient := base.(interface{ Client() *genai.Client }).Client()
			wrapped := WrapModel(base, ModelTelemetryConfig{Provider: "google"})
			client, ok := wrapped.(interface{ Client() *genai.Client })
			require.True(t, ok, "wrapping removed ADK RunLive capability")
			require.Same(t, originalClient, client.Client())
			variant, ok := wrapped.(interface{ GetGoogleLLMVariant() genai.Backend })
			require.True(t, ok, "wrapping removed Google backend detection")
			require.Equal(t, backend, variant.GetGoogleLLMVariant())
			require.Same(t, wrapped, WrapModel(wrapped, ModelTelemetryConfig{}))
		})
	}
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
