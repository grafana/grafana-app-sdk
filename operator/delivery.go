package operator

import "context"

// Delivery is how an event reached a ResourceWatcher. Informers that know it put it in the handler's context. Read
// it with DeliveryFromContext.
//
// Use it for logs and metrics. For example, the time from a notification to a reconcile only makes sense for a
// DeliveryLive event. To get the version in the notification, use AnnouncedVersionFromContext, not the delivered
// object: a delete carries the last known object, and a GET returns whatever version the API has.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
type Delivery string

const (
	// DeliveryUnknown is the zero value. Informers that do not record the delivery report it, including the API
	// watch, whose resync replays its cache instead of listing.
	DeliveryUnknown Delivery = ""
	// DeliveryLive is an event that the change source (such as a bus) announced.
	DeliveryLive Delivery = "live"
	// DeliveryRelist is an event that the informer found in a LIST: the first LIST, an unchanged object delivered
	// again, or a change that the live stream did not deliver.
	DeliveryRelist Delivery = "relist"
)

type deliveryContextKey struct{}

// DeliveryFromContext returns how the current event reached the watcher. It returns DeliveryUnknown outside a
// handler call, and for informers that do not record it.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
func DeliveryFromContext(ctx context.Context) Delivery {
	delivery, ok := ctx.Value(deliveryContextKey{}).(Delivery)
	if !ok {
		return DeliveryUnknown
	}
	return delivery
}

// ContextWithDelivery returns a copy of ctx that records delivery. Call it before you call a handler, if you write
// your own informer.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
func ContextWithDelivery(ctx context.Context, delivery Delivery) context.Context {
	return context.WithValue(ctx, deliveryContextKey{}, delivery)
}

type announcedVersionContextKey struct{}

// AnnouncedVersionFromContext returns the resourceVersion in the notification for the current event. It can differ
// from the version of the delivered object. It is empty for a DeliveryRelist event, and outside a handler call.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
func AnnouncedVersionFromContext(ctx context.Context) string {
	version, ok := ctx.Value(announcedVersionContextKey{}).(string)
	if !ok {
		return ""
	}
	return version
}

// ContextWithAnnouncedVersion returns a copy of ctx that records the resourceVersion in a live notification.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
func ContextWithAnnouncedVersion(ctx context.Context, resourceVersion string) context.Context {
	return context.WithValue(ctx, announcedVersionContextKey{}, resourceVersion)
}

type initialListContextKey struct{}

func contextWithInitialList(ctx context.Context) context.Context {
	return context.WithValue(ctx, initialListContextKey{}, struct{}{})
}

func isInitialList(ctx context.Context) bool {
	return ctx.Value(initialListContextKey{}) != nil
}
