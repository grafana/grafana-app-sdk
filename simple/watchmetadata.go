package simple

import (
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/operator"
)

// WatchMetadataFromManifests returns the extra metadata keys each resource's change notifications should carry,
// unioned across the versions of each manifest and across manifests. A publisher sends one allowlist per resource to
// every subscriber, so pass every installed manifest. A manifest declares keys only for its own group's kinds.
//
// Experimental: this API may change in a minor release.
func WatchMetadataFromManifests(manifests ...app.ManifestData) map[schema.GroupResource]operator.MetadataSet {
	out := map[schema.GroupResource]operator.MetadataSet{}
	for _, manifest := range manifests {
		for gr, md := range manifest.WatchMetadata() {
			out[gr] = out[gr].Union(operator.MetadataSet{
				Labels:      md.Labels,
				Annotations: md.Annotations,
				Finalizers:  md.Finalizers,
			})
		}
	}
	return out
}
