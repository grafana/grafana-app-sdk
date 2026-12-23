package legacy

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"

	wire "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
)

// folderScope settles a kind's folder scope from what each of its versions
// declares. A kind is folder scoped when any version is, and an unset value
// counts, as it does for one version. A cluster-scoped kind is never folder
// scoped, so versions that disagree leave it unset.
func folderScope(kind sdkmanifest.KindDefinition, declared []*bool) *bool {
	if len(declared) == 0 {
		return nil
	}
	first := declared[0]
	if !slices.ContainsFunc(declared[1:], func(v *bool) bool { return !reflect.DeepEqual(v, first) }) {
		return first
	}
	if kind.ClusterScoped != nil {
		return nil
	}
	return new(true)
}

// admissionDeclarations holds the operations each version of a kind admits, by
// kind, then hook ("validation" or "mutation"), then version.
type admissionDeclarations map[string]map[string]map[string][]sdkmanifest.AdmissionOperation

func (a admissionDeclarations) add(kind, hook, version string, ops []wire.AppManifestAdmissionOperation) {
	if a[kind] == nil {
		a[kind] = make(map[string]map[string][]sdkmanifest.AdmissionOperation)
	}
	if a[kind][hook] == nil {
		a[kind][hook] = make(map[string][]sdkmanifest.AdmissionOperation)
	}
	converted := make([]sdkmanifest.AdmissionOperation, len(ops))
	for i, op := range ops {
		converted[i] = sdkmanifest.AdmissionOperation(op)
	}
	a[kind][hook][version] = converted
}

// hooks returns the plugin admission hooks of a kind. A version may leave
// admission out: the hook then names the versions the plugin admits instead
// of a default. Versions that declare a hook must declare the same operations,
// because a v3 hook has one list of operations for all its versions.
func (a admissionDeclarations) hooks(name string, kind sdkmanifest.KindDefinition) (sdkmanifest.KindHooks, error) {
	var hooks sdkmanifest.KindHooks
	for _, hook := range []string{"validation", "mutation"} {
		declared := a[name][hook]
		if len(declared) == 0 {
			continue
		}
		versions := slices.Sorted(maps.Keys(declared))
		ops := declared[versions[0]]
		for _, version := range versions[1:] {
			if !slices.Equal(declared[version], ops) {
				return sdkmanifest.KindHooks{}, fmt.Errorf("kind %s %s operations differ across versions", name, hook)
			}
		}
		h := sdkmanifest.AdmissionHook{Operations: ops}
		if len(declared) == len(kind.Versions) {
			h.Default = &sdkmanifest.HookHandler{Engine: "plugin"}
		} else {
			h.Versions = make(map[string]sdkmanifest.HookHandler, len(declared))
			for _, version := range versions {
				h.Versions[version] = sdkmanifest.HookHandler{Engine: "plugin"}
			}
		}
		if hook == "validation" {
			hooks.Validation = []sdkmanifest.AdmissionHook{h}
		} else {
			hooks.Mutation = &h
		}
	}
	return hooks, nil
}

// hookServes reports whether a plugin hook admits objects of a version.
func hookServes(h sdkmanifest.AdmissionHook, version string) bool {
	if h.Default != nil {
		return true
	}
	_, ok := h.Versions[version]
	return ok
}
