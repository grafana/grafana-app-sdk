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

func TestManifestJSON(t *testing.T) {
	m := app.ManifestData{
		AppName:          "my-app",
		Group:            "myapp.ext.grafana.app",
		Operator:         &app.ManifestOperatorInfo{URL: "https://operator.example"},
		ExtraPermissions: &app.Permissions{AccessKinds: []app.KindPermission{{Group: "folder.grafana.app", Resource: "folders", Actions: []app.KindPermissionAction{"get"}}}},
	}
	b, err := ManifestJSON("grafana-my-app", m)
	require.NoError(t, err)

	var item map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(b, &item))
	// Only these fields, as an item of /apis/discovery/v1alpha2/manifests.
	assert.ElementsMatch(t, []string{"apiVersion", "kind", "metadata", "spec"}, keys(item))
	assert.JSONEq(t, `"apps.grafana.app/v1alpha2"`, string(item["apiVersion"]))
	assert.JSONEq(t, `"AppManifest"`, string(item["kind"]))
	// Named by the group, which is unique where the app name isn't, and labeled with the plugin
	// that serves it.
	assert.JSONEq(t, `{"name":"myapp.ext.grafana.app","labels":{"plugins.grafana.app/id":"grafana-my-app"}}`, string(item["metadata"]))

	var spec map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(item["spec"], &spec))
	assert.NotContains(t, spec, "operator")
	assert.JSONEq(t, `{"accessKinds":[{"group":"folder.grafana.app","resource":"folders","actions":["get"]}]}`, string(spec["extraPermissions"]))

	// Without a plugin ID, it has no labels.
	b, err = ManifestJSON("", m)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, &item))
	assert.JSONEq(t, `{"name":"myapp.ext.grafana.app"}`, string(item["metadata"]))

	// The caller's manifest is left alone.
	assert.NotNil(t, m.Operator)
	assert.NotNil(t, m.ExtraPermissions)
}

func TestDiscoveryAdapter(t *testing.T) {
	manifests := []app.ManifestData{
		{AppName: "my-app", Group: "myapp.ext.grafana.app"},
		{AppName: "my-app", Group: "other.ext.grafana.app"},
	}
	server, err := NewDiscoveryAdapter("grafana-my-app", manifests...)
	require.NoError(t, err)

	for _, version := range []string{"", "v1alpha2"} {
		req := &pluginv3.ListManifestsRequest{}
		req.SetVersion(version)
		resp, err := server.ListManifests(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.GetManifests(), len(manifests))
		for i, m := range manifests {
			want, err := ManifestJSON("grafana-my-app", m)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(resp.GetManifests()[i]))
		}
	}

	req := &pluginv3.ListManifestsRequest{}
	req.SetVersion("v1alpha1")
	_, err = server.ListManifests(context.Background(), req)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestDiscoveryAdapterEmpty(t *testing.T) {
	server, err := NewDiscoveryAdapter("grafana-my-app")
	require.NoError(t, err)
	resp, err := server.ListManifests(context.Background(), &pluginv3.ListManifestsRequest{})
	require.NoError(t, err)
	assert.Empty(t, resp.GetManifests())
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
