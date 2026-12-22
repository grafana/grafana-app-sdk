package pluginmanifest_test

import (
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"testing"

	"k8s.io/kube-openapi/pkg/spec3"
	"k8s.io/kube-openapi/pkg/validation/spec"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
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
	props := pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app", Title: "Sample", Server: true, Runnables: []sdkmanifest.Runnable{{Target: "worker", Description: "Work"}}})
	before, err := json.Marshal(input)
	require.NoError(t, err)
	manifest, err := pluginmanifest.FromAppManifests(props, input, second)
	require.NoError(t, err)
	require.Len(t, manifest.APIs, 3) // the settings group, then the two app-sdk groups
	require.Len(t, props.APIs, 1)
	after, err := json.Marshal(input)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after))
	require.Equal(t, props.Runnables, manifest.Runnables)
	require.Equal(t, "folder.grafana.app", manifest.Access.Kinds[0].Group)
	require.Equal(t, "v1", manifest.APIs[1].Versions[1].Rewrite)
	restored, err := pluginmanifest.ToAppManifests(manifest)
	require.NoError(t, err)
	require.Len(t, restored, 2)
	require.Equal(t, input.Versions[1], restored[0].Versions[1])
	kind := restored[0].Versions[0].Kinds[0]
	require.NotNil(t, kind.Health)
	require.True(t, *kind.Health.Endpoint)
	require.Equal(t, details.AsOpenAPI3SchemasMap(), kind.Health.Details.AsOpenAPI3SchemasMap())
	require.Nil(t, kind.Query) // the plugin SDK leaves out a query declared with endpoint: false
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
			input := app.ManifestData{AppName: "sample-app", Group: "sample.ext.grafana.app", Versions: []app.ManifestVersion{{Name: "v1", Served: true}, version}}
			result, err := pluginmanifest.FromAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app"}), input)
			require.Error(t, err)
			require.Empty(t, result.ID)
			_, err = wire.SpecFromManifestData(input)
			require.Error(t, err)
		})
	}
}

func TestTypedConversionPreservesOpenAPINumbersAndAliases(t *testing.T) {
	input := app.ManifestData{AppName: "sample-app", Group: "sample.ext.grafana.app", Versions: []app.ManifestVersion{
		{Name: "v1", Served: true, OpenAPI: app.ManifestVersionOpenAPI{Paths: map[string]spec3.PathProps{"/number": {Get: &spec3.Operation{OperationProps: spec3.OperationProps{OperationId: "getNumber"}, Extensions: spec.Extensions{"x-number": jsonv1.Number("9007199254740993")}}}}}},
		{Name: "v0", Rewrite: "v1"},
	}}
	manifest, err := pluginmanifest.FromAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app"}), input)
	require.NoError(t, err)
	restored, err := pluginmanifest.ToAppManifests(manifest)
	require.NoError(t, err)
	require.Equal(t, "v1", restored[0].PreferredVersion)
	require.Equal(t, jsonv1.Number("9007199254740993"), restored[0].Versions[0].OpenAPI.Paths["/number"].Get.Extensions["x-number"])
}

func TestTypedConversionRejectsConflictingRoleGrant(t *testing.T) {
	input := app.ManifestData{AppName: "sample-app", Group: "sample.ext.grafana.app", Versions: []app.ManifestVersion{{Name: "v1", Served: true, Kinds: []app.ManifestVersionKind{{Kind: "Widget", Plural: "Widgets", Resource: "widgets", Scope: "Namespaced"}}}}, Roles: map[string]app.ManifestRole{"reader": {Kinds: []app.ManifestRoleKind{{Kind: "Widget", PermissionSet: new("viewer"), Verbs: []string{"delete"}}}}}}
	_, err := pluginmanifest.FromAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app"}), input)
	require.ErrorContains(t, err, "both permissionSet and verbs")
}

func TestTypedImportIdentifiesInvalidInput(t *testing.T) {
	first := app.ManifestData{AppName: "sample-app", Group: "first.ext.grafana.app", Versions: []app.ManifestVersion{{Name: "v1", Served: true}}}
	second := first
	second.Group = "second.ext.grafana.app"
	second.PreferredVersion = "missing"
	result, err := pluginmanifest.FromAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app"}), first, second)
	require.ErrorContains(t, err, `AppManifest[1] group "second.ext.grafana.app"`)
	require.ErrorContains(t, err, "unknown preferred version")
	require.Equal(t, sdkmanifest.PluginManifest{}, result)
}

func TestTypedImportRejectsEmptyOperation(t *testing.T) {
	input := app.ManifestData{AppName: "sample-app", Group: "sample.ext.grafana.app", Versions: []app.ManifestVersion{{
		Name: "v1", Served: true, OpenAPI: app.ManifestVersionOpenAPI{Paths: map[string]spec3.PathProps{"/ping": {Get: &spec3.Operation{}}}},
	}}}
	m, err := pluginmanifest.FromAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app"}), input)
	require.ErrorContains(t, err, "GET /ping: custom route must declare an operationId")
	require.Empty(t, m.APIs)
}
