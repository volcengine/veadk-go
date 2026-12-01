package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

func TestCallTypePrecedence(t *testing.T) {
	t.Setenv(EnvCallType, "environment")
	state, err := trace.ParseTraceState("call_type=trace")
	require.NoError(t, err)
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceState: state}))
	require.Equal(t, "trace", GetCallType(ctx))
	require.Equal(t, "explicit", GetCallType(context.WithValue(ctx, ContextKeyCallType, "explicit")))
	require.Empty(t, GetCallType(context.WithValue(ctx, ContextKeyCallType, "")))
	require.Equal(t, "environment", GetCallType(t.Context()))
}
