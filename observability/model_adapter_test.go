package observability_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	vemodel "github.com/volcengine/veadk-go/v2/model"
	"github.com/volcengine/veadk-go/v2/observability"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestAdapterModelTelemetry(t *testing.T) {
	for _, provider := range []string{"openai", "ark"} {
		for _, stream := range []bool{false, true} {
			for _, requestName := range []string{"", "requested", "rewritten"} {
				expectedModel := "requested"
				t.Run(fmt.Sprintf("%s/stream=%t/request=%s", provider, stream, requestName), func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var req struct {
							Model  string `json:"model"`
							Stream bool   `json:"stream"`
						}
						if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != expectedModel || req.Stream != stream {
							http.Error(w, "unexpected model request", 400)
							return
						}
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							fmt.Fprint(w, "data: {\"id\":\"test\",\"model\":\"resolved\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":8,\"total_tokens\":35,\"prompt_tokens_details\":{\"cached_tokens\":5}}}\n\ndata: [DONE]\n\n")
						} else {
							w.Header().Set("Content-Type", "application/json")
							fmt.Fprint(w, `{"id":"test","model":"resolved","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":35,"prompt_tokens_details":{"cached_tokens":5}}}`)
						}
					}))
					defer server.Close()
					var llm model.LLM
					var err error
					if provider == "ark" {
						llm, err = vemodel.NewArkModel(context.Background(), "requested", &vemodel.ArkClientConfig{APIKey: "synthetic", BaseURL: server.URL})
					} else {
						llm, err = vemodel.NewOpenAIModel(context.Background(), "requested", &vemodel.ClientConfig{APIKey: "synthetic", BaseURL: server.URL})
					}
					require.NoError(t, err)
					llm = observability.WrapModel(llm, observability.ModelTelemetryConfig{Provider: provider, ServerAddress: server.URL, RequestModel: llm.Name()})
					recorder := tracetest.NewSpanRecorder()
					tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
					t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
					ctx, span := tp.Tracer("test").Start(t.Context(), "generate_content requested")
					for _, err := range llm.GenerateContent(ctx, &model.LLMRequest{Model: requestName, Contents: genai.Text("hello")}, stream) {
						require.NoError(t, err)
					}
					span.End()
					require.Len(t, recorder.Ended(), 1)
					attrs := make(map[string]attribute.Value)
					for _, kv := range recorder.Ended()[0].Attributes() {
						attrs[string(kv.Key)] = kv.Value
					}
					require.Equal(t, provider, attrs["gen_ai.system"].AsString())
					require.Equal(t, expectedModel, attrs["gen_ai.request.model"].AsString())
					require.Equal(t, expectedModel, attrs["gen_ai.response.model"].AsString())
					require.Equal(t, "chat", attrs["gen_ai.request.type"].AsString())
					require.Equal(t, server.URL, attrs["server.address"].AsString())
					require.Equal(t, int64(20), attrs["gen_ai.usage.input_tokens"].AsInt64())
					require.Equal(t, int64(8), attrs["gen_ai.usage.output_tokens"].AsInt64())
					require.Equal(t, int64(35), attrs["gen_ai.usage.total_tokens"].AsInt64())
					require.Equal(t, int64(5), attrs["gen_ai.usage.cache_read_input_tokens"].AsInt64())
				})
			}
		}
	}
}
