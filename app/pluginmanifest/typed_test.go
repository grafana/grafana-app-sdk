package pluginmanifest_test

import (
	"encoding/json/v2"
	"testing"

	sdkapp "github.com/grafana/grafana-plugin-sdk-go/v3/app"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-app-sdk/app"
	wire "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
	"github.com/grafana/grafana-app-sdk/app/pluginmanifest"
)

func TestTypedConversion(t *testing.T) {
	details, err := app.VersionSchemaFromMap(map[string]any{"HealthCheckDetails": map[string]any{"type": "object", "properties": map[string]any{"status": map[string]any{"type": "string"}}}}, "HealthCheckDetails")
	require.NoError(t, err)
	input := app.ManifestData{AppName: "sample-app", Group: "sample.ext.grafana.app", PreferredVersion: "v1",
		Versions: []app.ManifestVersion{
			{Name: "v1", Served: true, Kinds: []app.ManifestVersionKind{{Kind: "DataSource", Plural: "DataSources", Resource: "datasources", Scope: "Namespaced", Health: &app.ManifestVersionKindHealth{Endpoint: new(true), Details: details}, Query: &app.ManifestVersionKindQuery{Endpoint: new(false)}}}},
			{Name: "v0alpha1", Rewrite: "v1"},
		},
		ExtraPermissions: &app.Permissions{AccessKinds: []app.KindPermission{{Group: "folder.grafana.app", Resource: "folders", Actions: []app.KindPermissionAction{"get"}}}},
	}
	second := app.ManifestData{AppName: "sample-app", Group: "other.ext.grafana.app", Versions: []app.ManifestVersion{{Name: "v1", Served: true}}}
	props := sdkapp.PluginManifest{ID: "sample-app", Title: "Sample", Server: true, Runnables: []sdkapp.Runnable{{Target: "worker", Description: "Work"}}}
	before, err := json.Marshal(input)
	require.NoError(t, err)
	manifest, err := pluginmanifest.FromAppManifests(props, input, second)
	require.NoError(t, err)
	require.Len(t, manifest.APIs, 2)
	require.Empty(t, props.APIs)
	after, err := json.Marshal(input)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after))
	require.Equal(t, props.Runnables, manifest.Runnables)
	require.Equal(t, "folder.grafana.app", manifest.Access.Kinds[0].Group)
	require.Equal(t, "v1", manifest.APIs[0].Versions[1].Rewrite)
	restored, err := pluginmanifest.ToAppManifests(manifest)
	require.NoError(t, err)
	require.Len(t, restored, 2)
	require.Equal(t, input.Versions[1], restored[0].Versions[1])
	kind := restored[0].Versions[0].Kinds[0]
	require.NotNil(t, kind.Health)
	require.True(t, *kind.Health.Endpoint)
	require.Equal(t, details.AsOpenAPI3SchemasMap(), kind.Health.Details.AsOpenAPI3SchemasMap())
	require.False(t, *kind.Query.Endpoint)
	spec, err := wire.SpecFromManifestData(restored[0])
	require.NoError(t, err)
	raw, err := json.Marshal(spec.Versions[1])
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"v0alpha1","rewrite":"v1"}`, string(raw))
}

func TestTypedConversionRejectsInvalidRewrite(t *testing.T) {
	for name, version := range map[string]app.ManifestVersion{
		"missing target": {Name: "v0", Rewrite: "missing"},
		"self":           {Name: "v0", Rewrite: "v0"},
		"served":         {Name: "v0", Rewrite: "v1", Served: true},
	} {
		t.Run(name, func(t *testing.T) {
			input := app.ManifestData{AppName: "sample-app", Group: "sample-app", Versions: []app.ManifestVersion{{Name: "v1", Served: true}, version}}
			result, err := pluginmanifest.FromAppManifests(sdkapp.PluginManifest{ID: "sample-app"}, input)
			require.Error(t, err)
			require.Empty(t, result.ID)
			_, err = wire.SpecFromManifestData(input)
			require.Error(t, err)
		})
	}
}
