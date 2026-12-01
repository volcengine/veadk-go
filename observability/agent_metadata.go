package observability

import (
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/genai"
)

// AgentTelemetryCallback captures immutable construction metadata without a
// global agent registry. Only the entry agent updates invocation identity.
func AgentTelemetryCallback(provider string) func(agent.Context) (*genai.Content, error) {
	if provider == "" {
		provider = FallbackModelProvider
	}
	return func(ctx agent.Context) (*genai.Content, error) {
		trace.SpanFromContext(ctx).SetAttributes(attribute.String(AttrGenAISystem, provider))
		name, _ := ctx.State().Get(stateKeyEntryAgent)
		branch, _ := ctx.State().Get(stateKeyEntryBranch)
		if name == ctx.AgentName() && branch == ctx.Branch() {
			if value, _ := ctx.State().Get(stateKeyInvocationSpan); value != nil {
				if span, ok := value.(trace.Span); ok {
					span.SetAttributes(attribute.String(AttrGenAISystem, provider))
				}
			}
		}
		return nil, nil
	}
}
