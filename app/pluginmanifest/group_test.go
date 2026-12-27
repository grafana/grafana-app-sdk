package pluginmanifest_test

import (
	"bytes"
	"testing"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	"github.com/stretchr/testify/require"
	"k8s.io/kube-openapi/pkg/spec3"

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

	// Operations that differ across versions are logged, not an error: the hook admits all of them.
	group, err = pluginmanifest.GroupFromAppManifest(widgetManifest(widget(validates(app.AdmissionOperationCreate)), widget(validates(app.AdmissionOperationUpdate, app.AdmissionOperationCreate))))
	require.NoError(t, err)
	require.Equal(t, []sdkmanifest.AdmissionOperation{"CREATE", "UPDATE"}, group.Kinds["Widget"].Hooks.Validation[0].Operations)
	group, err = pluginmanifest.GroupFromAppManifest(widgetManifest(widget(validates(app.AdmissionOperationCreate)), widget(validates(app.AdmissionOperationAny))))
	require.NoError(t, err)
	require.Equal(t, []sdkmanifest.AdmissionOperation{"*"}, group.Kinds["Widget"].Hooks.Validation[0].Operations)
}

// Shared properties that differ across versions are logged, not an error, so an app loading its
// manifest at startup still runs: the first version's are kept, and conversion is on if any
// version declares it.
func TestGroupFromAppManifestAllowsSharedDifferences(t *testing.T) {
	group, err := pluginmanifest.GroupFromAppManifest(widgetManifest(widget(nil), widget(func(k *app.ManifestVersionKind) { k.Scope = "Cluster" })))
	require.NoError(t, err)
	require.Nil(t, group.Kinds["Widget"].ClusterScoped)
	require.Len(t, group.Kinds["Widget"].Versions, 2)

	group, err = pluginmanifest.GroupFromAppManifest(widgetManifest(widget(nil), widget(func(k *app.ManifestVersionKind) { k.Conversion = true })))
	require.NoError(t, err)
	require.Equal(t, []sdkmanifest.ObjectConversion{{Engine: "plugin"}}, group.Kinds["Widget"].Hooks.Conversions)
}

// A route without an operationId is still a route of the group. Only a
// PluginManifest, which publishes every route, needs one.
func TestGroupFromAppManifestKeepsUnnamedRoutes(t *testing.T) {
	m := widgetManifest(widget(func(k *app.ManifestVersionKind) {
		k.Routes = map[string]spec3.PathProps{"inspect": {Get: &spec3.Operation{}}}
	}), widget(nil))
	m.Versions[1].OpenAPI.Paths = map[string]spec3.PathProps{"/namespaces/{namespace}/report": {Get: &spec3.Operation{}}}

	group, err := pluginmanifest.GroupFromAppManifest(m)
	require.NoError(t, err)
	require.Contains(t, group.Versions[0].OpenAPI.Paths, "/namespaces/{namespace}/widgets/{name}/inspect")
	require.Contains(t, group.Versions[1].OpenAPI.Paths, "/namespaces/{namespace}/report")

	m.Group = "widgets.ext.grafana.app"
	_, err = pluginmanifest.FromAppManifests(pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "widgets-app", Server: true}), m)
	require.ErrorContains(t, err, "operationId")
}

// A kind version without a schema has none, so it is served with the plugin
// SDK's default schema.
func TestGroupFromAppManifestLeavesAMissingSchemaUnset(t *testing.T) {
	schema, err := app.VersionSchemaFromMap(map[string]any{"Widget": map[string]any{
		"type": "object", "properties": map[string]any{"spec": map[string]any{"type": "object"}},
	}}, "Widget")
	require.NoError(t, err)
	group, err := pluginmanifest.GroupFromAppManifest(widgetManifest(widget(nil), widget(func(k *app.ManifestVersionKind) { k.Schema = schema })))
	require.NoError(t, err)
	require.Nil(t, group.Kinds["Widget"].Versions["v1"].Schema)
	require.NotNil(t, group.Kinds["Widget"].Versions["v2"].Schema)
}

// A manifest that serves no version converts to a group that serves none, so a
// caller can tell it has nothing to serve. Its preferred version is dropped.
func TestGroupFromAppManifestServingNoVersion(t *testing.T) {
	for name, versions := range map[string][]app.ManifestVersion{
		"no versions":   nil,
		"only unserved": {{Name: "v1", Served: false, Kinds: []app.ManifestVersionKind{widget(nil)}}},
	} {
		t.Run(name, func(t *testing.T) {
			group, err := pluginmanifest.GroupFromAppManifest(app.ManifestData{AppName: "widgets", Group: "widgets.example.com", PreferredVersion: "v1", Versions: versions})
			require.NoError(t, err)
			require.Empty(t, group.PreferredVersion)
			for _, v := range group.Versions {
				require.False(t, v.Served)
			}
		})
	}

	m := widgetManifest(widget(nil), widget(nil))
	m.Versions[1].Served = false
	_, err := pluginmanifest.GroupFromAppManifest(m)
	require.Error(t, err, "a preferred version that is not served is still refused when another is")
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

// A manifest built in code, or converted from a document written before
// Resource was required, has no resource, as decoding one would fill in.
func TestGroupFromAppManifestDefaultsResource(t *testing.T) {
	noResource := widget(func(k *app.ManifestVersionKind) { k.Resource = "" })
	m := widgetManifest(noResource, noResource)
	group, err := pluginmanifest.GroupFromAppManifest(m)
	require.NoError(t, err)
	require.Equal(t, "widgets", group.Kinds["Widget"].Resource)
	require.Empty(t, m.Versions[0].Kinds[0].Resource, "the input is not changed")

	properties := pluginmanifest.WithSettings(sdkmanifest.PluginManifest{ID: "widgets-app"})
	m.Group = "widgets.ext.grafana.app"
	pm, err := pluginmanifest.FromAppManifests(properties, m)
	require.NoError(t, err)
	require.Equal(t, "widgets", pm.APIs[len(pm.APIs)-1].Kinds["Widget"].Resource)
}

func TestAccessFromAppManifest(t *testing.T) {
	m := widgetManifest(widget(nil), widget(nil))
	m.ExtraPermissions = &app.Permissions{
		AccessKinds:          []app.KindPermission{{Group: "folder.grafana.app", Resource: "folders", Actions: []app.KindPermissionAction{"get"}}},
		DelegatedAccessKinds: []app.KindPermission{{Group: "dashboard.grafana.app", Resource: "dashboards", Actions: []app.KindPermissionAction{"list"}}},
	}
	m.Roles = map[string]app.ManifestRole{"reader": {Title: "Reader", Kinds: []app.ManifestRoleKind{{Kind: "Widget", Verbs: []string{"get", "list"}}}}}
	m.RoleBindings = &app.ManifestRoleBindings{Viewer: []string{"reader"}}

	access, roles, err := pluginmanifest.AccessFromAppManifest(m)
	require.NoError(t, err)
	require.Equal(t, sdkmanifest.PluginAccess{
		Kinds:     []sdkmanifest.KindPermission{{Group: "folder.grafana.app", Resource: "folders", Actions: []sdkmanifest.KindPermissionAction{"get"}}},
		Delegated: []sdkmanifest.KindPermission{{Group: "dashboard.grafana.app", Resource: "dashboards", Actions: []sdkmanifest.KindPermissionAction{"list"}}},
	}, access)
	require.Equal(t, []sdkmanifest.RoleKind{{Group: "widgets.example.com", Kind: "Widget", Verbs: []string{"get", "list"}}}, roles.Declare["reader"].Kinds,
		"a role's kinds are in the declaration's group")
	require.Equal(t, []string{"reader"}, roles.Bindings.Viewer)

	t.Run("an API that cannot be converted still yields its access", func(t *testing.T) {
		broken := m
		broken.PreferredVersion = "v1"
		// A kind needs a plural.
		broken.Versions = []app.ManifestVersion{{Name: "v1", Served: true, Kinds: []app.ManifestVersionKind{{Kind: "Widget"}}}}
		_, err := pluginmanifest.GroupFromAppManifest(broken)
		require.Error(t, err)
		access, _, err := pluginmanifest.AccessFromAppManifest(broken)
		require.NoError(t, err)
		require.Len(t, access.Kinds, 1)
	})

	t.Run("role routes are refused", func(t *testing.T) {
		_, _, err := pluginmanifest.AccessFromAppManifest(app.ManifestData{Group: "widgets.example.com", Roles: map[string]app.ManifestRole{"r": {Routes: []string{"ping"}}}})
		require.ErrorContains(t, err, "routes")
	})

	t.Run("additional bindings are refused", func(t *testing.T) {
		_, _, err := pluginmanifest.AccessFromAppManifest(app.ManifestData{Group: "widgets.example.com", RoleBindings: &app.ManifestRoleBindings{Additional: map[string][]string{"x": {"r"}}}})
		require.ErrorContains(t, err, "additional")
	})
}
