package observability_test

import (
	"context"
	"errors"
	"github.com/volcengine/veadk-go/v2/auth/veauth"
	"github.com/volcengine/veadk-go/v2/common"
	vemodel "github.com/volcengine/veadk-go/v2/model"
	"iter"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/apps"
	"github.com/volcengine/veadk-go/v2/configs"
	"github.com/volcengine/veadk-go/v2/observability"
	arkmodel "github.com/volcengine/volcengine-go-sdk/service/arkruntime/model"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/agent/workflowagents/sequentialagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// Each case gets its own process because providers and instruments initialize
// once globally. Only synthetic configuration is passed to the child.
func TestLLMExceptionMetricsRunner(t *testing.T) {
	cases := []string{"success", "error", "stream_error", "plugin_fallback", "agent_fallback", "metrics_disabled", "three_calls"}
	if scenario := os.Getenv("VEADK_LLM_EXCEPTION_CASE"); scenario != "" {
		runLLMExceptionCase(t, scenario)
		return
	}
	for _, scenario := range cases {
		t.Run(scenario, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestLLMExceptionMetricsRunner$", "-test.v")
			cmd.Env = []string{"VEADK_LLM_EXCEPTION_CASE=" + scenario}
			cmd.Dir = t.TempDir()
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)
			t.Logf("%s", output)
		})
	}
}

// Opt-in smoke test against ARK using the existing lazy Role credential source.
// No credentials or provider error bodies are written to test output.
func TestLLMExceptionMetricsLiveArk(t *testing.T) {
	if os.Getenv("VEADK_LIVE_ARK") != "1" {
		t.Skip("set VEADK_LIVE_ARK=1 with Role credentials to run live ARK checks")
	}
	for _, scenario := range []string{"live_success", "live_error"} {
		t.Run(scenario, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestLLMExceptionMetricsRunner$", "-test.v", "-test.timeout=60s")
			cmd.Env = append(os.Environ(), "VEADK_LLM_EXCEPTION_CASE="+scenario)
			cmd.Dir = t.TempDir()
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)
			t.Logf("%s", output)
		})
	}
}

type exceptionFixture struct {
	provider  model.LLM
	scenario  string
	original  error
	calls     int
	streaming bool
}

func (m *exceptionFixture) Name() string {
	if m.provider != nil {
		return m.provider.Name()
	}
	return "exception-fixture"
}
func (m *exceptionFixture) GenerateContent(ctx context.Context, _req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	m.calls++
	m.streaming = stream
	return func(yield func(*model.LLMResponse, error) bool) {
		if m.provider != nil {
			for resp, err := range m.provider.GenerateContent(ctx, _req, stream) {
				if err != nil {
					m.original = err
				}
				if !yield(resp, err) {
					return
				}
			}
			return
		}
		if m.scenario == "stream_error" {
			if !yield(&model.LLMResponse{Content: genai.NewContentFromText("partial", genai.RoleModel), Partial: true}, nil) {
				return
			}
		}
		if m.scenario != "success" && (m.scenario != "three_calls" || m.calls == 2) {
			yield(nil, m.original)
			return
		}
		yield(&model.LLMResponse{Content: genai.NewContentFromText("success", genai.RoleModel), TurnComplete: true}, nil)
	}
}

func runLLMExceptionCase(t *testing.T, scenario string) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, observability.ContextKeyModelProvider, "fixture")
	reader := sdkmetric.NewManualReader()
	observability.RegisterMetricsForTest([]sdkmetric.Reader{reader})
	t.Cleanup(func() {
		require.NoError(t, otel.GetMeterProvider().(*sdkmetric.MeterProvider).Shutdown(context.Background()))
	})
	// Configure only synthetic telemetry, then exercise SDK default assembly.
	enabled := scenario != "metrics_disabled"
	cfgGlobal := configs.GetGlobalConfig().Observability
	cfgGlobal.OpenTelemetry.EnableMetrics = &enabled
	cfgGlobal.OpenTelemetry.Stdout = &configs.StdoutConfig{Enable: true}
	original := errors.New("synthetic model failure")
	fixture := &exceptionFixture{scenario: scenario, original: original}
	if scenario == "live_success" || scenario == "live_error" {
		name := common.DEFAULT_MODEL_AGENT_NAME
		if value := os.Getenv("VEADK_LIVE_ARK_MODEL"); value != "" {
			name = value
		}
		if scenario == "live_error" {
			name = "veadk-exception-metrics-nonexistent-model"
		}
		var err error
		fixture.provider, err = vemodel.NewArkModel(ctx, name, &vemodel.ArkClientConfig{
			APIKeyProvider: veauth.NewArkTokenProvider(veauth.ArkTokenProviderConfig{MaxAttempts: 1}),
			ExtraBody:      map[string]any{"thinking": map[string]string{"type": "disabled"}},
		})
		require.NoError(t, err)
	}
	var fallbackCalls int
	fallback := func(_ agent.Context, _ *model.LLMRequest, err error) (*model.LLMResponse, error) {
		require.ErrorIs(t, err, original)
		fallbackCalls++
		return &model.LLMResponse{Content: genai.NewContentFromText("fallback", genai.RoleModel), TurnComplete: true}, nil
	}
	cfg := llmagent.Config{Name: "test_agent", Model: fixture}
	plugins := []*plugin.Plugin{}
	if scenario == "plugin_fallback" {
		p, err := plugin.New(plugin.Config{Name: "fallback", OnModelErrorCallback: fallback})
		require.NoError(t, err)
		plugins = append(plugins, p)
	}
	if scenario == "agent_fallback" || scenario == "three_calls" {
		cfg.OnModelErrorCallbacks = []llmagent.OnModelErrorCallback{fallback}
	}
	appConfig := apps.RunConfig{PluginConfig: runner.PluginConfig{Plugins: plugins}}
	appConfig.AppendObservability()
	plugins = appConfig.PluginConfig.Plugins
	a, err := llmagent.New(cfg)
	require.NoError(t, err)
	if scenario == "three_calls" {
		subAgents := []agent.Agent{a}
		for _, name := range []string{"second_agent", "third_agent"} {
			cfg.Name = name
			subAgent, err := llmagent.New(cfg)
			require.NoError(t, err)
			subAgents = append(subAgents, subAgent)
		}
		a, err = sequentialagent.New(sequentialagent.Config{AgentConfig: agent.Config{Name: "three_model_calls", SubAgents: subAgents}})
		require.NoError(t, err)
	}
	r, err := runner.New(runner.Config{AppName: "exceptions_test", Agent: a, SessionService: session.InMemoryService(), AutoCreateSession: true, PluginConfig: runner.PluginConfig{Plugins: plugins}})
	require.NoError(t, err)
	runConfig := agent.RunConfig{}
	if scenario == "stream_error" {
		runConfig.StreamingMode = agent.StreamingModeSSE
	}
	runs := 1
	var partialSeen bool
	for i := 0; i < runs; i++ {
		var runErr error
		var text string
		for event, err := range r.Run(ctx, "user", "session", genai.NewContentFromText("hello", genai.RoleUser), runConfig) {
			if err != nil {
				runErr = err
				break
			}
			if event != nil && event.Content != nil {
				for _, part := range event.Content.Parts {
					text += part.Text
				}
				partialSeen = partialSeen || event.Partial
			}
		}
		switch scenario {
		case "error", "stream_error", "metrics_disabled":
			require.ErrorIs(t, runErr, original)
		case "live_error":
			require.True(t, runErr != nil, "expected a live model error")
			require.True(t, errors.Is(runErr, fixture.original), "original live error must propagate")
			var apiErr *arkmodel.APIError
			require.True(t, errors.As(runErr, &apiErr), "expected an ARK API error, not a local or credential failure")
			require.True(t, apiErr.HTTPStatusCode == 400 || apiErr.HTTPStatusCode == 404, "expected a rejected model request")
		case "live_success":
			require.True(t, runErr == nil, "live model call failed (provider details withheld)")
			require.NotEmpty(t, text)
		case "three_calls":
			require.NoError(t, runErr)
			require.Equal(t, "successfallbacksuccess", text)
		default:
			require.NoError(t, runErr)
			if scenario == "plugin_fallback" || scenario == "agent_fallback" {
				require.Equal(t, "fallback", text)
			} else {
				require.Equal(t, "success", text)
			}
		}
	}
	wantCalls := runs
	if scenario == "three_calls" {
		wantCalls = 3
	}
	require.Equal(t, wantCalls, fixture.calls)
	if scenario == "stream_error" {
		require.True(t, fixture.streaming)
		require.True(t, partialSeen)
	}
	if scenario == "plugin_fallback" || scenario == "agent_fallback" || scenario == "three_calls" {
		require.Equal(t, 1, fallbackCalls)
	}
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	var count int64
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != observability.MetricNameExceptions {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			require.True(t, sum.IsMonotonic)
			for _, dp := range sum.DataPoints {
				count += dp.Value
				require.Equal(t, 5, dp.Attributes.Len())
				for key, want := range map[string]string{observability.AttrGenAISystem: "fixture", "gen_ai_response_model": fixture.Name(), observability.MetricAttrGenAIOperationName: observability.OperationNameChat, observability.MetricAttrGenAIOperationType: observability.OperationTypeLLM, observability.MetricAttrErrorType: observability.ErrorTypeError} {
					value, ok := dp.Attributes.Value(attribute.Key(key))
					require.True(t, ok, "missing %s", key)
					require.Equal(t, want, value.AsString())
				}
			}
		}
	}
	want := int64(1)
	if scenario == "success" || scenario == "metrics_disabled" || scenario == "live_success" {
		want = 0
	}
	require.Equal(t, want, count)
	t.Logf("scenario=%s model_calls=%d exceptions=%d fallback_calls=%d", scenario, fixture.calls, count, fallbackCalls)
}
