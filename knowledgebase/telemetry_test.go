// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd. and/or its affiliates.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package knowledgebase

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/integrations/ve_sign"
	"github.com/volcengine/veadk-go/v2/integrations/ve_tos"
	"github.com/volcengine/veadk-go/v2/integrations/ve_viking"
	"github.com/volcengine/veadk-go/v2/integrations/ve_viking/viking_knowledge"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/local_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/opensearch_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/redis_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/backend/viking_knowledge_backend"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"github.com/volcengine/veadk-go/v2/observability"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/session"
)

const (
	retrievalDuration = "gen_ai.retrieval.duration"
	clientDuration    = "knowledge.client.operation.duration"
	emptySearch       = `{"code":0,"data":{"result_list":[]}}`
)

type searchSignals struct {
	*tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func collectSearch(t *testing.T, sampler sdktrace.Sampler, opts ...sdkmetric.Option) searchSignals {
	t.Helper()
	return collectSearchWithSpanLimit(t, sampler, "-1", opts...)
}

func collectSearchWithSpanLimit(t *testing.T, sampler sdktrace.Sampler, limit string, opts ...sdkmetric.Option) searchSignals {
	t.Helper()
	return collectSearchWithProcessor(t, sampler, limit, nil, opts...)
}

func collectSearchWithProcessor(t *testing.T, sampler sdktrace.Sampler, limit string, processor sdktrace.SpanProcessor, opts ...sdkmetric.Option) searchSignals {
	t.Helper()
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT", "")
	t.Setenv("OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT", "true")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", limit)
	t.Setenv("OTEL_ATTRIBUTE_VALUE_LENGTH_LIMIT", "-1")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT", "128")
	s := searchSignals{tracetest.NewSpanRecorder(), sdkmetric.NewManualReader()}
	previousTP, previousMP := otel.GetTracerProvider(), otel.GetMeterProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler), sdktrace.WithSpanProcessor(observability.NewVeADKSpanProcessor()))
	if processor != nil {
		tp.RegisterSpanProcessor(processor)
	}
	tp.RegisterSpanProcessor(s.SpanRecorder)
	mp := sdkmetric.NewMeterProvider(append(opts, sdkmetric.WithReader(s.reader))...)
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previousTP)
		otel.SetMeterProvider(previousMP)
		require.NoError(t, tp.Shutdown(context.Background()))
		require.NoError(t, mp.Shutdown(context.Background()))
	})
	return s
}

func (s searchSignals) durations(t *testing.T) map[string]metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var metrics metricdata.ResourceMetrics
	require.NoError(t, s.reader.Collect(t.Context(), &metrics))
	result := map[string]metricdata.HistogramDataPoint[float64]{}
	for _, scope := range metrics.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != retrievalDuration && m.Name != clientDuration {
				continue
			}
			require.Equal(t, "s", m.Unit)
			require.NotContains(t, result, m.Name)
			pts := m.Data.(metricdata.Histogram[float64]).DataPoints
			require.Len(t, pts, 1)
			p := pts[0]
			allowed := map[attribute.Key]bool{"gen_ai.operation.name": true, "error.type": true}
			if m.Name == retrievalDuration {
				allowed["veadk.knowledge.backend"] = true
				assert.Equal(t, []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}, p.Bounds)
			} else {
				for _, key := range []attribute.Key{"gen_ai.system", "gen_ai.operation.type", "gen_ai.knowledge.collection", "instrumentation_source"} {
					allowed[key] = true
				}
				assert.Len(t, p.Bounds, 14)
				for i, bound := range p.Bounds {
					assert.Equal(t, math.Ldexp(0.01, i), bound)
				}
			}
			for _, kv := range p.Attributes.ToSlice() {
				assert.True(t, allowed[kv.Key], "unexpected metric label %q", kv.Key)
			}
			result[m.Name] = p
		}
	}
	return result
}

func searchAttrs(span sdktrace.ReadOnlySpan) map[string]any {
	attrs := map[string]any{}
	for _, attr := range span.Attributes() {
		attrs[string(attr.Key)] = attr.Value.AsInterface()
	}
	return attrs
}

// Keep the pre-context call signature as a compile-time compatibility check.
type legacySearcher interface {
	Search(string, ...map[string]any) ([]ktypes.KnowledgeEntry, error)
}

func TestBackendSearchRecordsRetrieval(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	kb, err := NewKnowledgeBase(ktypes.LocalBackend)
	require.NoError(t, err)
	var legacy legacySearcher = kb.Backend
	hits, err := legacy.Search("query", map[string]any{"top_k": 7})
	require.NoError(t, err)
	require.Empty(t, hits)
	require.Len(t, s.Ended(), 1)
	span := s.Ended()[0]
	assert.Equal(t, "retrieval", span.Name())
	assert.False(t, span.Parent().IsValid())
	attrs := searchAttrs(span)
	assert.Equal(t, int64(7), attrs["gen_ai.retrieval.top_k"])
	assert.Equal(t, int64(0), attrs["veadk.retrieval.result_count"])
	assert.Equal(t, "[]", attrs["gen_ai.retrieval.documents"])
	assert.Equal(t, "local", attrs["veadk.knowledge.backend"])
	require.Equal(t, uint64(1), s.durations(t)[retrievalDuration].Count)
}

func TestLegacyLocalSearchStillReturnsMatches(t *testing.T) {
	kb, err := NewKnowledgeBase(ktypes.LocalBackend)
	require.NoError(t, err)
	require.NoError(t, kb.Backend.AddFromText([]string{"an offline fixture"}))
	var old legacySearcher = kb.Backend
	hits, err := old.Search("offline")
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, "an offline fixture", hits[0].Content)
}

func TestLocalSearchCanceledBeforeTextScan(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	kb, err := NewKnowledgeBase(ktypes.LocalBackend)
	require.NoError(t, err)
	require.NoError(t, kb.Backend.AddFromText([]string{"an offline fixture"}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	hits, err := kb.Search(ctx, "offline")
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, hits)
	require.Len(t, s.Ended(), 1)
	attrs := searchAttrs(s.Ended()[0])
	assert.Equal(t, "Canceled", attrs["error.type"])
	assert.NotContains(t, attrs, "gen_ai.retrieval.documents")
	assert.NotContains(t, attrs, "veadk.retrieval.result_count")
	dp := s.durations(t)[retrievalDuration]
	kind, _ := dp.Attributes.Value("error.type")
	assert.Equal(t, "Canceled", kind.AsString())
}

func TestLegacyBlankSearchOnNilBackend(t *testing.T) {
	for _, backend := range []any{
		(*local_knowledge_backend.LocalKnowledgeBackend)(nil),
		(*redis_knowledge_backend.RedisKnowledgeBackend)(nil),
		(*opensearch_knowledge_backend.OpenSearchKnowledgeBackend)(nil),
	} {
		kb, err := NewKnowledgeBase(backend)
		require.NoError(t, err)
		var old legacySearcher = kb.Backend
		assert.NotPanics(t, func() {
			hits, err := old.Search(" ")
			assert.NoError(t, err)
			assert.Equal(t, []ktypes.KnowledgeEntry{}, hits)
		})
	}
}

type overridingSearch struct {
	*local_knowledge_backend.LocalKnowledgeBackend
	search func(string, ...map[string]any) ([]ktypes.KnowledgeEntry, error)
}

func (b *overridingSearch) Search(query string, opts ...map[string]any) ([]ktypes.KnowledgeEntry, error) {
	return b.search(query, opts...)
}

func TestCustomBackendKeepsOverrideResultsAndLimits(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	query := strings.Repeat("查", 1300)
	options := map[string]any{"filter": "private"}
	docs := make([]ktypes.KnowledgeEntry, 21)
	docs[0] = ktypes.KnowledgeEntry{Content: strings.Repeat("字", 1200), Metadata: []map[string]any{{"id": strings.Repeat("x", 257), "score": math.Inf(1), "filter": "private"}}}
	docs[1] = ktypes.KnowledgeEntry{Content: "hidden", Metadata: []map[string]any{{"id": "kept", "score": json.Number("0")}}}
	longScore := json.Number("0." + strings.Repeat("0", 4096))
	docs[2] = ktypes.KnowledgeEntry{Metadata: []map[string]any{{"id": "bounded", "score": longScore}}}
	atLimit := json.Number("0.5" + strings.Repeat("0", 253))
	docs[3] = ktypes.KnowledgeEntry{Metadata: []map[string]any{{"score": atLimit}}}
	docs[4] = ktypes.KnowledgeEntry{Metadata: []map[string]any{{"score": atLimit + "0"}}}
	calls := 0
	kb, err := NewKnowledgeBase(&overridingSearch{search: func(q string, opts ...map[string]any) ([]ktypes.KnowledgeEntry, error) {
		calls++
		require.Equal(t, query, q)
		require.Equal(t, []map[string]any{options}, opts)
		return docs, nil
	}})
	require.NoError(t, err)
	results, err := kb.Search(t.Context(), query, options)
	require.NoError(t, err)
	require.Same(t, &docs[0], &results[0])
	require.Equal(t, 1, calls)
	require.Len(t, s.Ended(), 1)
	attrs := searchAttrs(s.Ended()[0])
	assert.Equal(t, "custom", attrs["veadk.knowledge.backend"])
	assert.Equal(t, strings.Repeat("查", 1024), attrs["gen_ai.retrieval.query.text"])
	assert.Equal(t, int64(21), attrs["veadk.retrieval.result_count"])
	var preview []map[string]any
	require.NoError(t, json.Unmarshal([]byte(attrs["gen_ai.retrieval.documents"].(string)), &preview))
	require.Len(t, preview, 20)
	assert.Equal(t, map[string]any{"content": strings.Repeat("字", 1024)}, preview[0])
	assert.Equal(t, map[string]any{"id": "kept", "score": float64(0)}, preview[1])
	assert.Equal(t, map[string]any{"id": "bounded"}, preview[2])
	assert.Equal(t, float64(0.5), preview[3]["score"])
	assert.NotContains(t, preview[4], "score")
	assert.Equal(t, longScore, results[2].Metadata[0]["score"])
}

type vikingTransport func(*http.Request) (*http.Response, error)

func (f vikingTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// Exercise the real request builder, body decoder, and tool-facing backend.
// The transport intercepts every call, including constructor validation.
func signedSearch(t *testing.T, send vikingTransport) *KnowledgeBase {
	t.Helper()
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: vikingTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == viking_knowledge.CollectionInfoPath {
			return reply(200, `{"code":0}`)
		}
		if req.URL.Path != viking_knowledge.SearchKnowledgePath {
			return nil, errors.New("unexpected operation")
		}
		return send(req)
	})}
	cfg := &viking_knowledge_backend.Config{Index: "test_collection", AK: "sample", SK: "sample", Region: "cn-beijing", Project: "default", TosConfig: &ve_tos.Config{Endpoint: "https://test.invalid", Bucket: "test-knowledge", Region: "cn-beijing"}}
	kb, err := NewKnowledgeBase(ktypes.VikingBackend, WithBackendConfig(cfg))
	require.NoError(t, err)
	return kb
}

type knowledgeCaller struct{ agent.StrictContextMock }

func (*knowledgeCaller) Session() session.Session { return nil }
func (*knowledgeCaller) Agent() agent.Agent       { return nil }
func (*knowledgeCaller) SessionID() string        { return "session-1" }
func (*knowledgeCaller) UserID() string           { return "user-1" }
func (*knowledgeCaller) InvocationID() string     { return "invocation-1" }
func (*knowledgeCaller) AppName() string          { return "app-1" }
func (*knowledgeCaller) AgentName() string        { return "agent-1" }

func currentKnowledgeCaller(t *testing.T) *knowledgeCaller {
	t.Helper()
	// Values saved by the previous invocation must not override the active ADK caller.
	stale := context.WithValue(t.Context(), observability.ContextKeyAgentName, "previous")
	stale = context.WithValue(stale, observability.ContextKeySessionID, "old-session")
	stale = context.WithValue(stale, observability.ContextKeyUserID, "old-user")
	stale = context.WithValue(stale, observability.ContextKeyAppName, "old-app")
	stale = context.WithValue(stale, observability.ContextKeyInvocationID, "old-invocation")
	return &knowledgeCaller{agent.NewStrictContextMock(stale)}
}

type dropRetrievalSampler struct {
	sdktrace.Sampler
	parent trace.SpanContext
}

func (s *dropRetrievalSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if p.Name == "retrieval" {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	if p.Kind == trace.SpanKindClient {
		s.parent = trace.SpanContextFromContext(p.ParentContext)
	}
	return s.Sampler.ShouldSample(p)
}

func TestVikingClientAfterDroppedRetrieval(t *testing.T) {
	sampler := &dropRetrievalSampler{Sampler: sdktrace.AlwaysSample()}
	s := collectSearch(t, sampler)
	ctx := currentKnowledgeCaller(t)
	kb := signedSearch(t, func(req *http.Request) (*http.Response, error) {
		assert.Empty(t, req.Header.Get("Baggage"))
		assert.Zero(t, baggage.FromContext(req.Context()).Len())
		return reply(200, emptySearch)
	})
	_, err := kb.Search(ctx, "query")
	require.NoError(t, err)
	require.Len(t, s.Ended(), 1)
	client := s.Ended()[0]
	require.Equal(t, "knowledge_search_knowledge", client.Name())
	require.True(t, client.SpanContext().IsSampled())
	require.True(t, sampler.parent.IsValid())
	assert.False(t, sampler.parent.IsSampled())
	assert.Equal(t, sampler.parent.SpanID(), client.Parent().SpanID())
	assert.Equal(t, sampler.parent.TraceID(), client.SpanContext().TraceID())
	attrs := searchAttrs(client)
	assert.Equal(t, ctx.SessionID(), attrs[observability.AttrGenAISessionID])
	assert.Equal(t, ctx.UserID(), attrs[observability.AttrGenAIUserID])
	assert.Equal(t, ctx.InvocationID(), attrs[observability.AttrGenAIInvocationID])
	assert.Equal(t, ctx.AppName(), attrs[observability.AttrGenAIAppName])
	assert.Equal(t, ctx.AgentName(), attrs[observability.AttrGenAIAgentName])
	durations := s.durations(t)
	assert.Equal(t, uint64(1), durations[clientDuration].Count)
	assert.Equal(t, uint64(1), durations[retrievalDuration].Count)
}

func TestSampledRetrievalCallerOnlyAppliesToDirectChild(t *testing.T) {
	checkRetrievalCallerScope(t, sdktrace.AlwaysSample())
}

func TestDroppedRetrievalCallerOnlyAppliesToDirectChild(t *testing.T) {
	checkRetrievalCallerScope(t, &dropRetrievalSampler{Sampler: sdktrace.AlwaysSample()})
}

func checkRetrievalCallerScope(t *testing.T, sampler sdktrace.Sampler) {
	t.Helper()
	s := collectSearchWithSpanLimit(t, sampler, "8")
	client := offlineVikingClient(t, emptySearch)
	ctx, finish := observability.StartKnowledgeRetrieval(currentKnowledgeCaller(t), ktypes.VikingBackend, "query", 1)
	var hits []ktypes.KnowledgeEntry
	var err error
	defer finish(&hits, &err)
	trace.SpanFromContext(ctx).SetAttributes(attribute.String(observability.AttrGenAISessionID, "changed"))
	// Matching just one ID must not inherit the saved retrieval caller.
	retrieval := trace.SpanContextFromContext(ctx)
	for i, parent := range []trace.SpanContext{
		retrieval.WithSpanID(trace.SpanID{1}),
		retrieval.WithTraceID(trace.TraceID{1}),
	} {
		other := trace.ContextWithSpanContext(ctx, parent)
		other = context.WithValue(other, observability.ContextKeySessionID, "other")
		_, err = client.SearchKnowledgeWithContext(other, "query", 1, false, 0, nil)
		require.NoError(t, err)
		require.Len(t, s.Ended(), i+1)
		assert.True(t, parent.Equal(s.Ended()[i].Parent()))
		assert.Equal(t, "other", searchAttrs(s.Ended()[i])[observability.AttrGenAISessionID])
	}
}

func TestVikingClientRetrievalIdentityEdits(t *testing.T) {
	for _, tc := range []struct {
		name, limit string
		sampler     sdktrace.Sampler
		recorded    bool
	}{
		{"sampled", "-1", sdktrace.AlwaysSample(), true},
		{"sampled_limit_8", "8", sdktrace.AlwaysSample(), true},
		{"dropped_limit_8", "8", &dropRetrievalSampler{Sampler: sdktrace.AlwaysSample()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := collectSearchWithSpanLimit(t, tc.sampler, tc.limit)
			client := offlineVikingClient(t, emptySearch)
			ctx := context.WithValue(t.Context(), observability.ContextKeyUserID, "original-user")
			ctx = context.WithValue(ctx, observability.ContextKeyAgentName, "agent")
			ctx = context.WithValue(ctx, observability.ContextKeyInvocationID, "private")
			ctx, finish := observability.StartKnowledgeRetrieval(ctx, ktypes.VikingBackend, "query", 1)
			parent := trace.SpanFromContext(ctx)
			require.Equal(t, tc.recorded, parent.IsRecording())
			caller := &knowledgeCaller{agent.NewStrictContextMock(ctx)}
			search := func() {
				t.Helper()
				_, err := client.SearchKnowledgeWithContext(caller, "query", 1, false, 0, nil)
				require.NoError(t, err)
			}
			search()
			parent.SetAttributes(
				attribute.String(observability.AttrGenAIUserID, "anon"),
				attribute.String(observability.AttrUserID, "anon"),
				attribute.String(observability.AttrGenAISessionID, "s2"),
				attribute.String(observability.AttrAgentNameDot, "masked"),
				attribute.String(observability.AttrGenAIInvocationID, observability.FallbackInvocationID),
				// At limit 8 this is indistinguishable from the starting placeholder.
				attribute.String(observability.AttrGenAIAppName, "<unknown-new-app>"),
			)
			search()
			var hits []ktypes.KnowledgeEntry
			var err error
			finish(&hits, &err)

			spans := s.Ended()
			require.GreaterOrEqual(t, len(spans), 2)
			for _, span := range spans[:2] {
				require.Equal(t, "knowledge_search_knowledge", span.Name())
				assert.True(t, parent.SpanContext().Equal(span.Parent()))
			}
			before, after := searchAttrs(spans[0]), searchAttrs(spans[1])
			original := "original-user"
			if tc.limit == "8" {
				original = "original"
			}
			assert.Equal(t, original, before[observability.AttrGenAIUserID])
			assert.Equal(t, original, before[observability.AttrUserID])
			assert.Equal(t, caller.AppName(), before[observability.AttrGenAIAppName])
			if tc.recorded {
				require.Len(t, spans, 3)
				for _, key := range []string{observability.AttrGenAIUserID, observability.AttrUserID} {
					assert.Equal(t, "anon", searchAttrs(spans[2])[key])
					assert.Equal(t, "anon", after[key])
				}
				assert.Equal(t, "s2", after[observability.AttrGenAISessionID])
				assert.Equal(t, "s2", after[observability.AttrSessionID])
				assert.Equal(t, "masked", after[observability.AttrGenAIAgentName])
				assert.Equal(t, "masked", after[observability.AttrAgentNameDot])
				if tc.limit == "8" {
					assert.Equal(t, caller.AppName(), after[observability.AttrGenAIAppName])
					assert.Equal(t, "<unknown", after[observability.AttrGenAIInvocationID])
				} else {
					assert.Equal(t, "<unknown-new-app>", after[observability.AttrGenAIAppName])
					assert.Equal(t, observability.FallbackInvocationID, after[observability.AttrGenAIInvocationID])
				}
			} else {
				require.Len(t, spans, 2)
				assert.Equal(t, before, after)
			}
			assert.Zero(t, baggage.FromContext(caller).Len())
			durations := s.durations(t)
			assert.Equal(t, uint64(2), durations[clientDuration].Count)
			assert.Equal(t, uint64(1), durations[retrievalDuration].Count)
		})
	}
}

func TestVikingClientClearedParentUser(t *testing.T) {
	for _, limit := range []string{"-1", "8"} {
		for _, tc := range []struct {
			name, edit, want string
			reattach, adk    bool
		}{
			{"original", "", "", false, false},
			{"original_adk", "", "", false, true},
			{"reattached", "", "", true, false},
			{"reattached_adk", "", "", true, true},
			{"reattached_anon", "anon", "anon", true, true},
		} {
			t.Run(limit+"/"+tc.name, func(t *testing.T) {
				s := collectSearchWithSpanLimit(t, sdktrace.AlwaysSample(), limit)
				base := context.WithValue(t.Context(), observability.ContextKeyUserID, "U")
				ctx, finish := observability.StartKnowledgeRetrieval(base, ktypes.VikingBackend, "query", 1)
				parent := trace.SpanFromContext(ctx)
				require.True(t, parent.IsRecording())
				parent.SetAttributes(attribute.String(observability.AttrGenAIUserID, tc.edit),
					attribute.String(observability.AttrUserID, tc.edit))
				if tc.reattach {
					ctx = trace.ContextWithSpan(base, parent)
				}
				if tc.adk {
					ctx = &knowledgeCaller{agent.NewStrictContextMock(ctx)}
				}

				clientCtx, end := observability.StartVikingKnowledgeSearch(ctx, "collection", "query", 1)
				end(nil, false, func(int) []map[string]any { return nil })
				var hits []ktypes.KnowledgeEntry
				var err error
				finish(&hits, &err)
				spans := s.Ended()
				require.Len(t, spans, 2)
				require.Equal(t, trace.SpanKindClient, spans[0].SpanKind())
				require.True(t, parent.SpanContext().Equal(spans[0].Parent()))
				for _, span := range spans {
					attrs := searchAttrs(span)
					for _, key := range []string{observability.AttrGenAIUserID, observability.AttrUserID} {
						assert.Equal(t, tc.want, attrs[key], "%s %s", span.Name(), key)
					}
				}
				assert.Zero(t, baggage.FromContext(clientCtx).Len())
				counts := s.durations(t)
				assert.Equal(t, uint64(1), counts[retrievalDuration].Count)
				assert.Equal(t, uint64(1), counts[clientDuration].Count)
			})
		}
	}
}

func TestVikingClientEmptyUserScope(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	client := offlineVikingClient(t, emptySearch)
	check := func(ctx context.Context, want string) {
		t.Helper()
		ctx = context.WithValue(ctx, observability.ContextKeyUserID, "child")
		_, err := client.SearchKnowledgeWithContext(ctx, "query", 1, false, 0, nil)
		require.NoError(t, err)
		spans := s.Ended()
		span := spans[len(spans)-1]
		require.True(t, trace.SpanContextFromContext(ctx).Equal(span.Parent()))
		assert.Equal(t, want, searchAttrs(span)[observability.AttrGenAIUserID])
		assert.Equal(t, want, searchAttrs(span)[observability.AttrUserID])
	}

	// A different provider, without VeADK's processor, creates a real
	// recording parent with neither user attribute present.
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
	defer func() { require.NoError(t, tp.Shutdown(context.Background())) }()
	unmarked, end := tp.Tracer(observability.InstrumentationName).Start(t.Context(), "retrieval")
	check(unmarked, "child")
	end.End()

	base := context.WithValue(t.Context(), observability.ContextKeyUserID, "U")
	ctx, finish := observability.StartKnowledgeRetrieval(base, ktypes.VikingBackend, "query", 1)
	parent := trace.SpanFromContext(ctx)
	parent.SetAttributes(attribute.String(observability.AttrGenAIUserID, ""),
		attribute.String(observability.AttrUserID, ""))
	other, middle := tp.Tracer("other").Start(ctx, "middle")
	check(other, "child")
	middle.End()
	var hits []ktypes.KnowledgeEntry
	var err error
	finish(&hits, &err)
	check(ctx, "")
	// A new context attached only after End has no caller snapshot.
	check(trace.ContextWithSpan(t.Context(), parent), "child")
}

func TestVikingClientNestedRetrievalEdits(t *testing.T) {
	s := collectSearchWithSpanLimit(t, sdktrace.AlwaysSample(), "8")
	client := offlineVikingClient(t, emptySearch)
	outer, finishOuter := observability.StartKnowledgeRetrieval(currentKnowledgeCaller(t), ktypes.VikingBackend, "outer", 1)
	trace.SpanFromContext(outer).SetAttributes(attribute.String(observability.AttrGenAIUserID, "outer"))
	inner, finishInner := observability.StartKnowledgeRetrieval(outer, ktypes.VikingBackend, "inner", 1)
	trace.SpanFromContext(inner).SetAttributes(attribute.String(observability.AttrUserID, "inner"))
	var hits []ktypes.KnowledgeEntry
	_, err := client.SearchKnowledgeWithContext(inner, "query", 1, false, 0, nil)
	finishInner(&hits, &err)
	require.NoError(t, err)
	_, err = client.SearchKnowledgeWithContext(outer, "query", 1, false, 0, nil)
	finishOuter(&hits, &err)
	require.NoError(t, err)
	spans := s.Ended()
	require.Len(t, spans, 4)
	assert.True(t, spans[1].SpanContext().Equal(spans[0].Parent()))
	assert.True(t, spans[3].SpanContext().Equal(spans[2].Parent()))
	assert.Equal(t, "inner", searchAttrs(spans[0])[observability.AttrGenAIUserID])
	assert.Equal(t, "outer", searchAttrs(spans[2])[observability.AttrUserID])
}

func TestConcurrentVikingClientsShareEditedParent(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	client := offlineVikingClient(t, emptySearch)
	ctx, finish := observability.StartKnowledgeRetrieval(currentKnowledgeCaller(t), ktypes.VikingBackend, "query", 1)
	parent := trace.SpanFromContext(ctx)
	parent.SetAttributes(attribute.String(observability.AttrGenAIUserID, "anon"), attribute.String(observability.AttrSessionID, ""))
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			_, err := client.SearchKnowledgeWithContext(ctx, "query", 1, false, 0, nil)
			assert.NoError(t, err)
		})
		group.Go(func() {
			_, end := observability.StartKnowledgeRetrieval(ctx, ktypes.VikingBackend, "nested", 1)
			var hits []ktypes.KnowledgeEntry
			var err error
			end(&hits, &err)
		})
	}
	group.Wait()
	var hits []ktypes.KnowledgeEntry
	var err error
	finish(&hits, &err)
	spans := s.Ended()
	require.Len(t, spans, 17)
	clients := 0
	for _, span := range spans {
		if span.SpanKind() != trace.SpanKindClient {
			continue
		}
		clients++
		assert.True(t, parent.SpanContext().Equal(span.Parent()))
		attrs := searchAttrs(span)
		assert.Equal(t, "anon", attrs[observability.AttrUserID])
		assert.Equal(t, "", attrs[observability.AttrGenAISessionID])
	}
	assert.Equal(t, 8, clients)
}

func TestVikingClientCallerFallbackPerField(t *testing.T) {
	for _, tc := range []struct {
		name, limit string
		sampler     sdktrace.Sampler
		wantSpans   int
	}{
		{"sampled", "-1", sdktrace.AlwaysSample(), 4},
		{"dropped", "-1", &dropRetrievalSampler{Sampler: sdktrace.AlwaysSample()}, 2},
		{"sampled_limit_8", "8", sdktrace.AlwaysSample(), 4},
		{"dropped_limit_8", "8", &dropRetrievalSampler{Sampler: sdktrace.AlwaysSample()}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := collectSearchWithSpanLimit(t, tc.sampler, tc.limit)
			displayed := func(value string) string {
				if tc.limit == "8" && len(value) > 8 {
					return value[:8]
				}
				return value
			}
			client := offlineVikingClient(t, emptySearch)
			search := func(ctx context.Context) map[string]any {
				t.Helper()
				parent := trace.SpanContextFromContext(ctx)
				require.True(t, parent.IsValid())
				assert.Zero(t, baggage.FromContext(ctx).Len())
				_, err := client.SearchKnowledgeWithContext(ctx, "query", 1, false, 0, nil)
				require.NoError(t, err)
				spans := s.Ended()
				require.NotEmpty(t, spans)
				span := spans[len(spans)-1]
				require.Equal(t, "knowledge_search_knowledge", span.Name())
				assert.True(t, span.SpanContext().IsSampled())
				assert.True(t, parent.Equal(span.Parent()))
				assert.Equal(t, parent.TraceID(), span.SpanContext().TraceID())
				return searchAttrs(span)
			}

			// The outer retrieval starts without any identity. A nested retrieval
			// knows two fields and leaves the rest for the client's ADK context.
			outer, finishOuter := observability.StartKnowledgeRetrieval(t.Context(), ktypes.VikingBackend, "outer", 1)
			partial := context.WithValue(outer, observability.ContextKeySessionID, "inner")
			// This real ID and the missing user placeholder look identical at limit 8.
			partial = context.WithValue(partial, observability.ContextKeyUserID, "<unknown-real-user")
			partial = context.WithValue(partial, observability.ContextKeyAgentName, observability.FallbackAgentName)
			inner, finishInner := observability.StartKnowledgeRetrieval(partial, ktypes.VikingBackend, "inner", 1)
			inner = context.WithValue(inner, observability.ContextKeyAppName, "stale-app")
			caller := &knowledgeCaller{agent.NewStrictContextMock(inner)}
			attrs := search(caller)
			assert.Equal(t, "inner", attrs[observability.AttrGenAISessionID])
			assert.Equal(t, displayed("<unknown-real-user"), attrs[observability.AttrGenAIUserID])
			assert.Equal(t, caller.AgentName(), attrs[observability.AttrGenAIAgentName])
			assert.Equal(t, caller.AppName(), attrs[observability.AttrGenAIAppName])
			assert.Equal(t, displayed(caller.InvocationID()), attrs[observability.AttrGenAIInvocationID])
			var hits []ktypes.KnowledgeEntry
			var err error
			finishInner(&hits, &err)

			attrs = search(context.WithValue(outer, observability.ContextKeySessionID, "s1"))
			assert.Equal(t, "s1", attrs[observability.AttrGenAISessionID])
			assert.Equal(t, "s1", attrs[observability.AttrSessionID])
			assert.Equal(t, displayed(observability.FallbackUserID), attrs[observability.AttrGenAIUserID])
			finishOuter(&hits, &err)
			require.Len(t, s.Ended(), tc.wantSpans)
			if tc.wantSpans == 4 {
				parentAttrs := searchAttrs(s.Ended()[3])
				assert.Equal(t, displayed(observability.FallbackSessionID), parentAttrs[observability.AttrGenAISessionID])
			}
			durations := s.durations(t)
			assert.Equal(t, uint64(2), durations[clientDuration].Count)
			assert.Equal(t, uint64(2), durations[retrievalDuration].Count)
		})
	}
}

func TestVikingClientRetainsRetrievalCaller(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	kb := signedSearch(t, func(*http.Request) (*http.Response, error) { return reply(200, emptySearch) })
	ctx := currentKnowledgeCaller(t)
	_, err := kb.Search(ctx, "query")
	require.NoError(t, err)
	require.Len(t, s.Ended(), 2)
	for _, span := range s.Ended() {
		attrs := searchAttrs(span)
		assert.Equal(t, ctx.SessionID(), attrs[observability.AttrGenAISessionID], span.Name())
		assert.Equal(t, ctx.UserID(), attrs[observability.AttrGenAIUserID], span.Name())
		assert.Equal(t, ctx.InvocationID(), attrs[observability.AttrGenAIInvocationID], span.Name())
		assert.Equal(t, ctx.AppName(), attrs[observability.AttrGenAIAppName], span.Name())
		assert.Equal(t, ctx.AgentName(), attrs[observability.AttrGenAIAgentName], span.Name())
	}
	s.durations(t) // Caller identifiers must never become histogram labels.
}

func TestVikingClientCallerFallback(t *testing.T) {
	for _, tc := range []struct {
		name, scope, parentAgent string
	}{
		{"unrelated retrieval", "external", "another-agent"},
		{"unknown caller", observability.InstrumentationName, observability.FallbackAgentName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := collectSearch(t, sdktrace.AlwaysSample())
			client := offlineVikingClient(t, emptySearch)
			ctx, parent := otel.Tracer(tc.scope).Start(t.Context(), "retrieval")
			defer parent.End()
			parent.SetAttributes(attribute.String(observability.AttrGenAIAgentName, tc.parentAgent))
			ctx = context.WithValue(ctx, observability.ContextKeyAgentName, "current")
			_, err := client.SearchKnowledgeWithContext(ctx, "query", 1, false, 0, nil)
			require.NoError(t, err)
			require.Len(t, s.Ended(), 1)
			assert.Equal(t, "current", searchAttrs(s.Ended()[0])[observability.AttrGenAIAgentName])
		})
	}
}

func TestKnowledgeDerivedContextKeepsCallerIdentity(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	kb := signedSearch(t, func(*http.Request) (*http.Response, error) { return reply(200, emptySearch) })
	caller := &knowledgeCaller{agent.NewStrictContextMock(t.Context())}
	ctx, tool := otel.Tracer(observability.ADKInstrumentationName).Start(caller, "execute_tool lookup")
	defer tool.End()
	timeout, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	_, err := kb.Search(timeout, "ask")
	require.NoError(t, err)
	require.Len(t, s.Ended(), 2)
	for _, span := range s.Ended() {
		attrs := searchAttrs(span)
		assert.Equal(t, caller.SessionID(), attrs[observability.AttrGenAISessionID])
		assert.Equal(t, caller.InvocationID(), attrs[observability.AttrGenAIInvocationID])
		assert.Equal(t, caller.UserID(), attrs[observability.AttrGenAIUserID])
		assert.Equal(t, caller.AppName(), attrs[observability.AttrGenAIAppName])
		assert.Equal(t, caller.AgentName(), attrs[observability.AttrGenAIAgentName])
	}
}

func TestVikingSpanNameDoesNotOverrideOtherScopes(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	ctx := context.WithValue(t.Context(), observability.ContextKeyModelProvider, "external")
	_, span := otel.Tracer("other").Start(ctx, "knowledge_search_knowledge")
	span.End()
	_, tagged := otel.Tracer("other").Start(t.Context(), "knowledge_search_knowledge",
		trace.WithAttributes(attribute.String("gen_ai.system", "different")))
	tagged.End()
	require.Len(t, s.Ended(), 2)
	assert.Equal(t, "external", searchAttrs(s.Ended()[0])["gen_ai.system"])
	assert.Equal(t, "different", searchAttrs(s.Ended()[1])["gen_ai.system"])
}

func TestVikingCollectionViewAndExemplars(t *testing.T) {
	const key = "gen_ai.knowledge.collection"
	view := sdkmetric.NewView(sdkmetric.Instrument{Name: clientDuration}, sdkmetric.Stream{
		AttributeFilter: attribute.NewDenyKeysFilter(key),
	})
	for _, filter := range []string{"trace_based", "always_off"} {
		t.Run(filter, func(t *testing.T) {
			t.Setenv("OTEL_METRICS_EXEMPLAR_FILTER", filter)
			s := collectSearch(t, sdktrace.AlwaysSample(), sdkmetric.WithView(view))
			t.Setenv("OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT", "false")
			client := offlineVikingClient(t, emptySearch)
			_, err := client.SearchKnowledgeWithContext(t.Context(), "query", 1, false, 0, nil)
			require.NoError(t, err)

			require.Len(t, s.Ended(), 1)
			attrs := searchAttrs(s.Ended()[0])
			assert.Equal(t, client.Index, attrs[key])
			assert.NotContains(t, attrs, "veadk.knowledge.viking.request")
			dp := s.durations(t)[clientDuration]
			assert.False(t, dp.Attributes.HasValue(key))
			if filter == "always_off" {
				assert.Empty(t, dp.Exemplars)
			} else {
				require.Len(t, dp.Exemplars, 1)
				assert.Contains(t, dp.Exemplars[0].FilteredAttributes, attribute.String(key, client.Index))
			}
		})
	}
}

func TestVikingSearchSpansAndContent(t *testing.T) {
	for _, content := range []string{"", "true", "false"} {
		t.Run("content_"+content, func(t *testing.T) {
			s := collectSearch(t, sdktrace.AlwaysSample())
			t.Setenv("OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT", content)
			var sent trace.SpanID
			kb := signedSearch(t, func(req *http.Request) (*http.Response, error) {
				sent = trace.SpanContextFromContext(req.Context()).SpanID()
				return reply(200, `{"code":0,"data":{"result_list":[
     {"point_id":"p1","score":0,"rerank_score":0.4,"chunk_id":0,"doc_info":{"doc_id":"d1"},"content":"hit"},
     {"point_id":"p2","score":0.25,"doc_info":{"doc_meta":"[{\"id\":\"mine\"},{\"field_name\":\"score\",\"field_value\":0.7},{\"private\":\"excluded\"}]"}},
     {"point_id":" ","content":"third"}]}}`)
			})
			ctx, parent := otel.Tracer("test").Start(t.Context(), "parent")
			defer parent.End()
			hits, err := kb.Search(ctx, "ask", map[string]any{"topK": int32(3)})
			require.NoError(t, err)
			require.Len(t, hits, 3)
			assert.Equal(t, []map[string]any{{"id": "p1", "score": float64(0)}}, hits[0].Metadata)
			require.Len(t, hits[1].Metadata, 3)
			assert.Equal(t, "mine", hits[1].Metadata[0]["id"])
			assert.Nil(t, hits[2].Metadata)
			require.Len(t, s.Ended(), 2)
			client, retrieval := s.Ended()[0], s.Ended()[1]
			assert.Equal(t, parent.SpanContext().SpanID(), retrieval.Parent().SpanID())
			assert.Equal(t, retrieval.SpanContext().SpanID(), client.Parent().SpanID())
			assert.Equal(t, sent, client.SpanContext().SpanID())
			assert.Equal(t, "retrieval", retrieval.Name())
			assert.Equal(t, "knowledge_search_knowledge", client.Name())
			assert.Equal(t, trace.SpanKindInternal, retrieval.SpanKind())
			assert.Equal(t, trace.SpanKindClient, client.SpanKind())
			ra, ca := searchAttrs(retrieval), searchAttrs(client)
			assert.Equal(t, "volcengine", ra["gen_ai.provider.name"])
			assert.Equal(t, "viking_knowledge", ca["gen_ai.system"])
			assert.Equal(t, "veadk", ca["instrumentation_source"])
			if content == "true" {
				assert.Equal(t, "ask", ra["gen_ai.retrieval.query.text"])
				assert.JSONEq(t, `[{"content":"hit","id":"p1","score":0},{"id":"mine","score":0.7},{"content":"third"}]`, ra["gen_ai.retrieval.documents"].(string))
				assert.JSONEq(t, `{"query":"ask","limit":3}`, ca["veadk.knowledge.viking.request"].(string))
				assert.JSONEq(t, `{"result_list":[{"point_id":"p1","score":0,"rerank_score":0.4,"chunk_id":0,"doc_id":"d1"},{"point_id":"p2","score":0.25},{}]}`, ca["veadk.knowledge.viking.response"].(string))
			} else {
				assert.NotContains(t, ra, "gen_ai.retrieval.query.text")
				assert.NotContains(t, ra, "gen_ai.retrieval.documents")
				assert.NotContains(t, ca, "veadk.knowledge.viking.request")
				assert.NotContains(t, ca, "veadk.knowledge.viking.response")
			}
			durations := s.durations(t)
			rd, cd := durations[retrievalDuration], durations[clientDuration]
			require.Equal(t, uint64(1), rd.Count)
			require.Equal(t, uint64(1), cd.Count)
			assert.GreaterOrEqual(t, rd.Sum, cd.Sum)
			assert.Equal(t, attribute.NewSet(attribute.String("gen_ai.operation.name", "retrieval"), attribute.String("veadk.knowledge.backend", "viking")), rd.Attributes)
			assert.Equal(t, attribute.NewSet(attribute.String("gen_ai.operation.name", "knowledge_search_knowledge"), attribute.String("gen_ai.system", "viking_knowledge"), attribute.String("gen_ai.operation.type", "tool"), attribute.String("gen_ai.knowledge.collection", "test_collection"), attribute.String("instrumentation_source", "veadk")), cd.Attributes)
		})
	}
}
func TestSearchErrorOutcome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, kind string
	}{
		{"http", 503, "bad gateway", "503"},
		{"business", 200, `{"code":42,"message":"private"}`, "VikingBusinessError"},
		{"invalid", 200, "{", "*errors.errorString"},
		{"trailing garbage", 200, validVikingHit + " trailing", "*errors.errorString"},
		{"second root", 200, validVikingHit + "{}", "*errors.errorString"},
		{"missing", 200, `{"code":0}`, "*errors.errorString"},
		{"missing_hit", 200, `{"code":0,"data":{"result_list":[null]}}`, "*errors.errorString"},
		{"timeout", 0, "", "DeadlineExceeded"},
		{"cancel", 0, "", "Canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := collectSearch(t, sdktrace.AlwaysSample())
			kb := signedSearch(t, func(req *http.Request) (*http.Response, error) {
				if tc.name == "cancel" {
					return nil, req.Context().Err()
				}
				if tc.name == "timeout" {
					return nil, context.DeadlineExceeded
				}
				return reply(tc.status, tc.body)
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.name == "cancel" {
				cancel()
			}
			hits, err := kb.Search(ctx, "private")
			require.ErrorIs(t, err, viking_knowledge_backend.ErrVikingKnowledgeBaseSearch)
			require.Nil(t, hits)
			if tc.name == "cancel" {
				require.ErrorIs(t, err, context.Canceled)
			}
			if tc.name == "timeout" {
				require.ErrorIs(t, err, context.DeadlineExceeded)
			}
			if tc.name == "http" {
				var status *ve_sign.HTTPError
				require.ErrorAs(t, err, &status)
				require.Equal(t, 503, status.StatusCode)
			}
			require.Len(t, s.Ended(), 2)
			for _, span := range s.Ended() {
				attrs := searchAttrs(span)
				assert.Equal(t, codes.Error, span.Status().Code)
				assert.Equal(t, tc.kind, attrs["error.type"])
				assert.NotContains(t, attrs, "veadk.retrieval.result_count")
				assert.NotContains(t, attrs, "gen_ai.retrieval.query.text")
				assert.NotContains(t, attrs, "veadk.knowledge.viking.request")
			}
			histograms := s.durations(t)
			require.Len(t, histograms, 2)
			for _, p := range histograms {
				require.Equal(t, uint64(1), p.Count)
				kind, _ := p.Attributes.Value("error.type")
				assert.Equal(t, tc.kind, kind.AsString())
			}
		})
	}
}

type brokenMeterProvider struct{ metric.MeterProvider }

func (brokenMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter {
	panic("meter unavailable")
}

type brokenTracerProvider struct{ trace.TracerProvider }

func (brokenTracerProvider) Tracer(string, ...trace.TracerOption) trace.Tracer {
	panic("tracer unavailable")
}

func TestLegacyVikingSearchSignals(t *testing.T) {
	for _, mode := range []string{"default", "dropped", "no_processor", "no_tracer", "no_reader", "meter_panic", "tracer_panic", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			sampler := sdktrace.AlwaysSample()
			if mode == "dropped" {
				sampler = sdktrace.NeverSample()
			}
			s := collectSearch(t, sampler)
			switch mode {
			case "disabled":
				t.Setenv("OTEL_SDK_DISABLED", "true")
			case "no_processor":
				tp := sdktrace.NewTracerProvider()
				otel.SetTracerProvider(tp)
				defer func() { require.NoError(t, tp.Shutdown(context.Background())) }()
			case "no_tracer":
				otel.SetTracerProvider(noop.NewTracerProvider())
			case "no_reader":
				mp := sdkmetric.NewMeterProvider()
				otel.SetMeterProvider(mp)
				defer func() { require.NoError(t, mp.Shutdown(context.Background())) }()
			case "tracer_panic":
				otel.SetTracerProvider(brokenTracerProvider{})
			case "meter_panic":
				otel.SetMeterProvider(brokenMeterProvider{})
			}
			kb := signedSearch(t, func(req *http.Request) (*http.Response, error) {
				return reply(200, emptySearch)
			})
			// The context-free API still observes the search, starting a new trace.
			var legacy legacySearcher = kb.Backend
			hits, err := legacy.Search("query")
			require.NoError(t, err)
			require.Empty(t, hits)
			if mode == "default" || mode == "no_reader" || mode == "meter_panic" {
				spans := s.Ended()
				require.Len(t, spans, 2)
				client, retrieval := spans[0], spans[1]
				assert.Equal(t, "retrieval", retrieval.Name())
				assert.False(t, retrieval.Parent().IsValid())
				assert.Equal(t, "knowledge_search_knowledge", client.Name())
				assert.Equal(t, retrieval.SpanContext().SpanID(), client.Parent().SpanID())
			} else {
				assert.Empty(t, s.Ended())
			}
			durations := s.durations(t)
			if mode == "no_reader" || mode == "meter_panic" || mode == "disabled" {
				assert.Empty(t, durations)
			} else {
				assert.Equal(t, uint64(1), durations[clientDuration].Count)
				assert.Equal(t, uint64(1), durations[retrievalDuration].Count)
			}
		})
	}
}

func TestConcurrentNestedSearchScopes(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	var calls atomic.Int32
	var kb *KnowledgeBase
	kb = signedSearch(t, func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		ctx := req.Context()
		var payload struct{ Query string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		if payload.Query == "outer" {
			if _, err := kb.Search(ctx, "inner"); err != nil {
				return nil, err
			}
		}
		return reply(200, emptySearch)
	})
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			_, err := kb.Search(t.Context(), "outer")
			assert.NoError(t, err)
		})
	}
	group.Wait()
	assert.Equal(t, int32(16), calls.Load())
	require.Len(t, s.Ended(), 32)
	byID := map[trace.SpanID]sdktrace.ReadOnlySpan{}
	for _, span := range s.Ended() {
		byID[span.SpanContext().SpanID()] = span
	}
	for _, span := range s.Ended() {
		if span.Name() == "knowledge_search_knowledge" {
			parent := byID[span.Parent().SpanID()]
			require.NotNil(t, parent)
			assert.Equal(t, "retrieval", parent.Name())
			assert.Equal(t, span.SpanContext().TraceID(), parent.SpanContext().TraceID())
		}
	}
	durations := s.durations(t)
	assert.Equal(t, uint64(16), durations[clientDuration].Count)
	assert.Equal(t, uint64(16), durations[retrievalDuration].Count)
}

func TestOpenSearchBlankQuery(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		kind string
	}{
		{"canceled", canceled, context.Canceled, "Canceled"},
		{"expired", expired, context.DeadlineExceeded, "DeadlineExceeded"},
		{"active", t.Context(), nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := collectSearch(t, sdktrace.AlwaysSample())
			// A blank search must never touch the nil embedder or HTTP client.
			kb, err := NewKnowledgeBase(&opensearch_knowledge_backend.OpenSearchKnowledgeBackend{})
			require.NoError(t, err)
			hits, err := kb.Search(tc.ctx, " \t\n")
			assert.ErrorIs(t, err, tc.err)
			require.Len(t, s.Ended(), 1)
			span := s.Ended()[0]
			assert.Equal(t, "retrieval", span.Name())
			attrs := searchAttrs(span)
			dp := s.durations(t)[retrievalDuration]
			assert.Equal(t, uint64(1), dp.Count)
			kind, hasError := dp.Attributes.Value("error.type")
			if tc.err == nil {
				assert.Equal(t, []ktypes.KnowledgeEntry{}, hits)
				assert.NotEqual(t, codes.Error, span.Status().Code)
				assert.NotContains(t, attrs, "error.type")
				assert.Equal(t, int64(0), attrs["veadk.retrieval.result_count"])
				assert.False(t, hasError)
				return
			}
			assert.Nil(t, hits)
			assert.Equal(t, codes.Error, span.Status().Code)
			assert.Equal(t, tc.kind, attrs["error.type"])
			assert.NotContains(t, attrs, "veadk.retrieval.result_count")
			assert.NotContains(t, attrs, "gen_ai.retrieval.query.text")
			assert.NotContains(t, attrs, "gen_ai.retrieval.documents")
			assert.Equal(t, tc.kind, kind.AsString())
		})
	}
}

func TestBlankSearchNeedsNoServiceConfiguration(t *testing.T) {
	for _, backend := range []any{&redis_knowledge_backend.RedisKnowledgeBackend{}, &opensearch_knowledge_backend.OpenSearchKnowledgeBackend{}} {
		s := collectSearch(t, sdktrace.AlwaysSample())
		kb, err := NewKnowledgeBase(backend)
		require.NoError(t, err)
		hits, err := kb.Search(t.Context(), " ")
		require.NoError(t, err)
		require.Empty(t, hits)
		require.Len(t, s.Ended(), 1)
		assert.Equal(t, int64(0), searchAttrs(s.Ended()[0])["veadk.retrieval.result_count"])
	}
}

func TestVikingLegacyClientCountsEveryAttempt(t *testing.T) {
	s := collectSearch(t, sdktrace.AlwaysSample())
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	attempts := 0
	http.DefaultClient = &http.Client{Transport: vikingTransport(func(*http.Request) (*http.Response, error) {
		attempts++
		switch attempts {
		case 1:
			return reply(503, "unavailable")
		case 2:
			return reply(200, `{"code":0,"data":{"count":1,"result_list":[{"point_id":"p","score":0.3,"chunk_id":7,"rerank_score":0.5,"content":"hit"}]}}`)
		default:
			return reply(200, `{"code":42,"message":"business failure"}`)
		}
	})}
	client := &viking_knowledge.Client{ClientConfig: &ve_viking.ClientConfig{AK: "sample", SK: "sample", Index: "test_collection", Project: "default", Region: "cn-beijing"}}
	search := func() (*viking_knowledge.CollectionSearchKnowledgeResponse, error) {
		return client.SearchKnowledge("retry", 3, false, 0, nil)
	}
	_, err := search()
	var status *ve_sign.HTTPError
	require.ErrorAs(t, err, &status)
	require.Equal(t, 503, status.StatusCode)
	response, err := search()
	require.NoError(t, err)
	require.Len(t, response.Data.ResultList, 1)
	item := response.Data.ResultList[0]
	assert.Equal(t, "p", item.PointId)
	assert.Equal(t, 7, item.ChunkId)
	assert.Equal(t, 0.3, item.Score)
	assert.Equal(t, 0.5, item.RerankScore)
	response, err = search()
	require.NoError(t, err)
	assert.EqualValues(t, 42, response.Code)
	require.Len(t, s.Ended(), 3)
	assert.Equal(t, "503", searchAttrs(s.Ended()[0])["error.type"])
	assert.NotContains(t, searchAttrs(s.Ended()[1]), "error.type")
	assert.Equal(t, "VikingBusinessError", searchAttrs(s.Ended()[2])["error.type"])
	var rm metricdata.ResourceMetrics
	require.NoError(t, s.reader.Collect(t.Context(), &rm))
	counts := map[string]uint64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != clientDuration {
				continue
			}
			for _, pt := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				kind, _ := pt.Attributes.Value("error.type")
				counts[kind.AsString()] += pt.Count
			}
		}
	}
	assert.Equal(t, map[string]uint64{"503": 1, "": 1, "VikingBusinessError": 1}, counts)
}
