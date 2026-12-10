package operator

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

func TestBusRecoveryAfterSubscriptionGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready := make(chan struct{})
		initialList := make(chan struct{})
		var publish func(context.Context, resourcebus.Event)
		var reconnect func()
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, fn func(context.Context, resourcebus.Event), opts ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			publish = fn
			reconnect = resourcebus.NewSubscribeConfig(opts...).OnReconnect
			return &testBusSubscription{ready: func(context.Context) error { <-ready; return nil }}, nil
		})
		lists := 0
		lister := listerFunc(func(ctx context.Context) ([]resource.Object, string, error) {
			lists++
			if lists == 1 {
				select {
				case <-initialList:
				case <-ctx.Done():
					return nil, "", ctx.Err()
				}
			}
			obj := listerObj("item")
			obj.SetResourceVersion(strconv.Itoa(lists * 100))
			return []resource.Object{obj}, obj.GetResourceVersion(), nil
		})
		b, err := NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{}, BusRecoveryOptions{ResyncInterval: time.Hour})
		require.NoError(t, err)
		var deliveries []string
		require.NoError(t, b.AddEventHandler(&SimpleWatcher{
			AddFunc: func(_ context.Context, obj resource.Object) error {
				deliveries = append(deliveries, "add:"+obj.GetResourceVersion())
				return nil
			},
			UpdateFunc: func(_ context.Context, old, obj resource.Object) error {
				deliveries = append(deliveries, old.GetResourceVersion()+"->"+obj.GetResourceVersion())
				return nil
			},
			DeleteFunc: func(_ context.Context, obj resource.Object) error {
				deliveries = append(deliveries, "delete:"+obj.GetResourceVersion())
				return nil
			},
		}))
		done := make(chan error, 1)
		go func() { done <- b.Run(ctx) }()
		synctest.Wait()
		require.Zero(t, lists)
		require.Error(t, b.HealthCheck(ctx))
		publish(ctx, resourcebus.Event{Verb: resourcebus.VerbDeleted, Namespace: listerTestNamespace, Name: "item", ResourceVersion: "50"})
		close(ready)
		synctest.Wait()
		require.Equal(t, 1, lists)
		require.Error(t, b.HealthCheck(ctx), "subscription readiness alone does not make recovery healthy")
		close(initialList)
		require.NoError(t, b.WaitForSync(ctx))
		require.NoError(t, b.HealthCheck(ctx))
		synctest.Wait()
		require.Equal(t, []string{"add:100"}, deliveries)
		// The next snapshot catches a change delivered to a different group member.
		reconnect()
		synctest.Wait()
		require.Equal(t, []string{"add:100", "100->200"}, deliveries)
		for _, e := range []resourcebus.Event{
			{Verb: resourcebus.VerbDeleted, ResourceVersion: "250"},
			{Verb: resourcebus.VerbAdded, ResourceVersion: "220"},
			{Verb: resourcebus.VerbAdded, ResourceVersion: "260"},
			{Verb: resourcebus.VerbDeleted, ResourceVersion: "255"},
			// Another replica received the delete, then this replica received the recreation.
			{Verb: resourcebus.VerbAdded, ResourceVersion: "280"},
		} {
			e.Namespace, e.Name = listerTestNamespace, "item"
			publish(ctx, e)
		}
		synctest.Wait()
		require.Equal(t, []string{"add:100", "100->200", "delete:200", "add:260", "add:280"}, deliveries)
		cancel()
		require.NoError(t, <-done)
		require.Error(t, b.HealthCheck(ctx))
	})
}

func TestBusRecoverySchedulesRelistOnOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var publish func(context.Context, resourcebus.Event)
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, fn func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			publish = fn
			return &testBusSubscription{}, nil
		})
		calls := 0
		unblock := make(chan struct{})
		b, err := NewBusInformerWithRecovery(listerTestKind, subscriber, listerFunc(func(context.Context) ([]resource.Object, string, error) {
			calls++
			if calls == 1 {
				<-unblock
			}
			return nil, "5000", nil
		}), BusInformerOptions{}, BusRecoveryOptions{ResyncInterval: time.Hour})
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- b.Run(ctx) }()
		synctest.Wait()
		for i := range busQueueSize + 10 {
			publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Name: "item", ResourceVersion: strconv.Itoa(i + 1)})
		}
		close(unblock)
		require.NoError(t, b.WaitForSync(ctx))
		synctest.Wait()
		require.Equal(t, 2, calls)
		cancel()
		require.NoError(t, <-done)
	})
}

func TestBusRecoveryDegradedStartAndReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var attempts atomic.Int64
		recovered := &testBusSubscription{}
		subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			if attempts.Add(1) == 1 {
				return nil, errors.New("bus unavailable")
			}
			return recovered, nil
		})
		var lists atomic.Int64
		informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, listerFunc(func(context.Context) ([]resource.Object, string, error) {
			lists.Add(1)
			return nil, "100", nil
		}), BusInformerOptions{ErrorHandler: func(context.Context, error) {}}, BusRecoveryOptions{
			AllowDegradedStart: true,
			ResyncInterval:     time.Hour,
		})
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		require.NoError(t, informer.WaitForSync(ctx))
		synctest.Wait()
		require.Equal(t, int64(1), lists.Load())
		time.Sleep(busRetryInterval * 2)
		synctest.Wait()
		require.Equal(t, int64(2), attempts.Load())
		require.Equal(t, int64(2), lists.Load())
		cancel()
		require.NoError(t, <-done)
		require.True(t, recovered.closed)
	})
}

func TestBusRecoveryRejectsOpaqueListAndKeepsNumericWatermark(t *testing.T) {
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	version := "100"
	informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, listerFunc(func(context.Context) ([]resource.Object, string, error) {
		return nil, version, nil
	}), BusInformerOptions{}, BusRecoveryOptions{})
	require.NoError(t, err)
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{DeleteFunc: func(context.Context, resource.Object) error {
		t.Error("a delete the LIST already reflects reached the handler")
		return nil
	}}))
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	version = "opaque"
	require.ErrorContains(t, informer.relist(t.Context(), busRelistScheduled), "snapshot resource version")
	require.EqualValues(t, 100, informer.listVersion, "a rejected LIST leaves the watermark in place")
	informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbDeleted, Name: "item", ResourceVersion: "90"})
}

func TestBusRecoveryArbitratesStaleSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name          string
		live          resourcebus.Verb
		listRV        string
		listItemRV    string
		wantError     string
		wantNewerItem bool
	}{
		{name: "live write omitted", live: resourcebus.VerbModified, listRV: "150"},
		{name: "live write with older listed item", live: resourcebus.VerbModified, listRV: "150", listItemRV: "120"},
		{name: "live delete with older listed item", live: resourcebus.VerbDeleted, listRV: "150", listItemRV: "120"},
		{name: "live write followed by a newer first-page item", live: resourcebus.VerbModified, listRV: "150", listItemRV: "250", wantNewerItem: true},
		{name: "live delete followed by a recreated first-page item", live: resourcebus.VerbDeleted, listRV: "150", listItemRV: "250", wantNewerItem: true},
		{name: "live write omitted from opaque list", live: resourcebus.VerbModified, listRV: "opaque", wantError: "snapshot resource version"},
		{name: "live write with older item in opaque list", live: resourcebus.VerbModified, listRV: "opaque", listItemRV: "120", wantError: "snapshot resource version"},
		{name: "live delete followed by opaque list", live: resourcebus.VerbDeleted, listRV: "opaque", wantError: "snapshot resource version"},
		{name: "live delete followed by opaque item", live: resourcebus.VerbDeleted, listRV: "300", listItemRV: "opaque", wantError: "item resource version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
				return &testBusSubscription{}, nil
			})
			id := resource.Identifier{Namespace: listerTestNamespace, Name: "item"}
			listRV := "100"
			initial := listerObj(id.Name)
			initial.SetResourceVersion("100")
			objects := []resource.Object{initial}
			informer, err := NewBusInformerWithRecovery(listerTestKind, sub, listerFunc(func(context.Context) ([]resource.Object, string, error) {
				return objects, listRV, nil
			}), BusInformerOptions{}, BusRecoveryOptions{})
			require.NoError(t, err)
			seen := 0
			require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
				AddFunc:    func(context.Context, resource.Object) error { seen++; return nil },
				UpdateFunc: func(context.Context, resource.Object, resource.Object) error { seen++; return nil },
				DeleteFunc: func(context.Context, resource.Object) error { seen++; return nil },
			}))
			require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
			informer.applyLive(t.Context(), resourcebus.Event{Verb: tc.live, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "200"})
			require.Equal(t, 2, seen)

			listRV, objects = tc.listRV, nil
			if tc.listItemRV != "" {
				item := listerObj(id.Name)
				item.SetResourceVersion(tc.listItemRV)
				objects = []resource.Object{item}
			}
			err = informer.relist(t.Context(), busRelistScheduled)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
			} else {
				require.NoError(t, err)
			}
			informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "160"})
			informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "opaque"})
			if tc.wantNewerItem {
				require.Equal(t, 3, seen)
				require.Equal(t, tc.listItemRV, informer.items[id].GetResourceVersion())
				require.Equal(t, int64(150), informer.listVersion, "an item version is not the collection version")
				return
			}
			require.Equal(t, 2, seen)
			if tc.live == resourcebus.VerbDeleted {
				require.NotContains(t, informer.items, id)
				recreated := listerObj(id.Name)
				recreated.SetResourceVersion("250")
				listRV, objects = "300", []resource.Object{recreated}
				require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
				require.Equal(t, 3, seen)
				require.Equal(t, "250", informer.items[id].GetResourceVersion())
			} else {
				require.Equal(t, "200", informer.items[id].GetResourceVersion())
			}
		})
	}
}

func TestBusRecoveryBuildUsesKindWatchNeeds(t *testing.T) {
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	group := resourcebus.Group{Name: "workers"}
	var keyListOptions ClientListerOptions
	recovery := NewBusRecovery(subscriber, group, BusRecoveryDefaults{
		PageSize:       10,
		ResyncInterval: time.Hour,
		KeyListerFactory: func(_ resource.Kind, opts ClientListerOptions) (ResourceKeyLister, error) {
			keyListOptions = opts
			return nil, ErrProjectionUnsupported
		},
	})
	supply := NewSelectingInformerSupplier(nil,
		NewPeriodicList(PeriodicListOptions{}),
		NewBusNotifications(subscriber, group),
		recovery,
	)
	clients := keyListerClientGenerator{Client: keyListerFallbackClient{}}
	live := &WatchLiveOptions{Detail: WatchDetailIdentity, Distribution: WatchDistributionShared}
	resync := &WatchResyncOptions{Detail: WatchDetailIdentity, Interval: time.Minute, ListPageSize: 3}
	liveOnly, err := supply(listerTestKind, clients, InformerOptions{WatchNeeds: WatchOptions{Live: live}})
	require.NoError(t, err)
	require.IsType(t, &busInformer{}, liveOnly)
	resyncOnly, err := supply(listerTestKind, clients, InformerOptions{WatchNeeds: WatchOptions{Resync: resync}})
	require.NoError(t, err)
	require.IsType(t, &PeriodicInformer{}, resyncOnly)

	for _, tc := range []struct {
		configured uint64
		want       uint64
	}{{0, 10}, {1, 1}, {3, 3}} {
		informer, err := supply(listerTestKind, clients, InformerOptions{
			WatchNeeds:           WatchOptions{Live: live, Resync: resync},
			ListWatchOptions:     ListWatchOptions{Namespace: listerTestNamespace},
			MaxConcurrentWorkers: tc.configured,
		})
		require.NoError(t, err)
		require.IsType(t, &BusInformerWithRecovery{}, informer)
		bus := informer.(*BusInformerWithRecovery)
		require.Equal(t, tc.want, bus.opts.MaxConcurrentWorkers)
		require.Equal(t, time.Minute, bus.opts.ResyncInterval)
		require.Equal(t, group, bus.group)
		require.Equal(t, listerTestNamespace, bus.namespace)
		require.Equal(t, ClientListerOptions{
			ListWatchOptions: ListWatchOptions{Namespace: listerTestNamespace},
			PageSize:         3,
		}, keyListOptions)
	}
}

// TestBusRecoverySelectionAndReconnect checks that a reconnect LIST finds the
// missed object and that the next live update arrives without another LIST.
func TestBusRecoverySelectionAndReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		group := resourcebus.Group{Name: "workers"}
		bus := &reconnectTestBus{}

		type listPage struct {
			items         []resource.Object
			version, next string
		}
		pages := make(chan listPage, 2)
		requests := make(chan string, 2)
		client := keyListerFallbackClient{list: func(_ context.Context, namespace string, opts resource.ListOptions, into resource.ListObject) error {
			assert.Equal(t, listerTestNamespace, namespace)
			assert.Equal(t, 1, opts.Limit)
			select {
			case page := <-pages:
				requests <- opts.Continue
				into.SetItems(page.items)
				into.SetResourceVersion(page.version)
				into.SetContinue(page.next)
				return nil
			default:
				return fmt.Errorf("unexpected LIST request with continue token %q", opts.Continue)
			}
		}}
		expectPages := func(tokens ...string) {
			t.Helper()
			require.Len(t, requests, len(tokens))
			for _, token := range tokens {
				require.Equal(t, token, <-requests)
			}
		}

		informer, err := BuildInformer(InformerRequest{
			Kind:    listerTestKind,
			Clients: keyListerClientGenerator{Client: client},
			Supplier: NewSelectingInformerSupplier(nil,
				NewPeriodicList(PeriodicListOptions{}),
				NewBusNotifications(bus, group),
				NewBusRecovery(bus, group, BusRecoveryDefaults{})),
			Options: InformerOptions{
				ListWatchOptions: ListWatchOptions{Namespace: listerTestNamespace},
				WatchNeeds: WatchOptions{
					Live:   &WatchLiveOptions{Detail: WatchDetailIdentity, Distribution: WatchDistributionShared},
					Resync: &WatchResyncOptions{Detail: WatchDetailIdentity, Interval: time.Hour, ListPageSize: 1},
				},
				ErrorHandler: func(_ context.Context, err error) { t.Errorf("unexpected informer error: %v", err) },
			},
		})
		require.NoError(t, err)
		deliveries := newReconnectDeliveries(t, informer)

		existing := listerObj("existing")
		existing.SetResourceVersion("10")
		pages <- listPage{items: []resource.Object{existing}, version: "100"}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		defer func() {
			cancel()
			assert.NoError(t, <-done)
			assert.True(t, bus.subscription.closed)
			assert.Equal(t, 1, bus.subscriptions)
		}()

		deliveries.expect(t, reconnectDelivery{source: DeliveryRelist, name: "existing", version: "10"})
		require.Equal(t, listerTestKind.GroupVersionResource(), bus.gvr)
		require.Equal(t, listerTestNamespace, bus.namespace)
		require.Equal(t, group, bus.config.Group)
		require.NotNil(t, bus.config.OnReconnect)
		require.NotNil(t, bus.publish)
		syncCtx, stopWaiting := context.WithTimeout(ctx, time.Second)
		defer stopWaiting()
		require.NoError(t, informer.WaitForSync(syncCtx))
		expectPages("")

		// Storage gains an item during the gap without a matching notification.
		missed := listerObj("missed")
		missed.SetResourceVersion("150")
		pages <- listPage{items: []resource.Object{existing}, version: "200", next: "page-2"}
		pages <- listPage{items: []resource.Object{missed}, version: "200"}
		bus.config.OnReconnect()
		deliveries.expect(t, reconnectDelivery{source: DeliveryRelist, name: "missed", version: "150"})
		expectPages("", "page-2")

		bus.publish(ctx, resourcebus.Event{Namespace: listerTestNamespace, Name: "missed", Verb: resourcebus.VerbModified, ResourceVersion: "210"})
		deliveries.expect(t, reconnectDelivery{source: DeliveryLive, name: "missed", previous: "150", version: "210"})
		expectPages()
	})
}

type reconnectTestBus struct {
	subscriptions int
	gvr           schema.GroupVersionResource
	namespace     string
	config        resourcebus.SubscribeConfig
	publish       func(context.Context, resourcebus.Event)
	subscription  testBusSubscription
}

func (b *reconnectTestBus) Subscribe(_ context.Context, gvr schema.GroupVersionResource, namespace string, publish func(context.Context, resourcebus.Event), opts ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
	b.subscriptions++
	b.gvr, b.namespace, b.publish = gvr, namespace, publish
	b.config = resourcebus.NewSubscribeConfig(opts...)
	return &b.subscription, nil
}

type reconnectDelivery struct {
	source                  Delivery
	name, previous, version string
}

type reconnectDeliveries chan reconnectDelivery

func newReconnectDeliveries(t *testing.T, informer Informer) reconnectDeliveries {
	t.Helper()
	deliveries := make(reconnectDeliveries, 4)
	record := func(ctx context.Context, obj resource.Object, previous string) error {
		select {
		case deliveries <- reconnectDelivery{source: DeliveryFromContext(ctx), name: obj.GetName(), previous: previous, version: obj.GetResourceVersion()}:
		default:
			t.Errorf("unexpected extra delivery for %s", obj.GetName())
		}
		return nil
	}
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
		AddFunc: func(ctx context.Context, obj resource.Object) error { return record(ctx, obj, "") },
		UpdateFunc: func(ctx context.Context, old, obj resource.Object) error {
			return record(ctx, obj, old.GetResourceVersion())
		},
		DeleteFunc: func(_ context.Context, obj resource.Object) error {
			t.Errorf("unexpected delete for %s at version %s", obj.GetName(), obj.GetResourceVersion())
			return nil
		},
	}))
	return deliveries
}

func (d reconnectDeliveries) expect(t *testing.T, expected reconnectDelivery) {
	t.Helper()
	synctest.Wait()
	require.Len(t, d, 1)
	require.Equal(t, expected, <-d)
}

func TestBusRecoveryRetainsOverflowDuringCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var callbacks resourcebus.SubscribeConfig
		sub := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, _ func(context.Context, resourcebus.Event), opts ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			callbacks = resourcebus.NewSubscribeConfig(opts...)
			return &testBusSubscription{}, nil
		})
		var lists atomic.Int64
		informer, err := NewBusInformerWithRecovery(listerTestKind, sub, listerFunc(func(context.Context) ([]resource.Object, string, error) {
			if lists.Add(1) == 2 {
				time.Sleep(2 * overflowRelistInterval)
			}
			return nil, "100", nil
		}), BusInformerOptions{}, BusRecoveryOptions{ResyncInterval: time.Hour})
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		require.NoError(t, informer.WaitForSync(ctx))

		require.NotNil(t, callbacks.OnOverflow)
		callbacks.OnOverflow()
		synctest.Wait()
		require.Equal(t, int64(2), lists.Load())
		callbacks.OnOverflow()
		time.Sleep(2 * overflowRelistInterval)
		synctest.Wait()
		require.Equal(t, int64(2), lists.Load(), "cooldown starts after the slow LIST")
		time.Sleep(overflowRelistInterval)
		synctest.Wait()
		require.Equal(t, int64(3), lists.Load(), "recover the second drop before the normal resync")
		callbacks.OnOverflow()
		synctest.Wait()
		require.Equal(t, int64(3), lists.Load(), "another overflow waits for the cooldown")
		callbacks.OnReconnect()
		synctest.Wait()
		require.Equal(t, int64(4), lists.Load(), "reconnect catches up immediately")
		cancel()
		require.NoError(t, <-done)
	})
}

func TestBusRecoveryCoalescesRequestsDuringCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		bus := &reconnectTestBus{}
		var lists atomic.Int64
		informer, err := NewBusInformerWithRecovery(listerTestKind, bus, listerFunc(func(context.Context) ([]resource.Object, string, error) {
			lists.Add(1)
			return nil, "100", nil
		}), BusInformerOptions{}, BusRecoveryOptions{ResyncInterval: time.Hour})
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		defer func() { cancel(); assert.NoError(t, <-done) }()
		require.NoError(t, informer.WaitForSync(ctx))

		publish := func(name string) {
			bus.publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: listerTestNamespace, Name: name, ResourceVersion: "90"})
			synctest.Wait()
		}
		publish("first")
		require.EqualValues(t, 2, lists.Load(), "the first ambiguous notification starts the cooldown")
		publish("second")
		publish("third")
		require.EqualValues(t, 2, lists.Load(), "both requests wait for the cooldown")

		time.Sleep(overflowRelistInterval)
		synctest.Wait()
		require.EqualValues(t, 3, lists.Load(), "one LIST checks both keys")
		time.Sleep(overflowRelistInterval)
		synctest.Wait()
		require.EqualValues(t, 3, lists.Load(), "no new requests arrived during or after that LIST")
	})
}

func TestBusRecoveryReconnectsDoNotPostponeScheduledResync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var reconnect func()
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, _ func(context.Context, resourcebus.Event), opts ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			reconnect = resourcebus.NewSubscribeConfig(opts...).OnReconnect
			return &testBusSubscription{}, nil
		})
		version := "100"
		lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
			obj := listerObj("item")
			obj.SetResourceVersion(version)
			return []resource.Object{obj}, version, nil
		})
		informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{}, BusRecoveryOptions{ResyncInterval: time.Minute})
		require.NoError(t, err)
		updates := make(chan string, 16)
		require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
			UpdateFunc: func(_ context.Context, old, current resource.Object) error {
				updates <- old.GetResourceVersion() + "->" + current.GetResourceVersion()
				return nil
			},
		}))
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		require.NoError(t, informer.WaitForSync(ctx))
		synctest.Wait()
		version = "110"
		for range 11 {
			time.Sleep(5 * time.Second)
			reconnect()
			synctest.Wait()
		}
		informer.requestRateLimitedRelist()
		synctest.Wait()
		require.Len(t, updates, 1, "reconnects and overflow only deliver changes")
		require.Equal(t, "100->110", <-updates)
		// The initial scheduled interval, including jitter, has now passed.
		time.Sleep(12 * time.Second)
		synctest.Wait()
		require.Len(t, updates, 1, "scheduled resync still delivers unchanged objects")
		require.Equal(t, "110->110", <-updates)
		cancel()
		require.NoError(t, <-done)
	})
}

func TestBusRecoveryWorkersDeliverSameKeyInOrderWithFreshTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var publish func(context.Context, resourcebus.Event)
		var reconnect func()
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, handler func(context.Context, resourcebus.Event), opts ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			publish = handler
			reconnect = resourcebus.NewSubscribeConfig(opts...).OnReconnect
			return &testBusSubscription{}, nil
		})
		var items []resource.Object
		lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
			return items, "100", nil
		})
		const timeout = time.Second
		informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{EventTimeout: timeout}, BusRecoveryOptions{
			ResyncInterval: time.Hour, MaxConcurrentWorkers: 2,
		})
		require.NoError(t, err)
		type delivery struct {
			action    string
			err       error
			remaining time.Duration
		}
		received := make(chan delivery, 3)
		record := func(ctx context.Context, action string) {
			deadline, _ := ctx.Deadline()
			received <- delivery{action, ctx.Err(), time.Until(deadline)}
		}
		release := make(chan struct{})
		require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
			AddFunc: func(eventCtx context.Context, obj resource.Object) error {
				record(eventCtx, "add:"+obj.GetResourceVersion())
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil
			},
			UpdateFunc: func(eventCtx context.Context, old, current resource.Object) error {
				record(eventCtx, "update:"+old.GetResourceVersion()+"->"+current.GetResourceVersion())
				return nil
			},
			DeleteFunc: func(eventCtx context.Context, obj resource.Object) error {
				record(eventCtx, "delete:"+obj.GetResourceVersion())
				return nil
			},
		}))
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		require.NoError(t, informer.WaitForSync(ctx))
		synctest.Wait()
		item := listerObj("item")
		item.SetResourceVersion("100")
		items = []resource.Object{item}
		reconnect()
		require.Equal(t, delivery{"add:100", nil, timeout}, <-received)

		publish(ctx, resourcebus.Event{Verb: resourcebus.VerbModified, Namespace: item.GetNamespace(), Name: item.GetName(), ResourceVersion: "110"})
		publish(ctx, resourcebus.Event{Verb: resourcebus.VerbDeleted, Namespace: item.GetNamespace(), Name: item.GetName(), ResourceVersion: "120"})
		synctest.Wait()
		time.Sleep(2 * timeout)
		close(release)
		require.Equal(t, delivery{"update:100->110", nil, timeout}, <-received)
		require.Equal(t, delivery{"delete:110", nil, timeout}, <-received)
		cancel()
		require.NoError(t, <-done)
	})
}

func TestBusRecoveryCancelsBlockedWorkerEnqueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var publish func(context.Context, resourcebus.Event)
		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, handler func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			publish = handler
			return &testBusSubscription{}, nil
		})
		lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
			return nil, "100", nil
		})
		informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{}, BusRecoveryOptions{
			ResyncInterval: time.Hour, MaxConcurrentWorkers: 2,
		})
		require.NoError(t, err)
		blocked := make(chan struct{})
		require.NoError(t, informer.AddEventHandler(&SimpleWatcher{AddFunc: func(ctx context.Context, _ resource.Object) error {
			close(blocked)
			<-ctx.Done()
			return nil
		}}))
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		require.NoError(t, informer.WaitForSync(ctx))
		publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Name: "item", ResourceVersion: "110"})
		<-blocked
		publish(ctx, resourcebus.Event{Verb: resourcebus.VerbModified, Name: "item", ResourceVersion: "120"})
		publish(ctx, resourcebus.Event{Verb: resourcebus.VerbDeleted, Name: "item", ResourceVersion: "130"})
		synctest.Wait()
		queued := 0
		for _, queue := range informer.deliveries {
			queued += len(queue)
		}
		require.Equal(t, 1, queued, "update is queued behind the blocked add")
		require.Empty(t, informer.events, "delete has left the notification queue and is blocked on the worker queue")
		cancel()
		require.NoError(t, <-done)
	})
}

type hydrationTestClient struct {
	resource.Client
	list listerFunc
	get  func(context.Context, resource.Identifier) (resource.Object, error)
}

func (c hydrationTestClient) Get(ctx context.Context, id resource.Identifier) (resource.Object, error) {
	return c.get(ctx, id)
}

func (c hydrationTestClient) ListInto(ctx context.Context, _ string, _ resource.ListOptions, into resource.ListObject) error {
	items, version, err := c.list(ctx)
	if err != nil {
		return err
	}
	into.SetItems(items)
	into.SetResourceVersion(version)
	return nil
}

func newHydrationTestInformer(t *testing.T, sub resourcebus.Subscriber, opts InformerOptions, client hydrationTestClient) *BusInformerWithRecovery {
	t.Helper()
	mechanism := NewBusRecovery(sub, resourcebus.Group{}, BusRecoveryDefaults{
		Detail: WatchDetailFullObject, ResyncInterval: time.Hour,
	})
	inf, err := mechanism.NewInformer(listerTestKind, keyListerClientGenerator{Client: client}, opts)
	require.NoError(t, err)
	return inf.(*BusInformerWithRecovery)
}

func TestHydrationRecognizesRecreatedObject(t *testing.T) {
	existing := listerObj("item")
	existing.SetGroupVersionKind(schema.GroupVersionKind{Group: listerTestKind.Group()})
	existing.SetUID("old")
	existing.SetResourceVersion("10")
	existing.Spec = map[string]any{"value": "old"}
	recreated := listerObj("item")
	recreated.SetGroupVersionKind(schema.GroupVersionKind{})
	recreated.SetUID("new")
	recreated.SetResourceVersion("13")
	recreated.Spec = map[string]any{"value": "new"}
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	b := newHydrationTestInformer(t, sub, InformerOptions{}, hydrationTestClient{
		list: func(context.Context) ([]resource.Object, string, error) {
			return []resource.Object{existing}, existing.GetResourceVersion(), nil
		},
		get: func(_ context.Context, id resource.Identifier) (resource.Object, error) {
			assert.Equal(t, existing.GetStaticMetadata().Identifier(), id)
			return recreated, nil
		},
	})
	require.Equal(t, WatchDetailFullObject, b.WatchOptions().Live.Detail)
	require.Equal(t, WatchDetailFullObject, b.WatchOptions().Resync.Detail)
	var kinds []string
	var objects []resource.Object
	require.NoError(t, b.AddEventHandler(&SimpleWatcher{
		AddFunc: func(_ context.Context, obj resource.Object) error {
			kinds = append(kinds, "add")
			objects = append(objects, obj)
			return nil
		},
		DeleteFunc: func(_ context.Context, obj resource.Object) error {
			kinds = append(kinds, "delete")
			objects = append(objects, obj)
			return nil
		},
	}))
	require.NoError(t, b.relist(t.Context(), busRelistScheduled))
	// A delayed update for the old object reads the already-recreated object.
	for _, event := range []resourcebus.Event{
		{Verb: resourcebus.VerbModified, ResourceVersion: "11"},
		{Verb: resourcebus.VerbDeleted, ResourceVersion: "12"},
		{Verb: resourcebus.VerbAdded, ResourceVersion: "13"},
	} {
		event.Name, event.Namespace = existing.GetName(), existing.GetNamespace()
		b.applyLive(t.Context(), event)
	}
	require.Equal(t, []string{"add", "delete", "add"}, kinds)
	for _, delivered := range objects {
		require.Equal(t, listerTestKind.GroupVersionKind(), delivered.GroupVersionKind())
	}
	require.Empty(t, existing.GroupVersionKind().Kind)
	require.Empty(t, recreated.GroupVersionKind())
	require.Equal(t, existing.GetSpec(), objects[0].GetSpec())
	require.Equal(t, existing.GetUID(), objects[1].GetUID())
	require.Equal(t, existing.GetSpec(), objects[1].GetSpec())
	require.Equal(t, recreated.GetUID(), objects[2].GetUID())
	require.Equal(t, recreated.GetSpec(), objects[2].GetSpec())
}

func TestHydrationTimeoutAllowsRecoveryToProceed(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured time.Duration
		deadline   time.Duration
	}{
		{name: "configured timeout", configured: time.Second, deadline: time.Second},
		{name: "default timeout", deadline: 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var publish func(context.Context, resourcebus.Event)
				sub := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, fn func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
					publish = fn
					return &testBusSubscription{}, nil
				})
				var lists atomic.Int64
				item := listerObj("stalled")
				item.SetResourceVersion("101")
				item.Spec = map[string]any{"value": "recovered"}
				errorsSeen := make(chan error, 1)
				informer := newHydrationTestInformer(t, sub, InformerOptions{
					EventTimeout: tc.configured,
					ErrorHandler: func(_ context.Context, err error) { errorsSeen <- err },
				}, hydrationTestClient{
					list: func(context.Context) ([]resource.Object, string, error) {
						if lists.Add(1) == 1 {
							return nil, "100", nil
						}
						return []resource.Object{item}, "101", nil
					},
					get: func(ctx context.Context, _ resource.Identifier) (resource.Object, error) {
						<-ctx.Done()
						return nil, ctx.Err()
					},
				})
				deliveries := make(chan resource.Object, 1)
				require.NoError(t, informer.AddEventHandler(&SimpleWatcher{AddFunc: func(ctx context.Context, obj resource.Object) error {
					if DeliveryFromContext(ctx) == DeliveryRelist {
						deliveries <- obj
					}
					return nil
				}}))
				done := make(chan error, 1)
				go func() { done <- informer.Run(ctx) }()
				require.NoError(t, informer.WaitForSync(ctx))
				publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: item.GetNamespace(), Name: item.GetName(), ResourceVersion: "101"})
				time.Sleep(tc.deadline - time.Millisecond)
				synctest.Wait()
				require.EqualValues(t, 1, lists.Load())
				require.Empty(t, errorsSeen)
				time.Sleep(time.Millisecond)
				synctest.Wait()
				require.Len(t, errorsSeen, 1)
				require.ErrorIs(t, <-errorsSeen, context.DeadlineExceeded)
				require.EqualValues(t, 2, lists.Load())
				require.Len(t, deliveries, 1)
				require.Equal(t, item.GetSpec(), (<-deliveries).GetSpec())
				cancel()
				require.NoError(t, <-done)
			})
		})
	}
}

func TestHydrationFailuresShareRecoveryCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var publish func(context.Context, resourcebus.Event)
		sub := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, fn func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			publish = fn
			return &testBusSubscription{}, nil
		})
		var lists, failures atomic.Int64
		informer := newHydrationTestInformer(t, sub, InformerOptions{
			ErrorHandler: func(context.Context, error) { failures.Add(1) },
		}, hydrationTestClient{
			list: func(context.Context) ([]resource.Object, string, error) {
				lists.Add(1)
				return nil, "100", nil
			},
			get: func(context.Context, resource.Identifier) (resource.Object, error) {
				return nil, errors.New("transient GET failure")
			},
		})
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		require.NoError(t, informer.WaitForSync(ctx))
		event := resourcebus.Event{Verb: resourcebus.VerbAdded, Name: "item", ResourceVersion: "101"}
		publish(ctx, event)
		synctest.Wait()
		require.EqualValues(t, 2, lists.Load())
		for range 3 {
			publish(ctx, event)
		}
		synctest.Wait()
		require.EqualValues(t, 4, failures.Load())
		require.EqualValues(t, 2, lists.Load())
		time.Sleep(overflowRelistInterval)
		synctest.Wait()
		require.EqualValues(t, 3, lists.Load())
		cancel()
		require.NoError(t, <-done)
	})
}

func TestBusRecoveryDeliveryDetail(t *testing.T) {
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
		return nil, "0", nil
	})

	t.Run("identity by default", func(t *testing.T) {
		b, err := NewBusInformerWithRecovery(listerTestKind, subscriber, lister, BusInformerOptions{}, BusRecoveryOptions{})
		require.NoError(t, err)
		require.Equal(t, WatchDetailIdentity, b.WatchOptions().Live.Detail)
		require.Equal(t, WatchDetailIdentity, b.WatchOptions().Resync.Detail)
	})
	t.Run("unsupported metadata", func(t *testing.T) {
		mechanism := NewBusRecovery(subscriber, resourcebus.Group{}, BusRecoveryDefaults{Detail: WatchDetailMetadata})
		_, err := mechanism.NewInformer(listerTestKind, nil, InformerOptions{})
		require.ErrorContains(t, err, "unsupported bus recovery detail")
	})
}

func TestHydrationChecksGetResponse(t *testing.T) {
	item := listerObj("item")
	item.SetResourceVersion("10")
	id := item.GetStaticMetadata().Identifier()
	object := func(name, namespace, version string) resource.Object {
		obj := listerObj(name)
		obj.SetNamespace(namespace)
		obj.SetResourceVersion(version)
		return obj
	}
	cases := []struct {
		name     string
		response resource.Object
		wantErr  string
	}{
		{name: "nil response", wantErr: "does not match the notification identity"},
		{name: "wrong name", response: object("other", id.Namespace, "11"), wantErr: "does not match the notification identity"},
		{name: "wrong namespace", response: object(id.Name, "other", "11"), wantErr: "does not match the notification identity"},
		{name: "invalid version", response: object(id.Name, id.Namespace, "invalid"), wantErr: "invalid resource version"},
		{name: "older version", response: item, wantErr: "predates announced version"},
		{name: "equal version", response: object(id.Name, id.Namespace, "11")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
				return &testBusSubscription{}, nil
			})
			var reported []error
			bus := newHydrationTestInformer(t, subscriber, InformerOptions{
				ErrorHandler: func(_ context.Context, err error) { reported = append(reported, err) },
			}, hydrationTestClient{
				list: func(context.Context) ([]resource.Object, string, error) {
					return []resource.Object{item}, "10", nil
				},
				get: func(context.Context, resource.Identifier) (resource.Object, error) {
					return tc.response, nil
				},
			})
			var delivered []resource.Object
			require.NoError(t, bus.AddEventHandler(&SimpleWatcher{
				AddFunc: func(_ context.Context, current resource.Object) error {
					delivered = append(delivered, current)
					return nil
				},
				UpdateFunc: func(_ context.Context, _, current resource.Object) error {
					delivered = append(delivered, current)
					return nil
				},
				DeleteFunc: func(_ context.Context, current resource.Object) error {
					delivered = append(delivered, current)
					return nil
				},
			}))
			require.NoError(t, bus.relist(t.Context(), busRelistScheduled))
			installed := bus.items[id]
			delivered = nil

			bus.applyLive(t.Context(), resourcebus.Event{
				Verb: resourcebus.VerbModified, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "11",
			})
			if tc.wantErr != "" {
				require.Len(t, reported, 1)
				require.ErrorContains(t, reported[0], tc.wantErr)
				require.Empty(t, delivered)
				require.Len(t, bus.items, 1)
				require.Same(t, installed, bus.items[id])
				require.Len(t, bus.overflows, 1)
				return
			}
			require.Empty(t, reported)
			require.Empty(t, bus.overflows)
			require.Len(t, delivered, 1)
			require.Equal(t, "11", delivered[0].GetResourceVersion())
			require.Equal(t, "11", bus.items[id].GetResourceVersion())
		})
	}
}

func TestBusRecoveryFiltersSnapshotToSubscriptionNamespace(t *testing.T) {
	first := listerObj("item")
	first.SetResourceVersion("10")
	second := first.Copy()
	second.SetNamespace("other")
	second.SetResourceVersion("11")
	firstID := first.GetStaticMetadata().Identifier()
	secondID := second.GetStaticMetadata().Identifier()
	subscriber := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	for _, tc := range []struct {
		name      string
		namespace string
		want      []resource.Identifier
	}{
		{name: "one namespace", namespace: firstID.Namespace, want: []resource.Identifier{firstID}},
		{name: "all namespaces", want: []resource.Identifier{firstID, secondID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			informer, err := NewBusInformerWithRecovery(listerTestKind, subscriber, listerFunc(func(context.Context) ([]resource.Object, string, error) {
				return []resource.Object{first, second}, "12", nil
			}), BusInformerOptions{Namespace: tc.namespace}, BusRecoveryOptions{})
			require.NoError(t, err)
			var delivered []resource.Identifier
			require.NoError(t, informer.AddEventHandler(&SimpleWatcher{AddFunc: func(_ context.Context, obj resource.Object) error {
				delivered = append(delivered, obj.GetStaticMetadata().Identifier())
				return nil
			}}))

			require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
			require.ElementsMatch(t, tc.want, delivered)
			require.Len(t, informer.items, len(tc.want))
			require.EqualValues(t, 12, informer.listVersion)
		})
	}
}

func TestBusRecoveryBuildsClusterWideList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		first := listerObj("item")
		first.SetResourceVersion("10")
		second := first.Copy()
		second.SetNamespace("other")
		second.SetResourceVersion("11")

		subscriber := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, namespace string, _ func(context.Context, resourcebus.Event), _ ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			assert.Equal(t, resource.NamespaceAll, namespace)
			return &testBusSubscription{}, nil
		})
		client := keyListerFallbackClient{list: func(_ context.Context, namespace string, _ resource.ListOptions, into resource.ListObject) error {
			assert.Equal(t, resource.NamespaceAll, namespace)
			into.SetItems([]resource.Object{first, second})
			into.SetResourceVersion("12")
			return nil
		}}
		mechanism := NewBusRecovery(subscriber, resourcebus.Group{}, BusRecoveryDefaults{Detail: WatchDetailFullObject})
		informer, err := mechanism.NewInformer(listerTestKind, keyListerClientGenerator{Client: client}, InformerOptions{
			ListWatchOptions:     ListWatchOptions{Namespace: resource.NamespaceAll},
			MaxConcurrentWorkers: 1,
		})
		require.NoError(t, err)
		delivered := make(chan resource.Identifier, 2)
		require.NoError(t, informer.AddEventHandler(&SimpleWatcher{AddFunc: func(_ context.Context, obj resource.Object) error {
			delivered <- obj.GetStaticMetadata().Identifier()
			return nil
		}}))

		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		syncCtx, cancelSync := context.WithTimeout(ctx, time.Second)
		defer cancelSync()
		require.NoError(t, informer.WaitForSync(syncCtx))
		require.Len(t, delivered, 2)
		require.ElementsMatch(t, []resource.Identifier{first.GetStaticMetadata().Identifier(), second.GetStaticMetadata().Identifier()},
			[]resource.Identifier{<-delivered, <-delivered})
		cancel()
		require.NoError(t, <-done)
	})
}

func TestBusRecoverySnapshotReportsInstalledIdentities(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		item := listerObj("item")
		item.SetResourceVersion("10")
		id := resource.Identifier{Namespace: item.GetNamespace(), Name: item.GetName()}
		var reconnect func()
		sub := busSubscribeFunc(func(_ context.Context, _ schema.GroupVersionResource, _ string, _ func(context.Context, resourcebus.Event), opts ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			reconnect = resourcebus.NewSubscribeConfig(opts...).OnReconnect
			return &testBusSubscription{}, nil
		})
		calls := 0
		lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
			calls++
			if calls == 1 {
				return []resource.Object{item}, "10", nil
			}
			return nil, "20", nil
		})
		informer, err := NewBusInformerWithRecovery(listerTestKind, sub, lister, BusInformerOptions{}, BusRecoveryOptions{ResyncInterval: time.Hour})
		require.NoError(t, err)
		require.Empty(t, informer.Snapshot())

		seen := make(chan []resource.Identifier, 2)
		require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
			AddFunc: func(context.Context, resource.Object) error {
				seen <- informer.Snapshot()
				return nil
			},
			DeleteFunc: func(context.Context, resource.Object) error {
				seen <- informer.Snapshot()
				return nil
			},
		}))
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		require.NoError(t, informer.WaitForSync(ctx))
		keys := <-seen
		require.Equal(t, []resource.Identifier{id}, keys)
		keys[0].Name = "changed by caller"
		require.Equal(t, []resource.Identifier{id}, informer.Snapshot())

		reconnect()
		require.Empty(t, <-seen)
		require.Empty(t, informer.Snapshot())
		cancel()
		require.NoError(t, <-done)
	})
}

// Versions only increase per object, so a write can get a version below a LIST's and still commit after it. Its
// notification is then the only record of the change: it is compared with what the informer has seen for that key,
// not with the LIST's version. Full-object recovery confirms the write with its GET.
func TestBusRecoveryHydratesWriteCommittedAfterTheList(t *testing.T) {
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	written := listerObj("a")
	written.SetResourceVersion("90")
	// Connection B's write is the one the LIST reflects.
	other := listerObj("b")
	other.SetResourceVersion("100")
	informer := newHydrationTestInformer(t, sub, InformerOptions{}, hydrationTestClient{
		list: func(context.Context) ([]resource.Object, string, error) {
			return []resource.Object{other}, "100", nil
		},
		get: func(_ context.Context, id resource.Identifier) (resource.Object, error) {
			assert.Equal(t, written.GetStaticMetadata().Identifier(), id)
			return written, nil
		},
	})
	var added, deleted []string
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
		AddFunc: func(_ context.Context, obj resource.Object) error {
			added = append(added, obj.GetName()+"@"+obj.GetResourceVersion())
			return nil
		},
		DeleteFunc: func(_ context.Context, obj resource.Object) error {
			deleted = append(deleted, obj.GetName())
			return nil
		},
	}))
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	require.Equal(t, []string{"b@100"}, added)

	id := written.GetStaticMetadata().Identifier()
	event := resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "90"}
	// The write is already queued, but the catch-up LIST still omits it.
	informer.events <- event
	require.NoError(t, informer.relist(t.Context(), busRelistCatchUp))
	informer.applyLive(t.Context(), <-informer.events)
	require.Equal(t, []string{"b@100", "a@90"}, added, "the LIST did not see this write")

	informer.applyLive(t.Context(), event)
	require.Equal(t, []string{"b@100", "a@90"}, added, "a repeated notification for the same key is deduplicated")
	require.NoError(t, informer.relist(t.Context(), busRelistCatchUp))
	require.Contains(t, informer.Snapshot(), id, "a stale LIST must not remove the object confirmed by GET")
	require.Empty(t, deleted)

	// The delete is also below the LIST's version, but the informer now holds a@90 to compare it with.
	informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbDeleted, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "95"})
	require.Equal(t, []string{"a"}, deleted)
	require.NotContains(t, informer.Snapshot(), id)
}

func TestBusRecoveryVerifiesMissingOrOlderRowsForHydratedObject(t *testing.T) {
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	obj := listerObj("a")
	obj.SetResourceVersion("90")
	id := obj.GetStaticMetadata().Identifier()
	var listed []resource.Object
	var getErr error
	var reported []error
	informer := newHydrationTestInformer(t, sub, InformerOptions{ErrorHandler: func(_ context.Context, err error) {
		reported = append(reported, err)
	}}, hydrationTestClient{
		list: func(context.Context) ([]resource.Object, string, error) { return listed, "100", nil },
		get: func(context.Context, resource.Identifier) (resource.Object, error) {
			return obj, getErr
		},
	})
	var deleted []string
	var updated []string
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
		UpdateFunc: func(_ context.Context, old, current resource.Object) error {
			updated = append(updated, old.GetResourceVersion()+"->"+current.GetResourceVersion())
			return nil
		},
		DeleteFunc: func(_ context.Context, obj resource.Object) error {
			deleted = append(deleted, obj.GetName())
			return nil
		},
	}))
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "90"})
	require.Contains(t, informer.Snapshot(), id)

	require.NoError(t, informer.relist(t.Context(), busRelistCatchUp))
	require.Empty(t, updated, "catch-up skips the unchanged object")
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	require.Equal(t, []string{"90->90"}, updated, "a scheduled sweep delivers the verified object for drift repair")

	older := obj.Copy()
	older.SetResourceVersion("80")
	listed = []resource.Object{older}
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	require.Equal(t, []string{"90->90", "90->90"}, updated, "an older LIST row also needs verification before drift repair")

	getErr = errors.New("temporarily unavailable")
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	require.Equal(t, []string{"90->90", "90->90"}, updated, "a failed GET does not deliver the old object")
	require.Contains(t, informer.Snapshot(), id)
	require.Empty(t, deleted)
	require.Len(t, informer.overflows, 1)
	require.Len(t, reported, 1)
	require.ErrorIs(t, reported[0], getErr)

	getErr = apierrors.NewNotFound(schema.GroupResource{Group: listerTestKind.Group(), Resource: listerTestKind.Plural()}, id.Name)
	require.NoError(t, informer.relist(t.Context(), busRelistOverflow))
	require.NotContains(t, informer.Snapshot(), id)
	require.Equal(t, []string{"a"}, deleted)
	require.Empty(t, informer.overflows)
	require.Len(t, reported, 1, "confirmed absence is not an error")
}

func TestBusRecoveryBoundsVerificationOfOmittedObjects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sub := &reconnectTestBus{}
		late := map[string]resource.Object{"a": listerObj("a"), "b": listerObj("b")}
		for _, obj := range late {
			obj.SetResourceVersion("90")
		}
		var listed []resource.Object
		var slow bool
		checks := make(chan resource.Identifier, len(late))
		const timeout = time.Second
		informer := newHydrationTestInformer(t, sub, InformerOptions{
			EventTimeout: timeout,
			ErrorHandler: func(context.Context, error) {},
		}, hydrationTestClient{
			list: func(context.Context) ([]resource.Object, string, error) { return listed, "100", nil },
			get: func(ctx context.Context, id resource.Identifier) (resource.Object, error) {
				if !slow {
					return late[id.Name], nil
				}
				checks <- id
				<-ctx.Done()
				return nil, ctx.Err()
			},
		})
		deliveries := newReconnectDeliveries(t, informer)
		require.NoError(t, informer.relist(ctx, busRelistScheduled))
		for _, name := range []string{"a", "b"} {
			informer.applyLive(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: listerTestNamespace, Name: name, ResourceVersion: "90"})
			deliveries.expect(t, reconnectDelivery{source: DeliveryLive, name: name, version: "90"})
		}

		other := listerObj("other")
		other.SetResourceVersion("100")
		listed, slow = []resource.Object{other}, true
		relistCtx := ContextWithDelivery(ctx, DeliveryRelist)
		done := make(chan error, 1)
		go func() { done <- informer.relist(relistCtx, busRelistScheduled) }()
		defer func() { cancel(); synctest.Wait() }()
		deliveries.expect(t, reconnectDelivery{source: DeliveryRelist, name: "other", version: "100"})
		require.Len(t, checks, 1)
		require.Empty(t, done, "the GET is still in flight")

		time.Sleep(timeout)
		synctest.Wait()
		require.Len(t, done, 1, "the whole verification pass has one timeout")
		require.NoError(t, <-done)
		require.Len(t, checks, 1, "the remaining key is deferred")
		require.Len(t, informer.overflows, 1, "a retry is requested")
		require.ElementsMatch(t, []resource.Identifier{
			late["a"].GetStaticMetadata().Identifier(), late["b"].GetStaticMetadata().Identifier(), other.GetStaticMetadata().Identifier(),
		}, informer.Snapshot())
		require.Empty(t, deliveries, "unverified keys produce no callbacks")

		// A live update for a arrives before the retry. It still needs its scheduled callback.
		slow = false
		older := late["a"]
		late["a"] = older.Copy()
		late["a"].SetResourceVersion("105")
		informer.applyLive(ctx, resourcebus.Event{Verb: resourcebus.VerbModified, Namespace: listerTestNamespace, Name: "a", ResourceVersion: "105"})
		deliveries.expect(t, reconnectDelivery{source: DeliveryLive, name: "a", previous: "90", version: "105"})

		// The retry still lists a at 90, so it confirms a via GET and b via LIST.
		listed = []resource.Object{other, older, late["b"]}
		require.NoError(t, informer.relist(relistCtx, busRelistOverflow))
		require.Len(t, deliveries, 2)
		require.ElementsMatch(t, []reconnectDelivery{
			{source: DeliveryRelist, name: "a", previous: "105", version: "105"},
			{source: DeliveryRelist, name: "b", previous: "90", version: "90"},
		}, []reconnectDelivery{<-deliveries, <-deliveries})

		require.NoError(t, informer.relist(relistCtx, busRelistCatchUp))
		require.Empty(t, deliveries, "the scheduled callbacks have already been delivered")
	})
}

// An identity cannot show whether an absent key's upsert at or below the LIST's version committed after the LIST or
// was deleted before it. The informer synthesizes nothing and lets a fresh LIST decide.
func TestBusRecoveryRelistsForUnverifiedIdentityBelowTheList(t *testing.T) {
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	other := listerObj("b")
	other.SetResourceVersion("100")
	written := listerObj("a")
	written.SetResourceVersion("90")
	for _, tc := range []struct {
		name     string
		notified string
		deleted  string
		followUp resource.Object
		want     []string
	}{
		{name: "created at 80 and deleted at 90 before the LIST", notified: "80", want: []string{"b@100"}},
		{name: "written at 90 and committed after the LIST", notified: "90", followUp: written, want: []string{"b@100", "a@90"}},
		{name: "deleted while recovery is pending", notified: "90", deleted: "95", followUp: written, want: []string{"b@100"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []resource.Object{other}
			informer, err := NewBusInformerWithRecovery(listerTestKind, sub, listerFunc(func(context.Context) ([]resource.Object, string, error) {
				return items, "100", nil
			}), BusInformerOptions{}, BusRecoveryOptions{})
			require.NoError(t, err)
			var added []string
			require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
				AddFunc: func(_ context.Context, obj resource.Object) error {
					added = append(added, obj.GetName()+"@"+obj.GetResourceVersion())
					return nil
				},
				DeleteFunc: func(_ context.Context, obj resource.Object) error {
					t.Errorf("unexpected Delete for %s", obj.GetName())
					return nil
				},
			}))
			require.NoError(t, informer.relist(t.Context(), busRelistScheduled))

			id := resource.Identifier{Namespace: listerTestNamespace, Name: "a"}
			informer.events <- resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: id.Namespace, Name: id.Name, ResourceVersion: tc.notified}
			require.NoError(t, informer.relist(t.Context(), busRelistCatchUp))
			informer.applyLive(t.Context(), <-informer.events)
			require.Equal(t, []string{"b@100"}, added, "nothing is synthesized for an unverified key")
			require.NotContains(t, informer.Snapshot(), id)
			require.Len(t, informer.overflows, 1, "a fresh LIST is requested")

			if tc.deleted != "" {
				informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbDeleted, Namespace: id.Namespace, Name: id.Name, ResourceVersion: tc.deleted})
			}
			if tc.followUp != nil {
				items = []resource.Object{other, tc.followUp}
			}
			require.NoError(t, informer.relist(t.Context(), busRelistOverflow))
			require.Equal(t, tc.want, added)
		})
	}
}

// A full-object GET that finds no object confirms that an absent key's upsert at or below the LIST's version is stale.
// That needs no recovery. Other GET failures, and a 404 for a change newer than the LIST, still request one.
func TestHydrationTreatsConfirmedAbsenceAsStale(t *testing.T) {
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	notFound := apierrors.NewNotFound(schema.GroupResource{Group: listerTestKind.Group(), Resource: listerTestKind.Plural()}, "a")
	for _, tc := range []struct {
		name         string
		version      string
		getErr       error
		wantRecovery bool
	}{
		{name: "404 at or below the LIST", version: "80", getErr: notFound},
		{name: "404 above the LIST", version: "120", getErr: notFound, wantRecovery: true},
		{name: "other failure at or below the LIST", version: "80", getErr: errors.New("unavailable"), wantRecovery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reported []error
			informer := newHydrationTestInformer(t, sub, InformerOptions{ErrorHandler: func(_ context.Context, err error) {
				reported = append(reported, err)
			}}, hydrationTestClient{
				list: func(context.Context) ([]resource.Object, string, error) { return nil, "100", nil },
				get: func(context.Context, resource.Identifier) (resource.Object, error) {
					return nil, tc.getErr
				},
			})
			require.NoError(t, informer.AddEventHandler(&SimpleWatcher{AddFunc: func(context.Context, resource.Object) error {
				t.Error("nothing should be delivered for an object the GET did not return")
				return nil
			}}))
			require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
			informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: listerTestNamespace, Name: "a", ResourceVersion: tc.version})
			if tc.wantRecovery {
				require.Len(t, reported, 1)
				require.Len(t, informer.overflows, 1)
				return
			}
			require.Empty(t, reported)
			require.Empty(t, informer.overflows)
		})
	}
}

// A delete can also commit after a LIST with a lower version than the LIST's. When the LIST included the object, the
// delete is compared with that object's version.
func TestBusRecoveryDeliversDeleteCommittedAfterTheList(t *testing.T) {
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	listed := listerObj("a")
	listed.SetResourceVersion("80")
	other := listerObj("b")
	other.SetResourceVersion("100")
	recreated := listerObj("a")
	recreated.SetResourceVersion("95")
	var items []resource.Object
	list := func(context.Context) ([]resource.Object, string, error) {
		return items, "100", nil
	}
	for _, mode := range []struct {
		name     string
		identity bool
		build    func(t *testing.T) *BusInformerWithRecovery
	}{
		{name: "identity", identity: true, build: func(t *testing.T) *BusInformerWithRecovery {
			informer, err := NewBusInformerWithRecovery(listerTestKind, sub, listerFunc(list), BusInformerOptions{}, BusRecoveryOptions{})
			require.NoError(t, err)
			return informer
		}},
		{name: "full object", build: func(t *testing.T) *BusInformerWithRecovery {
			return newHydrationTestInformer(t, sub, InformerOptions{}, hydrationTestClient{
				list: list,
				get:  func(context.Context, resource.Identifier) (resource.Object, error) { return recreated, nil },
			})
		}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			items = []resource.Object{listed, other}
			informer := mode.build(t)
			var added, deleted []string
			require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
				AddFunc: func(_ context.Context, obj resource.Object) error {
					added = append(added, obj.GetName())
					return nil
				},
				DeleteFunc: func(_ context.Context, obj resource.Object) error {
					deleted = append(deleted, obj.GetName())
					return nil
				},
			}))
			require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
			id := listed.GetStaticMetadata().Identifier()
			event := resourcebus.Event{Verb: resourcebus.VerbDeleted, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "90"}
			informer.applyLive(t.Context(), event)
			require.Equal(t, []string{"a"}, deleted, "the LIST saw a@80, so a delete at 90 is newer")
			require.NotContains(t, informer.Snapshot(), id)

			informer.applyLive(t.Context(), event)
			require.Equal(t, []string{"a"}, deleted, "a repeated delete for the same key is deduplicated")

			for range 2 {
				require.NoError(t, informer.relist(t.Context(), busRelistCatchUp))
				require.NotContains(t, informer.Snapshot(), id, "a stale LIST must not restore the deleted object")
			}
			require.ElementsMatch(t, []string{"a", "b"}, added, "a stale LIST must not deliver another Add for a")

			// Queue the recreate before another LIST that still contains a@80.
			informer.events <- resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "95"}
			require.NoError(t, informer.relist(t.Context(), busRelistCatchUp))
			informer.applyLive(t.Context(), <-informer.events)
			if mode.identity {
				require.Len(t, informer.overflows, 1, "the suppressed LIST row cannot settle the recreate")
				items = []resource.Object{recreated, other}
				require.NoError(t, informer.relist(t.Context(), busRelistOverflow))
			}
			require.ElementsMatch(t, []string{"a", "b", "a"}, added, "the recreate reaches handlers")
			require.Equal(t, "95", informer.items[id].GetResourceVersion())
		})
	}
}

// A change to an object the LIST included is compared with that object's version, not the LIST's: a@80 listed at 100
// and modified at 90 is an update, with no recovery needed.
func TestBusRecoveryUpdatesListedObjectBelowTheListVersion(t *testing.T) {
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	listed := listerObj("a")
	listed.SetResourceVersion("80")
	modified := listed.Copy()
	modified.SetResourceVersion("90")
	list := func(context.Context) ([]resource.Object, string, error) {
		return []resource.Object{listed}, "100", nil
	}
	for _, mode := range []struct {
		name  string
		build func(t *testing.T) *BusInformerWithRecovery
	}{
		{name: "identity", build: func(t *testing.T) *BusInformerWithRecovery {
			informer, err := NewBusInformerWithRecovery(listerTestKind, sub, listerFunc(list), BusInformerOptions{}, BusRecoveryOptions{})
			require.NoError(t, err)
			return informer
		}},
		{name: "full object", build: func(t *testing.T) *BusInformerWithRecovery {
			return newHydrationTestInformer(t, sub, InformerOptions{}, hydrationTestClient{
				list: list,
				get:  func(context.Context, resource.Identifier) (resource.Object, error) { return modified, nil },
			})
		}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			informer := mode.build(t)
			var updates []string
			require.NoError(t, informer.AddEventHandler(&SimpleWatcher{UpdateFunc: func(_ context.Context, old, current resource.Object) error {
				updates = append(updates, old.GetResourceVersion()+"->"+current.GetResourceVersion())
				return nil
			}}))
			require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
			id := listed.GetStaticMetadata().Identifier()
			informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbModified, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "90"})
			require.Equal(t, []string{"80->90"}, updates)
			require.Equal(t, "90", informer.items[id].GetResourceVersion())
			require.Empty(t, informer.overflows, "no recovery is needed")
		})
	}
}

// A listed object can be modified and then deleted before the informer reads the modification. The GET's NotFound is
// that race, not a failure: nothing is reported, and recovery is still requested to remove the held object.
func TestHydrationNotFoundForHeldObjectRequestsQuietRecovery(t *testing.T) {
	sub := busSubscribeFunc(func(context.Context, schema.GroupVersionResource, string, func(context.Context, resourcebus.Event), ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
		return &testBusSubscription{}, nil
	})
	listed := listerObj("a")
	listed.SetResourceVersion("80")
	var reported []error
	informer := newHydrationTestInformer(t, sub, InformerOptions{ErrorHandler: func(_ context.Context, err error) {
		reported = append(reported, err)
	}}, hydrationTestClient{
		list: func(context.Context) ([]resource.Object, string, error) { return []resource.Object{listed}, "100", nil },
		get: func(context.Context, resource.Identifier) (resource.Object, error) {
			return nil, apierrors.NewNotFound(schema.GroupResource{Group: listerTestKind.Group(), Resource: listerTestKind.Plural()}, "a")
		},
	})
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{UpdateFunc: func(context.Context, resource.Object, resource.Object) error {
		t.Error("nothing should be delivered for an object the GET did not return")
		return nil
	}}))
	require.NoError(t, informer.relist(t.Context(), busRelistScheduled))
	id := listed.GetStaticMetadata().Identifier()
	informer.applyLive(t.Context(), resourcebus.Event{Verb: resourcebus.VerbModified, Namespace: id.Namespace, Name: id.Name, ResourceVersion: "90"})
	require.Empty(t, reported)
	require.Len(t, informer.overflows, 1)
}

func TestBusRecoveryRelistsForNotificationQueuedDuringList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		bus := &reconnectTestBus{}
		captured := make(chan struct{})
		finish := make(chan struct{})
		late := listerObj("late")
		late.SetResourceVersion("90")
		var lists atomic.Int64
		informer, err := NewBusInformerWithRecovery(listerTestKind, bus, listerFunc(func(ctx context.Context) ([]resource.Object, string, error) {
			switch lists.Add(1) {
			case 1:
				return nil, "100", nil
			case 2:
				// This snapshot omits the key. Hold the response open while the write commits.
				close(captured)
				select {
				case <-finish:
				case <-ctx.Done():
					return nil, "", ctx.Err()
				}
				return nil, "100", nil
			default:
				return []resource.Object{late}, "100", nil
			}
		}), BusInformerOptions{}, BusRecoveryOptions{ResyncInterval: time.Hour})
		require.NoError(t, err)
		deliveries := newReconnectDeliveries(t, informer)
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		defer func() { cancel(); assert.NoError(t, <-done) }()
		require.NoError(t, informer.WaitForSync(ctx))

		bus.config.OnReconnect()
		<-captured
		bus.publish(ctx, resourcebus.Event{Verb: resourcebus.VerbAdded, Namespace: late.GetNamespace(), Name: late.GetName(), ResourceVersion: "90"})
		close(finish)

		deliveries.expect(t, reconnectDelivery{source: DeliveryRelist, name: "late", version: "90"})
		require.EqualValues(t, 3, lists.Load(), "the notification needs a follow-up LIST")
	})
}
