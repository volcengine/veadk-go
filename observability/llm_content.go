package observability

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// ADK's native message payloads are retained. These projections follow the
// prompt/completion and role-event contracts used by veadk-python and Java.
type contentMessage struct {
	Role  string        `json:"role"`
	Parts []contentPart `json:"parts"`
}
type contentPart struct {
	Type        string          `json:"type"`
	Content     string          `json:"content"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Arguments   json.RawMessage `json:"arguments"`
	Response    json.RawMessage `json:"response"`
	URI         string          `json:"uri"`
	MIMEType    string          `json:"mime_type"`
	Modality    string          `json:"modality"`
	DisplayName string          `json:"display_name"`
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
	if p.DisplayName != "" {
		return sourceImageName(p.DisplayName)
	}
	if p.URI == "" {
		return "<unknown_image_name>"
	}
	return path.Base(p.URI)
}
func toolCallAttributes(prefix string, p contentPart) []attribute.KeyValue {
	if p.ID == "" {
		p.ID = "<unkown_function_call_id>"
	}
	if p.Name == "" {
		p.Name = "<unknown_function_name>"
	}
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
func appendLLMProtocolAttributes(attrs []attribute.KeyValue, recorded ...bool) []attribute.KeyValue {
	existing := map[attribute.Key]bool{}
	for _, kv := range attrs {
		existing[kv.Key] = true
	}
	var values []attribute.KeyValue
	if len(recorded) < 1 || !recorded[0] {
		values = indexedMessageAttributes(readContentMessages(attrs, AttrGenAIInputMessages), AttrGenAIPrompt)
	}
	if len(recorded) < 2 || !recorded[1] {
		values = append(values, indexedMessageAttributes(readContentMessages(attrs, AttrGenAIOutputMessages), AttrGenAICompletion)...)
	}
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
	toolIndex := 0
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
			prefix := fmt.Sprintf("tool_calls.%d", toolIndex)
			if output {
				prefix = "message." + prefix
			}
			attrs = append(attrs, toolCallAttributes(prefix, part)...)
			toolIndex++
		case "uri", "blob":
			if part.Modality == "image" {
				prefix := fmt.Sprintf("parts.%d", i)
				if output {
					prefix = "message." + prefix
				}
				url := partImageURL(part)
				if url == "" {
					url = "<unknown_image_url>"
				}
				attrs = append(attrs, attribute.String(prefix+".type", "image_url"), attribute.String(prefix+".image_url.url", url), attribute.String(prefix+".image_url.name", partImageName(part)))
			}
		}
	}
	return sdktrace.Event{Name: name, Attributes: attrs, Time: t}
}
func appendLLMProtocolEvents(attrs []attribute.KeyValue, base []sdktrace.Event, t time.Time, recorded ...bool) []sdktrace.Event {
	fingerprint := func(event sdktrace.Event) string {
		values := map[string]any{}
		for _, kv := range event.Attributes {
			values[string(kv.Key)] = kv.Value.AsInterface()
		}
		encoded, _ := json.Marshal(values)
		return event.Name + string(encoded)
	}
	existing := map[string]int{}
	for _, event := range base {
		existing[fingerprint(event)]++
	}
	appendEvent := func(event sdktrace.Event) {
		key := fingerprint(event)
		if existing[key] > 0 {
			existing[key]--
			return
		}
		base = append(base, event)
	}
	var system []contentPart
	if (len(recorded) < 1 || !recorded[0]) && json.Unmarshal([]byte(getStringAttrFromList(attrs, "gen_ai.system_instructions", "")), &system) == nil && len(system) > 0 {
		texts := []string{}
		for _, part := range system {
			if part.Content != "" {
				texts = append(texts, part.Content)
			}
		}
		appendEvent(sdktrace.Event{Name: "gen_ai.system.message", Time: t, Attributes: []attribute.KeyValue{attribute.String("role", "system"), attribute.String("content", strings.Join(texts, "\n"))}})
	}
	for _, message := range readContentMessages(attrs, AttrGenAIInputMessages) {
		if len(recorded) > 0 && recorded[0] {
			break
		}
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
		if len(recorded) > 1 && recorded[1] {
			break
		}
		appendEvent(messageEvent(message, true, t))
	}
	return base
}

const requestContentRecorded = ADKAttributePrefix + "veadk_request_content_recorded"
const responseContentRecorded = ADKAttributePrefix + "veadk_response_content_recorded"

func sourceMessage(content *genai.Content) contentMessage {
	if content == nil {
		return contentMessage{}
	}
	message := contentMessage{Role: content.Role}
	for _, part := range content.Parts {
		value := contentPart{}
		if part != nil {
			switch {
			case part.FunctionCall != nil:
				value.Type = "tool_call"
				value.ID = part.FunctionCall.ID
				value.Name = part.FunctionCall.Name
				value.Arguments, _ = json.Marshal(part.FunctionCall.Args)
				if part.FunctionCall.Args == nil {
					value.Arguments = json.RawMessage("{}")
				}
			case part.FunctionResponse != nil:
				value.Type = "tool_call_response"
				value.ID = part.FunctionResponse.ID
				value.Name = part.FunctionResponse.Name
				value.Response, _ = json.Marshal(part.FunctionResponse.Response)
			case part.Text != "":
				value.Type = "text"
				if part.Thought {
					value.Type = "reasoning"
				}
				value.Content = part.Text
			case part.InlineData != nil:
				value.Type = "uri"
				value.Modality = "image"
				value.URI = part.InlineData.DisplayName
				value.DisplayName = part.InlineData.DisplayName
			case part.FileData != nil && strings.HasPrefix(part.FileData.MIMEType, "image/"):
				value.Type = "uri"
				value.Modality = "image"
				value.URI = part.FileData.FileURI
				value.DisplayName = part.FileData.DisplayName
			}
		}
		// Keep part positions for multipart events and output completion indexes.
		message.Parts = append(message.Parts, value)
	}
	return message
}

func recordRequestContent(span trace.Span, req *model.LLMRequest) {
	if req == nil || !span.IsRecording() || !captureSpanContent() {
		return
	}
	span.SetAttributes(attribute.Bool(requestContentRecorded, true))
	var messages []contentMessage
	for _, content := range req.Contents {
		if content != nil {
			messages = append(messages, sourceMessage(content))
		}
	}
	span.SetAttributes(indexedMessageAttributes(messages, AttrGenAIPrompt)...)
	system := "None"
	if req.Config != nil && req.Config.SystemInstruction != nil {
		system = serializeAgentInput(req.Config.SystemInstruction)
	}
	span.AddEvent("gen_ai.system.message", trace.WithAttributes(attribute.String("role", "system"), attribute.String("content", system)))
	for _, message := range messages {
		for _, event := range sourceRequestEvents(message) {
			span.AddEvent(event.Name, trace.WithAttributes(event.Attributes...))
		}
	}
}

func sourceRequestEvents(message contentMessage) []eventContent {
	var events []eventContent
	ordinary := false
	for _, part := range message.Parts {
		if part.Type == "tool_call_response" {
			events = append(events, eventContent{"gen_ai.tool.message", []attribute.KeyValue{attribute.String("role", "tool"), attribute.String("id", part.ID), attribute.String("content", jsonContent(part.Response))}})
		} else if part.Type != "" {
			ordinary = true
		}
	}
	if ordinary {
		event := messageEvent(message, false, time.Time{})
		events = append(events, eventContent{event.Name, event.Attributes})
	}
	return events
}

type eventContent struct {
	Name       string
	Attributes []attribute.KeyValue
}

func recordResponseContent(span trace.Span, response *model.LLMResponse) {
	if response == nil || !span.IsRecording() || !captureSpanContent() {
		return
	}
	span.SetAttributes(attribute.Bool(responseContentRecorded, true))
	if response.Content == nil || len(response.Content.Parts) == 0 {
		return
	}
	message := sourceMessage(response.Content)
	if !response.Partial {
		for i, part := range message.Parts {
			attrs := indexedMessageAttributes([]contentMessage{{Role: message.Role, Parts: []contentPart{part}}}, AttrGenAICompletion)
			for j := range attrs {
				attrs[j].Key = attribute.Key(strings.Replace(string(attrs[j].Key), AttrGenAICompletion+".0.", fmt.Sprintf("%s.%d.", AttrGenAICompletion, i), 1))
			}
			span.SetAttributes(attrs...)
		}
	}
	event := messageEvent(message, true, time.Time{})
	span.AddEvent(event.Name, trace.WithAttributes(event.Attributes...))
}

func sourceImageName(name string) string {
	if name == "" {
		return "<unknown_image_name>"
	}
	return path.Base(name)
}
