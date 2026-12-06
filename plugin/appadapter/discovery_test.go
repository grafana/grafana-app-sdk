package appadapter

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/grafana/grafana-app-sdk/app"
	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

func TestManifestListJSON(t *testing.T) {
	manifests := []app.ManifestData{
		{
			AppName:          "my-app",
			Group:            "myapp.ext.grafana.app",
			Operator:         &app.ManifestOperatorInfo{URL: "https://operator.example"},
			ExtraPermissions: &app.Permissions{AccessKinds: []app.KindPermission{{Group: "folder.grafana.app", Resource: "folders", Actions: []app.KindPermissionAction{"get"}}}},
		},
		{AppName: "my-app", Group: "other.ext.grafana.app"},
	}
	list, err := ManifestListJSON(manifests...)
	require.NoError(t, err)

	var doc struct {
		APIVersion string          `json:"apiVersion"`
		Kind       string          `json:"kind"`
		Metadata   json.RawMessage `json:"metadata"`
		Items      []map[string]json.RawMessage
	}
	require.NoError(t, json.Unmarshal(list, &doc))
	assert.Equal(t, "apps.grafana.app/v1alpha2", doc.APIVersion)
	assert.Equal(t, "AppManifestList", doc.Kind)
	assert.JSONEq(t, `{}`, string(doc.Metadata))
	require.Len(t, doc.Items, 2)

	for i, item := range doc.Items {
		// Only these fields, as /apis/discovery/v1alpha2/manifests serves.
		assert.ElementsMatch(t, []string{"apiVersion", "kind", "metadata", "spec"}, keys(item))
		var meta struct {
			Name string `json:"name"`
		}
		require.NoError(t, json.Unmarshal(item["metadata"], &meta))
		// Named by the group, which is unique where the app name isn't.
		assert.Equal(t, manifests[i].Group, meta.Name)

		var spec map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(item["spec"], &spec))
		assert.NotContains(t, spec, "operator")
		assert.NotContains(t, spec, "extraPermissions")
	}
	// The caller's manifests are left alone.
	assert.NotNil(t, manifests[0].Operator)
	assert.NotNil(t, manifests[0].ExtraPermissions)
}

func TestManifestListJSONEmpty(t *testing.T) {
	list, err := ManifestListJSON()
	require.NoError(t, err)
	assert.JSONEq(t, `{"apiVersion":"apps.grafana.app/v1alpha2","kind":"AppManifestList","metadata":{},"items":[]}`, string(list))
}

func TestDiscoveryAdapter(t *testing.T) {
	m := app.ManifestData{AppName: "my-app", Group: "myapp.ext.grafana.app"}
	server, err := NewDiscoveryAdapter(m)
	require.NoError(t, err)
	want, err := ManifestListJSON(m)
	require.NoError(t, err)

	for _, version := range []string{"", "v1alpha2"} {
		req := &pluginv3.ListManifestsRequest{}
		req.SetVersion(version)
		resp, err := server.ListManifests(context.Background(), req)
		require.NoError(t, err)
		assert.Equal(t, string(want), string(resp.GetManifestList()))
	}

	req := &pluginv3.ListManifestsRequest{}
	req.SetVersion("v1alpha1")
	_, err = server.ListManifests(context.Background(), req)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
