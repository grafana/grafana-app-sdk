package controller

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/operator"
	"github.com/grafana/grafana-app-sdk/resource"
)

var fooKind = resource.Kind{
	Schema: resource.NewSimpleSchema("example.grafana.app", "v1", &resource.UntypedObject{}, &resource.UntypedList{},
		resource.WithKind("Foo"), resource.WithPlural("foos")),
}

type fakeInformer struct {
	synced   chan struct{}
	handlers []operator.ResourceWatcher
}

func (f *fakeInformer) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func (f *fakeInformer) WaitForSync(ctx context.Context) error {
	select {
	case <-f.synced:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeInformer) AddEventHandler(h operator.ResourceWatcher) error {
	f.handlers = append(f.handlers, h)
	return nil
}

type noClients struct{ resource.ClientGenerator }

func newRuntime(inf *fakeInformer, needs *operator.WatchOptions) *app.Runtime {
	rt := &app.Runtime{Clients: noClients{}, Registerer: prometheus.NewPedanticRegistry()}
	rt.Provide(WatchMechanisms, operator.InformerSupplier(
		func(_ resource.Kind, _ resource.ClientGenerator, opts operator.InformerOptions) (operator.Informer, error) {
			if needs != nil {
				*needs = opts.WatchNeeds
			}
			return inf, nil
		}))
	return rt
}

func TestController_UsesEnvironmentMechanismAndReportsReady(t *testing.T) {
	inf := &fakeInformer{synced: make(chan struct{})}
	var got operator.WatchOptions
	ctl, err := New(newRuntime(inf, &got))
	require.NoError(t, err)

	needs := operator.WatchOptions{Live: &operator.WatchLiveOptions{Detail: operator.WatchDetailIdentity}}
	require.NoError(t, ctl.Reconcile(fooKind, &operator.TypedReconciler[*resource.UntypedObject]{}, Needs(needs)))
	assert.Equal(t, operator.WatchDetailIdentity, got.Live.Detail)

	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- ctl.Run(ctx, func() { close(ready) }) }()

	select {
	case <-ready:
		t.Fatal("ready before the informer synced")
	case <-time.After(20 * time.Millisecond):
	}
	close(inf.synced)
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("not ready after the informer synced")
	}
	cancel()
	assert.NoError(t, <-done)
}

func TestController_RejectsEmptyKind(t *testing.T) {
	ctl, err := New(newRuntime(&fakeInformer{}, nil))
	require.NoError(t, err)
	assert.Error(t, ctl.Watch(resource.Kind{}, nil))
}

type fakeElector struct{ elected chan struct{} }

func (e *fakeElector) Run(ctx context.Context, _ string, fn func(context.Context) error) error {
	select {
	case <-e.elected:
		return fn(ctx)
	case <-ctx.Done():
		return nil
	}
}

func TestLeaderElected(t *testing.T) {
	ran := make(chan struct{}, 1)
	inner := app.ReadyRunnableFunc(func(ctx context.Context, ready func()) error {
		ran <- struct{}{}
		ready()
		<-ctx.Done()
		return nil
	})

	t.Run("without an elector every replica runs", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- LeaderElected(&app.Runtime{}, "x", inner).Run(ctx, func() {}) }()
		<-ran
		cancel()
		assert.NoError(t, <-done)
	})

	t.Run("standby is ready and runs once elected", func(t *testing.T) {
		elector := &fakeElector{elected: make(chan struct{})}
		rt := &app.Runtime{}
		rt.Provide(LeaderElection, Elector(elector))
		ready := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- LeaderElected(rt, "x", inner).Run(ctx, func() { close(ready) }) }()

		<-ready
		assert.Empty(t, ran)
		close(elector.elected)
		<-ran
		cancel()
		assert.NoError(t, <-done)
	})
}
