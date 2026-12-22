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
	"errors"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"github.com/volcengine/veadk-go/v2/observability"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/agent"
)

type retrievalRedactor struct {
	tracetest.SpanRecorder
	before map[string]any
	hasADK bool
}

func (p *retrievalRedactor) OnStart(ctx context.Context, span sdktrace.ReadWriteSpan) {
	if span.Name() == "retrieval" {
		_, p.hasADK = ctx.(agent.Context)
		p.before = searchAttrs(span)
		span.SetAttributes(attribute.String(observability.AttrGenAIUserID, "anon"), attribute.String(observability.AttrUserID, "anon"))
	}
}

func TestVikingClientOnStartRedaction(t *testing.T) {
	for _, tc := range []struct {
		name, limit, original string
		adk                   bool
	}{
		{"unlimited", "-1", "original-user", false},
		{"limited", "8", "original", false},
		{"adk", "8", "user-1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redactor := &retrievalRedactor{}
			s := collectSearchWithProcessor(t, sdktrace.AlwaysSample(), tc.limit, redactor)
			client := offlineVikingClient(t, emptySearch)
			ctx := context.WithValue(t.Context(), observability.ContextKeyUserID, "original-user")
			if tc.adk {
				ctx = currentKnowledgeCaller(t)
			}
			ctx, finish := observability.StartKnowledgeRetrieval(ctx, ktypes.VikingBackend, "query", 1)
			_, err := client.SearchKnowledgeWithContext(ctx, "query", 1, false, 0, nil)
			var hits []ktypes.KnowledgeEntry
			finish(&hits, &err)
			require.NoError(t, err)
			require.Equal(t, tc.adk, redactor.hasADK)
			spans := s.Ended()
			require.Len(t, spans, 2)
			require.Equal(t, "knowledge_search_knowledge", spans[0].Name())
			require.True(t, spans[1].SpanContext().Equal(spans[0].Parent()))
			for _, key := range []string{observability.AttrGenAIUserID, observability.AttrUserID} {
				assert.Equal(t, tc.original, redactor.before[key], key)
				assert.Equal(t, "anon", searchAttrs(spans[1])[key], "parent %s", key)
				assert.Equal(t, "anon", searchAttrs(spans[0])[key], "client %s", key)
			}
		})
	}
}

// Pause inside the client processor after the real SDK has returned its
// attribute slice. The parent's duration measurement releases the reader.
type pausedRetrieval struct {
	sdktrace.ReadWriteSpan
	once      sync.Once
	t         *testing.T
	reading   chan struct{}
	finishing chan struct{}
}

func (p *pausedRetrieval) Attributes() []attribute.KeyValue {
	attrs := p.ReadWriteSpan.Attributes()
	p.once.Do(p.wait)
	return attrs
}

func (p *pausedRetrieval) wait() {
	close(p.reading)
	select {
	case <-p.finishing:
	case <-time.After(5 * time.Second):
		p.t.Error("parent did not enter finish during child start")
	}
}

func TestVikingClientDuringRetrievalFinish(t *testing.T) {
	for _, parent := range []string{"local", "viking", "reattached"} {
		for _, child := range []string{"client", "nested"} {
			for _, mode := range []string{"end", "at_capacity"} {
				t.Run(parent+"/"+child+"/"+mode, func(t *testing.T) {
					checkRetrievalOverlap(t, parent, child, mode)
				})
			}
		}
	}
}

// Gate the sampler instead of wrapping the SDK span. These cases use only
// public operations and leave all live attributes alone.
type childStartSampler struct {
	sdktrace.Sampler
	gate *pausedRetrieval
}

func (s childStartSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if s.gate.ReadWriteSpan != nil && trace.SpanContextFromContext(p.ParentContext).Equal(s.gate.SpanContext()) {
		s.gate.wait()
	}
	return s.Sampler.ShouldSample(p)
}

func TestKnowledgePublicParentFinish(t *testing.T) {
	for _, parent := range []string{ktypes.LocalBackend, ktypes.VikingBackend, "reattached", ktypes.RedisBackend, ktypes.OpensearchBackend, "custom", "client"} {
		for _, child := range []string{"client", "nested"} {
			t.Run(parent+"/"+child, func(t *testing.T) {
				checkRetrievalOverlap(t, parent, child, "public")
			})
		}
	}
}

// Drop skips OnStart. The nested retrieval still needs its parent's
// visible identity when it resolves the caller after sampling.
type finishParentSampler struct {
	sdktrace.Sampler
	finish func()
}

func (s *finishParentSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if s.finish != nil && p.Name == "retrieval" {
		s.finish()
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	return s.Sampler.ShouldSample(p)
}

func TestDroppedNestedRetrievalDuringParentFinish(t *testing.T) {
	sampler := &finishParentSampler{Sampler: sdktrace.AlwaysSample()}
	s := collectSearch(t, sampler)
	t.Setenv("OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT", "false")
	base := context.WithValue(t.Context(), observability.ContextKeyUserID, "caller")
	outer, endOuter := observability.StartKnowledgeRetrieval(base, ktypes.LocalBackend, "outer", 1)
	var hits []ktypes.KnowledgeEntry
	var err error
	sampler.finish = func() { endOuter(&hits, &err) }
	detached := trace.ContextWithSpan(t.Context(), trace.SpanFromContext(outer))
	inner, endInner := observability.StartKnowledgeRetrieval(detached, ktypes.VikingBackend, "inner", 1)
	require.False(t, trace.SpanFromContext(inner).IsRecording())
	_, endClient := observability.StartVikingKnowledgeSearch(inner, "collection", "query", 1)
	endClient(nil, false, nil)
	endInner(&hits, &err)
	spans := s.Ended()
	require.Len(t, spans, 2)
	assert.True(t, trace.SpanContextFromContext(inner).Equal(spans[1].Parent()))
	assert.Equal(t, "caller", searchAttrs(spans[1])[observability.AttrUserID])
}

func checkRetrievalOverlap(t *testing.T, parent, child, mode string) {
	t.Helper()
	p := &pausedRetrieval{t: t, reading: make(chan struct{}), finishing: make(chan struct{})}
	sampler := sdktrace.AlwaysSample()
	if mode == "public" {
		sampler = childStartSampler{sampler, p}
	}
	s := collectSearch(t, sampler, sdkmetric.WithExemplarFilter(func(ctx context.Context) bool {
		if trace.SpanContextFromContext(ctx).Equal(p.SpanContext()) {
			close(p.finishing)
			runtime.Gosched()
		}
		return false
	}))
	t.Setenv("OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT", "false")
	backend := parent
	if parent == "reattached" || parent == "client" {
		backend = ktypes.VikingBackend
	}
	base := context.WithValue(t.Context(), observability.ContextKeyUserID, "caller")
	var ctx context.Context
	var finish func()
	if parent == "client" {
		var end func(error, bool, func(int) []map[string]any)
		ctx, end = observability.StartVikingKnowledgeSearch(base, "collection", "query", 1)
		finish = func() { end(nil, false, nil) }
	} else {
		var end func(*[]ktypes.KnowledgeEntry, *error)
		ctx, end = observability.StartKnowledgeRetrieval(base, backend, "query", 1)
		finish = func() {
			var hits []ktypes.KnowledgeEntry
			var err error
			end(&hits, &err)
		}
	}
	p.ReadWriteSpan = trace.SpanFromContext(ctx).(sdktrace.ReadWriteSpan)
	if parent == "reattached" {
		ctx = trace.ContextWithSpan(t.Context(), p.ReadWriteSpan)
	}
	// All fixture writes finish before the child goroutine starts.
	wantUser := "caller"
	if mode != "public" && child == "client" {
		wantUser = "anon"
		p.SetAttributes(attribute.String(observability.AttrGenAIUserID, wantUser))
	}
	switch mode {
	case "at_capacity":
		p.SetAttributes(attribute.Int("veadk.retrieval.result_count", -1))
		for i := len(p.ReadWriteSpan.Attributes()); i < 128; i++ {
			p.SetAttributes(attribute.Int("pad."+strconv.Itoa(i), i))
		}
		require.Len(t, p.ReadWriteSpan.Attributes(), 128)
	case "end":
		p.SetAttributes(attribute.String("pad", "a"), attribute.String("pad", "b"))
		attrs := p.ReadWriteSpan.Attributes()
		require.Greater(t, cap(attrs), len(attrs))
	}
	if mode != "public" {
		ctx = trace.ContextWithSpan(ctx, p)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if child == "client" {
			_, endClient := observability.StartVikingKnowledgeSearch(ctx, "collection", "query", 1)
			endClient(nil, false, nil)
		} else {
			_, endNested := observability.StartKnowledgeRetrieval(ctx, backend, "nested", 1)
			var hits []ktypes.KnowledgeEntry
			var err error
			endNested(&hits, &err)
		}
	}()
	select {
	case <-p.reading:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not enter start")
	}
	finish()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not finish")
	}
	spans := s.Ended()
	require.Len(t, spans, 2)
	for _, span := range spans {
		if span.SpanContext().Equal(p.SpanContext()) {
			if parent != "client" {
				assert.Equal(t, int64(0), searchAttrs(span)["veadk.retrieval.result_count"])
			}
			if mode == "public" {
				assert.Equal(t, 1, span.ChildSpanCount())
			}
		} else {
			assert.True(t, p.SpanContext().Equal(span.Parent()))
			assert.Equal(t, wantUser, searchAttrs(span)[observability.AttrUserID])
		}
	}
	counts := s.durations(t)
	if child == "client" && parent == "client" {
		assert.Equal(t, uint64(2), counts[clientDuration].Count)
	} else if child == "client" || parent == "client" {
		assert.Equal(t, uint64(1), counts[clientDuration].Count)
		assert.Equal(t, uint64(1), counts[retrievalDuration].Count)
	} else {
		assert.Equal(t, uint64(2), counts[retrievalDuration].Count)
	}
}

type endProcessor struct {
	tracetest.SpanRecorder
	onEnd func(sdktrace.ReadOnlySpan)
}

func (p *endProcessor) OnEnd(span sdktrace.ReadOnlySpan) { p.onEnd(span) }

type observedRetrieval struct {
	sdktrace.ReadWriteSpan
	reads int
}

func (p *observedRetrieval) Attributes() []attribute.KeyValue {
	p.reads++
	return p.ReadWriteSpan.Attributes()
}

func TestVikingRetrievalEndReentry(t *testing.T) {
	for _, mode := range []string{"local", "viking", "reattached"} {
		t.Run(mode, func(t *testing.T) { checkRetrievalEndReentry(t, mode) })
	}
}

func checkRetrievalEndReentry(t *testing.T, mode string) {
	t.Helper()
	processor := &endProcessor{}
	s := collectSearchWithProcessor(t, sdktrace.AlwaysSample(), "8", processor)
	t.Setenv("OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT", "false")
	backend := ktypes.VikingBackend
	if mode == "local" {
		backend = ktypes.LocalBackend
	}
	ctx, finish := observability.StartKnowledgeRetrieval(currentKnowledgeCaller(t), backend, "outer", 1)
	parent := &observedRetrieval{ReadWriteSpan: trace.SpanFromContext(ctx).(sdktrace.ReadWriteSpan)}
	parent.SetAttributes(attribute.String(observability.AttrGenAIUserID, "anon"), attribute.String(observability.AttrGenAISystem, "updated"))
	if mode == "reattached" {
		ctx = t.Context()
	}
	ctx = trace.ContextWithSpan(ctx, parent)
	processor.onEnd = func(span sdktrace.ReadOnlySpan) {
		if !span.SpanContext().Equal(parent.SpanContext()) {
			return
		}
		// A synchronous processor can start new operations before End returns.
		_, endClient := observability.StartVikingKnowledgeSearch(ctx, "collection", "query", 1)
		endClient(nil, false, nil)
		_, endNested := observability.StartKnowledgeRetrieval(ctx, ktypes.VikingBackend, "nested", 1)
		var hits []ktypes.KnowledgeEntry
		var err error
		endNested(&hits, &err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var hits []ktypes.KnowledgeEntry
		err := errors.New("retrieval failed")
		finish(&hits, &err)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retrieval End blocked its own processor")
	}
	require.Zero(t, parent.reads, "OnEnd must not revisit the SDK's live attribute slice")
	spans := s.Ended()
	require.Len(t, spans, 3)
	assert.True(t, parent.SpanContext().Equal(spans[0].Parent()))
	assert.True(t, parent.SpanContext().Equal(spans[1].Parent()))
	assert.Equal(t, "anon", searchAttrs(spans[0])[observability.AttrUserID])
	assert.Equal(t, "updated", searchAttrs(spans[1])[observability.AttrGenAISystem])
	assert.Contains(t, searchAttrs(spans[2]), observability.AttrErrorType)
}
