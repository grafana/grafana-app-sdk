package legacy

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"

	wire "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
	"github.com/grafana/grafana-app-sdk/logging"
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
// of a default. A v3 hook has one list of operations for all its versions, so
// when the versions that declare a hook list different operations, hooks logs
// a warning and admits every operation any of them lists, rather than failing:
// an app that loads its manifest at startup would otherwise never start.
func (a admissionDeclarations) hooks(name string, kind sdkmanifest.KindDefinition) sdkmanifest.KindHooks {
	var hooks sdkmanifest.KindHooks
	for _, hook := range []string{"validation", "mutation"} {
		declared := a[name][hook]
		if len(declared) == 0 {
			continue
		}
		versions := slices.Sorted(maps.Keys(declared))
		ops := declared[versions[0]]
		if slices.ContainsFunc(versions[1:], func(version string) bool { return !slices.Equal(declared[version], ops) }) {
			ops = unionOperations(declared, versions)
			logging.DefaultLogger.Warn(fmt.Sprintf("kind %s %s operations differ across versions; admitting all of them", name, hook),
				"kind", name,
				"hook", hook,
				"operations", ops)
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
	return hooks
}

// unionOperations returns every operation the versions declare, in the order
// they are first declared, or only "*" when any version admits every operation.
func unionOperations(declared map[string][]sdkmanifest.AdmissionOperation, versions []string) []sdkmanifest.AdmissionOperation {
	var ops []sdkmanifest.AdmissionOperation
	for _, version := range versions {
		for _, op := range declared[version] {
			if op == sdkmanifest.AdmissionOperationAny {
				return []sdkmanifest.AdmissionOperation{sdkmanifest.AdmissionOperationAny}
			}
			if !slices.Contains(ops, op) {
				ops = append(ops, op)
			}
		}
	}
	return ops
}

// conversionDeclarations holds whether each version of a kind declares
// conversion, by kind, then version.
type conversionDeclarations map[string]map[string]bool

func (c conversionDeclarations) add(kind, version string, enabled bool) {
	if c[kind] == nil {
		c[kind] = make(map[string]bool)
	}
	c[kind][version] = enabled
}

// hooks returns the plugin conversion of a kind. A legacy AppManifest declares
// conversion on each version, but a v3 kind converts all its versions or none:
// when only some versions declare it, hooks logs a warning and converts them
// all, rather than failing, so that the versions that declared it still convert.
func (c conversionDeclarations) hooks(name string) []sdkmanifest.ObjectConversion {
	var enabled, disabled []string
	for _, version := range slices.Sorted(maps.Keys(c[name])) {
		if c[name][version] {
			enabled = append(enabled, version)
		} else {
			disabled = append(disabled, version)
		}
	}
	if len(enabled) == 0 {
		return nil
	}
	if len(disabled) > 0 {
		logging.DefaultLogger.Warn(fmt.Sprintf("kind %s conversion does not match across versions; converting all versions", name),
			"kind", name,
			"conversion", enabled,
			"noConversion", disabled)
	}
	return []sdkmanifest.ObjectConversion{{Engine: "plugin"}}
}

// hookServes reports whether a plugin hook admits objects of a version.
func hookServes(h sdkmanifest.AdmissionHook, version string) bool {
	if h.Default != nil {
		return true
	}
	_, ok := h.Versions[version]
	return ok
}
