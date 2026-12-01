package observability

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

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
