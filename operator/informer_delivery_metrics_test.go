package operator

import (
	"strconv"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/cache"

	"github.com/grafana/grafana-app-sdk/metrics"
	"github.com/grafana/grafana-app-sdk/resource"
)

func newTestDeliveryMetrics() *InformerDeliveryMetrics {
	return NewInformerDeliveryMetrics(InformerDeliveryMetricsConfig{
		MetricsConfig:       metrics.DefaultConfig("test"),
		ResourceVersionTime: func(rv int64) time.Time { return time.UnixMilli(rv) },
	})
}

// histogramSamples reads the sample count off one kind's series. CollectAndCount would only say whether the series
// exists, which a Recorder creates eagerly.
func histogramSamples(t *testing.T, vec *prometheus.HistogramVec) uint64 {
	t.Helper()
	metric, ok := vec.WithLabelValues(listerKindLabels...).(prometheus.Metric)
	require.True(t, ok)
	var dtoMetric dto.Metric
	require.NoError(t, metric.Write(&dtoMetric))
	return dtoMetric.GetHistogram().GetSampleCount()
}

func deliveryMetricValue(m *InformerDeliveryMetrics, vec string, extra ...string) float64 {
	labels := append(append([]string(nil), listerKindLabels...), extra...)
	if vec == "live_events" {
		return testutil.ToFloat64(m.liveEvents.WithLabelValues(labels...))
	}
	return testutil.ToFloat64(m.relistEvents.WithLabelValues(labels...))
}

// The watch-backed informer draws no live/re-list distinction of its own, so the meter derives it. Deriving it the
// same way is what keeps a kind's series stable when it moves between a watch and a change bus.
func TestDeliveryMeter_DerivesLiveFromRelist(t *testing.T) {
	m := newTestDeliveryMetrics()
	meter := deliveryMeter{metrics: newDeliveryKindMetrics(m, listerTestKind)}
	recent := time.Now().Add(-time.Second).UnixMilli()

	meter.OnAdd(listerObjRV("a", recent), true)
	meter.OnAdd(listerObjRV("b", recent), false)
	meter.OnUpdate(listerObjRV("a", recent), listerObjRV("a", recent))
	meter.OnUpdate(listerObjRV("a", recent), listerObjRV("a", recent+1))
	meter.OnDelete(cache.DeletedFinalStateUnknown{Key: "default/a", Obj: listerObjRV("a", recent)})
	meter.OnDelete(listerObjRV("b", recent))

	assert.Equal(t, float64(1), deliveryMetricValue(m, "relist_events", deliveryVerbAdd), "the initial list")
	assert.Equal(t, float64(1), deliveryMetricValue(m, "live_events", deliveryVerbAdd))
	assert.Equal(t, float64(1), deliveryMetricValue(m, "relist_events", deliveryVerbUpdate), "a resync replay")
	assert.Equal(t, float64(1), deliveryMetricValue(m, "live_events", deliveryVerbUpdate))
	assert.Equal(t, float64(1), deliveryMetricValue(m, "relist_events", deliveryVerbDelete), "a missed delete")
	assert.Equal(t, float64(1), deliveryMetricValue(m, "live_events", deliveryVerbDelete))

	// Only a live event carries a version which dates the change; the three re-list deliveries above cannot.
	assert.Equal(t, uint64(3), histogramSamples(t, m.liveLatency))
	assert.Zero(t, histogramSamples(t, m.relistLatency))
}

// An object with no readable metadata must not take the meter down with it.
func TestDeliveryMeter_ToleratesAnUnreadableObject(t *testing.T) {
	m := newTestDeliveryMetrics()
	meter := deliveryMeter{metrics: newDeliveryKindMetrics(m, listerTestKind)}

	meter.OnAdd("not an object", false)
	meter.OnDelete(cache.DeletedFinalStateUnknown{Key: "default/a"})

	assert.Equal(t, float64(1), deliveryMetricValue(m, "live_events", deliveryVerbAdd))
	assert.Zero(t, histogramSamples(t, m.liveLatency), "an unreadable version dates nothing")
}

// A nil set of collectors discards, so an informer given none needs no branch of its own.
func TestInformerDeliveryMetrics_NilDiscards(t *testing.T) {
	var m *InformerDeliveryMetrics
	assert.Nil(t, m.PrometheusCollectors())
	assert.Equal(t, RelistRecorder{}, m.RelistRecorder(listerTestKind))

	k := newDeliveryKindMetrics(nil, listerTestKind)
	k.observeLiveEvent(deliveryVerbAdd, 1)
	k.observeRelistEvent(deliveryVerbAdd, 1)
}

// The exported meter takes a GVK rather than a resource.Kind, because the informer it meters is a generated
// clientset's and its caller has no resource.Kind to hand over.
func TestNewDeliveryMeter(t *testing.T) {
	m := newTestDeliveryMetrics()
	meter := NewDeliveryMeter(listerTestKind.GroupVersionKind(), m)

	meter.OnAdd(listerObjRV("a", 1), true)
	meter.OnAdd(listerObjRV("b", 1), false)

	assert.Equal(t, float64(1), deliveryMetricValue(m, "relist_events", deliveryVerbAdd))
	assert.Equal(t, float64(1), deliveryMetricValue(m, "live_events", deliveryVerbAdd))

	t.Run("nil metrics discard", func(t *testing.T) {
		NewDeliveryMeter(listerTestKind.GroupVersionKind(), nil).OnAdd(listerObjRV("a", 1), false)
	})
}

// Wiring which holds a registerer rather than an SDK app registers as it builds, and building twice in one process
// must leave both instances updating the series the registry exports.
func TestInformerDeliveryMetrics_Registerer(t *testing.T) {
	reg := prometheus.NewRegistry()
	cfg := InformerDeliveryMetricsConfig{MetricsConfig: metrics.DefaultConfig("test"), Registerer: reg}

	first := NewInformerDeliveryMetrics(cfg)
	second := NewInformerDeliveryMetrics(cfg)

	newDeliveryKindMetrics(second, listerTestKind).observeLiveEvent(deliveryVerbAdd, 0)
	assert.Equal(t, float64(1), deliveryMetricValue(first, "live_events", deliveryVerbAdd),
		"the second build reuses the registered collectors")
	assert.Equal(t, 1, testutil.CollectAndCount(reg, "test_informer_live_events_total"))
}

// listerKindLabels is the label prefix every delivery metric carries, one dimension per GVK component.
var listerKindLabels = []string{listerTestKind.Group(), listerTestKind.Version(), listerTestKind.Kind()}

// listerObjRV is a listed object tagged with the resource version the latency histograms date a change from.
func listerObjRV(name string, rv int64) *resource.UntypedObject {
	obj := listerObj(name)
	obj.ResourceVersion = strconv.FormatInt(rv, 10)
	return obj
}
