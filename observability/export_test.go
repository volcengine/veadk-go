package observability

import "go.opentelemetry.io/otel/trace"

// RegisterMetricsForTest lets external integration tests attach an in-memory
// reader to the real shared instruments without adding a production API.
var RegisterMetricsForTest = registerMetrics

func ExpireTraceMappingForTest(id trace.TraceID) { GetRegistry().cleanupByTraceID(id, trace.SpanID{}) }
