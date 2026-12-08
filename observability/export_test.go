package observability

// RegisterMetricsForTest lets external integration tests attach an in-memory
// reader to the real shared instruments without adding a production API.
var RegisterMetricsForTest = registerMetrics
