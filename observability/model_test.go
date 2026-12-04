package observability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	vemodel "github.com/volcengine/veadk-go/v2/model"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"
)

type wrapperTestModel struct {
	generate func(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error]
}

func (*wrapperTestModel) Name() string { return "configured" }
func (m *wrapperTestModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return m.generate(ctx, req, stream)
}

func TestModelWrapperTransparentWithoutRecording(t *testing.T) {
	req := &model.LLMRequest{Model: "rewritten"}
	response := &model.LLMResponse{Content: genai.NewContentFromText("ok", "model")}
	wantErr := errors.New("model failure")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	base := &wrapperTestModel{generate: func(got context.Context, gotReq *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
		require.Same(t, req, gotReq)
		require.Equal(t, ctx, got)
		require.ErrorIs(t, got.Err(), context.Canceled)
		require.True(t, stream)
		return func(yield func(*model.LLMResponse, error) bool) { yield(response, wantErr) }
	}}
	wrapped := WrapModel(base, ModelTelemetryConfig{RequestModel: "configured"})
	for got, err := range wrapped.GenerateContent(ctx, req, true) {
		require.Same(t, response, got)
		require.Same(t, wantErr, err)
	}
	require.Equal(t, "rewritten", req.Model)
	require.Same(t, wrapped, WrapModel(wrapped, ModelTelemetryConfig{}))
}

func TestModelWrapperRecordsBeforeYieldWithoutChangingModel(t *testing.T) {
	t.Setenv(traceContentEnv, "true")
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
	ctx, span := tp.Tracer("test").Start(t.Context(), "call_llm")
	req := &model.LLMRequest{Model: "rewritten", Contents: genai.Text("hello")}
	base := &wrapperTestModel{generate: func(_ context.Context, got *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
		require.Same(t, req, got)
		require.Equal(t, "rewritten", got.Model)
		return func(yield func(*model.LLMResponse, error) bool) {
			if !yield(&model.LLMResponse{Partial: true, Content: genai.NewContentFromText("o", "model")}, nil) {
				return
			}
			yield(&model.LLMResponse{Content: genai.NewContentFromText("ok", "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 20, CandidatesTokenCount: 8, TotalTokenCount: 0}}, nil)
		}
	}}
	wrapped := WrapModel(base, ModelTelemetryConfig{Provider: "ark", ServerAddress: "https://model.example", RequestModel: "configured"})
	for resp, err := range wrapped.GenerateContent(ctx, req, true) {
		require.NoError(t, err)
		if !resp.Partial {
			// ADK ends the span here, before running AfterModel callbacks.
			span.End()
		}
	}
	require.Len(t, recorder.Ended(), 1)
	attrs := recorder.Ended()[0].Attributes()
	require.Equal(t, "configured", getStringAttrFromList(attrs, AttrGenAIRequestModel, ""))
	require.Equal(t, "configured", getStringAttrFromList(attrs, AttrGenAIResponseModel, ""))
	require.Equal(t, int64(0), getIntAttrFromList(attrs, AttrGenAIUsageTotalTokens, -1))
	require.Equal(t, "rewritten", req.Model)
}

func TestModelTracingExporterSelection(t *testing.T) {
	for _, tc := range []struct {
		selection, sdk string
		enabled        bool
	}{
		{"none", "", false}, {"otlp", "", true}, {"console", "", true},
		{"otlp", "true", false}, {"unknown", "", false},
	} {
		t.Run(tc.selection+tc.sdk, func(t *testing.T) {
			t.Setenv("OTEL_TRACES_EXPORTER", tc.selection)
			t.Setenv("OTEL_SDK_DISABLED", tc.sdk)
			require.Equal(t, tc.enabled, ModelTracingConfigured())
		})
	}
}

func TestTraceModelCallBeforeADKSpanEnds(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(map[bool]string{false: "nonstream", true: "stream"}[streaming], func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
			ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content requested")
			temperature, topP := float32(0), float32(0.8)
			req := &model.LLMRequest{Model: "requested", Config: &genai.GenerateContentConfig{MaxOutputTokens: 128, Temperature: &temperature, TopP: &topP}}
			usage := &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 20, CandidatesTokenCount: 8, ThoughtsTokenCount: 3, TotalTokenCount: 35, CachedContentTokenCount: 5}
			final := &model.LLMResponse{UsageMetadata: usage, CustomMetadata: map[string]any{"response_model": "resolved"}, FinishReason: genai.FinishReasonStop}
			responses := func(yield func(*model.LLMResponse, error) bool) {
				if streaming && !yield(&model.LLMResponse{Partial: true}, nil) {
					return
				}
				yield(final, nil)
			}
			count := 0
			for response, err := range TraceModelCall(ctx, req, "configured-default", "ark", streaming, responses) {
				require.NoError(t, err)
				count++
				if !response.Partial {
					// ADK overwrites usage and ends its span before model callbacks.
					span.SetAttributes(attribute.Int64(AttrGenAIUsageOutputTokens, 11), attribute.Int64("gen_ai.usage.reasoning.output_tokens", 3))
					span.End()
				}
			}
			require.Equal(t, 1+map[bool]int{false: 0, true: 1}[streaming], count)
			require.Len(t, recorder.Ended(), 1)
			attrs := (&translatedSpan{ReadOnlySpan: recorder.Ended()[0]}).Attributes()
			require.Equal(t, "requested", getStringAttrFromList(attrs, AttrGenAIRequestModel, ""))
			require.Equal(t, "requested", getStringAttrFromList(attrs, AttrGenAIResponseModel, ""))
			require.Equal(t, "ark", getStringAttrFromList(attrs, AttrGenAISystem, ""))
			require.Equal(t, "chat", getStringAttrFromList(attrs, AttrGenAIRequestType, ""))
			require.Equal(t, int64(20), getIntAttrFromList(attrs, AttrGenAIUsageInputTokens, -1))
			require.Equal(t, int64(8), getIntAttrFromList(attrs, AttrGenAIUsageOutputTokens, -1))
			// Response total is authoritative even when it differs from input+output.
			require.Equal(t, int64(35), getIntAttrFromList(attrs, AttrGenAIUsageTotalTokens, -1))
			require.Equal(t, int64(5), getIntAttrFromList(attrs, AttrGenAIUsageCacheReadInputTokens, -1))
			require.Equal(t, int64(128), getIntAttrFromList(attrs, AttrGenAIRequestMaxTokens, -1))
			require.True(t, hasAttrFromList(attrs, AttrGenAIRequestTemperature))
		})
	}
}

func TestTraceModelCallModelAttribution(t *testing.T) {
	for _, tc := range []struct{ request, configured, want string }{
		{"rewritten", "default", "rewritten"},
		{"", "default", "default"},
		{"", "", "<unknown_model_name>"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
			ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content test")
			response := &model.LLMResponse{CustomMetadata: map[string]any{"response_model": "server-resolved"}}
			responses := func(yield func(*model.LLMResponse, error) bool) { yield(response, nil) }
			for _, err := range TraceModelCall(ctx, &model.LLMRequest{Model: tc.request}, tc.configured, "test", false, responses) {
				require.NoError(t, err)
			}
			span.End()
			attrs := recorder.Ended()[0].Attributes()
			require.Equal(t, tc.want, getStringAttrFromList(attrs, AttrGenAIRequestModel, ""))
			require.Equal(t, tc.want, getStringAttrFromList(attrs, AttrGenAIResponseModel, ""))
			require.Equal(t, "chat", getStringAttrFromList(attrs, AttrGenAIRequestType, ""))
			require.Equal(t, "server-resolved", response.CustomMetadata["response_model"])
		})
	}
}

func TestTraceModelCallUnknownAndZeroUsage(t *testing.T) {
	for _, tc := range []struct {
		name      string
		response  *model.LLMResponse
		err       error
		wantUsage bool
	}{
		{name: "unknown", response: &model.LLMResponse{}},
		{name: "nil response"},
		{name: "error", response: &model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, err: errors.New("model failed")},
		{name: "explicit zero", response: &model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, wantUsage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
			ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content test")
			responses := iter.Seq2[*model.LLMResponse, error](func(yield func(*model.LLMResponse, error) bool) { yield(tc.response, tc.err) })
			for response, err := range TraceModelCall(ctx, nil, "test", "openai", false, responses) {
				require.Same(t, tc.response, response)
				require.Equal(t, tc.err, err)
			}
			span.End()
			attrs := (&translatedSpan{ReadOnlySpan: recorder.Ended()[0]}).Attributes()
			for _, key := range []string{AttrGenAIUsageInputTokens, AttrGenAIUsageOutputTokens, AttrGenAIUsageTotalTokens, AttrGenAIUsageCacheReadInputTokens} {
				require.Equal(t, tc.wantUsage, hasAttrFromList(attrs, key), key)
				if tc.wantUsage {
					require.Equal(t, int64(0), getIntAttrFromList(attrs, key, -1))
				}
			}
		})
	}
}

func TestTranslatedADKUsageKeys(t *testing.T) {
	for _, output := range []int64{0, 8} {
		span := &translatedSpan{ReadOnlySpan: tracetest.SpanStub{Name: "generate_content test", Attributes: []attribute.KeyValue{
			attribute.Int64(AttrGenAIUsageInputTokens, 20), attribute.Int64(AttrGenAIUsageOutputTokens, output),
			attribute.Int64("gen_ai.usage.cache_read.input_tokens", 0),
		}}.Snapshot()}
		attrs := span.Attributes()
		require.Equal(t, int64(20)+output, getIntAttrFromList(attrs, AttrGenAIUsageTotalTokens, -1))
		require.Equal(t, int64(0), getIntAttrFromList(attrs, AttrGenAIUsageCacheReadInputTokens, -1))
		require.False(t, hasAttrFromList(attrs, AttrGenAIUsageCacheCreationInputTokens))
	}
}

func TestRequestDeclarationsWithoutContentCapture(t *testing.T) {
	t.Setenv(traceContentEnv, "false")
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
	ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content configured")
	SetModelServerAddress(ctx, "https://model.example/api/v3")
	zero := float32(0)
	req := &model.LLMRequest{Model: "configured", Config: &genai.GenerateContentConfig{MaxOutputTokens: 128, Temperature: &zero, Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{
		{Name: "weather", Description: "lookup", ParametersJsonSchema: map[string]any{"type": "object", "properties": map[string]any{"userKey": map[string]any{"type": "string"}}}},
		{Name: "time", Parameters: &genai.Schema{Type: genai.TypeObject}},
	}}}}}
	responses := func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, nil)
	}
	for range TraceModelCall(ctx, req, "configured", "ark", false, responses) {
	}
	span.End()
	attrs := (&translatedSpan{ReadOnlySpan: recorder.Ended()[0]}).Attributes()
	require.Equal(t, "https://model.example/api/v3", getStringAttrFromList(attrs, "server.address", ""))
	require.Equal(t, "weather", getStringAttrFromList(attrs, "gen_ai.request.functions.0.name", ""))
	require.JSONEq(t, `{"type":"object","properties":{"userKey":{"type":"string"}}}`, getStringAttrFromList(attrs, "gen_ai.request.functions.0.parameters", ""))
	require.JSONEq(t, `{"type":"OBJECT"}`, getStringAttrFromList(attrs, "gen_ai.request.functions.1.parameters", ""))
	require.Equal(t, "<no_stop_reason_provided>", getStringAttrFromList(attrs, AttrGenAIResponseStopReason, ""))
	require.Equal(t, "<no_finish_reason_provided>", getStringAttrFromList(attrs, AttrGenAIResponseFinishReason, ""))
	require.Equal(t, int64(0), getIntAttrFromList(attrs, AttrGenAIUsageTotalTokens, -1))
}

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

func TestAdapterModelTelemetry(t *testing.T) {
	for _, provider := range []string{"openai", "ark"} {
		for _, stream := range []bool{false, true} {
			for _, requestName := range []string{"", "requested", "rewritten"} {
				expectedModel := "requested"
				t.Run(fmt.Sprintf("%s/stream=%t/request=%s", provider, stream, requestName), func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var req struct {
							Model  string `json:"model"`
							Stream bool   `json:"stream"`
						}
						if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != expectedModel || req.Stream != stream {
							http.Error(w, "unexpected model request", 400)
							return
						}
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							fmt.Fprint(w, "data: {\"id\":\"test\",\"model\":\"resolved\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":8,\"total_tokens\":35,\"prompt_tokens_details\":{\"cached_tokens\":5}}}\n\ndata: [DONE]\n\n")
						} else {
							w.Header().Set("Content-Type", "application/json")
							fmt.Fprint(w, `{"id":"test","model":"resolved","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":35,"prompt_tokens_details":{"cached_tokens":5}}}`)
						}
					}))
					defer server.Close()
					var llm model.LLM
					var err error
					if provider == "ark" {
						llm, err = vemodel.NewArkModel(context.Background(), "requested", &vemodel.ArkClientConfig{APIKey: "synthetic", BaseURL: server.URL})
					} else {
						llm, err = vemodel.NewOpenAIModel(context.Background(), "requested", &vemodel.ClientConfig{APIKey: "synthetic", BaseURL: server.URL})
					}
					require.NoError(t, err)
					llm = WrapModel(llm, ModelTelemetryConfig{Provider: provider, ServerAddress: server.URL, RequestModel: llm.Name()})
					recorder := tracetest.NewSpanRecorder()
					tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
					t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
					ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content requested")
					for _, err := range llm.GenerateContent(ctx, &model.LLMRequest{Model: requestName, Contents: genai.Text("hello")}, stream) {
						require.NoError(t, err)
					}
					span.End()
					require.Len(t, recorder.Ended(), 1)
					attrs := make(map[string]attribute.Value)
					for _, kv := range recorder.Ended()[0].Attributes() {
						attrs[string(kv.Key)] = kv.Value
					}
					require.Equal(t, provider, attrs["gen_ai.system"].AsString())
					require.Equal(t, expectedModel, attrs["gen_ai.request.model"].AsString())
					require.Equal(t, expectedModel, attrs["gen_ai.response.model"].AsString())
					require.Equal(t, "chat", attrs["gen_ai.request.type"].AsString())
					require.Equal(t, server.URL, attrs["server.address"].AsString())
					require.Equal(t, int64(20), attrs["gen_ai.usage.input_tokens"].AsInt64())
					require.Equal(t, int64(8), attrs["gen_ai.usage.output_tokens"].AsInt64())
					require.Equal(t, int64(35), attrs["gen_ai.usage.total_tokens"].AsInt64())
					require.Equal(t, int64(5), attrs["gen_ai.usage.cache_read_input_tokens"].AsInt64())
				})
			}
		}
	}
}
