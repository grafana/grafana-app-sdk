package operator

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/grafana/grafana-app-sdk/metrics"
	"github.com/grafana/grafana-app-sdk/resource"
)

const (
	dropQueueFull                = "queue_full"
	dropMissingName              = "missing_name"
	dropUnsupportedVerb          = "unsupported_verb"
	dropInvalidVersion           = "invalid_version"
	dropSuperseded               = "superseded"
	dropUnreadable               = "unreadable"
	dropUnavailableDeletePayload = "unavailable_delete_payload"

	listSuccess = "success"
	listError   = "error"
)

// InformerEventMetricsConfig controls the shared informer event collectors.
type InformerEventMetricsConfig struct {
	MetricsConfig metrics.Config
	// ResourceVersionTime decodes a provider's resource version. Return a
	// zero time for a version without a timestamp.
	ResourceVersionTime func(string) time.Time
}

// InformerEventMetrics collects events from bus and periodic LIST informers.
// Share one set across every informer using the same registry and metric
// namespace. Independent sets in one registry need distinct namespaces.
type InformerEventMetrics struct {
	collectors    []prometheus.Collector
	deliveries    *prometheus.CounterVec
	drops         *prometheus.CounterVec
	reconnects    *prometheus.CounterVec
	ready         *prometheus.GaugeVec
	lists         *prometheus.CounterVec
	pages         *prometheus.CounterVec
	projections   *prometheus.CounterVec
	latency       *prometheus.HistogramVec
	decodeVersion func(string) time.Time
}

// NewInformerEventMetrics creates a collector set for the caller's registry.
func NewInformerEventMetrics(cfg InformerEventMetricsConfig) *InformerEventMetrics {
	namespace := cfg.MetricsConfig.Namespace
	kind := []string{"group", "version", "kind"}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help},
			append(slices.Clone(kind), labels...))
	}
	m := &InformerEventMetrics{
		deliveries: counter("informer_event_deliveries_total", "Informer events presented to handlers by source and action.", "source", "action"),
		drops:      counter("informer_bus_events_dropped_total", "Bus notifications discarded by the informer.", "reason"),
		reconnects: counter("informer_bus_reconnects_total", "Bus subscriptions that reported a reconnect."),
		ready: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: namespace, Name: "informer_bus_ready_subscriptions",
			Help: "Open subscription handles that completed readiness."}, kind),
		lists:         counter("informer_list_attempts_total", "Complete LIST attempts by outcome.", "outcome"),
		pages:         counter("informer_list_page_requests_total", "Individual page requests from listers that expose paging."),
		projections:   counter("informer_list_identity_snapshots_total", "Successful identity snapshots by LIST projection.", "projection"),
		decodeVersion: cfg.ResourceVersionTime,
	}
	m.collectors = []prometheus.Collector{m.deliveries, m.drops, m.reconnects, m.ready, m.lists, m.pages, m.projections}
	if m.decodeVersion != nil {
		// Recovery LISTs can discover events minutes or hours after publication.
		buckets := slices.Concat(metrics.LatencyBuckets, []float64{200, 300, 450, 600, 900, 1800, 3600, 7200, 21600})
		slices.Sort(buckets)
		m.latency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace:                       namespace,
			Name:                            "informer_event_delivery_latency_seconds",
			Help:                            "Time from a published resource version to a live delivery or to an object first seen in a bus recovery LIST after startup.",
			Buckets:                         slices.Compact(buckets),
			NativeHistogramBucketFactor:     cfg.MetricsConfig.NativeHistogramBucketFactor,
			NativeHistogramMaxBucketNumber:  cfg.MetricsConfig.NativeHistogramMaxBucketNumber,
			NativeHistogramMinResetDuration: time.Hour,
		}, append(slices.Clone(kind), "source"))
		m.collectors = append(m.collectors, m.latency)
	}
	return m
}

// PrometheusCollectors returns the shared set for registration with Prometheus.
func (m *InformerEventMetrics) PrometheusCollectors() []prometheus.Collector {
	if m == nil {
		return nil
	}
	return slices.Clone(m.collectors)
}

func metricKindLabels(kind resource.Kind) []string {
	return []string{kind.Group(), kind.Version(), kind.Kind()}
}

type informerEventRecorder struct {
	metrics          *InformerEventMetrics
	labels           []string
	queueFullCounter prometheus.Counter
	reconnectCounter prometheus.Counter
}

func eventRecorder(m *InformerEventMetrics, kind resource.Kind) informerEventRecorder {
	if m == nil {
		return informerEventRecorder{}
	}
	return informerEventRecorder{metrics: m, labels: metricKindLabels(kind)}
}

func busEventRecorder(m *InformerEventMetrics, kind resource.Kind) informerEventRecorder {
	record := eventRecorder(m, kind)
	if m != nil {
		// Subscriber callbacks can increment these without locking metric vectors.
		record.queueFullCounter = m.drops.WithLabelValues(append(record.labels, dropQueueFull)...)
		record.reconnectCounter = m.reconnects.WithLabelValues(record.labels...)
		record.initializeDrops(dropMissingName, dropUnsupportedVerb)
	}
	return record
}

func (r informerEventRecorder) delivery(source, action, version string) {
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

func (r informerEventRecorder) drop(reason string) {
	if r.metrics != nil {
		r.metrics.drops.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], reason).Inc()
	}
}

func (r informerEventRecorder) initializeDrops(reasons ...string) {
	if r.metrics == nil {
		return
	}
	for _, reason := range reasons {
		r.metrics.drops.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], reason)
	}
}

func (r informerEventRecorder) queueFull() {
	if r.queueFullCounter != nil {
		r.queueFullCounter.Inc()
	}
}

func (r informerEventRecorder) reconnect() {
	if r.reconnectCounter != nil {
		r.reconnectCounter.Inc()
	}
}

func (r informerEventRecorder) ready(delta float64) {
	if r.metrics != nil {
		r.metrics.ready.WithLabelValues(r.labels...).Add(delta)
	}
}

func (r informerEventRecorder) listOutcome(err error) {
	if r.metrics == nil {
		return
	}
	outcome := listSuccess
	if err != nil {
		outcome = listError
	}
	r.metrics.lists.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], outcome).Inc()
}

func (r informerEventRecorder) initializeListOutcomes() {
	if r.metrics != nil {
		r.metrics.lists.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], listSuccess)
		r.metrics.lists.WithLabelValues(r.labels[0], r.labels[1], r.labels[2], listError)
	}
}

type listMetricsContextKey struct{}

type listMetrics struct {
	informerEventRecorder
	projectionRecorded *atomic.Bool
}

func withListMetrics(ctx context.Context, m *InformerEventMetrics, kind resource.Kind) context.Context {
	if m == nil {
		return ctx
	}
	return context.WithValue(ctx, listMetricsContextKey{}, listMetrics{informerEventRecorder: eventRecorder(m, kind)})
}

// withIdentityListProjectionMetric lets composed listers report the actual
// projection once. The outer lister supplies the label if its fallback did not.
func withIdentityListProjectionMetric(ctx context.Context) context.Context {
	r, ok := ctx.Value(listMetricsContextKey{}).(listMetrics)
	if !ok || r.projectionRecorded != nil {
		return ctx
	}
	r.projectionRecorded = new(atomic.Bool)
	return context.WithValue(ctx, listMetricsContextKey{}, r)
}

// RecordInformerListPage counts one request from a paginated ResourceLister or
// ResourceKeyLister. Call it at the page request boundary, including failures.
func RecordInformerListPage(ctx context.Context) {
	if r, ok := ctx.Value(listMetricsContextKey{}).(listMetrics); ok {
		r.metrics.pages.WithLabelValues(r.labels...).Inc()
	}
}

func recordIdentityListProjection(ctx context.Context, projection string) {
	r, ok := ctx.Value(listMetricsContextKey{}).(listMetrics)
	if !ok || r.projectionRecorded != nil && !r.projectionRecorded.CompareAndSwap(false, true) {
		return
	}
	r.metrics.projections.WithLabelValues(append(r.labels, projection)...).Inc()
}
