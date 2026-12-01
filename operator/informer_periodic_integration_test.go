package operator

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/grafana/grafana-app-sdk/resource"
)

func TestPeriodicListSelectionAndDelivery(t *testing.T) {
	for _, detail := range []WatchDetail{WatchDetailFullObject, WatchDetailIdentity} {
		t.Run(string(detail), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				testPeriodicListDelivery(t, detail)
			})
		})
	}
}

func testPeriodicListDelivery(t *testing.T, detail WatchDetail) {
	t.Helper()
	const (
		interval = time.Minute
		retry    = 20 * time.Second
		pageSize = 1
		pageTwo  = "page-2"
	)
	query := ListWatchOptions{Namespace: listerTestNamespace, LabelFilters: []string{"app=test"}}
	created := metav1.NewTime(time.Unix(123, 0))
	pageErr := errors.New("second keys page failed")
	type addition struct {
		name, version string
		created       metav1.Time
		initial       bool
	}
	type fullPage string
	var mu sync.Mutex
	var observed []any
	record := func(event any) {
		mu.Lock()
		defer mu.Unlock()
		observed = append(observed, event)
	}
	take := func() []any {
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		events := observed
		observed = nil
		return events
	}

	client := keyListerFallbackClient{list: func(_ context.Context, namespace string, opts resource.ListOptions, into resource.ListObject) error {
		assert.Equal(t, query.Namespace, namespace)
		assert.Equal(t, query.LabelFilters, opts.LabelFilters)
		assert.Equal(t, pageSize, opts.Limit)
		record(fullPage(opts.Continue))
		var obj *resource.UntypedObject
		switch opts.Continue {
		case "":
			into.SetContinue(pageTwo)
			obj = listerObj("full-first")
			obj.SetResourceVersion("11")
		case pageTwo:
			obj = listerObj("full-second")
			obj.SetResourceVersion("12")
		default:
			return fmt.Errorf("unexpected continue token %q", opts.Continue)
		}
		obj.SetCreationTimestamp(created)
		obj.Spec = map[string]any{"body": "from LIST"}
		into.SetItems([]resource.Object{obj})
		return nil
	}}
	factory := func(kind resource.Kind, opts ClientListerOptions) (ResourceKeyLister, error) {
		require.Equal(t, listerTestKind, kind)
		require.Equal(t, ClientListerOptions{ListWatchOptions: query, PageSize: pageSize}, opts)
		var pass int
		return keyListFunc(func(context.Context) (string, iter.Seq2[ResourceKey, error]) {
			pass++
			record("keys LIST")
			return "20", func(yield func(ResourceKey, error) bool) {
				if pass == 4 {
					yield(ResourceKey{}, fmt.Errorf("keys route: %w", ErrProjectionUnsupported))
					return
				}
				if !yield(ResourceKey{Namespace: query.Namespace, Name: "key-first", ResourceVersion: "15"}, nil) {
					return
				}
				if pass == 3 {
					yield(ResourceKey{}, pageErr)
					return
				}
				yield(ResourceKey{Namespace: query.Namespace, Name: "key-second", ResourceVersion: "16"}, nil)
			}
		}), nil
	}
	defaults := PeriodicListOptions{RetryInterval: retry}
	informer, err := BuildInformer(InformerRequest{
		Kind:    listerTestKind,
		Clients: keyListerClientGenerator{Client: client},
		Supplier: NewSelectingInformerSupplier(nil,
			NewPeriodicKeysList(factory, defaults), NewPeriodicList(defaults)),
		Options: InformerOptions{
			ListWatchOptions: query,
			WatchNeeds: WatchOptions{Resync: &WatchResyncOptions{
				Detail: detail, Interval: interval, ListPageSize: pageSize,
			}},
			ErrorHandler: func(_ context.Context, err error) {
				assert.ErrorIs(t, err, pageErr)
				record("LIST error")
			},
		},
	})
	require.NoError(t, err)

	source := NewDeltaSource(informer)
	registration, err := source.AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(raw any, initial bool) {
			obj, ok := raw.(*resource.UntypedObject)
			if !assert.True(t, ok, "expected the kind's object, got %T", raw) {
				return
			}
			assert.Equal(t, query.Namespace, obj.GetNamespace())
			if detail == WatchDetailFullObject {
				assert.Equal(t, map[string]any{"body": "from LIST"}, obj.Spec)
			} else {
				assert.Empty(t, obj.Spec)
			}
			record(addition{obj.GetName(), obj.GetResourceVersion(), obj.GetCreationTimestamp(), initial})
		},
		UpdateFunc: func(_, _ any) { t.Error("unexpected update during periodic LIST") },
		DeleteFunc: func(_ any) { t.Error("unexpected delete during periodic LIST") },
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.RunWithContext(ctx) }()
	defer func() {
		cancel()
		assert.NoError(t, <-done)
	}()

	fullSweep := func(initial bool) []any {
		return []any{
			fullPage(""), fullPage(pageTwo),
			addition{name: "full-first", version: "11", created: created, initial: initial},
			addition{name: "full-second", version: "12", created: created, initial: initial},
		}
	}
	selectedSweep := func(initial bool) []any {
		if detail == WatchDetailFullObject {
			return fullSweep(initial)
		}
		return []any{
			"keys LIST",
			addition{name: "key-first", version: "15", initial: initial},
			addition{name: "key-second", version: "16", initial: initial},
		}
	}

	require.Equal(t, selectedSweep(true), take())
	require.True(t, registration.HasSynced())
	// Each delay is jittered by up to 10 percent.
	time.Sleep(interval + interval/10)
	require.Equal(t, selectedSweep(false), take())
	if detail == WatchDetailFullObject {
		return
	}

	// Across two intervals, the jitter allowance can put the clock up to 12 seconds
	// past the failed sweep. The retry delay leaves time to inspect it separately.
	time.Sleep(interval + interval/10)
	require.Equal(t, []any{"keys LIST", "LIST error"}, take(), "a failed page must report an error without deliveries or fallback")

	time.Sleep(retry + retry/10)
	require.Equal(t, append([]any{"keys LIST"}, fullSweep(false)...), take(), "unsupported projection uses the paginated fallback")
}
