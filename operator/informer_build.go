package operator

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/resource"
)

// InformerRequest holds what BuildInformer needs to build the informer for one kind. Selector, or Supplier when
// Selector is nil, decides which informer to build.
//
// Experimental: this API may change in a minor release.
type InformerRequest struct {
	Kind     resource.Kind
	Clients  resource.ClientGenerator
	Supplier InformerSupplier
	// Selector builds the informer and reports whether it is the fallback. If set, it is used instead of Supplier.
	Selector InformerSelector
	// Options configures the informer. Options.WatchNeeds is the kind's declaration. BuildInformer fills in its
	// defaults on a copy.
	Options InformerOptions
	// OnInformerSelected, if set, is called by BuildInformer with the selected informer, after it passes validation.
	OnInformerSelected func(InformerSelection)
	// Opinionated is true when the kind's handler is an opinionated reconciler or watcher. These read the deletion
	// timestamp, the finalizers, and the generation from each event, so they need at least metadata.
	Opinionated bool
	// DiscardsResyncs is true when the kind's handler drops resync deliveries, as an OpinionatedWatcher does (it skips
	// updates with an unchanged generation). BuildInformer rejects a Resync declaration for such a handler.
	DiscardsResyncs bool
}

// BuildInformer builds the kind's informer, passing the kind's needs in InformerOptions.WatchNeeds. It returns an
// error if the declaration is invalid for the handler, or if the informer reports that it provides less than the
// kind needs. Then it calls req.OnInformerSelected.
//
// Experimental: this API may change in a minor release.
func BuildInformer(req InformerRequest) (Informer, error) {
	choice, err := BuildInformerWithSelection(req)
	if err != nil {
		return nil, err
	}
	choice.ReportSelection(req.Kind, req.OnInformerSelected)
	return choice.Informer, nil
}

// BuildInformerWithSelection works like BuildInformer, but returns the InformerChoice and does not report it. Call
// InformerChoice.ReportSelection yourself, for example after the informer is registered.
//
// Experimental: this API may change in a minor release.
func BuildInformerWithSelection(req InformerRequest) (InformerChoice, error) {
	req.Options.WatchNeeds = req.Options.WatchNeeds.WithDefaults()
	if req.Opinionated {
		req.Options.handlerMode = opinionatedInformerHandler
	} else if req.Options.handlerMode == unknownInformerHandler {
		req.Options.handlerMode = plainInformerHandler
	}
	if err := req.validate(); err != nil {
		return InformerChoice{}, err
	}

	var choice InformerChoice
	var err error
	if req.Selector != nil {
		choice, err = req.Selector(req.Kind, req.Clients, req.Options)
	} else {
		choice.Informer, err = req.Supplier(req.Kind, req.Clients, req.Options)
	}
	if err != nil {
		return InformerChoice{}, err
	}
	if err := req.checkProvision(choice.Informer); err != nil {
		return InformerChoice{}, err
	}
	return choice, nil
}

// ReportSelection calls report with an InformerSelection for the informer. It does nothing if report or the
// informer is nil.
func (choice InformerChoice) ReportSelection(kind resource.Kind, report func(InformerSelection)) {
	if report == nil || choice.Informer == nil {
		return
	}
	report(InformerSelection{
		Kind:      kind.GroupVersionKind(),
		Mechanism: informerMechanismName(choice.Informer),
		Fallback:  choice.Fallback,
	})
}

// InformerSelection describes the informer selected for a kind at startup.
type InformerSelection struct {
	Kind schema.GroupVersionKind
	// Mechanism is one of the InformerMechanism* constants.
	Mechanism string
	// Fallback reports whether the informer came from the fallback supplier. It is nil when this is unknown, for
	// example for an informer from an InformerSupplier. Use NewInformerSelector to know it.
	Fallback *bool
}

const (
	// InformerMechanismWatch is the API watch.
	InformerMechanismWatch = "watch"
	// InformerMechanismPeriodicList is a periodic LIST.
	InformerMechanismPeriodicList = "periodic_list"
	// InformerMechanismBusNotifications is bus notifications, without recovery.
	InformerMechanismBusNotifications = "bus_notifications"
	// InformerMechanismBusRecovery is bus notifications with LIST recovery.
	InformerMechanismBusRecovery = "bus_recovery"
	// InformerMechanismCustom is an informer that is not one of the SDK's informers.
	InformerMechanismCustom = "custom"
)

func informerMechanismName(inf Informer) string {
	for {
		switch current := inf.(type) {
		case *KubernetesBasedInformer, *CustomCacheInformer:
			return InformerMechanismWatch
		case *PeriodicInformer:
			return InformerMechanismPeriodicList
		case *busInformer:
			return InformerMechanismBusNotifications
		case *BusInformerWithRecovery:
			return InformerMechanismBusRecovery
		case *ConcurrentInformer:
			inf = current.Unwrap()
		case advertisedInformer:
			inf = current.Unwrap()
		default:
			return InformerMechanismCustom
		}
	}
}

// validate rejects declarations that the kind's handler cannot use: a resync for a handler that drops resyncs, and
// less than metadata for an opinionated handler. Because RefusedDeliveries holds every channel to the declared
// detail, this also keeps every delivery to an opinionated handler at metadata or more.
func (r InformerRequest) validate() error {
	if r.DiscardsResyncs && r.Options.WatchNeeds.Resync != nil {
		return fmt.Errorf("kind '%s' declares a resync, which its opinionated watcher would never act on: it skips"+
			" an update whose generation is unchanged, which is how a resync arrives. Use a reconciler, which the"+
			" opinionated variant passes resyncs to, or a plain watcher", r.Kind.GroupVersionKind().String())
	}
	if !r.Opinionated {
		return nil
	}
	if channels := channelsBelowMetadata(r.Options.WatchNeeds); len(channels) > 0 {
		return fmt.Errorf("kind '%s' declares %s deliveries carrying less than the object's metadata, which its"+
			" opinionated reconciler or watcher cannot be served by: it reads the deletion timestamp, the finalizer"+
			" list and the generation off the object on the event. Declare %q or more, or use a plain reconciler or"+
			" watcher for this kind and handle deletion yourself",
			r.Kind.GroupVersionKind().String(), strings.Join(channels, " and "), WatchDetailMetadata)
	}
	return nil
}

// checkProvision returns an error when the informer reports that it provides less than the kind needs. An informer
// that does not report what it provides is not checked.
func (r InformerRequest) checkProvision(inf Informer) error {
	needs := r.Options.WatchNeeds
	provided, stated := InformerWatchOptions(inf)
	if !stated {
		return nil
	}
	// Every channel reaches an opinionated handler, including channels the kind did not ask for. Identities on any
	// channel break its deletion handling.
	if channels := channelsBelowMetadata(provided); r.Opinionated && len(channels) > 0 {
		return fmt.Errorf("informer for kind '%s' carries less than the object's metadata on its %s channel, which"+
			" reaches its opinionated reconciler or watcher whether the kind asked for that channel or not and"+
			" leaves it unable to tell a delete in progress from a fresh object; use a plain reconciler or watcher"+
			" for this kind, or give it a mechanism carrying at least metadata on every channel",
			r.Kind.GroupVersionKind().String(), strings.Join(channels, " and "))
	}
	if needs.SatisfiedBy(provided) {
		return nil
	}
	handler := "its reconciler or watcher"
	if r.Opinionated {
		handler = "its opinionated reconciler or watcher"
	}
	if refused := needs.RefusedDeliveries(provided); len(refused) > 0 {
		return fmt.Errorf("informer for kind '%s' makes %s, which reach %s whether the kind asked for that channel"+
			" or not, and it needs %s", r.Kind.GroupVersionKind().String(), strings.Join(refused, " and "), handler,
			needs)
	}
	remedy := ""
	// Suggest a fix when the kind needs a resync but no interval is set anywhere.
	resolved := r.Options.ResyncOptions()
	if needs.Resync != nil && provided.Resync == nil && (resolved == nil || resolved.Interval == 0) {
		remedy = "; set WatchNeeds.Resync.Interval for the kind, or InformerOptions.CacheResyncInterval for the" +
			" app, so that a mechanism has a cadence to resync at"
	}
	return fmt.Errorf("informer for kind '%s' provides %s, but %s needs %s%s",
		r.Kind.GroupVersionKind().String(), provided, handler, needs, remedy)
}

// channelsBelowMetadata names the channels of o whose deliveries carry less than the object's metadata.
func channelsBelowMetadata(o WatchOptions) []string {
	var channels []string
	if o.Live != nil && !WatchDetailMetadata.SatisfiedBy(o.Live.Detail) {
		channels = append(channels, "Live")
	}
	if o.Resync != nil && !WatchDetailMetadata.SatisfiedBy(o.Resync.Detail) {
		channels = append(channels, "Resync")
	}
	return channels
}
