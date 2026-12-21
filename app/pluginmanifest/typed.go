package pluginmanifest

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"

	"github.com/grafana/grafana-app-sdk/app/internal/manifestjson"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"

	"github.com/grafana/grafana-app-sdk/app"
	wire "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
)

// FromAppManifests appends app-sdk declarations to caller-supplied plugin properties.
// An app plugin's properties hold its settings group (see ImportAppManifests).
// It does not modify the inputs. Operator installation metadata is not imported.
func FromAppManifests(properties sdkmanifest.PluginManifest, manifests ...app.ManifestData) (sdkmanifest.PluginManifest, error) {
	readers := make([]io.Reader, 0, len(manifests))
	for index, manifest := range manifests {
		if err := manifest.Validate(); err != nil {
			return sdkmanifest.PluginManifest{}, fmt.Errorf("AppManifest[%d] group %q: %w", index, manifest.Group, err)
		}
		spec, err := wire.SpecFromManifestData(manifest)
		if err != nil {
			return sdkmanifest.PluginManifest{}, fmt.Errorf("AppManifest[%d] group %q: %w", index, manifest.Group, err)
		}
		// Convert kind routes at the adapter boundary without changing the existing
		// AppManifest generator's field ordering.
		for i, version := range manifest.Versions {
			for j, kind := range version.Kinds {
				if len(kind.Routes) > 0 {
					paths, err := manifestjson.PathsToMap(kind.Routes)
					if err != nil {
						return sdkmanifest.PluginManifest{}, fmt.Errorf("AppManifest[%d] group %q: %w", index, manifest.Group, err)
					}
					spec.Versions[i].Kinds[j].Routes = paths
				}
			}
		}
		raw, err := json.Marshal(struct {
			APIVersion string                `json:"apiVersion"`
			Kind       string                `json:"kind"`
			Spec       *wire.AppManifestSpec `json:"spec"`
		}{wire.GroupVersion.String(), "AppManifest", spec})
		if err != nil {
			return sdkmanifest.PluginManifest{}, fmt.Errorf("AppManifest[%d] group %q: %w", index, manifest.Group, err)
		}
		readers = append(readers, bytes.NewReader(raw))
	}
	return ImportAppManifests(properties, readers...)
}

// ToAppManifests projects one app-sdk declaration per API group, as ExportAppManifests
// does. Plugin-only properties and IAM grants are omitted; this is not a lossless round trip.
func ToAppManifests(manifest sdkmanifest.PluginManifest) ([]app.ManifestData, error) {
	documents, err := ExportAppManifests(manifest)
	if err != nil {
		return nil, err
	}
	result := make([]app.ManifestData, 0, len(documents))
	for i, raw := range documents {
		var doc struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec wire.AppManifestSpec `json:"spec"`
		}
		if err := json.Unmarshal(raw, &doc, manifestjson.JSONNumbers); err != nil {
			return nil, fmt.Errorf("AppManifest[%d]: %w", i, err)
		}
		group := doc.Metadata.Name
		data, err := doc.Spec.ToManifestData()
		if err != nil {
			return nil, fmt.Errorf("group %q: %w", group, err)
		}
		result = append(result, data)
	}
	return result, nil
}
