package pluginmanifest

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/grafana/grafana-app-sdk/app/internal/manifestjson"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"

	"github.com/grafana/grafana-app-sdk/app"
	wire "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
	"github.com/grafana/grafana-app-sdk/logging"
)

// FromAppManifests appends app-sdk declarations to caller-supplied plugin properties.
// An app plugin's properties hold its settings group (see ImportAppManifests).
// It does not modify the inputs. Operator installation metadata is not imported.
func FromAppManifests(properties sdkmanifest.PluginManifest, manifests ...app.ManifestData) (sdkmanifest.PluginManifest, error) {
	readers := make([]io.Reader, 0, len(manifests))
	for index, manifest := range manifests {
		raw, err := appManifestDocument(manifest)
		if err != nil {
			return sdkmanifest.PluginManifest{}, fmt.Errorf("AppManifest[%d] group %q: %w", index, manifest.Group, err)
		}
		readers = append(readers, bytes.NewReader(raw))
	}
	return ImportAppManifests(properties, readers...)
}

// GroupFromAppManifest converts one app-sdk declaration to the v3 API group it
// declares, as FromAppManifests does for each manifest, without the plugin that
// owns it: plugin access, roles and the plugin's group naming rules are not
// checked. A v3 kind has one set of shared properties for all its versions; when
// an AppManifest's versions disagree, the conversion logs a warning rather than
// failing. A kind is folder scoped, converts, and admits an operation when any
// version declares it; its other shared properties come from its first version.
//
// Unlike FromAppManifests, a custom route needs no operationId: the group is
// served, not published as a PluginManifest. A kind version without a schema
// has none, and a manifest that serves no version converts to a group that
// serves none, without a preferred version.
func GroupFromAppManifest(manifest app.ManifestData) (sdkmanifest.GroupDefinition, error) {
	if manifest.Group == "" {
		return sdkmanifest.GroupDefinition{}, errors.New("the AppManifest has no group")
	}
	raw, err := appManifestDocument(manifest)
	if err != nil {
		return sdkmanifest.GroupDefinition{}, fmt.Errorf("group %q: %w", manifest.Group, err)
	}
	var document legacyDocument
	if err := json.Unmarshal(raw, &document, manifestjson.JSONNumbers); err != nil {
		return sdkmanifest.GroupDefinition{}, fmt.Errorf("group %q: %w", manifest.Group, err)
	}
	data, err := readAppManifest(document)
	if err == nil {
		err = data.ValidateGroup()
	}
	if err != nil {
		return sdkmanifest.GroupDefinition{}, fmt.Errorf("group %q: %w", manifest.Group, err)
	}
	return data.GroupDefinition(), nil
}

func appManifestDocument(manifest app.ManifestData) ([]byte, error) {
	manifest = withDefaultResources(manifest)
	if !slices.ContainsFunc(manifest.Versions, func(v app.ManifestVersion) bool { return v.Served }) {
		// Nothing is served, so nothing is preferred. The manifest still
		// converts, to a group a caller can see serves nothing.
		manifest.PreferredVersion = ""
	}
	// A kind whose properties differ across versions is logged rather than refused, so an app
	// loading its manifest at startup still runs; the conversion settles each difference.
	differences, err := manifest.ValidateAllowingKindDifferences()
	if err != nil {
		return nil, err
	}
	if differences != nil {
		logging.DefaultLogger.Warn("AppManifest kind properties differ across versions", "group", manifest.Group, "error", differences)
	}
	spec, err := wire.SpecFromManifestData(manifest)
	if err != nil {
		return nil, err
	}
	// Convert kind routes at the adapter boundary without changing the existing
	// AppManifest generator's field ordering.
	for i, version := range manifest.Versions {
		for j, kind := range version.Kinds {
			if len(kind.Routes) > 0 {
				paths, err := manifestjson.PathsToMap(kind.Routes)
				if err != nil {
					return nil, err
				}
				spec.Versions[i].Kinds[j].Routes = paths
			}
		}
	}
	return json.Marshal(struct {
		APIVersion string                `json:"apiVersion"`
		Kind       string                `json:"kind"`
		Spec       *wire.AppManifestSpec `json:"spec"`
	}{wire.GroupVersion.String(), "AppManifest", spec})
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

// withDefaultResources fills in Resource with the lowercased Plural for every
// kind that has none, as decoding an AppManifest does, so a manifest built in
// code or converted from a document written before Resource was required
// converts too. It copies what it changes.
func withDefaultResources(manifest app.ManifestData) app.ManifestData {
	manifest.Versions = slices.Clone(manifest.Versions)
	for i := range manifest.Versions {
		kinds := slices.Clone(manifest.Versions[i].Kinds)
		for j := range kinds {
			if kinds[j].Resource == "" {
				kinds[j].Resource = strings.ToLower(kinds[j].Plural)
			}
		}
		manifest.Versions[i].Kinds = kinds
	}
	return manifest
}
