package operator

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"github.com/grafana/grafana-app-sdk/k8s"
	"github.com/grafana/grafana-app-sdk/resource"
)

const listerTestNamespace = "default"

var listerTestKind = resource.Kind{
	Schema: resource.NewSimpleSchema("example.grafana.app", "v1", &resource.UntypedObject{}, &resource.UntypedList{},
		resource.WithKind("Widget"), resource.WithPlural("widgets")),
}

func listerObj(name string) *resource.UntypedObject {
	return &resource.UntypedObject{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: listerTestNamespace}}
}

func listerNames(objs []resource.Object) []string {
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o.GetName()
	}
	return out
}

// listerFunc adapts a function to ResourceLister.
type listerFunc func(ctx context.Context) ([]resource.Object, string, error)

func (f listerFunc) List(ctx context.Context) ([]resource.Object, string, error) { return f(ctx) }

func staticLister(objs ...resource.Object) ResourceLister {
	return listerFunc(func(context.Context) ([]resource.Object, string, error) { return objs, "", nil })
}

// addRecordingWatcher captures every add a PeriodicInformer dispatches.
type addRecordingWatcher struct {
	mu     sync.Mutex
	adds   []resource.Object
	addErr error
}

func (w *addRecordingWatcher) Add(_ context.Context, obj resource.Object) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.adds = append(w.adds, obj)
	return w.addErr
}

func (w *addRecordingWatcher) Update(context.Context, resource.Object, resource.Object) error {
	return nil
}

func (w *addRecordingWatcher) Delete(context.Context, resource.Object) error { return nil }

// added returns the objects as delivered, for a test which reads more than their names. The slice must be read
// under the lock: passing w.adds as an argument would read the slice header before the callee could acquire it,
// racing a concurrent append.
func (w *addRecordingWatcher) added() []resource.Object {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]resource.Object(nil), w.adds...)
}

func (w *addRecordingWatcher) addedNames() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return listerNames(w.adds)
}

var _ ResourceWatcher = (*addRecordingWatcher)(nil)

func TestNewPeriodicInformer_Validation(t *testing.T) {
	_, err := NewPeriodicInformer(resource.Kind{}, staticLister(), PeriodicInformerOptions{})
	assert.Error(t, err, "an empty kind is rejected")

	_, err = NewPeriodicInformer(listerTestKind, nil, PeriodicInformerOptions{})
	assert.Error(t, err, "a nil lister is rejected")

	inf, err := NewPeriodicInformer(listerTestKind, staticLister(), PeriodicInformerOptions{})
	require.NoError(t, err)
	assert.Error(t, inf.AddEventHandler(nil))
	assert.Equal(t, listerTestKind.Schema, inf.Schema())
}

// A resync carrying whole objects to every instance, and no live channel, so only a kind which needs no live
// delivery can be served by one.
func TestPeriodicInformer_ProvidesAResyncAndNothingLive(t *testing.T) {
	inf, err := NewPeriodicInformer(listerTestKind, staticLister(), PeriodicInformerOptions{})
	require.NoError(t, err)

	provided, stated := InformerWatchOptions(inf)
	require.True(t, stated)
	assert.Equal(t, WatchOptions{
		Resync: &WatchResyncOptions{Detail: WatchDetailFullObject, Distribution: WatchDistributionAll},
	}, provided)

	assert.False(t, WatchOptions{}.SatisfiedBy(provided), "a kind which declares nothing needs the live channel")
	assert.True(t, WatchOptions{Resync: &WatchResyncOptions{}}.SatisfiedBy(provided))
	assert.True(t, WatchOptions{
		Resync: &WatchResyncOptions{Detail: WatchDetailIdentity, Distribution: WatchDistributionAll},
	}.SatisfiedBy(provided), "a kind needing less detail of the resync is served too")
	assert.True(t, WatchOptions{
		Resync: &WatchResyncOptions{Interval: time.Hour, ListPageSize: 5000},
	}.SatisfiedBy(provided), "the cadence and page size are requests, not part of the comparison")
	assert.True(t, WatchOptions{
		Resync: &WatchResyncOptions{Distribution: WatchDistributionShared},
	}.SatisfiedBy(provided), "a kind which permits the resync to be divided is served by one which divides nothing")
	assert.False(t, WatchOptions{
		Resync: &WatchResyncOptions{Distribution: WatchDistributionSharded},
	}.SatisfiedBy(provided), "every instance lists the whole kind, so the affinity sharding gives is not available")
	assert.False(t, WatchOptions{
		Live:   &WatchLiveOptions{},
		Resync: &WatchResyncOptions{},
	}.SatisfiedBy(provided), "a kind which also acts on changes needs a mechanism with a live channel")
}

// Every pass delivers every listed object as an add, unchanged objects included: re-delivery is what re-triggers
// cadence-driven work.
func TestPeriodicInformer_ResyncsOnCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		watcher := &addRecordingWatcher{}
		var calls atomic.Int64
		lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
			calls.Add(1)
			return []resource.Object{listerObj("a")}, "", nil
		})
		inf, err := NewPeriodicInformer(listerTestKind, lister, PeriodicInformerOptions{ResyncInterval: time.Minute})
		require.NoError(t, err)
		require.NoError(t, inf.AddEventHandler(watcher))

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = inf.Run(ctx) }()
		defer func() { cancel(); <-done; synctest.Wait() }()

		synctest.Wait()
		require.True(t, inf.HasSynced())
		require.NoError(t, inf.HealthCheck(ctx))
		assert.Equal(t, []string{"a"}, watcher.addedNames())

		// The jitter spreads each interval by up to 10%, so sleeping past the longest possible one guarantees
		// exactly one more pass.
		time.Sleep(time.Minute + 7*time.Second)
		synctest.Wait()
		assert.Equal(t, []string{"a", "a"}, watcher.addedNames())
		assert.Equal(t, int64(2), calls.Load())
	})
}

// A failing initial list is retried, and the informer does not report synced until one succeeds.
func TestPeriodicInformer_RetriesInitialList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		watcher := &addRecordingWatcher{}
		var calls atomic.Int64
		lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
			if calls.Add(1) < 3 {
				return nil, "", errors.New("api unavailable")
			}
			return []resource.Object{listerObj("a")}, "", nil
		})
		inf, err := NewPeriodicInformer(listerTestKind, lister, PeriodicInformerOptions{
			ResyncInterval: time.Hour,
			ErrorHandler:   func(context.Context, error) {},
		})
		require.NoError(t, err)
		require.NoError(t, inf.AddEventHandler(watcher))

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = inf.Run(ctx) }()
		defer func() { cancel(); <-done; synctest.Wait() }()

		synctest.Wait()
		require.False(t, inf.HasSynced(), "must not sync while the initial list fails")
		require.Error(t, inf.HealthCheck(ctx))

		for range 5 {
			if inf.HasSynced() {
				break
			}
			time.Sleep(DefaultPeriodicRetryInterval)
			synctest.Wait()
		}
		require.True(t, inf.HasSynced())
		assert.Equal(t, []string{"a"}, watcher.addedNames())
	})
}

// A failed pass must not cost the kind a whole interval: it retries on the short one, and returns to the cadence
// once a pass succeeds.
func TestPeriodicInformer_RetriesAFailedPassOnTheShortInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int64
		lister := listerFunc(func(context.Context) ([]resource.Object, string, error) {
			// The initial pass succeeds; the next two fail.
			if n := calls.Add(1); n > 1 && n < 4 {
				return nil, "", errors.New("api unavailable")
			}
			return nil, "", nil
		})
		inf, err := NewPeriodicInformer(listerTestKind, lister, PeriodicInformerOptions{
			ResyncInterval: time.Hour,
			RetryInterval:  time.Second,
			ErrorHandler:   func(context.Context, error) {},
		})
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = inf.Run(ctx) }()
		defer func() { cancel(); <-done; synctest.Wait() }()

		synctest.Wait()
		require.Equal(t, int64(1), calls.Load())

		// Past the first jittered hour, plus seconds: the failed pass and its two retries all fit, which an hourly
		// retry could not.
		time.Sleep(time.Hour + 7*time.Minute + 5*time.Second)
		synctest.Wait()
		require.Equal(t, int64(4), calls.Load(), "retried on the short interval until one succeeded")

		// Back to the cadence once a pass succeeds: nothing more for the rest of the hour.
		time.Sleep(30 * time.Minute)
		synctest.Wait()
		assert.Equal(t, int64(4), calls.Load())
	})
}

// Handlers slower than the cadence must not accumulate a backlog: a pass waits for the last one's deliveries to

func TestPeriodicInformerWaitsForHandlerBeforeNextSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls atomic.Int64
		var handlerErr error
		informer, err := NewPeriodicInformer(listerTestKind, listerFunc(func(context.Context) ([]resource.Object, string, error) {
			calls.Add(1)
			return []resource.Object{listerObj("a")}, "", nil
		}), PeriodicInformerOptions{
			ResyncInterval: time.Minute,
			EventTimeout:   2 * time.Minute,
			ErrorHandler:   func(_ context.Context, err error) { handlerErr = err },
		})
		require.NoError(t, err)
		require.NoError(t, informer.AddEventHandler(&SimpleWatcher{AddFunc: func(ctx context.Context, _ resource.Object) error {
			<-ctx.Done()
			return ctx.Err()
		}}))
		go func() { _ = informer.Run(ctx) }()
		time.Sleep(90 * time.Second)
		synctest.Wait()
		require.Equal(t, int64(1), calls.Load())
		require.False(t, informer.HasSynced())
		time.Sleep(30 * time.Second)
		synctest.Wait()
		require.ErrorIs(t, handlerErr, context.DeadlineExceeded)
		require.True(t, informer.HasSynced())
		require.Equal(t, int64(1), calls.Load())
		time.Sleep(67 * time.Second)
		synctest.Wait()
		require.Equal(t, int64(2), calls.Load())
	})
}

func TestPeriodicInformerControllerRetriesWithFreshTimeout(t *testing.T) {
	for _, name := range []string{"watcher error", "reconciler error", "requeue"} {
		t.Run(name, func(t *testing.T) {
			runCtx, stop := context.WithCancel(t.Context())
			defer stop()
			const timeout = time.Second
			informer, err := NewPeriodicInformer(listerTestKind, staticLister(listerObj("item")), PeriodicInformerOptions{EventTimeout: timeout})
			require.NoError(t, err)
			controller := NewInformerController(InformerControllerConfig{})
			const key = "widget"
			require.NoError(t, controller.AddInformer(informer, key))

			var attempts []context.Context
			var attemptErrors []error
			record := func(ctx context.Context) error {
				attempts = append(attempts, ctx)
				attemptErrors = append(attemptErrors, ctx.Err())
				if len(attempts) == 1 && name != "requeue" {
					return errors.New("retry requested")
				}
				return nil
			}
			if name == "watcher error" {
				require.NoError(t, controller.AddWatcher(&SimpleWatcher{AddFunc: func(ctx context.Context, _ resource.Object) error {
					return record(ctx)
				}}, key))
			} else {
				require.NoError(t, controller.AddReconciler(&SimpleReconciler{ReconcileFunc: func(ctx context.Context, _ ReconcileRequest) (ReconcileResult, error) {
					err := record(ctx)
					if len(attempts) == 1 && name == "requeue" {
						return ReconcileResult{RequeueAfter: new(time.Second)}, nil
					}
					return ReconcileResult{}, err
				}}, key))
			}

			require.NoError(t, informer.sweep(runCtx))
			require.Len(t, attempts, 1)
			require.ErrorIs(t, attempts[0].Err(), context.Canceled)
			keys := controller.toRetry.Keys()
			require.Len(t, keys, 1)
			var retry retryInfo
			controller.toRetry.RemoveItems(keys[0], func(item retryInfo) bool {
				retry = item
				return true
			}, 1)
			_, err = retry.retryFunc()
			require.NoError(t, err)
			require.Len(t, attempts, 2)
			require.NoError(t, attemptErrors[1])
			retryDeadline, ok := attempts[1].Deadline()
			require.True(t, ok)
			originalDeadline, _ := attempts[0].Deadline()
			require.True(t, retryDeadline.After(originalDeadline))
			// Shutdown also cancels any later attempt.
			stop()
			_, err = retry.retryFunc()
			require.ErrorIs(t, err, context.Canceled)
			require.Len(t, attempts, 2)
		})
	}
}

func TestPeriodicListThroughRESTClient(t *testing.T) {
	server := newPeriodicListTestServer(t)

	kind := listerTestKind
	kind.Codecs = map[resource.KindEncoding]resource.Codec{resource.KindEncodingJSON: resource.NewJSONCodec()}
	keys := NewPeriodicKeysList(func(resource.Kind, ClientListerOptions) (ResourceKeyLister, error) {
		return nil, errors.New("full-object needs selected the keys-only lister")
	}, PeriodicListOptions{})
	informer, err := BuildInformer(InformerRequest{
		Kind:     kind,
		Clients:  k8s.NewClientRegistry(rest.Config{Host: server.URL, Transport: server.Client().Transport}, k8s.DefaultClientConfig()),
		Supplier: NewSelectingInformerSupplier(nil, keys, NewPeriodicList(PeriodicListOptions{})),
		Options: InformerOptions{
			ListWatchOptions: ListWatchOptions{Namespace: listerTestNamespace, LabelFilters: []string{"app=test"}},
			WatchNeeds: WatchOptions{Resync: &WatchResyncOptions{
				Detail: WatchDetailFullObject, Interval: 20 * time.Millisecond, ListPageSize: 1,
			}},
			ErrorHandler: func(_ context.Context, err error) { t.Errorf("periodic LIST failed: %v", err) },
		},
	})
	require.NoError(t, err)
	delivered := make(chan string)
	require.NoError(t, informer.AddEventHandler(&SimpleWatcher{
		AddFunc: func(ctx context.Context, obj resource.Object) error {
			full, ok := obj.(*resource.UntypedObject)
			if assert.True(t, ok, "expected the kind's full object, got %T", obj) {
				assert.Equal(t, map[string]any{"body": "from LIST"}, full.Spec)
			}
			select {
			case delivered <- obj.GetName():
			case <-ctx.Done():
			}
			return nil
		},
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- informer.Run(ctx) }()
	defer func() {
		cancel()
		assert.NoError(t, <-done)
	}()
	for _, name := range []string{"first-1", "second-1", "first-2", "second-2"} {
		select {
		case got := <-delivered:
			require.Equal(t, name, got)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", name)
		}
	}
}

func newPeriodicListTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	var sweep atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/apis/example.grafana.app/v1/namespaces/default/widgets", r.URL.Path)
		query := r.URL.Query()
		assert.Equal(t, "app=test", query.Get("labelSelector"))
		assert.Equal(t, "1", query.Get("limit"))
		name, next := "first", "page-2"
		if token := query.Get("continue"); token != "" {
			assert.Equal(t, "page-2", token)
			name, next = "second", ""
		} else {
			sweep.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"apiVersion":"example.grafana.app/v1","kind":"WidgetList",
			"metadata":{"resourceVersion":"20","continue":%q},
			"items":[{"apiVersion":"example.grafana.app/v1","kind":"Widget",
				"metadata":{"namespace":"default","name":%q},"spec":{"body":"from LIST"}}]}`, next, fmt.Sprintf("%s-%d", name, sweep.Load()))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(server.Client().CloseIdleConnections)
	return server
}

func TestPeriodicKeysListSelectionAndDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = time.Minute
		const retry = 20 * time.Second
		fixture := &periodicKeysFixture{created: metav1.NewTime(time.Unix(123, 0))}
		registration := startPeriodicKeysInformer(t, fixture, interval, retry)

		expectedKeys := []periodicAddition{{name: "key-first", version: "15"}, {name: "key-second", version: "16"}}
		initialKeys := append([]periodicAddition(nil), expectedKeys...)
		for i := range initialKeys {
			initialKeys[i].initial = true
		}
		require.Equal(t, periodicSweep{keysRequests: 1, additions: initialKeys}, fixture.takeSweep())
		require.True(t, registration.HasSynced())

		// Each interval may be jittered by up to 10 percent.
		time.Sleep(interval + interval/10)
		require.Equal(t, periodicSweep{keysRequests: 1, additions: expectedKeys}, fixture.takeSweep())

		pageError := errors.New("second keys page failed")
		fixture.setKeysError(pageError)
		time.Sleep(interval + interval/10)
		failed := fixture.takeSweep()
		require.ErrorIs(t, failed.err, pageError)
		failed.err = nil
		require.Equal(t, periodicSweep{keysRequests: 1}, failed, "a failed later page must not dispatch or fall back")

		fixture.setKeysError(fmt.Errorf("keys route: %w", ErrProjectionUnsupported))
		time.Sleep(retry + retry/10)
		require.Equal(t, periodicSweep{
			keysRequests: 1,
			fullPages:    []string{"", "page-2"},
			additions: []periodicAddition{
				{name: "full-first", version: "11", created: fixture.created},
				{name: "full-second", version: "12", created: fixture.created},
			},
		}, fixture.takeSweep(), "unsupported projection uses the paginated fallback")
	})
}

type periodicAddition struct {
	name, version string
	created       metav1.Time
	initial       bool
}

type periodicSweep struct {
	keysRequests int
	fullPages    []string
	additions    []periodicAddition
	err          error
}

type periodicKeysFixture struct {
	created   metav1.Time
	mu        sync.Mutex
	keysError error
	sweep     periodicSweep
}

func (f *periodicKeysFixture) setKeysError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keysError = err
}

func (f *periodicKeysFixture) takeSweep() periodicSweep {
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	sweep := f.sweep
	f.sweep = periodicSweep{}
	return sweep
}

func (f *periodicKeysFixture) listKeys(_ context.Context) (string, iter.Seq2[ResourceKey, error]) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweep.keysRequests++
	keysError := f.keysError
	return "20", func(yield func(ResourceKey, error) bool) {
		if errors.Is(keysError, ErrProjectionUnsupported) {
			yield(ResourceKey{}, keysError)
			return
		}
		if !yield(ResourceKey{Namespace: listerTestNamespace, Name: "key-first", ResourceVersion: "15"}, nil) {
			return
		}
		if keysError != nil {
			yield(ResourceKey{}, keysError)
			return
		}
		yield(ResourceKey{Namespace: listerTestNamespace, Name: "key-second", ResourceVersion: "16"}, nil)
	}
}

func (f *periodicKeysFixture) listFull(opts resource.ListOptions, into resource.ListObject) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweep.fullPages = append(f.sweep.fullPages, opts.Continue)
	var obj *resource.UntypedObject
	switch opts.Continue {
	case "":
		into.SetContinue("page-2")
		obj = listerObj("full-first")
		obj.SetResourceVersion("11")
	case "page-2":
		obj = listerObj("full-second")
		obj.SetResourceVersion("12")
	default:
		return fmt.Errorf("unexpected continue token %q", opts.Continue)
	}
	obj.SetCreationTimestamp(f.created)
	obj.Spec = map[string]any{"body": "from LIST"}
	into.SetItems([]resource.Object{obj})
	return nil
}

func startPeriodicKeysInformer(t *testing.T, fixture *periodicKeysFixture, interval, retry time.Duration) cache.ResourceEventHandlerRegistration {
	t.Helper()
	const pageSize = 1
	query := ListWatchOptions{Namespace: listerTestNamespace, LabelFilters: []string{"app=test"}}
	client := keyListerFallbackClient{list: func(_ context.Context, namespace string, opts resource.ListOptions, into resource.ListObject) error {
		assert.Equal(t, query.Namespace, namespace)
		assert.Equal(t, query.LabelFilters, opts.LabelFilters)
		assert.Equal(t, pageSize, opts.Limit)
		return fixture.listFull(opts, into)
	}}
	factory := func(kind resource.Kind, opts ClientListerOptions) (ResourceKeyLister, error) {
		require.Equal(t, listerTestKind, kind)
		require.Equal(t, ClientListerOptions{ListWatchOptions: query, PageSize: pageSize}, opts)
		return keyListFunc(fixture.listKeys), nil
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
				Detail: WatchDetailIdentity, Interval: interval, ListPageSize: pageSize,
			}},
			ErrorHandler: func(_ context.Context, err error) {
				fixture.mu.Lock()
				defer fixture.mu.Unlock()
				fixture.sweep.err = err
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
			assert.Empty(t, obj.Spec)
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if errors.Is(fixture.keysError, ErrProjectionUnsupported) {
				assert.Equal(t, []string{"", "page-2"}, fixture.sweep.fullPages, "both pages must be read before dispatch")
			}
			fixture.sweep.additions = append(fixture.sweep.additions, periodicAddition{
				name: obj.GetName(), version: obj.GetResourceVersion(), created: obj.GetCreationTimestamp(), initial: initial,
			})
		},
		UpdateFunc: func(_, _ any) { t.Error("unexpected update during periodic LIST") },
		DeleteFunc: func(_ any) { t.Error("unexpected delete during periodic LIST") },
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.RunWithContext(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	return registration
}
