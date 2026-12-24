// Package hooks registers an app's synchronous request handlers (validation, mutation, conversion and custom routes)
// per kind, and dispatches requests to them with logging and metrics.
//
// Experimental: this API may change in a minor release.
package hooks

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/grafana-app-sdk/metrics"
	"github.com/grafana/grafana-app-sdk/resource"
)

type (
	ValidateFunc func(ctx context.Context, req *app.AdmissionRequest) error
	MutateFunc   func(ctx context.Context, req *app.AdmissionRequest) (*app.MutatingResponse, error)
	ConvertFunc  func(ctx context.Context, req app.ConversionRequest) (*app.RawObject, error)
	RouteFunc    func(ctx context.Context, w app.CustomRouteResponseWriter, req *app.CustomRouteRequest) error
)

var (
	_ app.AdmissionHandler   = (*Registry)(nil)
	_ app.ConversionHandler  = (*Registry)(nil)
	_ app.CustomRouteHandler = (*Registry)(nil)
	_ app.HookCoverage       = (*Registry)(nil)
)

// Registry holds an app's hooks and implements the handler interfaces of app.Parts.
type Registry struct {
	logger     logging.Logger
	kinds      map[schema.GroupVersionKind]*Kind
	byResource map[schema.GroupVersionResource]schema.GroupVersionKind
	converters map[schema.GroupKind]ConvertFunc
	routes     map[string]RouteFunc

	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// NewRegistry returns an empty Registry which logs with the Runtime's Logger and registers its metrics on the
// Runtime's Registerer.
func NewRegistry(rt *app.Runtime) (*Registry, error) {
	r := &Registry{
		logger:     rt.Logger,
		kinds:      make(map[schema.GroupVersionKind]*Kind),
		byResource: make(map[schema.GroupVersionResource]schema.GroupVersionKind),
		converters: make(map[schema.GroupKind]ConvertFunc),
		routes:     make(map[string]RouteFunc),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Subsystem: "hooks",
			Name:      "requests_total",
			Help:      "Total number of requests handled by app hooks.",
		}, []string{"hook", "group", "version", "kind", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Subsystem: "hooks",
			Name:      "request_duration_seconds",
			Help:      "Time (in seconds) spent handling requests in app hooks.",
			Buckets:   metrics.LatencyBuckets,
		}, []string{"hook", "group", "version", "kind", "status"}),
	}
	if r.logger == nil {
		r.logger = logging.DefaultLogger
	}
	if rt.Registerer != nil {
		for _, c := range []prometheus.Collector{r.requests, r.duration} {
			if err := rt.Registerer.Register(c); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

// Kind holds the hooks of one kind version.
type Kind struct {
	registry *Registry
	kind     resource.Kind
	validate ValidateFunc
	mutate   MutateFunc
}

// ForKind returns the hooks of a kind version, creating them on first use.
func (r *Registry) ForKind(kind resource.Kind) *Kind {
	gvk := kind.GroupVersionKind()
	if k, ok := r.kinds[gvk]; ok {
		return k
	}
	k := &Kind{registry: r, kind: kind}
	r.kinds[gvk] = k
	r.byResource[gvk.GroupVersion().WithResource(kind.Resource())] = gvk
	return k
}

// Kinds returns every kind version that has hooks, for app.Parts.Kinds.
func (r *Registry) Kinds() []resource.Kind {
	out := make([]resource.Kind, 0, len(r.kinds))
	for _, k := range r.kinds {
		out = append(out, k.kind)
	}
	return out
}

func (k *Kind) Validate(fn ValidateFunc) *Kind { k.validate = fn; return k }
func (k *Kind) Mutate(fn MutateFunc) *Kind     { k.mutate = fn; return k }

// Convert sets the converter of the kind's group and kind, shared by all of its versions.
func (k *Kind) Convert(fn ConvertFunc) *Kind {
	k.registry.converters[k.kind.GroupVersionKind().GroupKind()] = fn
	return k
}

// CustomRoute sets the handler of a subresource route of the kind version.
func (k *Kind) CustomRoute(method, path string, fn RouteFunc) *Kind {
	k.registry.routes[routeKey(k.kind.GroupVersionKind(), method, path)] = fn
	return k
}

// VersionRoute sets the handler of a route attached to an API version rather than to a kind.
func (r *Registry) VersionRoute(group, version string, namespaced bool, method, path string, fn RouteFunc) {
	r.routes[versionRouteKey(group, version, namespaced, method, path)] = fn
}

func (r *Registry) Validates(gvk schema.GroupVersionKind) bool {
	k, ok := r.kinds[gvk]
	return ok && k.validate != nil
}

func (r *Registry) Mutates(gvk schema.GroupVersionKind) bool {
	k, ok := r.kinds[gvk]
	return ok && k.mutate != nil
}

func (r *Registry) Converts(gk schema.GroupKind) bool {
	_, ok := r.converters[gk]
	return ok
}

func (r *Registry) Validate(ctx context.Context, req *app.AdmissionRequest) error {
	k, ok := r.kinds[schema.GroupVersionKind{Group: req.Group, Version: req.Version, Kind: req.Kind}]
	if !ok || k.validate == nil {
		return app.ErrNotImplemented
	}
	start := time.Now()
	err := k.validate(ctx, req)
	r.record(start, "validate", req.Group, req.Version, req.Kind, err)
	return err
}

func (r *Registry) Mutate(ctx context.Context, req *app.AdmissionRequest) (*app.MutatingResponse, error) {
	k, ok := r.kinds[schema.GroupVersionKind{Group: req.Group, Version: req.Version, Kind: req.Kind}]
	if !ok || k.mutate == nil {
		return nil, app.ErrNotImplemented
	}
	start := time.Now()
	resp, err := k.mutate(ctx, req)
	r.record(start, "mutate", req.Group, req.Version, req.Kind, err)
	return resp, err
}

func (r *Registry) Convert(ctx context.Context, req app.ConversionRequest) (*app.RawObject, error) {
	fn, ok := r.converters[req.SourceGVK.GroupKind()]
	if !ok {
		return nil, app.ErrNotImplemented
	}
	start := time.Now()
	obj, err := fn(ctx, req)
	r.record(start, "convert", req.SourceGVK.Group, req.TargetGVK.Version, req.SourceGVK.Kind, err)
	return obj, err
}

func (r *Registry) CallCustomRoute(ctx context.Context, w app.CustomRouteResponseWriter, req *app.CustomRouteRequest) error {
	id := req.ResourceIdentifier
	key := ""
	switch {
	case id.Kind == "" && id.Plural == "":
		key = versionRouteKey(id.Group, id.Version, id.Namespace != "", req.Method, req.Path)
	case id.Kind != "":
		key = routeKey(schema.GroupVersionKind{Group: id.Group, Version: id.Version, Kind: id.Kind}, req.Method, req.Path)
	default:
		gvk, ok := r.byResource[schema.GroupVersionResource{Group: id.Group, Version: id.Version, Resource: id.Plural}]
		if !ok {
			return app.ErrCustomRouteNotFound
		}
		key = routeKey(gvk, req.Method, req.Path)
	}
	fn, ok := r.routes[key]
	if !ok {
		return app.ErrCustomRouteNotFound
	}
	start := time.Now()
	err := fn(ctx, w, req)
	r.record(start, "custom_route", id.Group, id.Version, id.Kind, err)
	return err
}

func (r *Registry) record(start time.Time, hook, group, version, kind string, err error) {
	status := "success"
	if err != nil {
		status = "error"
		r.logger.Error("hook failed", "hook", hook, "group", group, "version", version, "kind", kind, "error", err)
	}
	r.requests.WithLabelValues(hook, group, version, kind, status).Inc()
	r.duration.WithLabelValues(hook, group, version, kind, status).Observe(time.Since(start).Seconds())
}

func routeKey(gvk schema.GroupVersionKind, method, path string) string {
	return fmt.Sprintf("kind|%s|%s|%s|%s|%s", gvk.Group, gvk.Version, gvk.Kind, strings.ToUpper(method), strings.TrimPrefix(path, "/"))
}

func versionRouteKey(group, version string, namespaced bool, method, path string) string {
	return fmt.Sprintf("version|%s|%s|%t|%s|%s", group, version, namespaced, strings.ToUpper(method), strings.TrimPrefix(path, "/"))
}
