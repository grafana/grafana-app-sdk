package operator

import (
	"context"
	"fmt"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

// Snapshot returns the informer's last known identities. Missed notifications
// can leave this view behind storage until a recovery LIST succeeds.
func (b *BusInformerWithRecovery) Snapshot() []resource.Identifier {
	b.snapshotMu.RLock()
	defer b.snapshotMu.RUnlock()
	keys := make([]resource.Identifier, 0, len(b.items))
	for key := range b.items {
		keys = append(keys, key)
	}
	return keys
}

// applyLive applies the notification just taken from the queue.
func (b *BusInformerWithRecovery) applyLive(ctx context.Context, event resourcebus.Event) {
	if !b.acceptEvent(event) {
		return
	}
	ctx = ContextWithAnnouncedVersion(ContextWithDelivery(ctx, DeliveryLive), event.ResourceVersion)
	id := resource.Identifier{Namespace: event.Namespace, Name: event.Name}
	old := b.items[id]
	deleted := b.deleted[id]
	version := numericVersion(event.ResourceVersion)
	if version == 0 {
		b.reportError(ctx, fmt.Errorf("bus recovery notification for %v has an invalid resource version %q", id, event.ResourceVersion))
		return
	}
	// Versions only increase per object, so a write can commit after a LIST with a lower version than the LIST's.
	// Compare each change with what this key has seen.
	if version <= deleted || (old != nil && version <= numericVersion(old.GetResourceVersion())) {
		return
	}

	// An upsert for an omitted key may be missing from the LIST snapshot or
	// may have been superseded by a delete. Queue order cannot distinguish them.
	unverified := old == nil && version <= b.listVersion

	switch event.Verb {
	case resourcebus.VerbAdded, resourcebus.VerbModified:
		if unverified && b.getObject == nil {
			// Request a follow-up LIST so recovery can deliver the key once storage lists it.
			b.requestRateLimitedRelist()
			return
		}
		obj, err := b.objectAtLeastVersion(ctx, id, event.ResourceVersion)
		if apierrors.IsNotFound(err) && (unverified || old != nil) {
			// The object was deleted before the GET: a delete race, not a failure. A stale notification for an
			// omitted key needs nothing more. A held object still needs removing, which a LIST does if its
			// delete notification never arrives.
			if old != nil {
				b.requestRateLimitedRelist()
			}
			return
		}
		if err != nil {
			// Retry via LIST. If it still omits the key, delivery waits for a later
			// LIST or live event. A per-key GET retry would need bounded pending work.
			if ctx.Err() == nil {
				b.reportError(ctx, fmt.Errorf("read bus event %s/%s: %w", id.Namespace, id.Name, err))
				b.requestRateLimitedRelist()
			}
			return
		}
		b.snapshotMu.Lock()
		b.items[id] = obj
		b.snapshotMu.Unlock()
		if unverified {
			if b.unlistedKeys == nil {
				b.unlistedKeys = make(map[resource.Identifier]bool)
			}
			b.unlistedKeys[id] = false
		}
		delete(b.deleted, id)
		if event.Verb == resourcebus.VerbAdded && !busObjectReplaced(old, obj) {
			// A recreate can reach this group member even if its delete did not.
			old = nil
		}
		b.deliverChange(ctx, old, obj)
	case resourcebus.VerbDeleted:
		// Record the delete even for an omitted key. A pending LIST can still return an older row.
		b.deleted[id] = version
		if unverified {
			return
		}
		b.snapshotMu.Lock()
		delete(b.items, id)
		b.snapshotMu.Unlock()
		delete(b.unlistedKeys, id)
		if old == nil {
			if b.getObject != nil {
				// The object is gone and the informer never held a safe payload.
				return
			}
			old = b.kind.NewIdentityObject(id, event.ResourceVersion)
		}
		b.deliverChange(ctx, old, nil)
	default:
		b.reportError(ctx, fmt.Errorf("unknown bus verb %q", event.Verb))
	}
}

func (b *BusInformerWithRecovery) relist(ctx context.Context, trigger busRelistTrigger) error {
	next, version, err := b.readSnapshot(ctx)
	if err != nil {
		return err
	}
	b.applySnapshot(ctx, trigger, next, version)
	return ctx.Err()
}

func (b *BusInformerWithRecovery) readSnapshot(ctx context.Context) (map[resource.Identifier]resource.Object, int64, error) {
	items, rv, err := b.lister.List(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("bus recovery LIST: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	version := numericVersion(rv)
	if version == 0 && (rv != "0" || len(items) != 0) {
		return nil, 0, fmt.Errorf("bus recovery LIST requires a numeric snapshot resource version, got %q", rv)
	}
	if version < b.listVersion {
		return nil, 0, fmt.Errorf("bus recovery LIST version %q predates installed snapshot %d", rv, b.listVersion)
	}
	next := make(map[resource.Identifier]resource.Object, len(items))
	for _, item := range items {
		if item != nil && b.namespace != "" && b.namespace != item.GetNamespace() {
			continue
		}
		if item == nil || item.GetName() == "" {
			return nil, 0, fmt.Errorf("bus recovery LIST at %q contains an item without identity", rv)
		}
		id := resource.Identifier{Namespace: item.GetNamespace(), Name: item.GetName()}
		if numericVersion(item.GetResourceVersion()) == 0 {
			return nil, 0, fmt.Errorf("bus recovery LIST at %q has an invalid item resource version %q for %v", rv, item.GetResourceVersion(), id)
		}
		if _, duplicate := next[id]; duplicate {
			return nil, 0, fmt.Errorf("bus recovery LIST at %q contains duplicate key %v", rv, id)
		}
		next[id] = b.snapshotObject(item)
	}
	return next, version, nil
}

func (b *BusInformerWithRecovery) applySnapshot(ctx context.Context, trigger busRelistTrigger, next map[resource.Identifier]resource.Object, version int64) {
	// Inspect the LIST before removing stale rows. A row suppressed by a tombstone
	// is evidence that the LIST has not caught up with that deletion yet.
	for id, deleted := range b.deleted {
		if deleted > version {
			continue
		}
		if obj := next[id]; obj != nil {
			if numericVersion(obj.GetResourceVersion()) <= deleted {
				continue
			}
		} else if version == b.listVersion {
			// The same LIST version may still reflect the view before the key
			// was created. Its absence cannot confirm the delete.
			continue
		}
		delete(b.deleted, id)
	}
	changes := make([]busDelivery, 0, len(next))
	for id, obj := range next {
		old := b.items[id]
		// Grafana's first LIST page can see item writes committed after it
		// reads the collection version. Use the item's own version when present.
		itemVersion := numericVersion(obj.GetResourceVersion())
		if b.deleted[id] >= itemVersion {
			delete(next, id)
			continue
		}
		if old != nil {
			oldVersion := numericVersion(old.GetResourceVersion())
			if oldVersion > itemVersion {
				if _, unlisted := b.unlistedKeys[id]; unlisted {
					// An older row cannot confirm a hydrated object. Verify it with the omitted keys below.
					delete(next, id)
				} else {
					next[id] = old
				}
				continue
			}
			pending := b.unlistedKeys[id]
			delete(b.unlistedKeys, id)
			if trigger != busRelistScheduled && !pending && oldVersion == itemVersion {
				continue
			}
		}
		changes = append(changes, busDelivery{old: old, current: obj})
	}
	var unverified []resource.Identifier
	for id, old := range b.items {
		if next[id] != nil {
			continue
		}
		if _, unlisted := b.unlistedKeys[id]; unlisted {
			if trigger == busRelistScheduled {
				b.unlistedKeys[id] = true
			}
			next[id] = old
			unverified = append(unverified, id)
			continue
		}
		if numericVersion(old.GetResourceVersion()) > version {
			next[id] = old
			continue
		}
		changes = append(changes, busDelivery{old: old})
	}
	b.snapshotMu.Lock()
	b.items, b.listVersion = next, version
	b.snapshotMu.Unlock()
	for _, change := range changes {
		b.deliverChange(ctx, change.old, change.current)
	}
	b.verifyUnlistedObjects(ctx, unverified)
}

func (b *BusInformerWithRecovery) verifyUnlistedObjects(ctx context.Context, unverified []resource.Identifier) {
	if len(unverified) == 0 {
		return
	}
	// Every GET shares the same deadline. The installed snapshot retains any
	// object a GET fails to verify or the timeout prevents us from checking.
	verifyCtx, cancel := context.WithTimeout(ctx, b.hydrationTimeout())
	defer cancel()
	for _, id := range unverified {
		if verifyCtx.Err() != nil {
			if ctx.Err() == nil {
				b.requestRateLimitedRelist()
			}
			return
		}
		old := b.items[id]
		current, err := b.objectAtLeastVersion(verifyCtx, id, old.GetResourceVersion())
		if err != nil && !apierrors.IsNotFound(err) {
			if ctx.Err() == nil {
				b.reportError(ctx, fmt.Errorf("verify object %s/%s missing a current row in bus recovery LIST: %w", id.Namespace, id.Name, err))
				b.requestRateLimitedRelist()
			}
			continue
		}
		pending := b.unlistedKeys[id]
		b.snapshotMu.Lock()
		if current == nil {
			delete(b.items, id)
			delete(b.unlistedKeys, id)
		} else {
			b.items[id] = current
			b.unlistedKeys[id] = false
		}
		b.snapshotMu.Unlock()
		if current == nil || pending || current.GetResourceVersion() != old.GetResourceVersion() {
			b.deliverChange(ctx, old, current)
		}
	}
}

func numericVersion(version string) int64 {
	n, err := strconv.ParseInt(version, 10, 64)
	if err != nil {
		return 0
	}
	return max(0, n)
}
