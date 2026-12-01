package observability

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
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
	defer tp.Shutdown(t.Context())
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
