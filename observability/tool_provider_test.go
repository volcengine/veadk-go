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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func toolDurationReader(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	meter := mp.Meter("tool-provider-test")
	duration, err := meter.Float64Histogram(MetricNameOperationDuration)
	require.NoError(t, err)
	latency, err := meter.Float64Histogram(MetricNameAPMPlusSpanLatency)
	require.NoError(t, err)
	prev, prevLatency := operationDurationHistograms, apmPlusLatencyHistograms
	operationDurationHistograms = []metric.Float64Histogram{duration}
	apmPlusLatencyHistograms = []metric.Float64Histogram{latency}
	t.Cleanup(func() {
		operationDurationHistograms, apmPlusLatencyHistograms = prev, prevLatency
		require.NoError(t, mp.Shutdown(context.Background()))
	})
	return reader
}

func checkToolDurations(t *testing.T, reader *sdkmetric.ManualReader, want map[string]uint64) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	found := map[string]map[string]uint64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			counts := map[string]uint64{}
			points := m.Data.(metricdata.Histogram[float64]).DataPoints
			assert.Len(t, points, len(want))
			for _, dp := range points {
				provider, ok := dp.Attributes.Value(AttrGenAISystem)
				require.True(t, ok)
				name, _ := dp.Attributes.Value(MetricAttrGenAIOperationName)
				assert.Equal(t, "lookup", name.AsString())
				assert.Equal(t, float64(dp.Count), dp.Sum)
				counts[provider.AsString()] += dp.Count
			}
			found[m.Name] = counts
		}
	}
	assert.Equal(t, map[string]map[string]uint64{
		MetricNameOperationDuration:  want,
		MetricNameAPMPlusSpanLatency: want,
	}, found)
}

func runProviderTool(ctx context.Context, tracer trace.Tracer) {
	start := time.Now()
	_, tool := tracer.Start(ctx, "execute_tool lookup", trace.WithTimestamp(start))
	tool.End(trace.WithTimestamp(start.Add(time.Second)))
}

func TestToolProviderInheritance(t *testing.T) {
	t.Setenv("OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT", "128")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", "-1")
	for _, tc := range []struct {
		name, parent string
		explicit     any
		want         string
		ended        bool
	}{
		{"ended", "p", nil, "p", true},
		{"live", "p", nil, "p", false},
		{"empty_key", "p", "", "p", true},
		{"override_ended", "p", "q", "q", true},
		{"override_live", "p", "q", "q", false},
		{"missing_ended", "", nil, FallbackModelProvider, true},
		{"missing_live", "", nil, FallbackModelProvider, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := toolDurationReader(t)
			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()),
				sdktrace.WithSpanProcessor(NewVeADKSpanProcessor()), sdktrace.WithSpanProcessor(rec))
			defer func() { require.NoError(t, tp.Shutdown(context.Background())) }()
			tracer := tp.Tracer("ordinary")
			parentTracer := tracer
			if tc.parent == "" {
				// Leave gen_ai.system absent, including the VeADK placeholder.
				bare := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(rec))
				defer func() { require.NoError(t, bare.Shutdown(context.Background())) }()
				parentTracer = bare.Tracer("bare")
			}
			ctx, parent := parentTracer.Start(t.Context(), "parent")
			require.True(t, parent.SpanContext().IsSampled())
			if tc.parent != "" {
				parent.SetAttributes(attribute.String(AttrGenAISystem, tc.parent))
			}
			if tc.ended {
				parent.End()
			}
			if tc.explicit != nil {
				ctx = context.WithValue(ctx, ContextKeyModelProvider, tc.explicit)
			}
			runProviderTool(ctx, tracer)
			if !tc.ended {
				parent.End()
			}
			spans := rec.Ended()
			require.Len(t, spans, 2)
			for _, span := range spans {
				if span.Name() == "parent" {
					assert.Equal(t, tc.parent, getStringAttribute(span.Attributes(), AttrGenAISystem, ""))
					continue
				}
				assert.Equal(t, "execute_tool lookup", span.Name())
				assert.True(t, parent.SpanContext().Equal(span.Parent()))
				assert.Equal(t, tc.want, getStringAttribute(span.Attributes(), AttrGenAISystem, ""))
			}
			checkToolDurations(t, reader, map[string]uint64{tc.want: 1})
		})
	}
}

type toolParentSampler struct{ sdktrace.Sampler }

func (s toolParentSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	switch p.Name {
	case "record":
		return sdktrace.SamplingResult{Decision: sdktrace.RecordOnly}
	case "drop":
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	return s.Sampler.ShouldSample(p)
}

func TestToolProviderMixedSampling(t *testing.T) {
	t.Setenv("OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT", "128")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", "-1")
	reader := toolDurationReader(t)
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(toolParentSampler{sdktrace.AlwaysSample()}),
		sdktrace.WithSpanProcessor(NewVeADKSpanProcessor()), sdktrace.WithSpanProcessor(rec))
	defer func() { require.NoError(t, tp.Shutdown(context.Background())) }()
	tracer := tp.Tracer("ordinary")
	for _, tc := range []struct{ parent, want string }{{"record", "p"}, {"drop", FallbackModelProvider}} {
		ctx, parent := tracer.Start(t.Context(), tc.parent)
		assert.False(t, parent.SpanContext().IsSampled())
		parent.SetAttributes(attribute.String(AttrGenAISystem, "p"))
		parent.End()
		runProviderTool(ctx, tracer)
		spans := rec.Ended()
		tool := spans[len(spans)-1]
		assert.True(t, tool.SpanContext().IsSampled())
		assert.True(t, parent.SpanContext().Equal(tool.Parent()))
		assert.Equal(t, tc.want, getStringAttribute(tool.Attributes(), AttrGenAISystem, ""))
	}
	require.Len(t, rec.Ended(), 3)
	checkToolDurations(t, reader, map[string]uint64{"p": 1, FallbackModelProvider: 1})
}

// Pause the tool's processor after the SDK has returned the slice. Only
// SDK End runs concurrently with the processor's subsequent traversal.
type pausingToolParent struct {
	sdktrace.ReadWriteSpan
	reading, resume chan struct{}
}

func (p *pausingToolParent) Attributes() []attribute.KeyValue {
	attrs := p.ReadWriteSpan.Attributes()
	close(p.reading)
	<-p.resume
	return attrs
}

type toolOnParentEnd struct {
	tracetest.SpanRecorder
	start func()
}

func (p *toolOnParentEnd) OnEnd(s sdktrace.ReadOnlySpan) {
	if s.Name() == "parent" {
		p.start()
	}
}

func TestToolProviderDuringParentEnd(t *testing.T) {
	t.Setenv("OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT", "128")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", "-1")
	reader := toolDurationReader(t)
	rec := tracetest.NewSpanRecorder()
	reenter := &toolOnParentEnd{}
	// Reenter before VeADK's OnEnd runs. There is no opportunity to
	// populate a processor-local cache before this second child starts.
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(reenter), sdktrace.WithSpanProcessor(NewVeADKSpanProcessor()),
		sdktrace.WithSpanProcessor(rec))
	defer func() { require.NoError(t, tp.Shutdown(context.Background())) }()
	tracer := tp.Tracer("ordinary")
	ctx, parent := tracer.Start(t.Context(), "parent")
	parent.SetAttributes(attribute.String(AttrGenAISystem, "p"))
	reenter.start = func() { runProviderTool(ctx, tracer) }
	p := &pausingToolParent{parent.(sdktrace.ReadWriteSpan), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{}, 2)
	go func() {
		runProviderTool(trace.ContextWithSpan(ctx, p), tracer)
		done <- struct{}{}
	}()
	select {
	case <-p.reading:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not enter provider lookup")
	}
	go func() {
		close(p.resume)
		parent.End()
		done <- struct{}{}
	}()
	for range 2 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("parent end or tool start blocked")
		}
	}
	spans := rec.Ended()
	require.Len(t, spans, 3)
	for _, s := range spans {
		assert.Equal(t, "p", getStringAttribute(s.Attributes(), AttrGenAISystem, ""), s.Name())
		if s.Name() != "parent" {
			assert.True(t, parent.SpanContext().Equal(s.Parent()))
			assert.True(t, s.SpanContext().IsSampled())
		}
	}
	checkToolDurations(t, reader, map[string]uint64{"p": 2})
}
