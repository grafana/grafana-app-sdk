package metrics

import (
	"context"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/grafana/grafana-app-sdk/internal/informermetrics"
)

// InformerEventMetricsConfig controls bus and periodic LIST metrics.
type InformerEventMetricsConfig struct {
	MetricsConfig Config

	// ResourceVersionTime decodes the timestamp from a backend's resource
	// version. Leave nil to disable delivery latency. Return a zero time
	// for versions that do not encode a timestamp.
	ResourceVersionTime func(string) time.Time
}

// InformerEventMetrics collects events from bus and periodic LIST informers.
// Register the collectors once per registry and namespace, then share the set
// across informers through their Run context.
type InformerEventMetrics struct {
	collectors *informermetrics.Collectors
}

// NewInformerEventMetrics creates a collector set for the caller's registry.
func NewInformerEventMetrics(cfg InformerEventMetricsConfig) *InformerEventMetrics {
	// Recovery LISTs can discover events minutes or hours after publication.
	buckets := slices.Concat(LatencyBuckets, []float64{200, 300, 450, 600, 900, 1800, 3600, 7200, 21600})
	slices.Sort(buckets)
	return &InformerEventMetrics{collectors: informermetrics.NewCollectors(prometheus.HistogramOpts{
		Namespace:                       cfg.MetricsConfig.Namespace,
		Buckets:                         slices.Compact(buckets),
		NativeHistogramBucketFactor:     cfg.MetricsConfig.NativeHistogramBucketFactor,
		NativeHistogramMaxBucketNumber:  cfg.MetricsConfig.NativeHistogramMaxBucketNumber,
		NativeHistogramMinResetDuration: time.Hour,
	}, cfg.ResourceVersionTime)}
}

// PrometheusCollectors returns the shared set for registration with Prometheus.
func (m *InformerEventMetrics) PrometheusCollectors() []prometheus.Collector {
	return m.collectors.PrometheusCollectors()
}

// WithInformerEventMetrics makes the registered collector set available to
// bus and periodic LIST informers. Pass the returned context to Run on the
// informer, controller, or app runner that owns them.
func WithInformerEventMetrics(ctx context.Context, m *InformerEventMetrics) context.Context {
	if m == nil {
		return ctx
	}
	return informermetrics.WithCollectors(ctx, m.collectors)
}

// RecordInformerListPage counts one request from a paginated informer lister.
// Call it at the page request boundary so failed requests are counted too.
func RecordInformerListPage(ctx context.Context) {
	informermetrics.RecordInformerListPage(ctx)
}
