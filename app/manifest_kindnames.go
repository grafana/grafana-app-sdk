package app

import (
	"fmt"

	"github.com/hashicorp/go-multierror"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// reservedKindNames are the kind names the API server registers in every group
// version it serves, such as Status, WatchEvent and ListOptions. A kind can't
// take one, because a group version's kinds share its scheme with them.
var reservedKindNames = func() map[string]struct{} {
	scheme := runtime.NewScheme()
	metav1.AddToGroupVersion(scheme, schema.GroupVersion{Group: "reserved.grafana.app", Version: "v1"})
	names := make(map[string]struct{})
	for gvk := range scheme.AllKnownTypes() {
		names[gvk.Kind] = struct{}{}
	}
	return names
}()

// validateKindNames checks the names each version's kinds register in its
// scheme: a kind's own name, and its list type's (<Kind>List). Each must be
// free of the API server's reserved kinds and of the version's other kinds and
// their lists, and every resource in a version must be distinct. Otherwise an
// API server fails to install the version, or one kind silently replaces
// another.
func (m *ManifestData) validateKindNames() error {
	var errs error
	for _, version := range m.Versions {
		names := make(map[string]string, len(version.Kinds)*2)
		resources := make(map[string]string, len(version.Kinds))
		for _, kind := range version.Kinds {
			if kind.Resource != "" {
				if owner, ok := resources[kind.Resource]; ok {
					errs = multierror.Append(errs, fmt.Errorf("kind '%s' in version '%s' has the resource '%s' of kind '%s'", kind.Kind, version.Name, kind.Resource, owner))
				} else {
					resources[kind.Resource] = kind.Kind
				}
			}
			for _, name := range []string{kind.Kind, kind.Kind + "List"} {
				if _, reserved := reservedKindNames[name]; reserved {
					errs = multierror.Append(errs, fmt.Errorf("kind '%s' in version '%s' registers '%s', a kind the API server reserves", kind.Kind, version.Name, name))
					continue
				}
				if owner, ok := names[name]; ok {
					errs = multierror.Append(errs, fmt.Errorf("kind '%s' in version '%s' registers '%s', which kind '%s' already registers", kind.Kind, version.Name, name, owner))
					continue
				}
				names[name] = kind.Kind
			}
		}
	}
	return errs
}
