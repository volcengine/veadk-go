package observability

import (
	"fmt"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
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
