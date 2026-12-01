package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/session"
)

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
	defer tp.Shutdown(t.Context())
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
