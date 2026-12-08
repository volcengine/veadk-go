package observability

import (
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/genai"
)

func setAgentInputContent(span trace.Span, content *genai.Content, identity ...attribute.KeyValue) {
	if !captureSpanContent() || !span.IsRecording() || content == nil {
		return
	}
	raw := serializeAgentInput(content)
	if raw == "" {
		return
	}
	span.SetAttributes(attribute.String(AttrGenAIInput, raw))
	if len(identity) > 0 {
		span.AddEvent(EventGenAIUserMessage, trace.WithAttributes(identity...))
	}
	for i, part := range content.Parts {
		if part == nil {
			continue
		}
		attrs := []attribute.KeyValue{}
		if part.Text != "" {
			attrs = append(attrs, attribute.String(fmt.Sprintf("parts.%d.type", i), "text"), attribute.String(fmt.Sprintf("parts.%d.content", i), part.Text))
		} else if normalized := normalizePartForTelemetry(part); normalized != nil && normalized["type"] == "image_url" {
			image, _ := normalized["image_url"].(map[string]any)
			url, _ := image["url"].(string)
			name, _ := image["name"].(string)
			attrs = append(attrs, attribute.String(fmt.Sprintf("parts.%d.type", i), "image_url"), attribute.String(fmt.Sprintf("parts.%d.image_url.url", i), url), attribute.String(fmt.Sprintf("parts.%d.image_url.name", i), name))
		} else {
			continue
		}
		span.AddEvent(EventGenAIUserMessage, trace.WithAttributes(attrs...))
	}
}
func setAgentOutputContent(span trace.Span, content *genai.Content) {
	if !captureSpanContent() || !span.IsRecording() || content == nil {
		return
	}
	raw := serializeAgentOutput(content)
	if raw == "" {
		return
	}
	span.SetAttributes(attribute.String(AttrGenAIOutput, raw))
	for i, part := range content.Parts {
		if part == nil || part.Text == "" {
			continue
		}
		span.AddEvent(EventGenAIChoice, trace.WithAttributes(
			attribute.String(fmt.Sprintf("message.parts.%d.type", i), "text"), attribute.String(fmt.Sprintf("message.parts.%d.text", i), part.Text),
		))
	}
}

func agentInputIdentity(name, app, user, session string) []attribute.KeyValue {
	return []attribute.KeyValue{attribute.String("agent_name", name), attribute.String("app_name", app), attribute.String("user_id", user), attribute.String("session_id", session)}
}

// AgentTelemetryCallback captures immutable construction metadata without a
// global agent registry. Only the entry agent updates invocation identity.
func AgentTelemetryCallback(provider string) func(agent.Context) (*genai.Content, error) {
	if provider == "" {
		provider = FallbackModelProvider
	}
	return func(ctx agent.Context) (*genai.Content, error) {
		resolved := provider
		if value, ok := ctx.Value(ContextKeyModelProvider).(string); ok && value != "" {
			resolved = value
		}
		trace.SpanFromContext(ctx).SetAttributes(attribute.String(AttrGenAISystem, resolved))
		name, _ := ctx.State().Get(stateKeyEntryAgent)
		branch, _ := ctx.State().Get(stateKeyEntryBranch)
		if name == ctx.AgentName() && branch == ctx.Branch() {
			if value, _ := ctx.State().Get(stateKeyInvocationSpan); value != nil {
				if span, ok := value.(trace.Span); ok {
					span.SetAttributes(attribute.String(AttrGenAISystem, resolved))
				}
			}
		}
		return nil, nil
	}
}
