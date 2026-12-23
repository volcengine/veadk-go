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

package observability_test

import (
	"context"
	"net"
	"os"
	"os/exec"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/apps"
	"github.com/volcengine/veadk-go/v2/configs"
	"github.com/volcengine/veadk-go/v2/observability"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	metricsvc "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracesvc "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
	"google.golang.org/grpc"
)

type exemplarTraceSink struct {
	tracesvc.UnimplementedTraceServiceServer
	mu    sync.Mutex
	spans map[string]*tracepb.Span
}

func (s *exemplarTraceSink) Export(_ context.Context, request *tracesvc.ExportTraceServiceRequest) (*tracesvc.ExportTraceServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, resource := range request.ResourceSpans {
		for _, scope := range resource.ScopeSpans {
			for _, span := range scope.Spans {
				s.spans[string(span.SpanId)] = span
			}
		}
	}
	return &tracesvc.ExportTraceServiceResponse{}, nil
}

type exemplarMetricSink struct {
	metricsvc.UnimplementedMetricsServiceServer
	mu     sync.Mutex
	points map[string][]*metricpb.HistogramDataPoint
}

func (s *exemplarMetricSink) Export(_ context.Context, request *metricsvc.ExportMetricsServiceRequest) (*metricsvc.ExportMetricsServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, resource := range request.ResourceMetrics {
		for _, scope := range resource.ScopeMetrics {
			for _, m := range scope.Metrics {
				switch m.Name {
				case observability.MetricNameOperationDuration, observability.MetricNameAPMPlusSpanLatency:
					s.points[m.Name] = append(s.points[m.Name], m.GetHistogram().GetDataPoints()...)
				}
			}
		}
	}
	return &metricsvc.ExportMetricsServiceResponse{}, nil
}

// A subprocess isolates the SDK's global tracer, meter, and singleton registration.
func TestMetricExemplarsRunner(t *testing.T) {
	if os.Getenv("VEADK_EXEMPLAR_RUNNER") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMetricExemplarsRunner$", "-test.v")
		cmd.Env = []string{"VEADK_EXEMPLAR_RUNNER=1", "OTEL_TRACES_SAMPLER=always_on", "OTEL_METRICS_EXEMPLAR_FILTER=trace_based", "OTEL_METRIC_EXPORT_INTERVAL=600000", "OTEL_BSP_SCHEDULE_DELAY=600000"}
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		return
	}

	ctx := t.Context()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	traceSink := &exemplarTraceSink{spans: make(map[string]*tracepb.Span)}
	metricSink := &exemplarMetricSink{points: make(map[string][]*metricpb.HistogramDataPoint)}
	server := grpc.NewServer()
	tracesvc.RegisterTraceServiceServer(server, traceSink)
	metricsvc.RegisterMetricsServiceServer(server, metricSink)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	on := true
	configs.GetGlobalConfig().Observability.OpenTelemetry = &configs.OpenTelemetryConfig{
		EnableMetrics: &on, ApmPlus: &configs.ApmPlusConfig{Endpoint: "http://" + listener.Addr().String(), Protocol: "grpc", APIKey: "synthetic-local-only"},
	}
	var original trace.TraceID
	capture, err := plugin.New(plugin.Config{Name: "capture_agent_id", BeforeAgentCallback: func(ctx agent.Context) (*genai.Content, error) {
		original = trace.SpanContextFromContext(ctx).TraceID()
		return nil, nil
	}})
	require.NoError(t, err)
	run := apps.RunConfig{PluginConfig: runner.PluginConfig{Plugins: []*plugin.Plugin{capture}}}
	run.AppendObservability()
	a, err := llmagent.New(llmagent.Config{Name: "exemplar_agent", Model: &exceptionFixture{scenario: "success"}})
	require.NoError(t, err)
	r, err := runner.New(runner.Config{AppName: "exemplar_test", Agent: a, PluginConfig: run.PluginConfig, SessionService: session.InMemoryService(), AutoCreateSession: true})
	require.NoError(t, err)
	for _, err := range r.Run(ctx, "user", "session", genai.NewContentFromText("hello", genai.RoleUser), agent.RunConfig{}) {
		require.NoError(t, err)
	}

	// This trace is not bridged by the Runner. Its recorded duration and IDs must stay unchanged.
	plain, span := otel.Tracer("exemplar-test").Start(ctx, "unchanged")
	observability.RecordOperationDuration(plain, .375, attribute.String("test.case", "unchanged"))
	span.End()

	// Expire the Runner bridge after measurement, with both signals still queued.
	// This is the same cleanup normally performed by the two-minute timer.
	require.True(t, original.IsValid())
	_, ok := observability.GetRegistry().GetVeadkTraceID(original)
	require.True(t, ok)
	observability.ExpireTraceMappingForTest(original)
	_, ok = observability.GetRegistry().GetVeadkTraceID(original)
	require.False(t, ok)
	require.NoError(t, observability.Shutdown(ctx)) // collect after every measured operation has ended

	traceSink.mu.Lock()
	defer traceSink.mu.Unlock()
	metricSink.mu.Lock()
	defer metricSink.mu.Unlock()
	for _, name := range []string{observability.MetricNameOperationDuration, observability.MetricNameAPMPlusSpanLatency} {
		t.Run(name, func(t *testing.T) {
			var bridged, unchanged bool
			for _, p := range metricSink.points[name] {
				for _, e := range p.Exemplars {
					exported := traceSink.spans[string(e.SpanId)]
					require.NotNil(t, exported, "no exported span for %x", e.SpanId)
					require.Equalf(t, exported.TraceId, e.TraceId, "span %s (%x)", exported.Name, e.SpanId)
					if exported.Name == "unchanged" {
						require.Equal(t, uint64(1), p.Count)
						require.Equal(t, .375, p.GetSum())
						require.Equal(t, .375, e.GetAsDouble())
						unchanged = true
					} else if exported.Name == "invoke_agent exemplar_agent" {
						require.Equal(t, uint64(1), p.Count)
						require.Positive(t, p.GetSum())
						require.Equal(t, p.GetSum(), e.GetAsDouble())
						require.True(t, original.IsValid())
						require.NotEqual(t, original[:], exported.TraceId, "expected a remapped Runner trace")
						bridged = true
					}
				}
			}
			require.True(t, bridged, "missing Runner exemplar")
			if name == observability.MetricNameOperationDuration {
				require.True(t, unchanged, "missing unmapped exemplar")
			}
		})
	}
}
