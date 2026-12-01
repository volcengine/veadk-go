package observability

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ADK's native message payloads are retained. These projections follow the
// prompt/completion and role-event contracts used by veadk-python and Java.
type contentMessage struct {
	Role  string        `json:"role"`
	Parts []contentPart `json:"parts"`
}
type contentPart struct {
	Type      string          `json:"type"`
	Content   string          `json:"content"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Response  json.RawMessage `json:"response"`
	URI       string          `json:"uri"`
	MIMEType  string          `json:"mime_type"`
	Modality  string          `json:"modality"`
}

func legacyMessageRole(role string) string {
	switch role {
	case "assistant":
		return "model"
	case "tool":
		return "user"
	default:
		return role
	}
}
func readContentMessages(attrs []attribute.KeyValue, key string) []contentMessage {
	var messages []contentMessage
	if err := json.Unmarshal([]byte(getStringAttrFromList(attrs, key, "")), &messages); err != nil {
		return nil
	}
	return messages
}
func jsonContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}
func partImageURL(p contentPart) string {
	if p.Type == "uri" {
		return p.URI
	}
	if p.Type == "blob" && p.MIMEType != "" {
		return "data:" + p.MIMEType + ";base64," + p.Content
	}
	return ""
}

func partImageName(p contentPart) string {
	if p.URI == "" {
		return "<unknown_image_name>"
	}
	return path.Base(p.URI)
}
func toolCallAttributes(prefix string, p contentPart) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(prefix+".id", p.ID), attribute.String(prefix+".type", "function"),
		attribute.String(prefix+".function.name", p.Name), attribute.String(prefix+".function.arguments", jsonContent(p.Arguments)),
	}
}
func indexedMessageAttributes(messages []contentMessage, prefix string) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	index := 0
	for _, message := range messages {
		for _, part := range message.Parts {
			key := fmt.Sprintf("%s.%d", prefix, index)
			role := legacyMessageRole(message.Role)
			var values []attribute.KeyValue
			switch part.Type {
			case "text", "reasoning":
				values = []attribute.KeyValue{attribute.String(key+".role", role), attribute.String(key+".content", part.Content)}
			case "tool_call":
				if prefix == AttrGenAICompletion {
					values = append(values, attribute.String(key+".role", role))
				}
				values = append(values, toolCallAttributes(key+".tool_calls.0", part)...)
			case "tool_call_response":
				values = []attribute.KeyValue{attribute.String(key+".role", role), attribute.String(key+".content", jsonContent(part.Response))}
			case "uri", "blob":
				if prefix == AttrGenAIPrompt && part.Modality == "image" {
					url := partImageURL(part)
					values = []attribute.KeyValue{attribute.String(key+".type", "image_url"), attribute.String(key+".image_url.name", partImageName(part)), attribute.String(key+".image_url.url", url)}
				}
			}
			if len(values) > 0 {
				attrs = append(attrs, values...)
				index++
			}
		}
	}
	return attrs
}
func appendLLMProtocolAttributes(attrs []attribute.KeyValue) []attribute.KeyValue {
	existing := map[attribute.Key]bool{}
	for _, kv := range attrs {
		existing[kv.Key] = true
	}
	values := indexedMessageAttributes(readContentMessages(attrs, AttrGenAIInputMessages), AttrGenAIPrompt)
	values = append(values, indexedMessageAttributes(readContentMessages(attrs, AttrGenAIOutputMessages), AttrGenAICompletion)...)
	for _, kv := range values {
		if !existing[kv.Key] {
			attrs = append(attrs, kv)
			existing[kv.Key] = true
		}
	}
	return attrs
}
func messageEvent(message contentMessage, output bool, t time.Time) sdktrace.Event {
	role := legacyMessageRole(message.Role)
	name := "gen_ai.assistant.message"
	attrs := []attribute.KeyValue{attribute.String("role", role)}
	if output {
		name = EventGenAIChoice
		attrs = []attribute.KeyValue{attribute.String("message.role", role)}
	} else if role == "user" {
		name = EventGenAIUserMessage
	}
	for i, part := range message.Parts {
		switch part.Type {
		case "text", "reasoning":
			if output && len(message.Parts) == 1 {
				attrs = append(attrs, attribute.String("message.content", part.Content))
			} else if !output && role == "user" && len(message.Parts) == 1 {
				attrs = append(attrs, attribute.String("content", part.Content))
			} else {
				prefix := "parts"
				if output {
					prefix = "message.parts"
				}
				attrs = append(attrs, attribute.String(fmt.Sprintf("%s.%d.type", prefix, i), "text"), attribute.String(fmt.Sprintf("%s.%d.text", prefix, i), part.Content))
			}
		case "tool_call":
			prefix := "tool_calls.0"
			if output {
				prefix = "message.tool_calls.0"
			}
			attrs = append(attrs, toolCallAttributes(prefix, part)...)
		case "uri", "blob":
			if part.Modality == "image" {
				prefix := fmt.Sprintf("parts.%d", i)
				if output {
					prefix = "message." + prefix
				}
				attrs = append(attrs, attribute.String(prefix+".type", "image_url"), attribute.String(prefix+".image_url.url", partImageURL(part)), attribute.String(prefix+".image_url.name", partImageName(part)))
			}
		}
	}
	return sdktrace.Event{Name: name, Attributes: attrs, Time: t}
}
func appendLLMProtocolEvents(attrs []attribute.KeyValue, base []sdktrace.Event, t time.Time) []sdktrace.Event {
	existing := map[string]bool{}
	for _, event := range base {
		existing[event.Name] = true
	}
	appendEvent := func(event sdktrace.Event) {
		if !existing[event.Name] {
			base = append(base, event)
		}
	}
	var system []contentPart
	if json.Unmarshal([]byte(getStringAttrFromList(attrs, "gen_ai.system_instructions", "")), &system) == nil && len(system) > 0 {
		texts := []string{}
		for _, part := range system {
			if part.Content != "" {
				texts = append(texts, part.Content)
			}
		}
		appendEvent(sdktrace.Event{Name: "gen_ai.system.message", Time: t, Attributes: []attribute.KeyValue{attribute.String("role", "system"), attribute.String("content", strings.Join(texts, "\n"))}})
	}
	for _, message := range readContentMessages(attrs, AttrGenAIInputMessages) {
		hasOrdinary := false
		for _, part := range message.Parts {
			if part.Type == "tool_call_response" {
				appendEvent(sdktrace.Event{Name: "gen_ai.tool.message", Time: t, Attributes: []attribute.KeyValue{attribute.String("role", "tool"), attribute.String("id", part.ID), attribute.String("content", jsonContent(part.Response))}})
			} else {
				hasOrdinary = true
			}
		}
		if hasOrdinary {
			appendEvent(messageEvent(message, false, t))
		}
	}
	for _, message := range readContentMessages(attrs, AttrGenAIOutputMessages) {
		appendEvent(messageEvent(message, true, t))
	}
	return base
}
