package operator

import (
	"context"
	"errors"
	"iter"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/internal/informermetrics"
	"github.com/grafana/grafana-app-sdk/metrics"
	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

func TestEventMetricsSharedAcrossSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eventMetrics := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{MetricsConfig: metrics.Config{Namespace: "sdk_test"}})
		published := make(chan func(context.Context, resourcebus.Event), 2)
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, publish func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			published <- publish
			return &testBusSubscription{}, nil
		})
		newInformer := func() *busInformer {
			b, err := newBusInformer(listerTestKind, subscriber, BusInformerOptions{})
			require.NoError(t, err)
			require.NoError(t, b.AddEventHandler(&SimpleWatcher{}))
			return b
		}
		b1, b2 := newInformer(), newInformer()
		controller := NewInformerController(InformerControllerConfig{})
		require.NoError(t, controller.AddInformer(b1, "first"))
		require.NoError(t, controller.AddInformer(b2, "second"))
		registry := prometheus.NewRegistry()
		registry.MustRegister(eventMetrics.PrometheusCollectors()...)
		const family = "sdk_test_informer_bus_ready_subscriptions"

		ctx, cancel := context.WithCancel(metrics.WithInformerEventMetrics(t.Context(), eventMetrics))
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- controller.Run(ctx) }()
		require.NoError(t, b1.WaitForSync(ctx))
		require.NoError(t, b2.WaitForSync(ctx))
		const deliveries = "sdk_test_informer_event_deliveries_total"
		require.Equal(t, map[string]float64{"add": 0, "delete": 0}, gatheredCounterValues(t, registry, deliveries, "action"))
		for range 2 {
			publish := <-published
			publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Name: "item"})
		}
		synctest.Wait()
		// Initializing another informer must leave other ready handles counted.
		informermetrics.NewBusRecorder(ctx, listerTestKind)
		require.EqualValues(t, 2, gatheredMetric(t, registry, family).GetGauge().GetValue())
		require.Equal(t, map[string]float64{"add": 2, "delete": 0}, gatheredCounterValues(t, registry, deliveries, "action"))
		cancel()
		require.NoError(t, <-done)
		require.Zero(t, gatheredMetric(t, registry, family).GetGauge().GetValue())
	})
}

func TestEventMetricsRecoveryLatencyHistogram(t *testing.T) {
	eventMetrics := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{
		MetricsConfig: metrics.Config{
			Namespace:                      "sdk_test",
			NativeHistogramBucketFactor:    1.1,
			NativeHistogramMaxBucketNumber: 10,
		},
		ResourceVersionTime: func(string) time.Time { return time.Now().Add(-6 * time.Minute) },
	})
	recorder(t, eventMetrics).Delivery(string(DeliveryRelist), "add", "1")
	registry := prometheus.NewRegistry()
	registry.MustRegister(eventMetrics.PrometheusCollectors()...)
	histogram := gatheredMetric(t, registry, "sdk_test_informer_event_delivery_latency_seconds").GetHistogram()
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
		eventMetrics := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{MetricsConfig: metrics.Config{Namespace: "sdk_test"}})
		ctx, cancel := context.WithCancel(metrics.WithInformerEventMetrics(t.Context(), eventMetrics))
		defer cancel()
		var publish func(context.Context, resourcebus.Event)
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, handler func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			publish = handler
			return &testBusSubscription{ready: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}}, nil
		})
		inf, err := newBusInformer(listerTestKind, subscriber, BusInformerOptions{})
		require.NoError(t, err)
		registry := prometheus.NewRegistry()
		registry.MustRegister(eventMetrics.PrometheusCollectors()...)
		done := make(chan error, 1)
		go func() { done <- inf.Run(ctx) }()
		synctest.Wait()
		require.NotNil(t, publish)

		for range busQueueSize + 2 {
			publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Name: "item"})
		}
		require.Zero(t, gatheredMetric(t, registry, "sdk_test_informer_bus_ready_subscriptions").GetGauge().GetValue())
		require.Equal(t, map[string]float64{"queue_full": 2, "missing_name": 0, "unsupported_verb": 0},
			gatheredCounterValues(t, registry, "sdk_test_informer_bus_events_dropped_total", "reason"))
		cancel()
		require.NoError(t, <-done)
	})
}

func TestEventMetricsSkipCanceledNotifications(t *testing.T) {
	eventMetrics := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{
		ResourceVersionTime: func(string) time.Time { return time.Now().Add(-time.Second) },
	})
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	informer, err := newBusInformer(listerTestKind, subscriber, BusInformerOptions{})
	require.NoError(t, err)
	handler := func(context.Context, resource.Object) error {
		t.Error("canceled notification reached the handler")
		return nil
	}
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{AddFunc: handler, DeleteFunc: handler}))
	informer.record = recorder(t, eventMetrics)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, verb := range []resourcebus.Verb{resourcebus.VerbAdded, resourcebus.VerbDeleted} {
		informer.handleNotification(ctx, resourcebus.Event{Verb: verb, Name: "item", ResourceVersion: "1"})
	}

	registry := prometheus.NewRegistry()
	registry.MustRegister(eventMetrics.PrometheusCollectors()...)
	families, err := registry.Gather()
	require.NoError(t, err)
	require.Empty(t, families, "canceled notifications must record neither deliveries nor latency")
}

func TestEventMetricsCountInvalidNotifications(t *testing.T) {
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	for _, mode := range []string{"notifications", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			eventMetrics := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
			bus, err := newBusInformer(listerTestKind, subscriber, BusInformerOptions{
				Namespace:    listerTestNamespace,
				ErrorHandler: func(context.Context, error) {},
			})
			require.NoError(t, err)
			bus.record = informermetrics.NewBusRecorder(metrics.WithInformerEventMetrics(t.Context(), eventMetrics), listerTestKind)
			handle := bus.handleNotification
			expected := map[string]float64{
				"queue_full": 0, "missing_name": 0, "unsupported_verb": 0,
			}
			if mode == "recovery" {
				recovery := wrapBusWithRecovery(bus, staticLister(), BusRecoveryOptions{},
					func(context.Context, resource.Identifier) (resource.Object, error) { return nil, nil })
				recovery.initializeMetrics()
				handle = recovery.applyLive
				expected["invalid_version"] = 0
				expected["superseded"] = 0
				expected["unreadable"] = 0
				expected["unavailable_delete_payload"] = 0
			}
			registry := prometheus.NewRegistry()
			registry.MustRegister(eventMetrics.PrometheusCollectors()...)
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
	for _, mode := range []string{"periodic", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				eventMetrics := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
				registry := prometheus.NewRegistry()
				registry.MustRegister(eventMetrics.PrometheusCollectors()...)
				finish := make(chan struct{})
				lister := listerFunc(func(ctx context.Context) ([]resource.Object, string, error) {
					select {
					case <-finish:
						return nil, "", listError
					case <-ctx.Done():
						return nil, "", ctx.Err()
					}
				})
				ignoreError := func(context.Context, error) {}
				var informer Informer
				var err error
				if mode == "periodic" {
					informer, err = NewIdentityPeriodicInformer(listerTestKind, lister, PeriodicInformerOptions{ErrorHandler: ignoreError})
				} else {
					informer, err = NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{ErrorHandler: ignoreError}, BusRecoveryOptions{})
				}
				require.NoError(t, err)
				ctx, cancel := context.WithCancel(metrics.WithInformerEventMetrics(t.Context(), eventMetrics))
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- informer.Run(ctx) }()
				synctest.Wait()
				const requests, failures = "informer_list_requests_total", "informer_list_errors_total"
				require.Zero(t, gatheredMetric(t, registry, requests).GetCounter().GetValue())
				require.Zero(t, gatheredMetric(t, registry, failures).GetCounter().GetValue())
				require.Zero(t, gatheredMetric(t, registry, "informer_list_page_requests_total").GetCounter().GetValue())
				require.Equal(t, map[string]float64{"keys": 0, "full": 0, "metadata": 0, "unknown": 0},
					gatheredCounterValues(t, registry, "informer_list_identity_projections_total", "projection"))
				close(finish)
				synctest.Wait()
				require.EqualValues(t, 1, gatheredMetric(t, registry, requests).GetCounter().GetValue())
				require.EqualValues(t, 1, gatheredMetric(t, registry, failures).GetCounter().GetValue())
				cancel()
				require.NoError(t, <-done)
			})
		})
	}
}

func recorder(t *testing.T, m *metrics.InformerEventMetrics) informermetrics.Recorder {
	t.Helper()
	return informermetrics.NewRecorder(metrics.WithInformerEventMetrics(t.Context(), m), listerTestKind)
}

func gatheredMetric(t *testing.T, registry *prometheus.Registry, familyName string) *dto.Metric {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() == familyName {
			require.Len(t, family.GetMetric(), 1)
			return family.GetMetric()[0]
		}
	}
	t.Fatalf("metric %q was not collected", familyName)
	return nil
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
	m := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
	client := mockListWatchClient{ListIntoFunc: func(_ context.Context, _ string, opts resource.ListOptions, into resource.ListObject) error {
		if opts.Continue == "" {
			into.SetContinue("next")
		}
		return nil
	}}
	lister, err := NewClientLister(client, listerTestKind, ClientListerOptions{})
	require.NoError(t, err)
	_, _, err = lister.List(recorder(t, m).ListContext(t.Context()))
	require.NoError(t, err)
	registry := prometheus.NewRegistry()
	registry.MustRegister(m.PrometheusCollectors()...)
	require.EqualValues(t, 2, gatheredMetric(t, registry, "informer_list_page_requests_total").GetCounter().GetValue())
}

func TestEventMetricsCountNativeListPages(t *testing.T) {
	for _, projection := range []string{"metadata", "unknown"} {
		t.Run(projection, func(t *testing.T) {
			native, err := NewPagedIdentityLister(listerTestKind, func(_ context.Context, opts metav1.ListOptions) (runtime.Object, error) {
				var page interface {
					runtime.Object
					metav1.ListInterface
				} = &metav1.PartialObjectMetadataList{}
				if projection == "unknown" && opts.Continue != "" {
					page = &resource.UntypedList{}
				}
				if opts.Continue == "" {
					page.SetContinue("next")
				}
				return page, nil
			}, 0)
			require.NoError(t, err)
			fallback, err := NewIdentityLister(listerTestKind, nil, native)
			require.NoError(t, err)
			for _, lister := range []ResourceLister{native, fallback} {
				m := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
				ctx := recorder(t, m).ListContext(t.Context())
				_, _, err := lister.List(ctx)
				informermetrics.RecordListResult(ctx, err)
				require.NoError(t, err)
				registry := prometheus.NewRegistry()
				registry.MustRegister(m.PrometheusCollectors()...)
				require.EqualValues(t, 2, gatheredMetric(t, registry, "informer_list_page_requests_total").GetCounter().GetValue())
				require.Equal(t, map[string]float64{projection: 1}, gatheredCounterValues(t, registry, "informer_list_identity_projections_total", "projection"))
			}
		})
	}
}

func TestEventMetricsDistinguishPeriodicSweeps(t *testing.T) {
	m := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
	informer, err := NewPeriodicInformer(listerTestKind, staticLister(listerObj("item")), PeriodicInformerOptions{})
	require.NoError(t, err)
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
		AddFunc: func(ctx context.Context, _ resource.Object) error {
			require.Equal(t, DeliveryRelist, DeliveryFromContext(ctx))
			return nil
		},
	}))
	informer.record = recorder(t, m)
	informer.record.InitializeList()
	require.NoError(t, informer.sweep(t.Context()))
	registry := prometheus.NewRegistry()
	registry.MustRegister(m.PrometheusCollectors()...)
	require.Equal(t, map[string]float64{"periodic": 1}, gatheredCounterValues(t, registry, "informer_event_deliveries_total", "source"))
	require.EqualValues(t, 1, gatheredMetric(t, registry, "informer_list_requests_total").GetCounter().GetValue())
	require.Zero(t, gatheredMetric(t, registry, "informer_list_errors_total").GetCounter().GetValue())
}

func TestEventMetricsCountDirectIdentityLists(t *testing.T) {
	stock, err := NewClientLister(mockListWatchClient{ListIntoFunc: func(_ context.Context, _ string, _ resource.ListOptions, into resource.ListObject) error {
		into.SetResourceVersion("1")
		return nil
	}}, listerTestKind, ClientListerOptions{})
	require.NoError(t, err)
	custom := listerFunc(func(context.Context) ([]resource.Object, string, error) {
		return nil, "1", nil
	})
	metadata, err := NewPagedIdentityLister(listerTestKind, func(context.Context, metav1.ListOptions) (runtime.Object, error) {
		return &metav1.PartialObjectMetadataList{ListMeta: metav1.ListMeta{ResourceVersion: "1"}}, nil
	}, 0)
	require.NoError(t, err)
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})

	for _, tc := range []struct {
		projection string
		lister     ResourceLister
	}{
		{projection: "full", lister: stock},
		{projection: "unknown", lister: custom},
		{projection: "metadata", lister: metadata},
	} {
		for _, mode := range []string{"periodic", "recovery"} {
			t.Run(mode+"/"+tc.projection, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					m := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
					registry := prometheus.NewRegistry()
					registry.MustRegister(m.PrometheusCollectors()...)
					var informer Informer
					var err error
					if mode == "periodic" {
						informer, err = NewIdentityPeriodicInformer(listerTestKind, tc.lister, PeriodicInformerOptions{})
					} else {
						informer, err = NewBusInformerWithRecovery(listerTestKind, subscriber, tc.lister, BusInformerOptions{}, BusRecoveryOptions{})
					}
					require.NoError(t, err)
					ctx, cancel := context.WithCancel(metrics.WithInformerEventMetrics(t.Context(), m))
					defer cancel()
					done := make(chan error, 1)
					go func() { done <- informer.Run(ctx) }()
					require.NoError(t, informer.WaitForSync(ctx))

					expected := map[string]float64{"keys": 0, "full": 0, "metadata": 0, "unknown": 0}
					expected[tc.projection] = 1
					require.Equal(t, expected, gatheredCounterValues(t, registry, "informer_list_identity_projections_total", "projection"))
					cancel()
					require.NoError(t, <-done)
				})
			})
		}
	}
}

func TestEventMetricsSkipRejectedRecoveryProjections(t *testing.T) {
	page := &metav1.PartialObjectMetadataList{}
	lister, err := NewPagedIdentityLister(listerTestKind, func(context.Context, metav1.ListOptions) (runtime.Object, error) {
		return page, nil
	}, 0)
	require.NoError(t, err)
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{}, BusRecoveryOptions{})
	require.NoError(t, err)
	m := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
	informer.record = recorder(t, m)
	informer.initializeMetrics()
	registry := prometheus.NewRegistry()
	registry.MustRegister(m.PrometheusCollectors()...)
	const projections = "informer_list_identity_projections_total"

	page.ResourceVersion = "opaque"
	require.ErrorContains(t, informer.relist(t.Context(), busRelistScheduled), "numeric snapshot resource version")
	item := metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: "item", ResourceVersion: "1"}}
	page.ResourceVersion = "2"
	page.Items = []metav1.PartialObjectMetadata{item, item}
	require.ErrorContains(t, informer.relist(t.Context(), busRelistScheduled), "duplicate key")
	require.Zero(t, gatheredCounterValues(t, registry, projections, "projection")["metadata"])

	page.Items = []metav1.PartialObjectMetadata{item}
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	require.Equal(t, map[string]float64{"keys": 0, "full": 0, "metadata": 1, "unknown": 0},
		gatheredCounterValues(t, registry, projections, "projection"))
	require.EqualValues(t, 3, gatheredMetric(t, registry, "informer_list_requests_total").GetCounter().GetValue())
	require.EqualValues(t, 3, gatheredMetric(t, registry, "informer_list_page_requests_total").GetCounter().GetValue())
	require.EqualValues(t, 2, gatheredMetric(t, registry, "informer_list_errors_total").GetCounter().GetValue())
}

func TestEventMetricsCountIdentityProjection(t *testing.T) {
	keys := func(err error) ResourceKeyLister {
		return keyListFunc(func(context.Context) (string, iter.Seq2[ResourceKey, error]) {
			return "1", func(yield func(ResourceKey, error) bool) {
				yield(ResourceKey{Name: "item", ResourceVersion: "1"}, err)
			}
		})
	}
	stock, err := NewClientLister(mockListWatchClient{ListIntoFunc: func(_ context.Context, _ string, _ resource.ListOptions, into resource.ListObject) error {
		into.SetItems([]resource.Object{listerObj("item")})
		return nil
	}}, listerTestKind, ClientListerOptions{})
	require.NoError(t, err)
	custom := staticLister(listerObj("item"))
	for _, projection := range []struct {
		keys     ResourceKeyLister
		fallback ResourceLister
		want     string
	}{
		{keys: keys(nil), fallback: stock, want: "keys"},
		{keys: keys(ErrProjectionUnsupported), fallback: stock, want: "full"},
		{keys: keys(ErrProjectionUnsupported), fallback: custom, want: "unknown"},
	} {
		lister, err := NewIdentityLister(listerTestKind, projection.keys, projection.fallback)
		require.NoError(t, err)
		wrapped, err := NewIdentityLister(listerTestKind, nil, lister)
		require.NoError(t, err)
		for _, candidate := range []ResourceLister{lister, wrapped} {
			m := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{})
			registry := prometheus.NewRegistry()
			registry.MustRegister(m.PrometheusCollectors()...)
			ctx := recorder(t, m).ListContext(t.Context())
			_, _, err := candidate.List(ctx)
			informermetrics.RecordListResult(ctx, err)
			require.NoError(t, err)
			require.Equal(t, map[string]float64{projection.want: 1}, gatheredCounterValues(t, registry, "informer_list_identity_projections_total", "projection"))
		}
	}
}

func TestEventMetricsReplacementHasOneLatencySample(t *testing.T) {
	eventMetrics := metrics.NewInformerEventMetrics(metrics.InformerEventMetricsConfig{
		ResourceVersionTime: func(string) time.Time { return time.Now().Add(-time.Second) },
	})
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	inf, err := NewBusInformerWithRecovery(listerTestKind, subscriber, staticLister(), BusInformerOptions{}, BusRecoveryOptions{})
	require.NoError(t, err)
	require.NoError(t, inf.AddEventHandler(&SimpleWatcher{}))
	old, current := listerObj("item"), listerObj("item")
	old.SetUID("old")
	current.SetUID("new")

	ctx := ContextWithAnnouncedVersion(ContextWithDelivery(t.Context(), DeliveryLive), "2")
	inf.record = recorder(t, eventMetrics)
	inf.deliverChange(ctx, old, current)

	registry := prometheus.NewRegistry()
	registry.MustRegister(eventMetrics.PrometheusCollectors()...)
	require.Equal(t, map[string]float64{"add": 1, "delete": 1}, gatheredCounterValues(t, registry, "informer_event_deliveries_total", "action"))
	require.EqualValues(t, 1, gatheredMetric(t, registry, "informer_event_delivery_latency_seconds").GetHistogram().GetSampleCount())
}
