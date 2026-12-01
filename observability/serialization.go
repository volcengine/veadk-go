package observability

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"unicode"

	"google.golang.org/genai"
)

// Agent inputs use the SDK Content object, as in veadk-python and Java.
func serializeAgentInput(content *genai.Content) string {
	if content == nil {
		return ""
	}
	raw, err := marshalPythonSDK(content)
	if err != nil {
		return ""
	}
	return string(raw)
}

// Python wraps text/reasoning output in messages for APMPlus. Tool and
// multimodal outputs retain the SDK Content representation.
func serializeAgentOutput(content *genai.Content) string {
	if content == nil || len(content.Parts) == 0 {
		return ""
	}
	parts := make([]map[string]string, 0, len(content.Parts))
	for _, part := range content.Parts {
		if part == nil || part.Text == "" {
			return serializeAgentInput(content)
		}
		kind := "text"
		if part.Thought {
			kind = "reasoning"
		}
		parts = append(parts, map[string]string{"type": kind, "content": part.Text})
	}
	raw, err := json.Marshal(map[string]any{"messages": []any{map[string]any{"role": content.Role, "parts": parts}}})
	if err != nil {
		return ""
	}
	return string(raw)
}

func normalizePartForTelemetry(part *genai.Part) map[string]any {
	if part.Text != "" {
		return map[string]any{
			"type": "text",
			"text": part.Text,
		}
	}

	if part.FunctionCall != nil {
		return map[string]any{
			"type": "function_call",
			"id":   part.FunctionCall.ID,
			"name": part.FunctionCall.Name,
			"args": part.FunctionCall.Args,
		}
	}

	if part.FunctionResponse != nil {
		return map[string]any{
			"type":     "function_response",
			"id":       part.FunctionResponse.ID,
			"name":     part.FunctionResponse.Name,
			"response": part.FunctionResponse.Response,
		}
	}

	if part.FileData != nil {
		return normalizeFileDataForTelemetry(part.FileData)
	}

	if part.InlineData != nil {
		return normalizeInlineDataForTelemetry(part.InlineData)
	}

	return nil
}

func normalizeFileDataForTelemetry(file *genai.FileData) map[string]any {
	if file == nil {
		return nil
	}

	mimeType := file.MIMEType
	name := file.DisplayName
	url := file.FileURI

	if strings.HasPrefix(mimeType, "image/") {
		return map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"name": sourceImageName(name),
				"url":  url,
			},
		}
	}

	if strings.HasPrefix(mimeType, "video/") {
		return map[string]any{
			"type": "video_url",
			"video_url": map[string]any{
				"name": name,
				"url":  url,
			},
		}
	}

	if strings.HasPrefix(mimeType, "audio/") {
		return map[string]any{
			"type": "audio_url",
			"audio_url": map[string]any{
				"name": name,
				"url":  url,
			},
		}
	}

	return map[string]any{
		"type": "file",
		"file": map[string]any{
			"name":      name,
			"url":       url,
			"mime_type": mimeType,
		},
	}
}

func normalizeInlineDataForTelemetry(blob *genai.Blob) map[string]any {
	if blob == nil {
		return nil
	}

	mimeType := blob.MIMEType
	name := blob.DisplayName

	if strings.HasPrefix(mimeType, "text/") {
		return map[string]any{
			"type": "text",
			"text": string(blob.Data),
		}
	}

	url := ""
	if len(blob.Data) > 0 && mimeType != "" {
		url = fmt.Sprintf("data:%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(blob.Data))
	}

	if strings.HasPrefix(mimeType, "image/") {
		url = blob.DisplayName
		if url == "" {
			url = "<unknown_image_url>"
		}
		return map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"name": sourceImageName(name),
				"url":  url,
			},
		}
	}

	if strings.HasPrefix(mimeType, "video/") {
		return map[string]any{
			"type": "video_url",
			"video_url": map[string]any{
				"name": name,
				"url":  url,
			},
		}
	}

	if strings.HasPrefix(mimeType, "audio/") {
		return map[string]any{
			"type": "audio_url",
			"audio_url": map[string]any{
				"name": name,
				"url":  url,
			},
		}
	}

	return map[string]any{
		"type": "file",
		"file": map[string]any{
			"name":        name,
			"mime_type":   mimeType,
			"data_base64": url,
		},
	}
}

// Only SDK struct fields are renamed. Business maps (function arguments and
// responses) keep their keys, including nested camelCase keys.
func marshalPythonSDK(value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var data any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&data); err != nil {
		return nil, err
	}
	return json.Marshal(pythonSDKFields(data, reflect.TypeOf(value)))
}
func pythonSDKFields(data any, typ reflect.Type) any {
	if typ == nil || data == nil {
		return data
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Struct:
		object, ok := data.(map[string]any)
		if !ok || typ.PkgPath() != "google.golang.org/genai" {
			return data
		}
		out := make(map[string]any, len(object))
		for key, value := range object {
			out[key] = value
		}
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			key := strings.Split(field.Tag.Get("json"), ",")[0]
			if key == "" {
				key = field.Name
			}
			if key == "-" {
				continue
			}
			if value, exists := object[key]; exists {
				delete(out, key)
				out[sdkSnakeCase(key)] = pythonSDKFields(value, field.Type)
			}
		}
		return out
	case reflect.Slice, reflect.Array:
		if typ.Elem().Kind() == reflect.Uint8 {
			return "<not serializable>"
		}
		if list, ok := data.([]any); ok {
			for i := range list {
				list[i] = pythonSDKFields(list[i], typ.Elem())
			}
		}
	case reflect.Map:
		// Interface-valued maps contain arbitrary user data.
		if typ.Elem().Kind() != reflect.Interface {
			if object, ok := data.(map[string]any); ok {
				for key, value := range object {
					object[key] = pythonSDKFields(value, typ.Elem())
				}
			}
		}
	}
	return data
}
func sdkSnakeCase(value string) string {
	var out strings.Builder
	runes := []rune(value)
	for i, r := range runes {
		if unicode.IsUpper(r) && i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
			out.WriteByte('_')
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return out.String()
}
