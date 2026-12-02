package informermetrics

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/grafana/grafana-app-sdk/resource"
)

const (
	dropQueueFull                = "queue_full"
	DropMissingName              = "missing_name"
	DropUnsupportedVerb          = "unsupported_verb"
	DropInvalidVersion           = "invalid_version"
	DropSuperseded               = "superseded"
	DropUnreadable               = "unreadable"
	DropUnavailableDeletePayload = "unavailable_delete_payload"
)

const (
	ProjectionKeys     = "keys"
	ProjectionFull     = "full"
	ProjectionMetadata = "metadata"
	ProjectionUnknown  = "unknown"
)

// Collectors holds the Prometheus vectors shared across informers.
type Collectors struct {
	collectors    []prometheus.Collector
	deliveries    *prometheus.CounterVec
	drops         *prometheus.CounterVec
	reconnects    *prometheus.CounterVec
	ready         *prometheus.GaugeVec
	listRequests  *prometheus.CounterVec
	listErrors    *prometheus.CounterVec
	pages         *prometheus.CounterVec
	projections   *prometheus.CounterVec
	latency       *prometheus.HistogramVec
	decodeVersion func(string) time.Time
}

// NewCollectors creates a collector set for the caller's registry.
func NewCollectors(latency prometheus.HistogramOpts, decodeVersion func(string) time.Time) *Collectors {
	namespace := latency.Namespace
	kind := []string{"group", "version", "kind"}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help},
			append(slices.Clone(kind), labels...))
	}
	m := &Collectors{
		deliveries: counter("informer_event_deliveries_total", "Informer events presented to handlers by source and action.", "source", "action"),
		drops:      counter("informer_bus_events_dropped_total", "Bus notifications discarded by the informer.", "reason"),
		reconnects: counter("informer_bus_reconnects_total", "Bus subscriptions that reported a reconnect."),
		ready: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: namespace, Name: "informer_bus_ready_subscriptions",
			Help: "Open subscription handles that completed readiness."}, kind),
		listRequests:  counter("informer_list_requests_total", "Completed LIST attempts, including failed attempts."),
		listErrors:    counter("informer_list_errors_total", "LIST attempts that returned an error."),
		pages:         counter("informer_list_page_requests_total", "Individual page requests from listers that expose paging."),
		projections:   counter("informer_list_identity_projections_total", "Successful identity results by LIST projection.", "projection"),
		decodeVersion: decodeVersion,
	}
	m.collectors = []prometheus.Collector{m.deliveries, m.drops, m.reconnects, m.ready, m.listRequests, m.listErrors, m.pages, m.projections}
	if m.decodeVersion != nil {
		latency.Name = "informer_event_delivery_latency_seconds"
		latency.Help = "Time from a published resource version to a live delivery or to an object first seen in a bus recovery LIST after startup."
		m.latency = prometheus.NewHistogramVec(latency, append(slices.Clone(kind), "source"))
		m.collectors = append(m.collectors, m.latency)
	}
	return m
}

// PrometheusCollectors returns the shared set for registration with Prometheus.
func (m *Collectors) PrometheusCollectors() []prometheus.Collector {
	if m == nil {
		return nil
	}
	return slices.Clone(m.collectors)
}

type collectorsContextKey struct{}

func WithCollectors(ctx context.Context, m *Collectors) context.Context {
	return context.WithValue(ctx, collectorsContextKey{}, m)
}

type Recorder struct {
	metrics          *Collectors
	labels           []string
	queueFullCounter prometheus.Counter
	reconnectCounter prometheus.Counter
}

func NewRecorder(ctx context.Context, kind resource.Kind) Recorder {
	m, ok := ctx.Value(collectorsContextKey{}).(*Collectors)
	if !ok || m == nil {
		return Recorder{}
	}
	return Recorder{metrics: m, labels: []string{kind.Group(), kind.Version(), kind.Kind()}}
}

func NewBusRecorder(ctx context.Context, kind resource.Kind) Recorder {
	r := NewRecorder(ctx, kind)
	if r.Enabled() {
		// Subscriber callbacks can increment these without locking metric vectors.
		r.queueFullCounter = r.metrics.drops.WithLabelValues(append(r.labels, dropQueueFull)...)
		r.reconnectCounter = r.metrics.reconnects.WithLabelValues(r.labels...)
		r.InitializeDrops(DropMissingName, DropUnsupportedVerb)
		r.Ready(0)
	}
	return r
}

func (r Recorder) Enabled() bool { return r.metrics != nil }

func (r Recorder) InitializeDeliveries(source string, actions ...string) {
	if r.metrics == nil {
		return
	}
	for _, action := range actions {
		r.metrics.deliveries.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], source, action)
	}
}

func (r Recorder) Delivery(source, action, version string) {
	if r.metrics == nil {
		return
	}
	r.metrics.deliveries.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], source, action).Inc()
	if r.metrics.decodeVersion == nil || version == "" {
		return
	}
	if at := r.metrics.decodeVersion(version); !at.IsZero() && !at.After(time.Now()) {
		r.metrics.latency.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], source).Observe(time.Since(at).Seconds())
	}
}

func (r Recorder) Drop(reason string) {
	if r.metrics != nil {
		r.metrics.drops.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], reason).Inc()
	}
}

func (r Recorder) InitializeDrops(reasons ...string) {
	if r.metrics == nil {
		return
	}
	for _, reason := range reasons {
		r.metrics.drops.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], reason)
	}
}

func (r Recorder) QueueFull() {
	if r.queueFullCounter != nil {
		r.queueFullCounter.Inc()
	}
}

func (r Recorder) Reconnect() {
	if r.reconnectCounter != nil {
		r.reconnectCounter.Inc()
	}
}

func (r Recorder) Ready(delta float64) {
	if r.metrics != nil {
		r.metrics.ready.WithLabelValues(r.labels...).Add(delta)
	}
}

func (r Recorder) InitializeList() {
	if r.metrics == nil {
		return
	}
	r.metrics.listRequests.WithLabelValues(r.labels...)
	r.metrics.listErrors.WithLabelValues(r.labels...)
	r.metrics.pages.WithLabelValues(r.labels...)
}

func (r Recorder) InitializeIdentityProjections() {
	if r.metrics == nil {
		return
	}
	for _, projection := range []string{ProjectionKeys, ProjectionFull, ProjectionMetadata, ProjectionUnknown} {
		r.metrics.projections.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], projection)
	}
}

type listMetricsContextKey struct{}

type listMetrics struct {
	Recorder
	projection atomic.Pointer[string]
}

func (r Recorder) ListContext(ctx context.Context) context.Context {
	if r.metrics == nil {
		return ctx
	}
	return context.WithValue(ctx, listMetricsContextKey{}, &listMetrics{Recorder: r})
}

// RecordListResult commits the metrics for the attempt after the informer has
// validated the LIST result. A rejected snapshot has no successful projection.
func RecordListResult(ctx context.Context, err error) {
	list, ok := ctx.Value(listMetricsContextKey{}).(*listMetrics)
	if !ok {
		return
	}
	list.metrics.listRequests.WithLabelValues(list.labels...).Inc()
	if err != nil {
		list.metrics.listErrors.WithLabelValues(list.labels...).Inc()
		return
	}
	if projection := list.projection.Load(); projection != nil {
		list.metrics.projections.WithLabelValues(list.labels[0], list.labels[1], list.labels[2], *projection).Inc()
	}
}

// RecordInformerListPage counts one request from a paginated ResourceLister or
// ResourceKeyLister. Call it at the page request boundary, including failures.
func RecordInformerListPage(ctx context.Context) {
	if list, ok := ctx.Value(listMetricsContextKey{}).(*listMetrics); ok {
		list.metrics.pages.WithLabelValues(list.labels...).Inc()
	}
}

// SelectIdentityListProjection keeps the first projection reported by a
// composed lister. A fallback label is used when the inner lister has none.
func SelectIdentityListProjection(ctx context.Context, projection string) {
	if list, ok := ctx.Value(listMetricsContextKey{}).(*listMetrics); ok {
		list.projection.CompareAndSwap(nil, &projection)
	}
}
