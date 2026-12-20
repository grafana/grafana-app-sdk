package pluginmanifest

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/grafana/grafana-app-sdk/app/internal/manifestjson"

	"github.com/grafana/grafana-app-sdk/app/pluginmanifest/internal/legacy"

	sdkapp "github.com/grafana/grafana-plugin-sdk-go/v3/app"

	appv1alpha2 "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
)

// ImportAppManifests appends legacy AppManifest documents to a copy of m.
// The caller supplies plugin properties: an AppManifest cannot describe them.
// An app plugin (ID ending in "-app") must also declare the Settings kind in the
// group named by its ID, which app-sdk left to Grafana. Pass the properties that
// the plugin SDK's plugin.DeriveManifestFromPluginJSON derives from plugin.json,
// which hold that group.
// This is a temporary migration helper. Native APIs belong in plugin.api.json.
// A failure returns no manifest; m and its API definitions are never modified.
func ImportAppManifests(m sdkapp.PluginManifest, readers ...io.Reader) (sdkapp.PluginManifest, error) {
	m.APIs = slices.Clone(m.APIs)
	for i := range m.APIs {
		m.APIs[i] = m.APIs[i].DeepCopy()
	}
	m.Runnables = slices.Clone(m.Runnables)
	m.Access = m.Access.DeepCopy()
	m.Roles = m.Roles.DeepCopy()
	for i, reader := range readers {
		if reader == nil {
			return sdkapp.PluginManifest{}, fmt.Errorf("AppManifest[%d]: reader is nil", i)
		}
		var document legacyDocument
		if err := json.UnmarshalRead(reader, &document, manifestjson.JSONNumbers, json.RejectUnknownMembers(true)); err != nil {
			return sdkapp.PluginManifest{}, fmt.Errorf("AppManifest[%d]: %w", i, err)
		}
		api, err := readAppManifest(document)
		if err != nil {
			return sdkapp.PluginManifest{}, fmt.Errorf("AppManifest[%d]: %w", i, err)
		}
		m.Access = sdkapp.MergeAccess(m.Access, legacyAccess(api))
		roles, err := legacyRoles(api)
		if err != nil {
			return sdkapp.PluginManifest{}, fmt.Errorf("AppManifest[%d]: %w", i, err)
		}
		m.Roles, err = sdkapp.MergeRoles(m.Roles, roles)
		if err != nil {
			return sdkapp.PluginManifest{}, fmt.Errorf("AppManifest[%d]: %w", i, err)
		}
		m.APIs = append(m.APIs, api.GroupDefinition())
	}
	if err := m.Validate(); err != nil {
		return sdkapp.PluginManifest{}, err
	}
	return m, nil
}

// ExportAppManifests returns one legacy AppManifest document per API, in API order.
// This temporary compatibility projection omits plugin properties, runnables and
// legacy IAM grants, and an app plugin's settings group when it holds only the
// Settings kind: Grafana derives that group from plugin.json. It is not a lossless round trip. A plugin with no APIs exports
// an empty slice. Output is deterministic for unchanged declarations.
// New consumers should use the PluginManifest instead.
func ExportAppManifests(m sdkapp.PluginManifest) ([]jsontext.Value, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	documents := make([]jsontext.Value, 0, len(m.APIs))
	for _, api := range m.APIs {
		if onlySettings(m.ID, api) {
			continue
		}
		spec, err := legacy.SpecFromManifestData(legacyForGroup(m, api))
		if err != nil {
			return nil, fmt.Errorf("group %q: %w", api.Group, err)
		}
		raw, err := json.Marshal(struct {
			APIVersion string                       `json:"apiVersion"`
			Kind       string                       `json:"kind"`
			Metadata   map[string]string            `json:"metadata"`
			Spec       *appv1alpha2.AppManifestSpec `json:"spec"`
		}{appv1alpha2.GroupVersion.String(), "AppManifest", map[string]string{"name": api.Group}, spec}, json.Deterministic(true))
		if err != nil {
			return nil, fmt.Errorf("group %q: %w", api.Group, err)
		}
		documents = append(documents, raw)
	}
	return documents, nil
}

func readAppManifest(group legacyDocument) (legacy.ManifestData, error) {
	if group.Kind != "AppManifest" {
		return legacy.ManifestData{}, fmt.Errorf("expected AppManifest, got kind %q", group.Kind)
	}
	if group.Spec == nil {
		return legacy.ManifestData{}, errors.New("AppManifest spec is required")
	}
	switch group.APIVersion {
	case appv1alpha2.GroupVersion.String():
		data, err := json.Marshal(group.Spec)
		if err != nil {
			return legacy.ManifestData{}, err
		}
		var spec appv1alpha2.AppManifestSpec
		if err := json.Unmarshal(data, &spec, manifestjson.JSONNumbers, json.RejectUnknownMembers(true)); err != nil {
			return legacy.ManifestData{}, err
		}
		converted, err := legacy.ToManifestData(&spec)
		if err != nil {
			return legacy.ManifestData{}, err
		}
		return converted, converted.Validate()
	default:
		return legacy.ManifestData{}, fmt.Errorf("unsupported AppManifest apiVersion %q", group.APIVersion)
	}
}

type legacyDocument struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Spec       map[string]any `json:"spec"`
	Metadata   jsontext.Value `json:"metadata,omitempty"`
	Status     jsontext.Value `json:"status,omitempty"`
}

// onlySettings reports whether api is the group named by the plugin ID and holds
// only the Settings kind.
func onlySettings(pluginID string, api sdkapp.GroupDefinition) bool {
	if api.Group != pluginID {
		return false
	}
	for _, version := range api.Versions {
		for _, kind := range version.Kinds {
			if kind.Kind != sdkapp.SettingsKind {
				return false
			}
		}
	}
	return true
}
