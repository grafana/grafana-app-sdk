package legacy

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	"github.com/grafana/grafana-plugin-sdk-go/v3/routes"
)

// ManifestData is the temporary group-scoped AppManifest compatibility model.
type ManifestData struct {
	AppName          string                             `json:"appName"`
	AppDisplayName   string                             `json:"appDisplayName"`
	Group            string                             `json:"group"`
	Versions         []manifest.VersionDefinition       `json:"versions"`
	Kinds            map[string]manifest.KindDefinition `json:"kinds,omitempty"`
	PreferredVersion string                             `json:"preferredVersion"`
	ExtraPermissions *Permissions                       `json:"extraPermissions,omitempty"`
	Roles            map[string]ManifestRole            `json:"roles,omitempty"`
	RoleBindings     *RoleBindings                      `json:"roleBindings,omitempty"`
}

// GroupDefinition returns only the API declaration, excluding plugin access.
func (m ManifestData) GroupDefinition() manifest.GroupDefinition {
	return manifest.GroupDefinition{Group: m.Group, Versions: m.Versions, Kinds: m.Kinds, PreferredVersion: m.PreferredVersion}
}

// ValidateGroup checks the API declaration as the plugin SDK does.
func (m ManifestData) ValidateGroup() error {
	g := m.GroupDefinition()
	return g.Validate()
}

// Validate checks the API declaration for a PluginManifest, which also needs
// every custom route to have an operationId. ImportAppManifests validates
// promoted access.
func (m ManifestData) Validate() error {
	if err := m.ValidateGroup(); err != nil {
		return err
	}
	g := m.GroupDefinition()
	// Check the effective routes after resolving legacy kind and version declarations.
	for _, version := range g.Versions {
		paths := version.OpenAPI.Paths
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			props := paths[path]
			ops := routes.Operations(&props)
			for _, method := range slices.Sorted(maps.Keys(ops)) {
				if strings.TrimSpace(ops[method].OperationId) == "" {
					return fmt.Errorf("group %q: %s %s %s: custom route must declare an operationId", g.Group, version.Name, method, path)
				}
			}
		}
	}
	return nil
}

// RoleBindings preserves the legacy AppManifest binding format for compatibility.
type RoleBindings struct {
	Viewer     []string            `json:"viewer"`
	Editor     []string            `json:"editor"`
	Admin      []string            `json:"admin"`
	Additional map[string][]string `json:"additional,omitempty"`
}
