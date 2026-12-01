package observability

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"unicode"
)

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
