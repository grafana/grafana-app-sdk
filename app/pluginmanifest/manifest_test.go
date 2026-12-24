package pluginmanifest_test

import (
	"bytes"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"strings"
	"testing"

	wire "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
	appcompat "github.com/grafana/grafana-app-sdk/app/pluginmanifest"

	"github.com/stretchr/testify/require"
	"k8s.io/kube-openapi/pkg/spec3"
	"k8s.io/kube-openapi/pkg/validation/spec"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	"github.com/grafana/grafana-plugin-sdk-go/v3/manifest/manifestio"
)

// migrationManifest is an app plugin with its settings group first, then two app-sdk groups.
func migrationManifest() sdkmanifest.PluginManifest {
	return appcompat.WithSettings(sdkmanifest.PluginManifest{
		ID: "test-app", Title: "Test", Version: "1.2.3", Server: true,
		Runnables: []sdkmanifest.Runnable{{Target: "watcher", Description: "Watch things"}},
		Access:    sdkmanifest.PluginAccess{Permissions: []sdkmanifest.Permission{{Action: "plugins.app:access", Scope: "plugins:id:test-app"}}},
		APIs: []sdkmanifest.GroupDefinition{
			{Group: "first.ext.grafana.app", PreferredVersion: "v1", Versions: []sdkmanifest.VersionDefinition{{Name: "v1", Served: true}, {Name: "v0alpha1", Rewrite: "v1"}}},
			{Group: "second.ext.grafana.app", PreferredVersion: "v2", Versions: []sdkmanifest.VersionDefinition{{Name: "v2", Served: true}}},
		},
	})
}

func TestPluginManifestNativeAndLegacyConversion(t *testing.T) {
	original := migrationManifest()
	original.APIs[1].Versions[0].OpenAPI.Paths = map[string]spec3.PathProps{
		"/large": {Get: &spec3.Operation{OperationProps: spec3.OperationProps{OperationId: "getLarge"}, Extensions: spec.Extensions{"x-number": jsonv1.Number("9007199254740993")}}},
	}
	var native bytes.Buffer
	require.NoError(t, manifestio.Write(&native, original))
	require.NotContains(t, native.String(), `"kind": "AppManifest"`)
	require.NotContains(t, native.String(), `"kind": "GroupDefinition"`)
	loaded, err := manifestio.Read(bytes.NewReader(native.Bytes()))
	require.NoError(t, err)
	require.Equal(t, original.ID, loaded.ID)
	require.Equal(t, original.Runnables, loaded.Runnables)
	require.Equal(t, original.Access.Permissions, loaded.Access.Permissions)
	require.Equal(t, "v1", loaded.APIs[1].Versions[1].Rewrite)

	legacy, err := appcompat.ExportAppManifests(original)
	require.NoError(t, err)
	require.Len(t, legacy, 2)
	require.Contains(t, string(legacy[0]), `"x-number":9007199254740993`)
	for i, document := range legacy {
		var envelope struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Spec       struct {
				Group          string `json:"group"`
				AppName        string `json:"appName"`
				AppDisplayName string `json:"appDisplayName"`
			} `json:"spec"`
		}
		require.NoError(t, json.Unmarshal(document, &envelope))
		require.Equal(t, "apps.grafana.app/v1alpha2", envelope.APIVersion)
		require.Equal(t, "AppManifest", envelope.Kind)
		require.Equal(t, original.APIs[i+1].Group, envelope.Spec.Group) // the settings group is not exported
		require.Equal(t, original.ID, envelope.Spec.AppName)
		require.Equal(t, original.Title, envelope.Spec.AppDisplayName)
		require.NotContains(t, string(document), "watcher")
		require.NotContains(t, string(document), "plugins.app:access")
	}
	properties := appcompat.WithSettings(sdkmanifest.PluginManifest{ID: original.ID, Title: original.Title, Server: true, Runnables: original.Runnables})
	restored, err := appcompat.ImportAppManifests(properties, bytes.NewReader(legacy[0]), bytes.NewReader(legacy[1]))
	require.NoError(t, err)
	require.Len(t, properties.APIs, 1)
	require.Equal(t, jsonv1.Number("9007199254740993"), restored.APIs[1].Versions[0].OpenAPI.Paths["/large"].Get.Extensions["x-number"])
	require.Len(t, restored.APIs, 3)
	require.Equal(t, properties.Runnables, restored.Runnables)
	require.Empty(t, restored.Access.Permissions) // Plugin-only data is not encoded in AppManifest.
	roundTrip, err := appcompat.ExportAppManifests(restored)
	require.NoError(t, err)
	require.Equal(t, legacy, roundTrip)
	restored.Runnables[0].Description = "Changed"
	require.Equal(t, "Watch things", properties.Runnables[0].Description)
}

func TestLegacyKindResourceNames(t *testing.T) {
	const input = `{"apiVersion":"apps.grafana.app/v1alpha2","kind":"AppManifest",
		"spec":{"appName":"example-app","group":"example.ext.grafana.app","versions":[{
			"name":"v1","served":true,"kinds":[
				{"kind":"Person","plural":"People","scope":"Namespaced"},
				{"kind":"Widget","plural":"Widgets","resource":"gadgets","scope":"Namespaced"}
			]
		}]}}`
	props := appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "example-app"})
	m, err := appcompat.ImportAppManifests(props, strings.NewReader(input))
	require.NoError(t, err)
	kinds := m.APIs[1].Kinds
	require.Equal(t, "people", kinds["Person"].Resource)
	require.Equal(t, "gadgets", kinds["Widget"].Resource)

	docs, err := appcompat.ExportAppManifests(m)
	require.NoError(t, err)
	require.Len(t, docs, 1)
	var exported wire.AppManifest
	require.NoError(t, json.Unmarshal(docs[0], &exported))
	require.Len(t, exported.Spec.Versions, 1)
	require.Len(t, exported.Spec.Versions[0].Kinds, 2)
	for _, kind := range exported.Spec.Versions[0].Kinds {
		want := kinds[kind.Kind].Resource
		require.NotEmpty(t, want)
		require.Equal(t, new(want), kind.Resource)
		require.Equal(t, new(want), kind.Plural)
	}
}

func TestAppManifestImportIsAtomic(t *testing.T) {
	original := migrationManifest()
	legacy, err := appcompat.ExportAppManifests(original)
	require.NoError(t, err)
	properties := appcompat.WithSettings(sdkmanifest.PluginManifest{ID: original.ID})
	for _, readers := range [][]jsontext.Value{
		{legacy[0], legacy[0]},
		{legacy[0], jsontext.Value(`{"kind":"AppManifest","apiVersion":"apps.grafana.app/v1alpha1","spec":{}}`)},
	} {
		got, err := appcompat.ImportAppManifests(properties, bytes.NewReader(readers[0]), bytes.NewReader(readers[1]))
		require.Error(t, err)
		require.Equal(t, sdkmanifest.PluginManifest{}, got)
		require.Len(t, properties.APIs, 1)
	}
	_, err = appcompat.ImportAppManifests(original, bytes.NewReader(legacy[0]))
	require.ErrorContains(t, err, "duplicate group")
	require.Len(t, original.APIs, 3)
}

func TestZeroAPIManifestExport(t *testing.T) {
	manifest := appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "test-app", Runnables: []sdkmanifest.Runnable{{Target: "watcher"}}})
	documents, err := appcompat.ExportAppManifests(manifest)
	require.NoError(t, err)
	require.Empty(t, documents) // the settings group is not exported
	var native bytes.Buffer
	require.NoError(t, manifestio.Write(&native, manifest))
	loaded, err := manifestio.Read(&native)
	require.NoError(t, err)
	require.Len(t, loaded.APIs, 1)
	require.Equal(t, manifest.ID, loaded.APIs[0].Group)
	require.Equal(t, manifest.Runnables, loaded.Runnables)
}

func TestPluginManifestVersionSelection(t *testing.T) {
	var native bytes.Buffer
	require.NoError(t, manifestio.Write(&native, migrationManifest()))
	const current = `"apiVersion": "apps.grafana.app/v1alpha1"`
	require.Equal(t, 1, strings.Count(native.String(), current))
	// The group before grafana-plugin-sdk-go#2016 is still read.
	legacy := strings.Replace(native.String(), current, `"apiVersion": "app.grafana.app/v1alpha1"`, 1)
	loaded, err := manifestio.Read(strings.NewReader(legacy))
	require.NoError(t, err)
	require.Equal(t, migrationManifest().ID, loaded.ID)
	const unknown = "apps.grafana.app/v99"
	raw := strings.Replace(native.String(), current, `"apiVersion": "`+unknown+`"`, 1)
	_, err = manifestio.Read(strings.NewReader(raw))
	require.ErrorContains(t, err, `unsupported PluginManifest apiVersion "`+unknown+`"`)
}

func TestImportDefaultsPreferredToConcreteVersion(t *testing.T) {
	raw := `{"apiVersion":"apps.grafana.app/v1alpha2","kind":"AppManifest","spec":{"appName":"test-app","group":"test.ext.grafana.app","versions":[{"name":"v1","served":true,"kinds":[]},{"name":"v0alpha1","rewrite":"v1"}]}}`
	manifest, err := appcompat.ImportAppManifests(appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "test-app"}), strings.NewReader(raw))
	require.NoError(t, err)
	require.Equal(t, "v1", manifest.APIs[1].PreferredVersion)
	require.Equal(t, "v1", manifest.APIs[1].Versions[1].Rewrite)
}

func TestImportRejectsLossyDeclarations(t *testing.T) {
	for name, spec := range map[string]string{
		"unknown role field": `"roles":{"reader":{"title":"Reader","description":"Read","unknownGrant":true}}`,
		"unknown field":      `"unknownCapability":true`,
		"conflicting grant":  `"roles":{"reader":{"title":"Reader","description":"Read","kinds":[{"kind":"Widget","permissionSet":"viewer","verbs":["delete"]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			raw := `{"apiVersion":"apps.grafana.app/v1alpha2","kind":"AppManifest","spec":{"appName":"test-app","group":"test.ext.grafana.app","versions":[],` + spec + `}}`
			manifest, err := appcompat.ImportAppManifests(appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "test-app"}), strings.NewReader(raw))
			require.Error(t, err)
			require.Empty(t, manifest.ID)
		})
	}
}

func TestMixedRoutesSurviveAppManifestRoundTrip(t *testing.T) {
	original := migrationManifest()
	group := &original.APIs[1]
	group.Versions[0].OpenAPI.Paths = map[string]spec3.PathProps{
		"/hello": {Get: &spec3.Operation{OperationProps: spec3.OperationProps{OperationId: "hello"}}},
	}
	group.Kinds = map[string]sdkmanifest.KindDefinition{
		"Widget": {Resource: "widgets", Versions: map[string]sdkmanifest.VersionedKindDefinition{
			"v1": {Routes: map[string]spec3.PathProps{"/describe": {Get: &spec3.Operation{OperationProps: spec3.OperationProps{OperationId: "describeWidget"}}}}},
		}},
		"Global": {Resource: "globals", ClusterScoped: &sdkmanifest.ClusterScopedKind{}, Versions: map[string]sdkmanifest.VersionedKindDefinition{
			"v1": {Routes: map[string]spec3.PathProps{"/inspect": {Post: &spec3.Operation{OperationProps: spec3.OperationProps{OperationId: "inspectGlobal"}}}}},
		}},
	}

	documents, err := appcompat.ExportAppManifests(original)
	require.NoError(t, err)
	require.Len(t, group.Versions[0].OpenAPI.Paths, 1, "export must not change the native group")
	require.Contains(t, group.Kinds["Widget"].Versions["v1"].Routes, "/describe")

	restored, err := appcompat.ImportAppManifests(appcompat.WithSettings(sdkmanifest.PluginManifest{ID: original.ID, Server: true}), bytes.NewReader(documents[0]))
	require.NoError(t, err)
	paths := restored.APIs[1].Versions[0].OpenAPI.Paths
	require.Len(t, paths, 3)
	require.Equal(t, "hello", paths["/hello"].Get.OperationId)
	require.Equal(t, "describeWidget", paths["/namespaces/{namespace}/widgets/{name}/describe"].Get.OperationId)
	require.Equal(t, "inspectGlobal", paths["/globals/{name}/inspect"].Post.OperationId)
	require.Equal(t, 1, bytes.Count(documents[0], []byte("describeWidget")))
}

func TestImportAppExamplesBookmark(t *testing.T) {
	raw, err := os.ReadFile("testdata/bookmark.json")
	require.NoError(t, err)
	manifest, err := appcompat.ImportAppManifests(appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "example-bookmark-app"}), bytes.NewReader(raw))
	require.NoError(t, err)
	require.Len(t, manifest.APIs, 2)
	api := manifest.APIs[1]
	require.Equal(t, "examplebookmarkapp.ext.grafana.app", api.Group)
	require.Contains(t, api.KindNamesForVersion(api.Versions[0].Name), "Bookmark")
	require.Nil(t, api.Kinds["Bookmark"].ClusterScoped)
	require.Equal(t, new(false), api.Kinds["Bookmark"].FolderScoped)
	require.Len(t, manifest.Roles.Declare, 3)
	require.Equal(t, api.Group, manifest.Roles.Declare["example-bookmark-app:reader"].Kinds[0].Group)
	documents, err := appcompat.ExportAppManifests(manifest)
	require.NoError(t, err)
	restored, err := appcompat.ImportAppManifests(appcompat.WithSettings(sdkmanifest.PluginManifest{ID: manifest.ID}), bytes.NewReader(documents[0]))
	require.NoError(t, err)
	require.Equal(t, manifest, restored)
}

func TestExportIsDeterministic(t *testing.T) {
	raw, err := os.ReadFile("testdata/bookmark.json")
	require.NoError(t, err)
	manifest, err := appcompat.ImportAppManifests(appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "example-bookmark-app"}), bytes.NewReader(raw))
	require.NoError(t, err)
	first, err := appcompat.ExportAppManifests(manifest)
	require.NoError(t, err)
	for range 32 {
		next, err := appcompat.ExportAppManifests(manifest)
		require.NoError(t, err)
		require.Len(t, next, len(first))
		for i := range first {
			require.Equal(t, string(first[i]), string(next[i]), "unchanged declarations must produce identical generated files")
		}
	}
}

func TestImportRejectsNilReader(t *testing.T) {
	documents, err := appcompat.ExportAppManifests(migrationManifest())
	require.NoError(t, err)
	properties := appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "test-app"})
	result, err := appcompat.ImportAppManifests(properties, bytes.NewReader(documents[0]), nil)
	require.ErrorContains(t, err, "AppManifest[1]: reader is nil")
	require.Equal(t, sdkmanifest.PluginManifest{}, result)
	require.Len(t, properties.APIs, 1)
}

func TestExportKeepsCustomRoutes(t *testing.T) {
	for _, id := range []string{"test-app", "test-datasource"} {
		m := migrationManifest()
		m.ID = id
		m.APIs = m.APIs[:1]
		m.APIs[0].Group = id
		v := &m.APIs[0].Versions[0]
		if id == "test-datasource" {
			m.APIs[0].Kinds = nil
		}
		v.OpenAPI.Paths = map[string]spec3.PathProps{"/ping": {Get: &spec3.Operation{OperationProps: spec3.OperationProps{OperationId: "getPing"}}}}
		docs, err := appcompat.ExportAppManifests(m)
		require.NoError(t, err)
		require.Len(t, docs, 1)
		require.Contains(t, string(docs[0]), "getPing")
	}
}

func TestLegacyKindConversions(t *testing.T) {
	const input = `{"apiVersion":"apps.grafana.app/v1alpha2","kind":"AppManifest",
 "spec":{"group":"sample.ext.grafana.app","appName":"sample-app","versions":[
 {"name":"v1","kinds":[{"kind":"Widget","scope":"Cluster","conversion":true}]},
 {"name":"v2","kinds":[{"kind":"Widget","scope":"Cluster","conversion":true}]}]}}`
	props := appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app", Server: true})
	manifest, err := appcompat.ImportAppManifests(props, strings.NewReader(input))
	require.NoError(t, err)
	group := manifest.APIs[1]
	widget := group.Kinds["Widget"]
	require.NotNil(t, widget.ClusterScoped)
	require.Equal(t, []sdkmanifest.ObjectConversion{{Engine: "plugin"}}, widget.Hooks.Conversions)
	for _, v := range group.Versions {
		require.Contains(t, group.Kinds["Widget"].Versions, v.Name)
	}

	script := sdkmanifest.ObjectConversion{Engine: "risor", Source: "v1", Target: "v2", Script: "object"}
	widget.Hooks.Conversions = append(widget.Hooks.Conversions, script)
	group.Kinds["Widget"] = widget
	legacy, err := appcompat.ToAppManifests(manifest)
	require.NoError(t, err)
	require.Len(t, legacy, 1)
	require.Len(t, legacy[0].Versions, 2)
	for _, v := range legacy[0].Versions {
		require.True(t, v.Kinds[0].Conversion)
		require.Equal(t, "Cluster", v.Kinds[0].Scope)
	}
	widget.Hooks.Conversions = []sdkmanifest.ObjectConversion{script}
	group.Kinds["Widget"] = widget
	_, err = appcompat.ExportAppManifests(manifest)
	require.ErrorContains(t, err, "without a plugin default")

	// Shared properties that differ across versions are logged, not an error, so an
	// app loading its manifest at startup still runs: the first version's are kept,
	// and conversion is on when any version declares it.
	mixed, err := appcompat.ImportAppManifests(props, strings.NewReader(strings.Replace(input, "Cluster", "Namespaced", 1)))
	require.NoError(t, err)
	widget = mixed.APIs[1].Kinds["Widget"]
	require.Nil(t, widget.ClusterScoped)
	require.Len(t, widget.Versions, 2)
	mixed, err = appcompat.ImportAppManifests(props, strings.NewReader(strings.Replace(input, "true", "false", 1)))
	require.NoError(t, err)
	require.Equal(t, []sdkmanifest.ObjectConversion{{Engine: "plugin"}}, mixed.APIs[1].Kinds["Widget"].Hooks.Conversions)
	duplicate := strings.Replace(input, `"kinds":[`, `"kinds":[{"kind":"Widget","scope":"Cluster","conversion":true},`, 1)
	_, err = appcompat.ImportAppManifests(props, strings.NewReader(duplicate))
	require.ErrorContains(t, err, "duplicate kind")
}

func TestPrinterColumnsRoundTrip(t *testing.T) {
	const input = `{"apiVersion":"apps.grafana.app/v1alpha2","kind":"AppManifest",
 "spec":{"group":"sample.ext.grafana.app","appName":"sample-app","versions":[
 {"name":"v1","kinds":[{"kind":"Widget","scope":"Namespaced","additionalPrinterColumns":[
  {"name":"Title","type":"string","jsonPath":".spec.title"},
  {"name":"Age","type":"date","format":"date-time","description":"Creation time","priority":1,"jsonPath":".metadata.creationTimestamp"}]}]}]}}`
	props := appcompat.WithSettings(sdkmanifest.PluginManifest{ID: "sample-app", Server: true})
	manifest, err := appcompat.ImportAppManifests(props, strings.NewReader(input))
	require.NoError(t, err)
	want := []sdkmanifest.AdditionalPrinterColumn{
		{Name: "Title", Type: "string", JSONPath: ".spec.title"},
		{Name: "Age", Type: "date", Format: "date-time", Description: "Creation time", Priority: new(int32(1)), JSONPath: ".metadata.creationTimestamp"},
	}
	require.Equal(t, want, manifest.APIs[1].Kinds["Widget"].Versions["v1"].AdditionalPrinterColumns)

	documents, err := appcompat.ExportAppManifests(manifest)
	require.NoError(t, err)
	restored, err := appcompat.ImportAppManifests(props, bytes.NewReader(documents[0]))
	require.NoError(t, err)
	require.Equal(t, want, restored.APIs[1].Kinds["Widget"].Versions["v1"].AdditionalPrinterColumns)
}
