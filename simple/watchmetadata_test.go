package simple

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/operator"
)

func TestWatchMetadataFromManifest(t *testing.T) {
	t.Run("a manifest which announces nothing yields nothing", func(t *testing.T) {
		assert.Empty(t, WatchMetadataFromManifest(app.ManifestData{
			Group: "test.ext.grafana.app",
			Versions: []app.ManifestVersion{{
				Name:  "v1",
				Kinds: []app.ManifestVersionKind{{Kind: "Test", Resource: "tests"}},
			}},
		}))
	})

	t.Run("announcements are keyed by resource and unioned across versions", func(t *testing.T) {
		got := WatchMetadataFromManifest(app.ManifestData{
			Group: "test.ext.grafana.app",
			Versions: []app.ManifestVersion{
				{Name: "v1", Kinds: []app.ManifestVersionKind{{
					Kind:     "Test",
					Resource: "tests",
					Watch: &app.ManifestVersionKindWatch{Metadata: &app.ManifestVersionKindWatchMetadata{
						Labels:     []string{"app"},
						Finalizers: []string{"myapp/finalizer"},
						Generation: true,
					}},
				}}},
				{Name: "v2", Kinds: []app.ManifestVersionKind{{
					Kind:     "Test",
					Resource: "tests",
					Watch: &app.ManifestVersionKindWatch{Metadata: &app.ManifestVersionKindWatchMetadata{
						Annotations:       []string{"myapp/paused"},
						DeletionTimestamp: true,
					}},
				}}},
			},
		})

		assert.Equal(t, map[schema.GroupResource]operator.WatchMetadata{
			{Group: "test.ext.grafana.app", Resource: "tests"}: {
				Labels:            []string{"app"},
				Annotations:       []string{"myapp/paused"},
				Finalizers:        []string{"myapp/finalizer"},
				Generation:        true,
				DeletionTimestamp: true,
			},
		}, got)
	})
}
