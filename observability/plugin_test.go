package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/session"
)

func TestMergeUsageTotals(t *testing.T) {
	t.Run("use provided total", func(t *testing.T) {
		prompt, candidate, total := mergeUsageTotals(100, 200, 300, 10, 20, 40)
		assert.Equal(t, int64(110), prompt)
		assert.Equal(t, int64(220), candidate)
		assert.Equal(t, int64(340), total)
	})

	t.Run("preserve SDK zero total", func(t *testing.T) {
		prompt, candidate, total := mergeUsageTotals(100, 200, 300, 10, 20, 0)
		assert.Equal(t, int64(110), prompt)
		assert.Equal(t, int64(220), candidate)
		assert.Equal(t, int64(300), total)
	})

	t.Run("all zeros", func(t *testing.T) {
		prompt, candidate, total := mergeUsageTotals(0, 0, 0, 0, 0, 0)
		assert.Equal(t, int64(0), prompt)
		assert.Equal(t, int64(0), candidate)
		assert.Equal(t, int64(0), total)
	})
}

func TestRegisterTraceMappingIfPossible(t *testing.T) {
	t.Run("register when both span contexts are valid", func(t *testing.T) {
		registry := GetRegistry()

		adkTraceID, _ := trace.TraceIDFromHex("11111111111111111111111111111111")
		adkSpanID, _ := trace.SpanIDFromHex("1111111111111111")
		veadkTraceID, _ := trace.TraceIDFromHex("22222222222222222222222222222222")
		veadkSpanID, _ := trace.SpanIDFromHex("2222222222222222")

		adkSC := trace.NewSpanContext(trace.SpanContextConfig{TraceID: adkTraceID, SpanID: adkSpanID, TraceFlags: trace.FlagsSampled})
		veadkSC := trace.NewSpanContext(trace.SpanContextConfig{TraceID: veadkTraceID, SpanID: veadkSpanID, TraceFlags: trace.FlagsSampled})

		ok := registerTraceMappingIfPossible(registry, adkSC, veadkSC)
		assert.True(t, ok)

		mappedTraceID, exists := registry.GetVeadkTraceID(adkTraceID)
		assert.True(t, exists)
		assert.Equal(t, veadkTraceID, mappedTraceID)
	})

	t.Run("skip when adk span context is invalid", func(t *testing.T) {
		registry := GetRegistry()

		veadkTraceID, _ := trace.TraceIDFromHex("33333333333333333333333333333333")
		veadkSpanID, _ := trace.SpanIDFromHex("3333333333333333")
		veadkSC := trace.NewSpanContext(trace.SpanContextConfig{TraceID: veadkTraceID, SpanID: veadkSpanID, TraceFlags: trace.FlagsSampled})

		ok := registerTraceMappingIfPossible(registry, trace.SpanContext{}, veadkSC)
		assert.False(t, ok)
	})
}

type metadataContext struct {
	agent.Context
	base         context.Context
	state        session.State
	name, branch string
}

func (c metadataContext) Value(key any) any    { return c.base.Value(key) }
func (c metadataContext) State() session.State { return c.state }
func (c metadataContext) AgentName() string    { return c.name }
func (c metadataContext) Branch() string       { return c.branch }

func TestAgentMetadataDoesNotOverwriteEntryProvider(t *testing.T) {
	svc := session.InMemoryService()
	created, err := svc.Create(t.Context(), &session.CreateRequest{AppName: "test", UserID: "u", SessionID: "s"})
	require.NoError(t, err)
	state := created.Session.State()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(NewVeADKSpanProcessor()), sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
	ctx, root := tp.Tracer("test").Start(t.Context(), "invocation")
	require.NoError(t, state.Set(stateKeyInvocationSpan, root))
	require.NoError(t, state.Set(stateKeyEntryAgent, "entry"))
	require.NoError(t, state.Set(stateKeyEntryBranch, ""))
	agentCtx, entry := tp.Tracer("test").Start(ctx, "invoke_agent entry")
	_, err = AgentTelemetryCallback("ark")(metadataContext{base: agentCtx, state: state, name: "entry"})
	require.NoError(t, err)
	childCtx, child := tp.Tracer("test").Start(agentCtx, "invoke_agent child")
	_, err = AgentTelemetryCallback("openai")(metadataContext{base: childCtx, state: state, name: "child", branch: "entry.child"})
	require.NoError(t, err)
	_, llm := tp.Tracer("test").Start(childCtx, "generate_content child")
	llm.End()
	child.End()
	entry.End()
	root.End()
	spans := recorder.Ended()
	require.Equal(t, "openai", getStringAttribute(spans[0].Attributes(), AttrGenAISystem, ""))
	require.Equal(t, "ark", getStringAttribute(spans[3].Attributes(), AttrGenAISystem, ""))
}
