# Informer instrumentation

Which informer watches a kind, and how a kind declares what it needs of the changes it is watched by, is covered in
[Declaring What a Reconciler Needs From a Watch](writing-a-reconciler.md#declaring-what-a-reconciler-needs-from-a-watch-experimental).
This page is about measuring what those informers actually deliver.

> [!CAUTION]
> Both are **experimental**. Their Go APIs may change in a minor release.

## Delivery metrics

Every informer can report its deliveries on one shared set of collectors, `operator.InformerDeliveryMetrics`:

```
informer_live_events_total{group,version,kind,verb}
informer_relist_events_total{group,version,kind,verb}
informer_live_event_latency_seconds{group,version,kind}
informer_relist_event_latency_seconds{group,version,kind}
informer_relist_requests_total{group,version,kind}
informer_relist_projection_total{group,version,kind,projection}
```

Live and re-list are separate families on purpose: a live event is a delivery, while a re-list add or delete is a
change the live stream did not deliver to this replica, so counting them together would hide exactly what the pair
is there to measure. The two map onto the channels a kind declares — `WatchOptions.Live` and `WatchOptions.Resync` —
so a kind which moves between watch mechanisms shifts between families rather than losing one set of series and
gaining another.

A watch-backed informer draws no such distinction of its own, so the SDK derives it: the initial list, a resync
replay (the same version on both sides of an update) and a `DeletedFinalStateUnknown` tombstone are re-list
deliveries, and everything else came from the watch. Pass the collectors to `InformerOptions.DeliveryMetrics` and
`KubernetesBasedInformer` meters itself.

Share one instance across every informer in the process, which is what keeps a kind's series stable when its watch
mechanism changes. For an informer the SDK did not build — a generated clientset's `SharedIndexInformer` — register
`operator.NewDeliveryMeter(gvk, delivery)` as one extra event handler and its deliveries land on the same series:

```go
_, _ = sharedInformer.AddEventHandler(operator.NewDeliveryMeter(gvk, delivery))
```

`InformerDeliveryMetricsConfig` takes a `Registerer`, for wiring which holds a `prometheus.Registerer` rather than an
SDK app to expose the collectors through `metrics.Provider`. A collector another component already registered there
is reused rather than rejected, so building the metrics twice in one process is safe — `metrics.Register` is the
same behaviour for a collector of your own.

## Read freshness

A change source can announce a write to this replica before the read path can serve it, and a reconcile which reads
a version older than the one it was woken for is acting on state the system already knows is stale. That is what
`operator.FreshnessMetrics` measures, and it is the one thing the informer's own metrics cannot see — the informer
knows what it delivered, not what the handler's read came back with.

```go
freshness := operator.NewFreshnessMetrics(operator.FreshnessMetricsConfig{
    MetricsConfig:       metrics.DefaultConfig("myapp"),
    ResourceVersionTime: decodeVersionTimestamp,
})
tracker := operator.NewAnnouncementTracker(operator.AnnouncementTrackerOptions{})
// Registered before the watchers which act on the events, since informers dispatch in order.
_ = informer.AddEventHandler(tracker.Watcher())

// Around your own read, with the announcement sampled first:
obj, err := operator.ObserveRead(ctx, tracker, freshness.Recorder(kind), id,
    func(ctx context.Context) (*v1.Repository, error) { return client.Get(ctx, id) })
```

`ObserveRead` passes the result through untouched, error and all, and a nil tracker skips the observation — so a
deployment with read-freshness switched off needs no second code path. Its object is any type carrying kubernetes
metadata, since the version is all that is read off it: a kind read through a generated clientset needs no wrapping
to be judged.

Two outcomes are excluded by construction, so a non-zero `behind` cannot be dismissed as ordinary concurrency: the
announcement is sampled **before** the read is issued, because a read already in flight when a newer write commits
may legitimately return the earlier state; and a `NotFound` is its own outcome and never `behind`, because an object
deleted after its announcement is correctly absent.

A handler which reads inside the dispatch needs no tracker — `operator.AnnouncedVersionFromContext(ctx)` has the
version. The tracker is for a work queue, where the read happens long after the event that enqueued the key.

## Listing identities

A mechanism which recovers changes by listing can read identities rather than whole objects, which is what
`operator.ResourceKey` and `operator.NewIdentityLister` are for. Where the list is over a client the SDK does not
own — a generated clientset or a dynamic client, neither of which satisfies `ListWatchClient` —
`operator.NewPagedIdentityLister` is the continue-token loop over a bare page function.

`resource.NewKind` builds the `resource.Kind` such wiring needs from an explicit GVK and GVR, rather than deriving
the plural from the kind name by appending `"s"` as `resource.NewSimpleSchema` does — a `Repository` is served at
`repositories`, and the guess surfaces only later as a request against a resource the server does not have. It also
checks that the resource is in the kind's group and version, which the two being read from different fields of a
generated clientset's resource info makes worth checking.
