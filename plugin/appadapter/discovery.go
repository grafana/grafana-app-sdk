package appadapter

import (
	"context"
	"encoding/json"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

// PluginIDLabel labels each manifest ListManifests returns with the ID of the
// plugin that serves it. One backend may serve the groups of several plugins,
// and each plugin's settings API is named by its ID, which no group names.
const PluginIDLabel = "plugins.grafana.app/id"

// NewDiscoveryAdapter returns a DiscoveryService server that lists manifests,
// the manifests of the API groups plugin pluginID serves, each rendered once,
// here, by ManifestJSON.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func NewDiscoveryAdapter(pluginID string, manifests ...app.ManifestData) (pluginv3.DiscoveryServiceServer, error) {
	rendered := make([][]byte, 0, len(manifests))
	for _, m := range manifests {
		b, err := ManifestJSON(pluginID, m)
		if err != nil {
			return nil, fmt.Errorf("converting the manifest of %q: %w", m.Group, err)
		}
		rendered = append(rendered, b)
	}
	return &discoveryAdapter{manifests: rendered}, nil
}

type discoveryAdapter struct {
	manifests [][]byte
}

func (a *discoveryAdapter) ListManifests(_ context.Context, req *pluginv3.ListManifestsRequest) (*pluginv3.ListManifestsResponse, error) {
	if v := req.GetVersion(); v != "" && v != v1alpha2.APIVersion {
		return nil, status.Errorf(codes.InvalidArgument, "manifest version %q is not served; only %q is", v, v1alpha2.APIVersion)
	}
	resp := &pluginv3.ListManifestsResponse{}
	resp.SetManifests(a.manifests)
	return resp, nil
}

// ManifestJSON returns m as an apps.grafana.app/v1alpha2 AppManifest in JSON,
// as one item of the AppManifestList Grafana's
// /apis/discovery/v1alpha2/manifests serves. It is named by its API group,
// which is unique where app names need not be, and labeled with PluginIDLabel
// when pluginID is set, with only apiVersion, kind, metadata and spec. Its Operator is left out: its webhook URLs are addresses
// inside the app's deployment, not part of the API clients call. Its
// ExtraPermissions are kept, so whoever deploys the backend can read the access
// it needs.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func ManifestJSON(pluginID string, m app.ManifestData) ([]byte, error) {
	m.Operator = nil
	spec, err := v1alpha2.SpecFromManifestData(m)
	if err != nil {
		return nil, err
	}
	metadata := metav1.ObjectMeta{Name: m.Group}
	if pluginID != "" {
		metadata.Labels = map[string]string{PluginIDLabel: pluginID}
	}
	return json.Marshal(struct {
		metav1.TypeMeta `json:",inline"`
		Metadata        metav1.ObjectMeta        `json:"metadata"`
		Spec            v1alpha2.AppManifestSpec `json:"spec"`
	}{
		TypeMeta: metav1.TypeMeta{APIVersion: v1alpha2.GroupVersion.String(), Kind: "AppManifest"},
		Metadata: metadata,
		Spec:     *spec,
	})
}
