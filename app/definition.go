package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/health"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/grafana-app-sdk/resource"
)

// ErrNotReady is returned by a runnable's health check until the runnable calls ready.
var ErrNotReady = errors.New("not ready")

// ReadyRunnable runs until ctx is done, and calls ready once it serves (for example, once its caches are synced).
//
// Experimental: this API may change in a minor release.
type ReadyRunnable interface {
	Run(ctx context.Context, ready func()) error
}

// ReadyRunnableFunc adapts a function to a ReadyRunnable.
type ReadyRunnableFunc func(ctx context.Context, ready func()) error

func (f ReadyRunnableFunc) Run(ctx context.Context, ready func()) error { return f(ctx, ready) }

// AdmissionHandler handles validating and mutating admission requests.
type AdmissionHandler interface {
	Validate(ctx context.Context, request *AdmissionRequest) error
	Mutate(ctx context.Context, request *AdmissionRequest) (*MutatingResponse, error)
}

// ConversionHandler handles conversion requests.
type ConversionHandler interface {
	Convert(ctx context.Context, req ConversionRequest) (*RawObject, error)
}

// CustomRouteHandler handles custom route requests.
type CustomRouteHandler interface {
	CallCustomRoute(ctx context.Context, writer CustomRouteResponseWriter, req *CustomRouteRequest) error
}

// HookCoverage is optionally implemented by a handler in Parts to say which kinds it handles,
// so ValidateParts can check it against the manifest kind by kind.
type HookCoverage interface {
	Validates(gvk schema.GroupVersionKind) bool
	Mutates(gvk schema.GroupVersionKind) bool
	Converts(gk schema.GroupKind) bool
}

// Parts is what an app is made of. Every field is optional.
//
// Experimental: this API may change in a minor release.
type Parts struct {
	Kinds      []resource.Kind
	Admission  AdmissionHandler
	Conversion ConversionHandler
	Routes     CustomRouteHandler
	// Handler serves custom routes with full API paths for runners which use RouteHandlerProvider.
	Handler http.Handler
	// Runnables are the app's main loops, by name. The runner starts all of them, or only the named ones it selects.
	Runnables map[string]ReadyRunnable
	Checks    []health.Check
}

// Definition declares an app: its manifest, what it needs from the environment, and how to build its Parts.
//
// Experimental: this API may change in a minor release.
type Definition struct {
	Manifest Manifest
	Needs    Needs
	// Build assembles the app's Parts from the Runtime. It should only read configuration and construct things:
	// no goroutines, no blocking. Long-running work belongs in Parts.Runnables.
	Build func(rt *Runtime) (*Parts, error)
}

// FromDefinition returns a Provider for the Definition, so any runner which runs a Provider can run it.
//
// Experimental: this API may change in a minor release.
func FromDefinition(d Definition, specificConfig SpecificConfig) Provider {
	return &definitionProvider{def: d, specific: specificConfig}
}

type definitionProvider struct {
	def      Definition
	specific SpecificConfig
}

func (p *definitionProvider) Manifest() Manifest             { return p.def.Manifest }
func (p *definitionProvider) SpecificConfig() SpecificConfig { return p.specific }

func (p *definitionProvider) NewApp(cfg Config) (App, error) {
	if p.def.Build == nil {
		return nil, errors.New("definition has no Build function")
	}
	rt, collector := newRuntime(cfg)
	if err := rt.check(p.def.Needs); err != nil {
		return nil, err
	}
	parts, err := p.def.Build(rt)
	if err != nil {
		return nil, err
	}
	if parts == nil {
		parts = &Parts{}
	}
	if err := ValidateParts(cfg.ManifestData, parts); err != nil {
		return nil, err
	}
	if undeclared := rt.Undeclared(); len(undeclared) > 0 {
		rt.Logger.Warn("app looked up capabilities it does not declare in its Needs", "capabilities", undeclared)
	}
	return newPartsApp(cfg.ManifestData.AppName, parts, collector), nil
}

func newRuntime(cfg Config) (*Runtime, *collectingRegisterer) {
	rt := &Runtime{
		KubeConfig:     cfg.KubeConfig,
		Clients:        cfg.Clients,
		ManifestData:   cfg.ManifestData,
		SpecificConfig: cfg.SpecificConfig,
		Logger:         cfg.Logger,
		Registerer:     cfg.Registerer,
		Tracer:         cfg.Tracer,
	}
	for c, v := range cfg.Capabilities {
		rt.Provide(c, v)
	}
	if rt.Logger == nil {
		rt.Logger = logging.DefaultLogger
	}
	var collector *collectingRegisterer
	if rt.Registerer == nil {
		// The runner predates Config.Registerer and collects metrics with PrometheusCollectors instead.
		collector = &collectingRegisterer{}
		rt.Registerer = collector
	}
	return rt, collector
}

// ValidateParts checks that the Parts cover the kinds and capabilities the manifest declares.
func ValidateParts(manifest ManifestData, parts *Parts) error {
	kinds := make(map[schema.GroupVersionKind]bool, len(parts.Kinds))
	for _, k := range parts.Kinds {
		kinds[k.GroupVersionKind()] = true
	}
	// A handler which doesn't implement HookCoverage is trusted to handle every kind.
	handles := func(h any, covers func(HookCoverage) bool) bool {
		if h == nil {
			return false
		}
		if c, ok := h.(HookCoverage); ok {
			return covers(c)
		}
		return true
	}
	for _, v := range manifest.Versions {
		for _, k := range v.Kinds {
			gvk := schema.GroupVersionKind{Group: manifest.Group, Version: v.Name, Kind: k.Kind}
			if !kinds[gvk] {
				return fmt.Errorf("kind %s is in the manifest but not in the app's parts", gvk)
			}
			if k.Admission != nil && k.Admission.SupportsAnyValidation() &&
				!handles(parts.Admission, func(c HookCoverage) bool { return c.Validates(gvk) }) {
				return fmt.Errorf("kind %s supports validation but has no validator", gvk)
			}
			if k.Admission != nil && k.Admission.SupportsAnyMutation() &&
				!handles(parts.Admission, func(c HookCoverage) bool { return c.Mutates(gvk) }) {
				return fmt.Errorf("kind %s supports mutation but has no mutator", gvk)
			}
			if k.Conversion && !handles(parts.Conversion, func(c HookCoverage) bool { return c.Converts(gvk.GroupKind()) }) {
				return fmt.Errorf("kind %s has conversion enabled but no converter", gvk)
			}
		}
	}
	return nil
}

// partsApp implements App, NamedRunnerProvider and RouteHandlerProvider over Parts.
type partsApp struct {
	parts     *Parts
	collector *collectingRegisterer
	runner    *MultiRunner
	named     map[string]Runnable
	checks    []health.Check
}

func newPartsApp(name string, parts *Parts, collector *collectingRegisterer) *partsApp {
	a := &partsApp{
		parts:     parts,
		collector: collector,
		runner:    NewMultiRunner(),
		named:     make(map[string]Runnable, len(parts.Runnables)),
		checks:    slices.Clone(parts.Checks),
	}
	names := make([]string, 0, len(parts.Runnables))
	for n := range parts.Runnables {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		r := &readyTracked{name: fmt.Sprintf("%s/%s", name, n), wrapped: parts.Runnables[n]}
		a.named[n] = r
		a.runner.AddRunnable(r)
		a.checks = append(a.checks, r)
	}
	return a
}

func (a *partsApp) Validate(ctx context.Context, req *AdmissionRequest) error {
	if a.parts.Admission == nil {
		return ErrNotImplemented
	}
	return a.parts.Admission.Validate(ctx, req)
}

func (a *partsApp) Mutate(ctx context.Context, req *AdmissionRequest) (*MutatingResponse, error) {
	if a.parts.Admission == nil {
		return nil, ErrNotImplemented
	}
	return a.parts.Admission.Mutate(ctx, req)
}

func (a *partsApp) Convert(ctx context.Context, req ConversionRequest) (*RawObject, error) {
	if a.parts.Conversion == nil {
		return nil, ErrNotImplemented
	}
	return a.parts.Conversion.Convert(ctx, req)
}

func (a *partsApp) CallCustomRoute(ctx context.Context, w CustomRouteResponseWriter, req *CustomRouteRequest) error {
	if a.parts.Routes == nil {
		return ErrCustomRouteNotFound
	}
	return a.parts.Routes.CallCustomRoute(ctx, w, req)
}

func (a *partsApp) ProvideRouteHandler() (http.Handler, error) { return a.parts.Handler, nil }
func (a *partsApp) ManagedKinds() []resource.Kind              { return a.parts.Kinds }
func (a *partsApp) Runner() Runnable                           { return a.runner }
func (a *partsApp) NamedRunners() map[string]Runnable          { return a.named }
func (a *partsApp) HealthChecks() []health.Check               { return a.checks }

// PrometheusCollectors returns the collectors the app registered on its Runtime, or none when the runner passed
// a Registerer in Config, in which case they are already registered there.
func (a *partsApp) PrometheusCollectors() []prometheus.Collector {
	if a.collector == nil {
		return nil
	}
	return a.collector.collectors
}

// readyTracked runs a ReadyRunnable as a Runnable, and is a health check which fails until it is ready.
type readyTracked struct {
	name    string
	wrapped ReadyRunnable
	ready   atomic.Bool
}

func (r *readyTracked) Run(ctx context.Context) error {
	defer r.ready.Store(false)
	return r.wrapped.Run(ctx, func() { r.ready.Store(true) })
}

func (r *readyTracked) HealthCheckName() string { return r.name }

func (r *readyTracked) HealthCheck(context.Context) error {
	if !r.ready.Load() {
		return ErrNotReady
	}
	return nil
}

// collectingRegisterer records collectors for runners which gather them with PrometheusCollectors.
type collectingRegisterer struct {
	collectors []prometheus.Collector
}

func (c *collectingRegisterer) Register(col prometheus.Collector) error {
	c.collectors = append(c.collectors, col)
	return nil
}

func (c *collectingRegisterer) MustRegister(cols ...prometheus.Collector) {
	c.collectors = append(c.collectors, cols...)
}

func (c *collectingRegisterer) Unregister(col prometheus.Collector) bool {
	i := slices.Index(c.collectors, col)
	if i < 0 {
		return false
	}
	c.collectors = slices.Delete(c.collectors, i, i+1)
	return true
}
