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

package observability

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/volcengine/veadk-go/v2/integrations/ve_sign"
	"github.com/volcengine/veadk-go/v2/knowledgebase/ktypes"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	retrievalSpan          = "retrieval"
	vikingSpan             = "knowledge_search_knowledge"
	retrievalQuery         = "gen_ai.retrieval.query.text"
	retrievalDocuments     = "gen_ai.retrieval.documents"
	vikingRequest          = "veadk.knowledge.viking.request"
	vikingResponse         = "veadk.knowledge.viking.response"
	maxKnowledgeHits       = 20
	maxKnowledgeText       = 1024
	maxKnowledgeScoreBytes = 256
)

type knowledgeOperation struct {
	start     time.Time
	span      trace.Span
	histogram metric.Float64Histogram
	labels    []attribute.KeyValue
	access    *knowledgeSpanAccess
}

// Keep third-party instrumentation failures out of the search path. The
// actual backend call never runs inside this boundary.
func guardKnowledgeTelemetry(fn func()) {
	defer func() { _ = recover() }()
	fn()
}

func startKnowledge(ctx context.Context, name string, labels, spanAttrs []attribute.KeyValue, start *retrievalStart) (context.Context, *knowledgeOperation) {
	if sdkDisabled() {
		return ctx, nil
	}
	op := &knowledgeOperation{start: time.Now(), labels: append(labels, attribute.String(AttrGenAIOperationName, name))}
	kind := trace.SpanKindInternal
	duration := "gen_ai.retrieval.duration"
	buckets := []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	if name == vikingSpan {
		kind = trace.SpanKindClient
		duration = "knowledge.client.operation.duration"
		buckets = genAIClientOperationDurationBuckets
	}
	guardKnowledgeTelemetry(func() {
		h, err := mp.Meter(InstrumentationName).Float64Histogram(duration, metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(buckets...))
		if err == nil && h.Enabled(ctx) {
			op.histogram = h
		}
	})
	guardKnowledgeTelemetry(func() {
		parent := trace.SpanContextFromContext(ctx)
		// Keep the parent available through sampling, synchronous processors
		// and the caller fallback for dropped spans, even on a fresh context.
		if parent.IsValid() {
			defer retainKnowledgeParent(parentKey(parent)).release()
		}
		original := ctx
		startCtx := ctx
		if start != nil {
			startCtx = start.wrap(ctx)
		}
		next, span := tp.Tracer(InstrumentationName).Start(startCtx, name, trace.WithSpanKind(kind), trace.WithAttributes(op.labels...), trace.WithAttributes(spanAttrs...), trace.WithTimestamp(op.start))
		// A dropped span still has a distinct, valid ID. A no-op tracer may
		// simply return the parent, which we must never modify or end.
		sc := span.SpanContext()
		if next != nil && sc.IsValid() && !sc.Equal(parent) {
			op.span = span
			ctx = next
			if _, ok := span.(sdktrace.ReadWriteSpan); ok && span.IsRecording() {
				op.access = &knowledgeSpanAccess{key: parentKey(sc)}
				ctx = context.WithValue(ctx, op.access.key, op.access)
			}
			if start != nil {
				ctx = start.bind(original, ctx, span)
			}
		}
	})
	return ctx, op
}

func knowledgeErrorType(err error) string {
	var status *ve_sign.HTTPError
	switch {
	case errors.As(err, &status):
		return strconv.Itoa(status.StatusCode)
	case errors.Is(err, context.Canceled):
		return "Canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "DeadlineExceeded"
	case errors.Is(err, ErrVikingBusiness):
		return "VikingBusinessError"
	}
	// Existing backends wrap the backend sentinel and then the actual cause.
	for {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			causes := joined.Unwrap()
			if len(causes) > 0 {
				err = causes[len(causes)-1]
				continue
			}
		}
		cause := errors.Unwrap(err)
		if cause == nil {
			break
		}
		err = cause
	}

	return reflect.TypeOf(err).String()
}

// ErrVikingBusiness identifies a nonzero search code returned over HTTP 200.
var ErrVikingBusiness = errors.New("VikingBusinessError")

func (op *knowledgeOperation) finish(ctx context.Context, err error, panicked bool, success func(trace.Span)) {
	if op == nil {
		return
	}
	end := time.Now()
	outcome := ""
	if panicked {
		outcome = "panic"
	} else if err != nil {
		outcome = "error"
		guardKnowledgeTelemetry(func() { outcome = knowledgeErrorType(err) })
	}
	if outcome != "" {
		op.labels = append(op.labels, attribute.String(AttrErrorType, outcome))
	}
	if op.histogram != nil {
		guardKnowledgeTelemetry(func() { op.histogram.Record(ctx, end.Sub(op.start).Seconds(), metric.WithAttributes(op.labels...)) })
	}
	if op.span != nil {
		if op.access != nil {
			parent := retainKnowledgeParent(op.access.key)
			defer parent.release()
			// Stop live reads before SetAttributes or End can reuse the SDK
			// backing array. Never hold the retrieval lock across callbacks.
			guardKnowledgeTelemetry(func() {
				op.access.final.Store(parent.snapshot(op.span.(sdktrace.ReadWriteSpan), true))
			})
		}
		guardKnowledgeTelemetry(func() {
			if !op.span.IsRecording() {
				return
			}
			if outcome != "" {
				op.span.SetStatus(codes.Error, "")
				op.span.SetAttributes(attribute.String(AttrErrorType, outcome))
			} else {
				success(op.span)
			}
		})
		guardKnowledgeTelemetry(func() { op.span.End(trace.WithTimestamp(end)) })
	}
}

// StartKnowledgeRetrieval starts the logical search. Defer the returned
// function with pointers to the named results so errors and panics propagate.
func StartKnowledgeRetrieval(ctx context.Context, backend, query string, topK int) (context.Context, func(*[]ktypes.KnowledgeEntry, *error)) {
	var start *retrievalStart
	var attrs []attribute.KeyValue
	if topK > 0 {
		attrs = append(attrs, attribute.Int("gen_ai.retrieval.top_k", topK))
	}
	if backend == ktypes.VikingBackend {
		attrs = append(attrs, attribute.String("gen_ai.provider.name", ModelProviderVolcengine))
		start = &retrievalStart{}
	}
	next, op := startKnowledge(ctx, retrievalSpan, []attribute.KeyValue{attribute.String("veadk.knowledge.backend", backend)}, attrs, start)
	return next, func(entries *[]ktypes.KnowledgeEntry, err *error) {
		p := recover()
		op.finish(next, *err, p != nil, func(span trace.Span) {
			span.SetAttributes(attribute.Int("veadk.retrieval.result_count", len(*entries)))
			if captureSpanContent() {
				text, _ := knowledgePreview(query, maxKnowledgeText)
				docs, _ := json.Marshal(knowledgeDocuments(*entries))
				span.SetAttributes(attribute.String(retrievalQuery, text), attribute.String(retrievalDocuments, string(docs)))
			}
		})
		if p != nil {
			panic(p)
		}
	}
}

// StartVikingKnowledgeSearch observes one client search.
// The preview callback receives only the number of hits needed by the span.
func StartVikingKnowledgeSearch(ctx context.Context, collection, query string, limit int32) (context.Context, func(error, bool, func(int) []map[string]any)) {
	labels := []attribute.KeyValue{
		attribute.String(AttrGenAISystem, "viking_knowledge"),
		attribute.String("gen_ai.operation.type", OperationTypeTool),
		attribute.String("gen_ai.knowledge.collection", collection),
		attribute.String("instrumentation_source", "veadk"),
	}
	ctx, op := startKnowledge(ctx, vikingSpan, labels, nil, nil)
	return ctx, func(err error, panicked bool, preview func(int) []map[string]any) {
		op.finish(ctx, err, panicked, func(span trace.Span) {
			if !captureSpanContent() {
				return
			}
			text, _ := knowledgePreview(query, maxKnowledgeText)
			req := map[string]any{"query": text}
			if limit > 0 {
				req["limit"] = limit
			}
			input, _ := json.Marshal(req)
			output, e := json.Marshal(map[string]any{"result_list": preview(maxKnowledgeHits)})
			if e == nil {
				span.SetAttributes(attribute.String(vikingRequest, string(input)), attribute.String(vikingResponse, string(output)))
			}
		})
	}
}

func knowledgePreview(text string, limit int) (string, int) {
	n := 0
	for i := range text {
		if n == limit {
			text = strings.Clone(text[:i])
			break
		}
		n++
	}
	return strings.ToValidUTF8(text, "�"), n
}

func knowledgeDocuments(entries []ktypes.KnowledgeEntry) []map[string]any {
	entries = entries[:min(len(entries), maxKnowledgeHits)]
	docs := make([]map[string]any, 0, len(entries))
	remaining := maxKnowledgeText
	for _, entry := range entries {
		doc := map[string]any{}
		if id, ok := entry.MetadataValue("id"); ok {
			if s, ok := id.(string); ok && len(s) <= 256*utf8.UTFMax && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 256 && strings.TrimSpace(s) != "" {
				doc["id"] = s
			}
		}
		if raw, ok := entry.MetadataValue("score"); ok {
			switch score := raw.(type) {
			case json.Number:
				// json.Marshal preserves the entire literal, even for values like 0.000...
				if len(score) > maxKnowledgeScoreBytes {
					break
				}
				if _, err := score.Float64(); err == nil && json.Valid([]byte(score)) {
					doc["score"] = score
				}
			case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
				doc["score"] = score
			case float32, float64:
				f := reflect.ValueOf(score).Float()
				if !math.IsInf(f, 0) && !math.IsNaN(f) {
					doc["score"] = score
				}
			}
		}
		if remaining > 0 && entry.Content != "" {
			text, n := knowledgePreview(entry.Content, remaining)
			doc["content"] = text
			remaining -= n
		}
		docs = append(docs, doc)
	}
	return docs
}
