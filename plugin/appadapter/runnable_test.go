package appadapter_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	sdkplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"

	"github.com/grafana/grafana-app-sdk/health"
	"github.com/grafana/grafana-app-sdk/operator"
	"github.com/grafana/grafana-app-sdk/plugin/appadapter"
	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/simple"
)

func TestRunnableRunsAppWatchers(t *testing.T) {
	for _, direct := range []bool{false, true} {
		name := "adapter"
		if direct {
			name = "simple.App"
		}
		t.Run(name, func(t *testing.T) { testRunnableRunsAppWatchers(t, direct) })
	}
}

func testRunnableRunsAppWatchers(t *testing.T, direct bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	delivered := make(chan resource.Object, 1)
	stopped := make(chan struct{})
	unhealthy := errors.New("informer is not synchronized")
	informer := &testInformer{stopped: stopped, healthErr: unhealthy}
	kind := resource.Kind{Schema: resource.NewSimpleSchema("test.ext.grafana.app", "v1", &resource.UntypedObject{}, &resource.UntypedList{}, resource.WithKind("Widget"))}
	a, err := simple.NewApp(simple.AppConfig{
		Name: "test-app", KubeConfig: rest.Config{Host: "https://unused.example"},
		InformerConfig: simple.AppInformerConfig{
			InformerSupplier: func(resource.Kind, resource.ClientGenerator, operator.InformerOptions) (operator.Informer, error) {
				return informer, nil
			},
		},
		UnmanagedKinds: []simple.AppUnmanagedKind{{Kind: kind, Watcher: &simple.Watcher{
			AddFunc: func(_ context.Context, obj resource.Object) error { delivered <- obj; return nil },
		}}},
	})
	require.NoError(t, err)
	// Direct migration startup must not start unrelated background tasks.
	extra := &countingRunnable{}
	a.AddRunnable(extra)
	var runner sdkplugin.Runnable = a
	if direct {
		require.Equal(t, "informers", runner.Target())
	} else {
		runner = appadapter.Runnable("watchers", a.NamedRunners()[simple.RunnerNameInformers])
		require.Equal(t, "watchers", runner.Target())
	}
	require.ErrorIs(t, runner.HealthCheck(ctx), unhealthy)

	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	select {
	case obj := <-delivered:
		require.Equal(t, "widget", obj.GetName())
	case <-ctx.Done():
		t.Fatal("watcher did not receive the informer's event")
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop after cancellation")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("runner returned before the informer stopped")
	}
	require.Zero(t, extra.runs.Load(), "informer migration started an additional runner")
	require.Zero(t, extra.healthChecks.Load(), "informer migration checked an additional runner")
}

type testInformer struct {
	handler   operator.ResourceWatcher
	stopped   chan struct{}
	healthErr error
}

func (i *testInformer) AddEventHandler(handler operator.ResourceWatcher) error {
	i.handler = handler
	return nil
}
func (*testInformer) WaitForSync(context.Context) error { return nil }
func (i *testInformer) Run(ctx context.Context) error {
	defer close(i.stopped)
	obj := &resource.UntypedObject{}
	obj.SetName("widget")
	if err := i.handler.Add(ctx, obj); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}
func (i *testInformer) HealthChecks() []health.Check      { return []health.Check{i} }
func (i *testInformer) HealthCheck(context.Context) error { return i.healthErr }
func (*testInformer) HealthCheckName() string             { return "test informer" }

type failingRunnable struct{ err error }

func (r failingRunnable) Run(context.Context) error { return r.err }

func TestRunnablePropagatesErrors(t *testing.T) {
	want := errors.New("watch failed")
	runner := appadapter.Runnable("watchers", failingRunnable{err: want})
	require.ErrorIs(t, runner.Run(t.Context()), want)
	require.NoError(t, runner.HealthCheck(t.Context()))
	runner = appadapter.Runnable("watchers", nil)
	require.ErrorContains(t, runner.Run(t.Context()), "no app-sdk runner")
	require.ErrorContains(t, runner.HealthCheck(t.Context()), "no app-sdk runner")
}

type countingRunnable struct {
	runs         atomic.Int32
	healthChecks atomic.Int32
}

func (r *countingRunnable) Run(context.Context) error {
	r.runs.Add(1)
	return errors.New("additional runner must not start")
}
func (r *countingRunnable) HealthChecks() []health.Check { return []health.Check{r} }
func (r *countingRunnable) HealthCheck(context.Context) error {
	r.healthChecks.Add(1)
	return errors.New("additional runner must not be checked")
}
func (*countingRunnable) HealthCheckName() string { return "additional runner" }
