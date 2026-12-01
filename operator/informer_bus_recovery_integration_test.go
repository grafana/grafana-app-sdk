package operator

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

func TestBusRecoverySelectionAndReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pageTwo = "page-2"
		group := resourcebus.Group{Name: "workers", Delivery: resourcebus.GroupDeliveryRoundRobin}
		type busCallbacks struct {
			publish   func(context.Context, resourcebus.Event)
			reconnect func()
		}
		subscribed := make(chan busCallbacks, 1)
		subscription := &testBusSubscription{}
		bus := busSubscribeFunc(func(ctx context.Context, gvr schema.GroupVersionResource, namespace string, publish func(context.Context, resourcebus.Event), opts ...resourcebus.SubscribeOption) (resourcebus.Subscription, error) {
			assert.Equal(t, listerTestKind.GroupVersionResource(), gvr)
			assert.Equal(t, listerTestNamespace, namespace)
			config := resourcebus.NewSubscribeConfig(opts...)
			assert.Equal(t, group, config.Group)
			select {
			case subscribed <- busCallbacks{publish: publish, reconnect: config.OnReconnect}:
				return subscription, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})

		var gap atomic.Bool
		var listRequests atomic.Int64
		client := keyListerFallbackClient{list: func(_ context.Context, namespace string, opts resource.ListOptions, into resource.ListObject) error {
			listRequests.Add(1)
			assert.Equal(t, listerTestNamespace, namespace)
			assert.Equal(t, 1, opts.Limit)
			if opts.Continue == "" {
				item := listerObj("existing")
				item.SetResourceVersion("10")
				into.SetItems([]resource.Object{item})
				into.SetResourceVersion("100")
				if gap.Load() {
					into.SetContinue(pageTwo)
					into.SetResourceVersion("200")
				}
				return nil
			}
			if opts.Continue != pageTwo || !gap.Load() {
				return fmt.Errorf("unexpected continue token %q", opts.Continue)
			}
			item := listerObj("missed")
			item.SetResourceVersion("150")
			into.SetItems([]resource.Object{item})
			into.SetResourceVersion("200")
			return nil
		}}
		informer, err := BuildInformer(InformerRequest{
			Kind:    listerTestKind,
			Clients: keyListerClientGenerator{Client: client},
			Supplier: NewSelectingInformerSupplier(nil,
				NewPeriodicList(PeriodicListOptions{}), NewBusNotifications(bus, group), NewBusRecovery(bus, group, BusRecoveryDefaults{})),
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

		type delivery struct {
			source               Delivery
			name, previous, next string
		}
		delivered := make(chan delivery, 4)
		record := func(ctx context.Context, obj resource.Object, previous string) error {
			select {
			case delivered <- delivery{DeliveryFromContext(ctx), obj.GetName(), previous, obj.GetResourceVersion()}:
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
		expectDelivery := func(want delivery) {
			t.Helper()
			synctest.Wait()
			require.Len(t, delivered, 1)
			require.Equal(t, want, <-delivered)
		}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- informer.Run(ctx) }()
		defer func() {
			cancel()
			assert.NoError(t, <-done)
			assert.True(t, subscription.closed)
		}()
		expectDelivery(delivery{source: DeliveryRelist, name: "existing", next: "10"})
		require.Len(t, subscribed, 1)
		callbacks := <-subscribed
		require.NotNil(t, callbacks.reconnect)
		syncCtx, stopWaiting := context.WithTimeout(ctx, time.Second)
		defer stopWaiting()
		require.NoError(t, informer.WaitForSync(syncCtx))
		require.EqualValues(t, 1, listRequests.Load())

		// Storage gains an item during the gap without a matching notification.
		gap.Store(true)
		callbacks.reconnect()
		expectDelivery(delivery{source: DeliveryRelist, name: "missed", next: "150"})
		require.EqualValues(t, 3, listRequests.Load(), "reconnect read both pages without replaying the unchanged item")

		// The delayed delete is newer than the item but older than the recovered snapshot.
		callbacks.publish(ctx, resourcebus.Event{Namespace: listerTestNamespace, Name: "missed", Verb: resourcebus.VerbDeleted, ResourceVersion: "175"})
		callbacks.publish(ctx, resourcebus.Event{Namespace: listerTestNamespace, Name: "missed", Verb: resourcebus.VerbModified, ResourceVersion: "210"})
		expectDelivery(delivery{source: DeliveryLive, name: "missed", previous: "150", next: "210"})
		require.EqualValues(t, 3, listRequests.Load(), "live delivery did not need another LIST")
	})
}
