package apps

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/volcengine/veadk-go/v2/observability"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
)

func TestAppendObservabilityOrder(t *testing.T) {
	newPlugin := func(name string) *plugin.Plugin {
		p, err := plugin.New(plugin.Config{Name: name})
		require.NoError(t, err)
		return p
	}
	first, second := newPlugin("first"), newPlugin("second")
	configured := newPlugin(observability.PluginName)
	for _, tc := range []struct {
		name    string
		plugins []*plugin.Plugin
	}{
		{"empty", nil},
		{"business_plugins", []*plugin.Plugin{first, second}},
		{"configured_last", []*plugin.Plugin{first, second, configured}},
		{"configured_middle", []*plugin.Plugin{first, configured, second}},
		{"configured_first", []*plugin.Plugin{configured, first, second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := RunConfig{PluginConfig: runner.PluginConfig{Plugins: append([]*plugin.Plugin(nil), tc.plugins...), CloseTimeout: time.Second}}
			cfg.AppendObservability()
			require.Equal(t, observability.PluginName, cfg.PluginConfig.Plugins[0].Name())
			require.Equal(t, time.Second, cfg.PluginConfig.CloseTimeout)
			if len(tc.plugins) != 0 {
				require.Equal(t, []*plugin.Plugin{first, second}, cfg.PluginConfig.Plugins[1:])
			}
			if len(tc.plugins) == 3 {
				require.Same(t, configured, cfg.PluginConfig.Plugins[0])
			}
			before := append([]*plugin.Plugin(nil), cfg.PluginConfig.Plugins...)
			cfg.AppendObservability()
			require.Equal(t, before, cfg.PluginConfig.Plugins)
		})
	}
}
