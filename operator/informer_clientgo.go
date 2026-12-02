package operator

import (
	"context"
	"errors"
	"sync"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/cache"

	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/grafana-app-sdk/resource"
)

// InformerDeltaSource connects an Informer to client-go event handlers. See NewDeltaSource.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
type InformerDeltaSource struct {
	informer Informer
	syncErr  error

	once     sync.Once
	syncedCh chan struct{}
}

// NewDeltaSource connects informer to controllers that use a client-go cache.ResourceEventHandler. Its
// AddEventHandler and Run methods have the same signatures as on cache.SharedIndexInformer.
//
// The informer must finish its handler calls for the first LIST before WaitForSync returns. A ConcurrentInformer, or
// an informer that wraps one, does not do this, so AddEventHandler and RunWithContext return an error for it.
//
// Events map to client-go as follows:
//
//   - OnAdd gets isInInitialList set to true for objects from the first successful LIST.
//   - A delete found by a LIST arrives as a cache.DeletedFinalStateUnknown tombstone, because its object can be out
//     of date. A delete from the live stream arrives as the object.
//   - For an informer that reports DeliveryUnknown, deletes arrive as objects, and isInInitialList is false.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
func NewDeltaSource(informer Informer) *InformerDeltaSource {
	d := &InformerDeltaSource{informer: informer, syncedCh: make(chan struct{})}
	for inf := informer; inf != nil; {
		if _, queued := inf.(*ConcurrentInformer); queued {
			d.syncErr = errors.New("client-go adapter requires initial callbacks to complete before sync")
			break
		}
		wrapper, ok := inf.(interface{ Unwrap() Informer })
		if !ok {
			break
		}
		inf = wrapper.Unwrap()
	}
	return d
}

// AddEventHandler adds a client-go event handler. Add every handler before you call Run.
func (d *InformerDeltaSource) AddEventHandler(
	handler cache.ResourceEventHandler,
) (cache.ResourceEventHandlerRegistration, error) {
	if d.syncErr != nil {
		return nil, d.syncErr
	}
	if handler == nil {
		return nil, errors.New("handler cannot be nil")
	}
	if err := d.informer.AddEventHandler(&clientGoWatcher{handler: handler}); err != nil {
		return nil, err
	}
	return handlerRegistration{source: d}, nil
}

// Run runs the informer until stopCh is closed. It logs the error that stopped the informer. Use RunWithContext to
// get the error instead.
func (d *InformerDeltaSource) Run(stopCh <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := d.RunWithContext(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logging.DefaultLogger.Error("informer stopped with an error", "name", d.name(), "error", err)
	}
}

// RunWithContext runs the informer until ctx is done, and returns the error that stopped it.
func (d *InformerDeltaSource) RunWithContext(ctx context.Context) error {
	if d.syncErr != nil {
		return d.syncErr
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The wrapped informers have no HasSynced, so record the sync state here. The goroutine ends with the run,
	// because WaitForSync returns when ctx is done.
	go func() {
		if err := d.informer.WaitForSync(ctx); err == nil {
			d.markSynced()
		}
	}()
	return d.informer.Run(ctx)
}

// HasSynced reports whether the handlers have finished with the first LIST.
func (d *InformerDeltaSource) HasSynced() bool {
	select {
	case <-d.syncedCh:
		return true
	default:
		return false
	}
}

func (d *InformerDeltaSource) markSynced() {
	d.once.Do(func() { close(d.syncedCh) })
}

func (d *InformerDeltaSource) name() string {
	if schemaed, ok := d.informer.(interface{ Schema() resource.Schema }); ok {
		sch := schemaed.Schema()
		return schema.GroupVersionKind{Group: sch.Group(), Version: sch.Version(), Kind: sch.Kind()}.String()
	}
	return "informer"
}

// handlerRegistration is what AddEventHandler returns. It reports the informer's sync state. It cannot remove the
// handler, because the wrapped informers cannot remove handlers.
type handlerRegistration struct {
	source *InformerDeltaSource
}

var _ cache.ResourceEventHandlerRegistration = handlerRegistration{}

func (r handlerRegistration) HasSynced() bool { return r.source.HasSynced() }

func (r handlerRegistration) HasSyncedChecker() cache.DoneChecker { return r }

func (r handlerRegistration) Name() string { return r.source.name() }

func (r handlerRegistration) Done() <-chan struct{} { return r.source.syncedCh }

// clientGoWatcher calls a client-go event handler for each event. client-go handlers return no error, so these
// methods always return nil.
type clientGoWatcher struct {
	handler cache.ResourceEventHandler
	mu      sync.Mutex
}

var _ ResourceWatcher = (*clientGoWatcher)(nil)

func (w *clientGoWatcher) Add(ctx context.Context, obj resource.Object) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handler.OnAdd(clientGoObject(obj), isInitialList(ctx))
	return nil
}

func (w *clientGoWatcher) Update(_ context.Context, src, tgt resource.Object) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handler.OnUpdate(clientGoObject(src), clientGoObject(tgt))
	return nil
}

func (w *clientGoWatcher) Delete(ctx context.Context, obj resource.Object) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if DeliveryFromContext(ctx) == DeliveryRelist {
		// A LIST found this delete, so the object can be out of date. A tombstone tells a client-go handler that.
		key, err := cache.MetaNamespaceKeyFunc(obj)
		if err != nil {
			key = obj.GetName()
		}
		w.handler.OnDelete(cache.DeletedFinalStateUnknown{Key: key, Obj: clientGoObject(obj)})
		return nil
	}
	w.handler.OnDelete(clientGoObject(obj))
	return nil
}

func clientGoObject(obj resource.Object) runtime.Object {
	if wrapped, ok := obj.(interface{ UnwrapObject() runtime.Object }); ok {
		return wrapped.UnwrapObject()
	}
	return obj
}
