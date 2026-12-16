package simple

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/operator"
)

func watchKind(resource string, md app.ManifestVersionKindWatchMetadata) app.ManifestVersionKind {
	return app.ManifestVersionKind{Kind: "Test", Resource: resource, Watch: &app.ManifestVersionKindWatch{Metadata: &md}}
}

func TestWatchMetadataFromManifests_Empty(t *testing.T) {
	assert.Empty(t, WatchMetadataFromManifests())
	assert.Empty(t, WatchMetadataFromManifests(app.ManifestData{
		Group:    "test.ext.grafana.app",
		Versions: []app.ManifestVersion{{Name: "v1", Kinds: []app.ManifestVersionKind{{Kind: "Test", Resource: "tests"}}}},
	}))
}

func TestWatchMetadataFromManifests_UnionsVersionsAndManifests(t *testing.T) {
	owner := app.ManifestData{
		Group: "test.ext.grafana.app",
		Versions: []app.ManifestVersion{
			{Name: "v1", Kinds: []app.ManifestVersionKind{watchKind("tests", app.ManifestVersionKindWatchMetadata{
				Labels:     []string{"app"},
				Finalizers: []string{"owner/finalizer"},
			})}},
			{Name: "v2", Kinds: []app.ManifestVersionKind{watchKind("tests", app.ManifestVersionKindWatchMetadata{
				Annotations: []string{"owner/paused"},
			})}},
		},
	}
	other := app.ManifestData{
		Group: "test.ext.grafana.app",
		Versions: []app.ManifestVersion{{Name: "v1", Kinds: []app.ManifestVersionKind{
			watchKind("tests", app.ManifestVersionKindWatchMetadata{
				Labels:     []string{"app"},
				Finalizers: []string{"other/finalizer"},
			}),
		}}},
	}

	assert.Equal(t, map[schema.GroupResource]operator.MetadataSet{
		{Group: "test.ext.grafana.app", Resource: "tests"}: {
			Labels:      []string{"app"},
			Annotations: []string{"owner/paused"},
			Finalizers:  []string{"owner/finalizer", "other/finalizer"},
		},
	}, WatchMetadataFromManifests(owner, other))
}
