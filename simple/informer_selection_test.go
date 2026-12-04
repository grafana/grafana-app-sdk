package simple

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-app-sdk/operator"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

func TestAppReportsInformerSelection(t *testing.T) {
	// This test builds each informer. It never starts a subscription.
	bus := struct{ resourcebus.Subscriber }{}
	notifications := operator.NewBusNotifications(bus, resourcebus.Group{})
	recovery := operator.NewBusRecovery(bus, resourcebus.Group{}, operator.BusRecoveryDefaults{
		AllowDegradedStart: true,
	})
	periodic := operator.NewPeriodicList(operator.PeriodicListOptions{})
	identity := operator.WatchOptions{Live: &operator.WatchLiveOptions{Detail: operator.WatchDetailIdentity}}
	tests := []struct {
		name      string
		supplier  operator.InformerSupplier
		needs     operator.WatchOptions
		mechanism string
		fallback  bool
		wantError string
	}{
		{
			name:      "default watch",
			mechanism: "watch",
		},
		{
			name:      "periodic LIST",
			supplier:  operator.NewSelectingInformerSupplier(DefaultInformerSupplier, periodic),
			needs:     operator.WatchOptions{Resync: &operator.WatchResyncOptions{}},
			mechanism: "periodic_list",
		},
		{
			name:      "bus notifications",
			supplier:  operator.NewSelectingInformerSupplier(DefaultInformerSupplier, notifications),
			needs:     identity,
			mechanism: "bus_notifications",
		},
		{
			name:     "bus with LIST recovery",
			supplier: operator.NewSelectingInformerSupplier(DefaultInformerSupplier, notifications, recovery),
			needs: operator.WatchOptions{
				Live:   &operator.WatchLiveOptions{Detail: operator.WatchDetailIdentity},
				Resync: &operator.WatchResyncOptions{Detail: operator.WatchDetailIdentity},
			},
			mechanism: "bus_recovery",
		},
		{
			name: "disabled bus uses the watch fallback",
			supplier: operator.NewSelectingInformerSupplier(DefaultInformerSupplier,
				operator.NewBusNotifications(nil, resourcebus.Group{})),
			needs:     identity,
			mechanism: "watch",
			fallback:  true,
		},
		{
			name:      "need for a full object uses the watch fallback",
			supplier:  operator.NewSelectingInformerSupplier(OptimizedInformerSupplier, notifications),
			mechanism: "watch",
			fallback:  true,
		},
		{
			name:      "rejected fallback is not reported",
			supplier:  operator.NewSelectingInformerSupplier(DefaultInformerSupplier),
			needs:     operator.WatchOptions{Resync: &operator.WatchResyncOptions{}},
			wantError: "so that a mechanism has a cadence to resync at",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var selections []operator.InformerSelection
			kind := testKind()
			_, err := NewApp(AppConfig{
				InformerConfig: AppInformerConfig{
					InformerSupplier: tt.supplier,
					InformerOptions: operator.InformerOptions{
						OnInformerSelected: func(selection operator.InformerSelection) {
							selections = append(selections, selection)
						},
					},
				},
				ManagedKinds: []AppManagedKind{{
					Kind:       kind,
					Reconciler: &Reconciler{},
					ReconcileOptions: BasicReconcileOptions{
						UsePlain:   true,
						WatchNeeds: tt.needs,
					},
				}},
			})
			if tt.wantError != "" {
				require.ErrorContains(t, err, tt.wantError)
				require.Empty(t, selections)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []operator.InformerSelection{{
				Kind: kind.GroupVersionKind(), Mechanism: tt.mechanism, Fallback: tt.fallback,
			}}, selections)
		})
	}
}
