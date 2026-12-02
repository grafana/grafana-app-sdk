package simple

import (
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/operator"
)

// WatchMetadataFromManifest reads what each of a manifest's resources declares its change notifications should carry,
// in the terms a kind's handlers declare what they read, so that the two can be compared. It is what a deployment
// building a change-source mechanism sets as operator.WatchLiveOptions.Metadata, so that the mechanism announces
// what the manifests say rather than what a hand-written registration says.
//
// A resource announces one allowlist, shared by every consumer of it, so where a resource is watched by apps which
// do not own it the announcement has to be the union of what all of them read: merge this with those apps'
// declarations using operator.WatchMetadata.Union rather than registering this alone.
//
// Experimental: this API may change in a minor release.
func WatchMetadataFromManifest(data app.ManifestData) map[schema.GroupResource]operator.WatchMetadata {
	announced := data.WatchMetadata()
	out := make(map[schema.GroupResource]operator.WatchMetadata, len(announced))
	for gr, md := range announced {
		out[gr] = operator.WatchMetadata{
			Labels:            md.Labels,
			Annotations:       md.Annotations,
			Finalizers:        md.Finalizers,
			Generation:        md.Generation,
			CreationTimestamp: md.CreationTimestamp,
			DeletionTimestamp: md.DeletionTimestamp,
		}
	}
	return out
}
