package app

import (
	"fmt"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"
	"k8s.io/client-go/rest"

	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/grafana-app-sdk/resource"
)

// Capability names something an environment may or may not provide to an app, such as an event bus,
// leader election, or a service only some deployments have. A host provides it with Runtime.Provide,
// and an app reads it with Lookup.
//
// Experimental: this API may change in a minor release.
type Capability string

// Needs is what an app states about the capabilities it uses. A host refuses to build an app whose Required
// capabilities it does not provide. Optional capabilities may be missing, and the app must fall back without them.
//
// Experimental: this API may change in a minor release.
type Needs struct {
	Required []Capability
	Optional []Capability
}

// Runtime is what a host gives an app to build itself from. Everything process-wide (the metrics registry,
// the tracer, the logger) comes from here, so an app never reaches for a global.
//
// Experimental: this API may change in a minor release.
type Runtime struct {
	KubeConfig     rest.Config
	Clients        resource.ClientGenerator
	ManifestData   ManifestData
	SpecificConfig SpecificConfig
	Logger         logging.Logger
	Registerer     prometheus.Registerer
	Tracer         trace.Tracer

	capabilities map[Capability]any
	declared     map[Capability]bool
	looked       map[Capability]bool
}

// Provide makes a capability available to the app built from this Runtime.
func (rt *Runtime) Provide(c Capability, value any) {
	if rt.capabilities == nil {
		rt.capabilities = make(map[Capability]any)
	}
	rt.capabilities[c] = value
}

// Provides reports whether the host provides the capability.
func (rt *Runtime) Provides(c Capability) bool {
	_, ok := rt.capabilities[c]
	return ok
}

// Undeclared returns the capabilities the app looked up without declaring them in its Needs, sorted.
// A host can report them: an app reaching around its declared needs may miss improvements made to the defaults.
func (rt *Runtime) Undeclared() []Capability {
	out := make([]Capability, 0, len(rt.looked))
	for c := range rt.looked {
		if !rt.declared[c] {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// Lookup returns the capability's value when the host provides it as a T.
//
// Experimental: this API may change in a minor release.
func Lookup[T any](rt *Runtime, c Capability) (T, bool) {
	if rt.looked == nil {
		rt.looked = make(map[Capability]bool)
	}
	rt.looked[c] = true
	v, ok := rt.capabilities[c].(T)
	return v, ok
}

func (rt *Runtime) check(needs Needs) error {
	rt.declared = make(map[Capability]bool, len(needs.Required)+len(needs.Optional))
	for _, c := range needs.Optional {
		rt.declared[c] = true
	}
	var missing []Capability
	for _, c := range needs.Required {
		rt.declared[c] = true
		if !rt.Provides(c) {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("environment does not provide required capabilities %v", missing)
	}
	return nil
}
