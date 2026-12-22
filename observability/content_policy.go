package observability

import (
	"os"
	"strconv"
	"strings"

	"github.com/volcengine/veadk-go/v2/configs"
	"go.opentelemetry.io/otel/attribute"
)

const captureContentEnv = "OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT"
const traceContentEnv = "OBSERVABILITY_OPENTELEMETRY_TRACE_CONTENT"

// Configure before ADK caches its content mode. An explicit disable takes
// precedence; otherwise the standard flag selects the destination.
func configureContentCapture(cfg *configs.OpenTelemetryConfig) error {
	if os.Getenv(traceContentEnv) == "" && cfg != nil && cfg.TraceContent != nil {
		if err := os.Setenv(traceContentEnv, strconv.FormatBool(*cfg.TraceContent)); err != nil {
			return err
		}
	}
	enabled, err := strconv.ParseBool(os.Getenv(traceContentEnv))
	if err != nil {
		return nil
	}
	if !enabled {
		return os.Setenv(captureContentEnv, "false")
	}
	if os.Getenv(captureContentEnv) == "" {
		return os.Setenv(captureContentEnv, "SPAN_ONLY")
	}
	return nil
}

func captureSpanContent() bool {
	if enabled, err := strconv.ParseBool(os.Getenv(traceContentEnv)); err == nil && !enabled {
		return false
	}
	mode := strings.ToUpper(strings.TrimSpace(os.Getenv(captureContentEnv)))
	if mode == "" {
		enabled, _ := strconv.ParseBool(os.Getenv(traceContentEnv))
		return enabled
	}
	return mode == "SPAN_ONLY" || mode == "SPAN_AND_EVENT"
}

func isContentAttribute(key string) bool {
	switch key {
	case retrievalQuery, retrievalDocuments, vikingRequest, vikingResponse:
		return true
	}
	return key == AttrGenAIInput || key == AttrGenAIOutput || key == AttrGenAIInputMessages || key == AttrGenAIOutputMessages || key == "gen_ai.system_instructions" || key == AttrGenAIToolInput || key == AttrGenAIToolOutput || key == AttrCozeloopInput || key == AttrCozeloopOutput || key == AttrInputValue || key == AttrOutputValue || key == ADKAttrToolCallArgsName || key == ADKAttrToolResponseName || key == AttrGenAIPrompt || key == AttrGenAICompletion || key == AttrGenAIMessages || key == AttrGenAIChoice || strings.HasPrefix(key, "gen_ai.prompt.") || strings.HasPrefix(key, "gen_ai.completion.")
}
func filterContentAttributes(attrs []attribute.KeyValue) []attribute.KeyValue {
	if captureSpanContent() {
		return attrs
	}
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, kv := range attrs {
		if !isContentAttribute(string(kv.Key)) {
			out = append(out, kv)
		}
	}
	return out
}
func isContentEvent(name string) bool {
	switch name {
	case "gen_ai.system.message", "gen_ai.user.message", "gen_ai.assistant.message", "gen_ai.tool.message", "gen_ai.choice", "gen_ai.content.prompt", "gen_ai.content.completion":
		return true
	}
	return false
}
