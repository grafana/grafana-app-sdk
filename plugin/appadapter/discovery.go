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

// NewDiscoveryAdapter returns a DiscoveryService server that lists manifests,
// the manifests of the API groups the plugin serves, as an AppManifestList (see
// ManifestListJSON). The list is rendered once, here.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func NewDiscoveryAdapter(manifests ...app.ManifestData) (pluginv3.DiscoveryServiceServer, error) {
	list, err := ManifestListJSON(manifests...)
	if err != nil {
		return nil, err
	}
	return &discoveryAdapter{list: list}, nil
}

type discoveryAdapter struct {
	list []byte
}

func (a *discoveryAdapter) ListManifests(_ context.Context, req *pluginv3.ListManifestsRequest) (*pluginv3.ListManifestsResponse, error) {
	if v := req.GetVersion(); v != "" && v != v1alpha2.APIVersion {
		return nil, status.Errorf(codes.InvalidArgument, "manifest version %q is not served; only %q is", v, v1alpha2.APIVersion)
	}
	resp := &pluginv3.ListManifestsResponse{}
	resp.SetManifestList(a.list)
	return resp, nil
}

// ManifestListJSON returns manifests as an apps.grafana.app/v1alpha2
// AppManifestList in JSON, the document Grafana's
// /apis/discovery/v1alpha2/manifests serves. Each manifest is an AppManifest
// named by its API group, which is unique where app names need not be, with
// only apiVersion, kind, metadata and spec. Its Operator and ExtraPermissions
// are left out: they describe how the app's own backend is deployed and
// authorized, not the API clients call.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func ManifestListJSON(manifests ...app.ManifestData) ([]byte, error) {
	list := []byte(`{"apiVersion":"` + v1alpha2.GroupVersion.String() + `","kind":"AppManifestList","metadata":{},"items":[`)
	for i, m := range manifests {
		item, err := appManifestJSON(m)
		if err != nil {
			return nil, fmt.Errorf("converting the manifest of %q: %w", m.Group, err)
		}
		if i > 0 {
			list = append(list, ',')
		}
		list = append(list, item...)
	}
	return append(list, "]}"...), nil
}

// appManifestJSON renders m as one item of ManifestListJSON.
func appManifestJSON(m app.ManifestData) ([]byte, error) {
	m.Operator = nil
	m.ExtraPermissions = nil
	spec, err := v1alpha2.SpecFromManifestData(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		metav1.TypeMeta `json:",inline"`
		Metadata        metav1.ObjectMeta        `json:"metadata"`
		Spec            v1alpha2.AppManifestSpec `json:"spec"`
	}{
		TypeMeta: metav1.TypeMeta{APIVersion: v1alpha2.GroupVersion.String(), Kind: "AppManifest"},
		Metadata: metav1.ObjectMeta{Name: m.Group},
		Spec:     *spec,
	})
}
