package pluginmanifest_test

import (
	"bytes"
	"testing"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/app/pluginmanifest"
)

func widgetManifest(kinds ...app.ManifestVersionKind) app.ManifestData {
	m := app.ManifestData{AppName: "widgets", Group: "widgets.example.com", PreferredVersion: "v2"}
	for i, kind := range kinds {
		m.Versions = append(m.Versions, app.ManifestVersion{Name: []string{"v1", "v2", "v3"}[i], Served: true, Kinds: []app.ManifestVersionKind{kind}})
	}
	return m
}

func widget(edit func(*app.ManifestVersionKind)) app.ManifestVersionKind {
	kind := app.ManifestVersionKind{Kind: "Widget", Plural: "Widgets", Resource: "widgets", Scope: "Namespaced"}
	if edit != nil {
		edit(&kind)
	}
	return kind
}

func TestGroupFromAppManifest(t *testing.T) {
	// The group need not belong to a plugin, and there is no settings kind.
	group, err := pluginmanifest.GroupFromAppManifest(widgetManifest(widget(nil), widget(nil)))
	require.NoError(t, err)
	require.Equal(t, "widgets.example.com", group.Group)
	require.Equal(t, "v2", group.PreferredVersion)
	require.Equal(t, []string{"Widget"}, group.KindNamesForVersion("v1"))
	require.Equal(t, "widgets", group.Kinds["Widget"].Resource)
	require.Len(t, group.Kinds["Widget"].Versions, 2)
	require.Nil(t, group.Kinds["Widget"].FolderScoped)

	_, err = pluginmanifest.GroupFromAppManifest(app.ManifestData{})
	require.Error(t, err)
}

func TestGroupFromAppManifestFolderScope(t *testing.T) {
	scoped := func(v *bool) func(*app.ManifestVersionKind) {
		return func(k *app.ManifestVersionKind) { k.FolderScoped = v }
	}
	cluster := func(v *bool) func(*app.ManifestVersionKind) {
		return func(k *app.ManifestVersionKind) { k.Scope = "Cluster"; k.FolderScoped = v }
	}
	for name, tc := range map[string]struct {
		kinds []app.ManifestVersionKind
		want  *bool
	}{
		"every version unset":         {[]app.ManifestVersionKind{widget(nil), widget(nil)}, nil},
		"every version opts out":      {[]app.ManifestVersionKind{widget(scoped(new(false))), widget(scoped(new(false)))}, new(false)},
		"one version unset":           {[]app.ManifestVersionKind{widget(scoped(new(false))), widget(nil)}, new(true)},
		"one version folder scoped":   {[]app.ManifestVersionKind{widget(scoped(new(false))), widget(scoped(new(true))), widget(scoped(new(false)))}, new(true)},
		"cluster versions disagree":   {[]app.ManifestVersionKind{widget(cluster(new(false))), widget(cluster(nil))}, nil},
		"every version folder scoped": {[]app.ManifestVersionKind{widget(nil), widget(scoped(new(true)))}, new(true)},
	} {
		t.Run(name, func(t *testing.T) {
			group, err := pluginmanifest.GroupFromAppManifest(widgetManifest(tc.kinds...))
			require.NoError(t, err)
			require.Equal(t, tc.want, group.Kinds["Widget"].FolderScoped)
		})
	}
}

func TestGroupFromAppManifestAdmission(t *testing.T) {
	validates := func(ops ...app.AdmissionOperation) func(*app.ManifestVersionKind) {
		return func(k *app.ManifestVersionKind) {
			k.Admission = &app.AdmissionCapabilities{Validation: &app.ValidationCapability{Operations: ops}}
		}
	}
	plugin := sdkmanifest.HookHandler{Engine: "plugin"}

	group, err := pluginmanifest.GroupFromAppManifest(widgetManifest(widget(validates(app.AdmissionOperationCreate)), widget(validates(app.AdmissionOperationCreate))))
	require.NoError(t, err)
	require.Equal(t, []sdkmanifest.AdmissionHook{{Operations: []sdkmanifest.AdmissionOperation{"CREATE"}, Default: &plugin}}, group.Kinds["Widget"].Hooks.Validation)

	group, err = pluginmanifest.GroupFromAppManifest(widgetManifest(widget(nil), widget(validates(app.AdmissionOperationCreate)), widget(func(k *app.ManifestVersionKind) {
		k.Admission = &app.AdmissionCapabilities{Mutation: &app.MutationCapability{Operations: []app.AdmissionOperation{app.AdmissionOperationUpdate}}}
	})))
	require.NoError(t, err)
	hooks := group.Kinds["Widget"].Hooks
	require.Equal(t, []sdkmanifest.AdmissionHook{{Operations: []sdkmanifest.AdmissionOperation{"CREATE"}, Versions: map[string]sdkmanifest.HookHandler{"v2": plugin}}}, hooks.Validation)
	require.Equal(t, &sdkmanifest.AdmissionHook{Operations: []sdkmanifest.AdmissionOperation{"UPDATE"}, Versions: map[string]sdkmanifest.HookHandler{"v3": plugin}}, hooks.Mutation)

	_, err = pluginmanifest.GroupFromAppManifest(widgetManifest(widget(validates(app.AdmissionOperationCreate)), widget(validates(app.AdmissionOperationUpdate))))
	require.ErrorContains(t, err, "validation operations differ across versions")
}

func TestGroupFromAppManifestRefusesSharedDifferences(t *testing.T) {
	_, err := pluginmanifest.GroupFromAppManifest(widgetManifest(widget(nil), widget(func(k *app.ManifestVersionKind) { k.Scope = "Cluster" })))
	require.ErrorContains(t, err, "different scope")
}

// Per-version admission survives export to an AppManifest and import back.
func TestPerVersionAdmissionRoundTrip(t *testing.T) {
	m := widgetManifest(widget(nil), widget(func(k *app.ManifestVersionKind) {
		k.Admission = &app.AdmissionCapabilities{Validation: &app.ValidationCapability{Operations: []app.AdmissionOperation{app.AdmissionOperationCreate}}}
	}))
	m.Group = "sample.ext.grafana.app"
	manifest, err := pluginmanifest.FromAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app", Server: true}), m)
	require.NoError(t, err)
	documents, err := pluginmanifest.ExportAppManifests(manifest)
	require.NoError(t, err)
	restored, err := pluginmanifest.ImportAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app", Server: true}), bytes.NewReader(documents[0]))
	require.NoError(t, err)
	require.Equal(t, manifest, restored)
	require.Equal(t, map[string]sdkmanifest.HookHandler{"v2": {Engine: "plugin"}}, restored.APIs[1].Kinds["Widget"].Hooks.Validation[0].Versions)
}
