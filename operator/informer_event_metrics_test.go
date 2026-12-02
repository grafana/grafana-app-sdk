package operator

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/metrics"
	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

func TestEventMetricsSharedAcrossSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		metrics := NewInformerEventMetrics(InformerEventMetricsConfig{MetricsConfig: metrics.Config{Namespace: "sdk_test"}})
		var published []func(context.Context, resourcebus.Event)
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, publish func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			published = append(published, publish)
			return &testBusSubscription{}, nil
		})
		newInformer := func() *busInformer {
			b, err := newBusInformer(listerTestKind, subscriber, BusInformerOptions{Metrics: metrics})
			require.NoError(t, err)
			require.NoError(t, b.AddEventHandler(&SimpleWatcher{}))
			return b
		}
		b1, b2 := newInformer(), newInformer()
		registry := prometheus.NewRegistry()
		controller := NewInformerController(InformerControllerConfig{})
		require.NoError(t, controller.AddInformer(b1, "first"))
		require.NoError(t, controller.AddInformer(b2, "second"))
		registry.MustRegister(controller.PrometheusCollectors()...)
		require.Equal(t, b1.PrometheusCollectors(), b2.PrometheusCollectors())
		const family = "sdk_test_informer_bus_ready_subscriptions"
		require.NoError(t, testutil.GatherAndCompare(registry, strings.NewReader(`# HELP sdk_test_informer_bus_ready_subscriptions Open subscription handles that completed readiness.
# TYPE sdk_test_informer_bus_ready_subscriptions gauge
sdk_test_informer_bus_ready_subscriptions{group="example.grafana.app",kind="Widget",version="v1"} 0
`), family))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 2)
		go func() { done <- b1.Run(ctx) }()
		require.NoError(t, b1.WaitForSync(ctx))
		go func() { done <- b2.Run(ctx) }()
		require.NoError(t, b2.WaitForSync(ctx))
		for _, publish := range published {
			publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Name: "item"})
		}
		synctest.Wait()
		labels := metricKindLabels(listerTestKind)
		// Constructing another informer must leave other ready handles counted.
		_ = newInformer()
		require.Equal(t, float64(2), testutil.ToFloat64(metrics.ready.WithLabelValues(labels...)))
		require.Equal(t, float64(2), testutil.ToFloat64(metrics.deliveries.WithLabelValues(append(labels, "live", "add")...)))
		cancel()
		require.NoError(t, <-done)
		require.NoError(t, <-done)
		require.Zero(t, testutil.ToFloat64(metrics.ready.WithLabelValues(labels...)))
	})
}

func TestEventMetricsSharedAcrossControllers(t *testing.T) {
	eventMetrics := NewInformerEventMetrics(InformerEventMetricsConfig{})
	newController := func(namespace string) *InformerController {
		t.Helper()
		controller := NewInformerController(InformerControllerConfig{MetricsConfig: metrics.Config{Namespace: namespace}})
		informer, err := NewPeriodicInformer(listerTestKind, staticLister(), PeriodicInformerOptions{Metrics: eventMetrics})
		require.NoError(t, err)
		require.NoError(t, controller.AddInformer(informer, "test"))
		return controller
	}
	first, second := newController("first"), newController("second")
	operator := New()
	operator.AddController(first)
	operator.AddController(second)
	runner := app.NewMultiRunner()
	runner.AddRunnable(first)
	runner.AddRunnable(second)
	dynamic := app.NewDynamicMultiRunner()
	dynamic.AddRunnable(first)
	dynamic.AddRunnable(second)
	for _, provider := range []metrics.Provider{operator, runner, dynamic} {
		registry := prometheus.NewRegistry()
		for _, collector := range provider.PrometheusCollectors() {
			require.NoError(t, registry.Register(collector), "%T", provider)
		}
	}
}

func TestEventMetricsRecoveryLatencyHistogram(t *testing.T) {
	eventMetrics := NewInformerEventMetrics(InformerEventMetricsConfig{
		MetricsConfig: metrics.Config{
			Namespace:                      "sdk_test",
			NativeHistogramBucketFactor:    1.1,
			NativeHistogramMaxBucketNumber: 10,
		},
		ResourceVersionTime: func(string) time.Time { return time.Now().Add(-6 * time.Minute) },
	})
	eventRecorder(eventMetrics, listerTestKind).delivery(string(DeliveryRelist), "add", "1")
	registry := prometheus.NewRegistry()
	registry.MustRegister(eventMetrics.latency)
	families, err := registry.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1)
	require.Equal(t, "sdk_test_informer_event_delivery_latency_seconds", families[0].GetName())
	require.Len(t, families[0].GetMetric(), 1)
	histogram := families[0].GetMetric()[0].GetHistogram()
	require.NotNil(t, histogram.Schema, "native histogram must be enabled")
	for _, bucket := range histogram.GetBucket() {
		if bucket.GetUpperBound() == 450 {
			require.EqualValues(t, 1, bucket.GetCumulativeCount())
			return
		}
	}
	t.Fatal("expected a finite bucket covering six minutes of recovery latency")
}

func TestEventMetricsCountNotificationQueueOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		metrics := NewInformerEventMetrics(InformerEventMetricsConfig{MetricsConfig: metrics.Config{Namespace: "sdk_test"}})
		var publish func(context.Context, resourcebus.Event)
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, handler func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			publish = handler
			return &testBusSubscription{ready: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}}, nil
		})
		inf, err := newBusInformer(listerTestKind, subscriber, BusInformerOptions{Metrics: metrics})
		require.NoError(t, err)
		registry := prometheus.NewRegistry()
		registry.MustRegister(inf.PrometheusCollectors()...)
		done := make(chan error, 1)
		go func() { done <- inf.Run(ctx) }()
		synctest.Wait()
		require.NotNil(t, publish)

		for range busQueueSize + 2 {
			publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Name: "item"})
		}
		const family = "sdk_test_informer_bus_events_dropped_total"
		require.NoError(t, testutil.GatherAndCompare(registry, strings.NewReader(`# HELP sdk_test_informer_bus_events_dropped_total Bus notifications discarded by the informer.
# TYPE sdk_test_informer_bus_events_dropped_total counter
sdk_test_informer_bus_events_dropped_total{group="example.grafana.app",kind="Widget",reason="queue_full",version="v1"} 2
sdk_test_informer_bus_events_dropped_total{group="example.grafana.app",kind="Widget",reason="missing_name",version="v1"} 0
sdk_test_informer_bus_events_dropped_total{group="example.grafana.app",kind="Widget",reason="unsupported_verb",version="v1"} 0
`), family))
		cancel()
		require.NoError(t, <-done)
	})
}

func TestEventMetricsCountInvalidNotifications(t *testing.T) {
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	for _, mode := range []string{"notifications", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			metrics := NewInformerEventMetrics(InformerEventMetricsConfig{})
			bus, err := newBusInformer(listerTestKind, subscriber, BusInformerOptions{
				Namespace: listerTestNamespace, Metrics: metrics,
				ErrorHandler: func(context.Context, error) {},
			})
			require.NoError(t, err)
			handle := bus.handleNotification
			expected := map[string]float64{
				"queue_full": 0, "missing_name": 0, "unsupported_verb": 0,
			}
			if mode == "recovery" {
				recovery := wrapBusWithRecovery(bus, staticLister(), BusRecoveryOptions{},
					func(context.Context, resource.Identifier) (resource.Object, error) { return nil, nil })
				handle = recovery.applyLive
				expected["invalid_version"] = 0
				expected["superseded"] = 0
				expected["unreadable"] = 0
				expected["unavailable_delete_payload"] = 0
			}
			registry := prometheus.NewRegistry()
			registry.MustRegister(bus.PrometheusCollectors()...)
			const family = "informer_bus_events_dropped_total"
			require.Equal(t, expected, gatheredCounterValues(t, registry, family, "reason"))

			handle(t.Context(), resourcebus.Event{Namespace: "other", Verb: resourcebus.VerbAdded, ResourceVersion: "1"})
			handle(t.Context(), resourcebus.Event{Namespace: listerTestNamespace, Verb: resourcebus.VerbAdded, ResourceVersion: "1"})
			handle(t.Context(), resourcebus.Event{Namespace: listerTestNamespace, Name: "item", Verb: "unknown", ResourceVersion: "1"})
			expected["missing_name"] = 1
			expected["unsupported_verb"] = 1
			require.Equal(t, expected, gatheredCounterValues(t, registry, family, "reason"))
		})
	}
}

func TestEventMetricsExposeListFailuresBeforeFirstAttempt(t *testing.T) {
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	listError := errors.New("LIST failed")
	lister := listerFunc(func(context.Context) ([]resource.Object, string, error) { return nil, "", listError })
	for _, mode := range []string{"periodic", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			eventMetrics := NewInformerEventMetrics(InformerEventMetricsConfig{})
			var runList func(context.Context) error
			if mode == "periodic" {
				informer, err := NewPeriodicInformer(listerTestKind, lister, PeriodicInformerOptions{Metrics: eventMetrics})
				require.NoError(t, err)
				runList = informer.sweep
			} else {
				informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{Metrics: eventMetrics}, BusRecoveryOptions{})
				require.NoError(t, err)
				runList = func(ctx context.Context) error { return informer.relist(ctx, busRelistScheduled) }
			}
			registry := prometheus.NewRegistry()
			registry.MustRegister(eventMetrics.PrometheusCollectors()...)
			const family = "informer_list_attempts_total"
			require.Equal(t, map[string]float64{"success": 0, "error": 0}, gatheredCounterValues(t, registry, family, "outcome"))
			require.ErrorIs(t, runList(t.Context()), listError)
			require.Equal(t, map[string]float64{"success": 0, "error": 1}, gatheredCounterValues(t, registry, family, "outcome"))
		})
	}
}

func gatheredCounterValues(t *testing.T, registry *prometheus.Registry, familyName, labelName string) map[string]float64 {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	values := make(map[string]float64)
	for _, family := range families {
		if family.GetName() != familyName {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == labelName {
					values[label.GetValue()] = metric.GetCounter().GetValue()
				}
			}
		}
	}
	return values
}

func TestEventMetricsCountActualPages(t *testing.T) {
	m := NewInformerEventMetrics(InformerEventMetricsConfig{})
	client := mockListWatchClient{ListIntoFunc: func(_ context.Context, _ string, opts resource.ListOptions, into resource.ListObject) error {
		if opts.Continue == "" {
			into.SetContinue("next")
		}
		return nil
	}}
	lister, err := NewClientLister(client, listerTestKind, ClientListerOptions{})
	require.NoError(t, err)
	_, _, err = lister.List(withListMetrics(t.Context(), m, listerTestKind))
	require.NoError(t, err)
	require.Equal(t, float64(2), testutil.ToFloat64(m.pages.WithLabelValues(metricKindLabels(listerTestKind)...)))
}

func TestEventMetricsCountNativeListPages(t *testing.T) {
	native, err := NewPagedIdentityLister(listerTestKind, func(_ context.Context, opts metav1.ListOptions) (runtime.Object, error) {
		page := &resource.UntypedList{}
		if opts.Continue == "" {
			page.SetContinue("next")
		}
		return page, nil
	}, 0)
	require.NoError(t, err)
	fallback, err := NewIdentityLister(listerTestKind, nil, native)
	require.NoError(t, err)
	for _, lister := range []ResourceLister{native, fallback} {
		m := NewInformerEventMetrics(InformerEventMetricsConfig{})
		_, _, err := lister.List(withListMetrics(t.Context(), m, listerTestKind))
		require.NoError(t, err)
		labels := metricKindLabels(listerTestKind)
		require.Equal(t, float64(2), testutil.ToFloat64(m.pages.WithLabelValues(labels...)))
		require.Equal(t, float64(1), testutil.ToFloat64(m.projections.WithLabelValues(append(labels, "full")...)))
	}
}

func TestEventMetricsDistinguishPeriodicSweeps(t *testing.T) {
	m := NewInformerEventMetrics(InformerEventMetricsConfig{})
	informer, err := NewPeriodicInformer(listerTestKind, staticLister(listerObj("item")), PeriodicInformerOptions{Metrics: m})
	require.NoError(t, err)
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
		AddFunc: func(ctx context.Context, _ resource.Object) error {
			require.Equal(t, DeliveryRelist, DeliveryFromContext(ctx))
			return nil
		},
	}))
	require.NoError(t, informer.sweep(t.Context()))
	labels := metricKindLabels(listerTestKind)
	require.Equal(t, float64(1), testutil.ToFloat64(m.deliveries.WithLabelValues(append(labels, "periodic", "add")...)))
	require.Zero(t, testutil.ToFloat64(m.deliveries.WithLabelValues(append(labels, "relist", "add")...)))
}

func TestEventMetricsCountIdentityProjection(t *testing.T) {
	metrics := NewInformerEventMetrics(InformerEventMetricsConfig{})
	ctx := withListMetrics(t.Context(), metrics, listerTestKind)
	keys := func(err error) ResourceKeyLister {
		return keyListFunc(func(context.Context) (string, iter.Seq2[ResourceKey, error]) {
			return "1", func(yield func(ResourceKey, error) bool) {
				yield(ResourceKey{Name: "item", ResourceVersion: "1"}, err)
			}
		})
	}
	for _, projection := range []struct {
		keys   ResourceKeyLister
		want   string
		absent string
	}{
		{keys: keys(nil), want: "keys", absent: "full"},
		{keys: keys(ErrProjectionUnsupported), want: "full", absent: "keys"},
	} {
		lister, err := NewIdentityLister(listerTestKind, projection.keys, staticLister(listerObj("item")))
		require.NoError(t, err)
		wrapped, err := NewIdentityLister(listerTestKind, nil, lister)
		require.NoError(t, err)
		for _, candidate := range []ResourceLister{lister, wrapped} {
			_, _, err := candidate.List(ctx)
			require.NoError(t, err)
			require.Equal(t, float64(1), testutil.ToFloat64(metrics.projections.WithLabelValues(append(metricKindLabels(listerTestKind), projection.want)...)))
			require.Zero(t, testutil.ToFloat64(metrics.projections.WithLabelValues(append(metricKindLabels(listerTestKind), projection.absent)...)))
			metrics.projections.Reset()
		}
	}
}

func TestEventMetricsReplacementHasOneLatencySample(t *testing.T) {
	metrics := NewInformerEventMetrics(InformerEventMetricsConfig{
		ResourceVersionTime: func(string) time.Time { return time.Now().Add(-time.Second) },
	})
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	inf, err := NewBusInformerWithRecovery(listerTestKind, subscriber, staticLister(), BusInformerOptions{Metrics: metrics}, BusRecoveryOptions{})
	require.NoError(t, err)
	require.NoError(t, inf.AddEventHandler(&SimpleWatcher{}))
	old, current := listerObj("item"), listerObj("item")
	old.SetUID("old")
	current.SetUID("new")

	ctx := ContextWithAnnouncedVersion(ContextWithDelivery(t.Context(), DeliveryLive), "2")
	inf.deliverChange(ctx, old, current)

	labels := metricKindLabels(listerTestKind)
	require.Equal(t, float64(1), testutil.ToFloat64(metrics.deliveries.WithLabelValues(append(labels, "live", "delete")...)))
	require.Equal(t, float64(1), testutil.ToFloat64(metrics.deliveries.WithLabelValues(append(labels, "live", "add")...)))
	registry := prometheus.NewRegistry()
	registry.MustRegister(metrics.latency)
	families, err := registry.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1)
	require.Len(t, families[0].GetMetric(), 1)
	require.EqualValues(t, 1, families[0].GetMetric()[0].GetHistogram().GetSampleCount())
}
