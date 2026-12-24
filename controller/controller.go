// Package controller runs reconcilers and watchers for kinds, built from an app.Runtime. How a kind is watched,
// and whether only one replica runs, comes from what the environment provides, so the same controller runs
// unchanged wherever its needs are met.
//
// Experimental: this API may change in a minor release.
package controller

import (
	"context"
	"errors"
	"fmt"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/k8s"
	"github.com/grafana/grafana-app-sdk/metrics"
	"github.com/grafana/grafana-app-sdk/operator"
	"github.com/grafana/grafana-app-sdk/resource"
)

// WatchMechanisms is the capability under which an environment provides an operator.InformerSupplier,
// typically built with operator.NewSelectingInformerSupplier from the mechanisms it has. Without it,
// kinds are watched through the API server.
const WatchMechanisms app.Capability = "watch-mechanisms"

// LeaderElection is the capability under which an environment provides an Elector.
const LeaderElection app.Capability = "leader-election"

// Elector runs fn only while this replica is the leader for name, until ctx is done.
type Elector interface {
	Run(ctx context.Context, name string, fn func(context.Context) error) error
}

// Controller runs the reconcilers and watchers added to it. It is an app.ReadyRunnable: it is ready once every
// informer it started has synced.
type Controller struct {
	rt        *app.Runtime
	clients   resource.ClientGenerator
	supplier  operator.InformerSupplier
	ctrl      *operator.InformerController
	informers []operator.Informer
}

// New returns a Controller which builds its informers with the environment's watch mechanisms and registers
// its metrics on the Runtime's Registerer.
func New(rt *app.Runtime) (*Controller, error) {
	clients, err := k8s.RuntimeClients(rt)
	if err != nil {
		return nil, err
	}
	supplier, ok := app.Lookup[operator.InformerSupplier](rt, WatchMechanisms)
	if !ok {
		supplier = apiWatch
	}
	c := &Controller{
		rt:       rt,
		clients:  clients,
		supplier: supplier,
		ctrl:     operator.NewInformerController(operator.DefaultInformerControllerConfig()),
	}
	return c, c.register(c.ctrl)
}

type options struct {
	listWatch operator.ListWatchOptions
	needs     operator.WatchOptions
}

// Option configures how a kind is watched.
type Option func(*options)

// Namespace limits the watch to one namespace.
func Namespace(ns string) Option { return func(o *options) { o.listWatch.Namespace = ns } }

// LabelFilters limits the watch to objects matching the label filters.
func LabelFilters(filters ...string) Option {
	return func(o *options) { o.listWatch.LabelFilters = filters }
}

// Needs declares what the handler needs from the watch, which selects the mechanism that watches the kind.
func Needs(needs operator.WatchOptions) Option { return func(o *options) { o.needs = needs } }

// Reconcile watches kind and delivers its changes to reconciler.
func (c *Controller) Reconcile(kind resource.Kind, reconciler operator.Reconciler, opts ...Option) error {
	if err := c.addInformer(kind, opts); err != nil {
		return err
	}
	return c.ctrl.AddReconciler(reconciler, kind.GroupVersionKind().String())
}

// Watch watches kind and delivers its changes to watcher.
func (c *Controller) Watch(kind resource.Kind, watcher operator.ResourceWatcher, opts ...Option) error {
	if err := c.addInformer(kind, opts); err != nil {
		return err
	}
	return c.ctrl.AddWatcher(watcher, kind.GroupVersionKind().String())
}

func (c *Controller) addInformer(kind resource.Kind, opts []Option) error {
	if kind.Schema == nil {
		return errors.New("cannot watch an empty kind")
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	informerOpts := operator.InformerOptions{ListWatchOptions: o.listWatch, WatchNeeds: o.needs}
	inf, err := operator.BuildInformer(operator.InformerRequest{
		Kind:     kind,
		Clients:  c.clients,
		Supplier: c.supplier,
		Options:  informerOpts,
	})
	if err != nil {
		return fmt.Errorf("build informer for %s: %w", kind.GroupVersionKind(), err)
	}
	if err := c.ctrl.AddInformer(inf, kind.GroupVersionKind().String()); err != nil {
		return err
	}
	c.informers = append(c.informers, inf)
	return c.register(inf)
}

func (c *Controller) register(component any) error {
	if c.rt.Registerer == nil {
		return nil
	}
	provider, ok := component.(metrics.Provider)
	if !ok {
		return nil
	}
	for _, col := range provider.PrometheusCollectors() {
		if err := c.rt.Registerer.Register(col); err != nil && !alreadyRegistered(err) {
			return err
		}
	}
	return nil
}

func alreadyRegistered(err error) bool {
	var are prometheus.AlreadyRegisteredError
	return errors.As(err, &are)
}

// Run runs the informers and their handlers until ctx is done, and calls ready once every informer has synced.
func (c *Controller) Run(ctx context.Context, ready func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.ctrl.Run(ctx) }()
	for _, inf := range c.informers {
		if err := inf.WaitForSync(ctx); err != nil {
			cancel()
			return errors.Join(err, <-done)
		}
	}
	ready()
	return <-done
}

// LeaderElected runs r only on the elected replica when the environment provides LeaderElection, and on every
// replica otherwise. Replicas waiting to lead report ready, since they are healthy standbys.
func LeaderElected(rt *app.Runtime, name string, r app.ReadyRunnable) app.ReadyRunnable {
	elector, ok := app.Lookup[Elector](rt, LeaderElection)
	if !ok {
		return r
	}
	return app.ReadyRunnableFunc(func(ctx context.Context, ready func()) error {
		ready()
		return elector.Run(ctx, name, func(ctx context.Context) error {
			return r.Run(ctx, func() {})
		})
	})
}

func apiWatch(kind resource.Kind, clients resource.ClientGenerator, opts operator.InformerOptions) (operator.Informer, error) {
	client, err := clients.ClientFor(kind)
	if err != nil {
		return nil, err
	}
	if opts.ResourceKind == "" {
		opts.ResourceKind = kind.GroupVersionKind().String()
	}
	inf, err := operator.NewKubernetesBasedInformer(kind, client, opts)
	if err != nil {
		return nil, err
	}
	return operator.NewConcurrentInformerFromOptions(inf, opts)
}
