package observability

import (
	"fmt"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genai"
)

func setAgentInputContent(span trace.Span, content *genai.Content) {
	if !span.IsRecording() || content == nil {
		return
	}
	raw := serializeAgentInput(content)
	legacy := serializeContentForTelemetry(content)
	if raw == "" {
		return
	}
	span.SetAttributes(attribute.String(AttrGenAIInput, raw), attribute.String(AttrInputValue, legacy))
	for i, part := range content.Parts {
		if part == nil {
			continue
		}
		attrs := []attribute.KeyValue{attribute.String("role", content.Role), attribute.String(AttrGenAIMessages, legacy)}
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
	span.AddEvent(EventGenAIContentPrompt, trace.WithAttributes(attribute.String(AttrInputValue, legacy)))
}
func setAgentOutputContent(span trace.Span, content *genai.Content) {
	if !span.IsRecording() || content == nil {
		return
	}
	raw := serializeAgentOutput(content)
	legacy := serializeContentForTelemetry(content)
	if raw == "" {
		return
	}
	span.SetAttributes(attribute.String(AttrGenAIOutput, raw), attribute.String(AttrOutputValue, legacy))
	for i, part := range content.Parts {
		if part == nil || part.Text == "" {
			continue
		}
		span.AddEvent(EventGenAIChoice, trace.WithAttributes(
			attribute.String("message.role", content.Role), attribute.String(fmt.Sprintf("message.parts.%d.type", i), "text"), attribute.String(fmt.Sprintf("message.parts.%d.text", i), part.Text), attribute.String(AttrGenAIChoice, legacy),
		))
	}
	span.AddEvent(EventGenAIContentCompletion, trace.WithAttributes(attribute.String(AttrOutputValue, legacy)))
}
