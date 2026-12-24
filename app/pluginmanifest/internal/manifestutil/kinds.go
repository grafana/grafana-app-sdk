package manifestutil

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/grafana/grafana-plugin-sdk-go/v3/manifest"

	"github.com/grafana/grafana-app-sdk/logging"
)

// AddVersion records a kind's schema and checks that its shared properties agree. The plugin
// SDK's tools module assembles kinds the same way when it imports an AppManifest.
//
// A v3 kind has one set of shared properties for all its versions. When a version declares
// different ones, AddVersion logs a warning and keeps those of the first version read, rather
// than failing: an app that loads its manifest at startup would otherwise never start.
func AddVersion(kinds map[string]manifest.KindDefinition, name, version string, kind manifest.KindDefinition, entry manifest.VersionedKindDefinition) error {
	def, exists := kinds[name]
	if !exists {
		def = kind
		def.Versions = make(map[string]manifest.VersionedKindDefinition)
		kinds[name] = def
	} else {
		if _, duplicate := def.Versions[version]; duplicate {
			return fmt.Errorf("duplicate kind %q in version %q", name, version)
		}
		shared := def
		shared.Versions = nil
		if !reflect.DeepEqual(shared, kind) {
			logging.DefaultLogger.Warn(fmt.Sprintf("kind %s shared properties differ across versions; ignoring those of version %s", name, version),
				"kind", name,
				"version", version,
				"using", slices.Sorted(maps.Keys(def.Versions)),
				"fields", differingFields(shared, kind))
		}
	}
	def.Versions[version] = entry
	return nil
}

// differingFields names the top-level fields that differ between two kind definitions.
func differingFields(a, b manifest.KindDefinition) []string {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	var fields []string
	for i := range va.NumField() {
		if !va.Type().Field(i).IsExported() {
			continue
		}
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			fields = append(fields, va.Type().Field(i).Name)
		}
	}
	return fields
}
