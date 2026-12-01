package observability

import (
	"errors"
	"iter"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestTraceModelCallBeforeADKSpanEnds(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(map[bool]string{false: "nonstream", true: "stream"}[streaming], func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			defer tp.Shutdown(t.Context())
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
			defer tp.Shutdown(t.Context())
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
			defer tp.Shutdown(t.Context())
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
