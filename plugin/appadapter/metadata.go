package appadapter

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

// Metadata describes a plugin for the MetadataService (see NewMetadataAdapter).
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
type Metadata struct {
	// PluginID is the ID in the plugin's plugin.json.
	PluginID string
	// Version is the version of the plugin.
	Version string
	// PluginJSON is the plugin's plugin.json, if known.
	PluginJSON []byte
	// Manifests are the plugin's app manifests, as AppManifest resources in
	// JSON (see ManifestJSON).
	Manifests [][]byte
}

// NewMetadataAdapter returns a MetadataService server that describes the
// plugin m. grpcplugin.ServeOpts fills in its services and hash.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func NewMetadataAdapter(m Metadata) pluginv3.MetadataServiceServer {
	return &metadataAdapter{m: m}
}

type metadataAdapter struct {
	m Metadata
}

func (a *metadataAdapter) GetMetadata(context.Context, *pluginv3.GetMetadataRequest) (*pluginv3.GetMetadataResponse, error) {
	// A new message per call, as grpcplugin completes it.
	p := &pluginv3.PluginMetadata{}
	p.SetPluginId(a.m.PluginID)
	p.SetVersion(a.m.Version)
	p.SetPluginJson(a.m.PluginJSON)
	p.SetManifests(a.m.Manifests)
	resp := &pluginv3.GetMetadataResponse{}
	resp.SetPlugins([]*pluginv3.PluginMetadata{p})
	return resp, nil
}

// ManifestJSON returns m as an AppManifest resource in JSON, in the v1alpha2
// form an app plugin ships as app-sdk-manifest.json.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func ManifestJSON(m app.ManifestData) ([]byte, error) {
	spec, err := v1alpha2.SpecFromManifestData(m)
	if err != nil {
		return nil, fmt.Errorf("converting the manifest: %w", err)
	}
	return json.Marshal(map[string]any{
		"apiVersion": v1alpha2.GroupVersion.String(),
		"kind":       "AppManifest",
		"metadata":   map[string]string{"name": m.AppName},
		"spec":       spec,
	})
}
