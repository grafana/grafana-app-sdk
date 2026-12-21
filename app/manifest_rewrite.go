package app

import (
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"fmt"
)

// MarshalJSON preserves the compact declaration of a rewrite version.
func (v ManifestVersion) MarshalJSON() ([]byte, error) {
	if v.Rewrite != "" {
		return json.Marshal(struct {
			Name    string `json:"name"`
			Rewrite string `json:"rewrite"`
		}{v.Name, v.Rewrite})
	}
	type plain ManifestVersion
	return json.Marshal(plain(v), jsonv1.DefaultOptionsV1())
}

//nolint:staticcheck // Rewrite declarations cannot carry deprecated route fields either.
func (m *ManifestData) validateVersionRewrites() error {
	versions := make(map[string]ManifestVersion, len(m.Versions))
	for _, v := range m.Versions {
		if _, exists := versions[v.Name]; exists {
			return fmt.Errorf("duplicate version %q", v.Name)
		}
		versions[v.Name] = v
	}
	for _, v := range m.Versions {
		if v.Rewrite == "" {
			continue
		}
		target, exists := versions[v.Rewrite]
		if !exists || v.Rewrite == v.Name || target.Rewrite != "" {
			return fmt.Errorf("rewrite version %q must target an existing concrete version, got %q", v.Name, v.Rewrite)
		}
		if v.Served || len(v.Kinds) > 0 || !v.OpenAPI.IsZero() || !v.Routes.IsZero() {
			return fmt.Errorf("rewrite version %q must only declare name and rewrite", v.Name)
		}
		if m.PreferredVersion == v.Name {
			return fmt.Errorf("rewrite version %q cannot be preferred while runtime rewriting is unsupported", v.Name)
		}
	}
	return nil
}
