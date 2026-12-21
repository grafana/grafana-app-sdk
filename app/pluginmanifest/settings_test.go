package pluginmanifest

import (
	"bytes"
	"encoding/json/v2"
	"slices"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	sdkplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin"
)

// WithSettings returns m with the settings group that the plugin SDK derives from
// plugin.json for an app plugin, before m's own APIs, as callers pass the properties.
func WithSettings(m sdkmanifest.PluginManifest) sdkmanifest.PluginManifest {
	pluginJSON, err := json.Marshal(map[string]any{"id": m.ID, "type": "app", "backend": m.Server})
	if err != nil {
		panic(err)
	}
	derived, err := sdkplugin.DeriveManifestFromPluginJSON(bytes.NewReader(pluginJSON))
	if err != nil {
		panic(err)
	}
	m.APIs = append(slices.Clone(derived.APIs), m.APIs...)
	return m
}
