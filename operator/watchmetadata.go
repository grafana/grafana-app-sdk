package operator

import (
	"slices"
	"strings"
)

// WatchMetadata names parts of an object's metadata. It is read two ways: as the metadata a kind's handlers read off
// a change notification, and as the metadata a producer announces on one. Comparing the two is the point of the
// type, which is why both sides use it.
//
// A platform which can announce changes out of band of the watch carries only part of an object's metadata on each
// notification, so that a consumer can decide whether an event matters without reading the object. Each part is
// named rather than announced wholesale because announcing everything would make every notification carry the
// object.
//
// Experimental: this API may change in a minor release.
type WatchMetadata struct {
	// Labels are metadata.labels keys.
	Labels []string
	// Annotations are metadata.annotations keys.
	Annotations []string
	// Finalizers are metadata.finalizers values. A handler wrapped by OpinionatedReconciler or OpinionatedWatcher
	// reads its own finalizer, so that a delete in progress can be told from a fresh object without a read.
	Finalizers []string
	// Generation is metadata.generation, which tells a spec change from a subresource one.
	Generation bool
	// CreationTimestamp is metadata.creationTimestamp.
	CreationTimestamp bool
	// DeletionTimestamp is metadata.deletionTimestamp, which makes a delete in progress visible.
	DeletionTimestamp bool
}

// IsZero reports whether no metadata is named.
func (m WatchMetadata) IsZero() bool {
	return len(m.Labels) == 0 && len(m.Annotations) == 0 && len(m.Finalizers) == 0 &&
		!m.Generation && !m.CreationTimestamp && !m.DeletionTimestamp
}

// Missing returns the parts of m which announced does not carry, so that a deployment whose producer announces less
// than its consumers read can say which keys are short rather than only that something is.
//
// An announcement is exhaustive: a part it does not name is a part it does not carry. A consumer must treat metadata
// absent from a notification as unknown rather than as empty — the producer may also drop it per notification, for
// payload size — so a shortfall costs a read per event, not correctness.
func (m WatchMetadata) Missing(announced WatchMetadata) WatchMetadata {
	return WatchMetadata{
		Labels:            missingValues(m.Labels, announced.Labels),
		Annotations:       missingValues(m.Annotations, announced.Annotations),
		Finalizers:        missingValues(m.Finalizers, announced.Finalizers),
		Generation:        m.Generation && !announced.Generation,
		CreationTimestamp: m.CreationTimestamp && !announced.CreationTimestamp,
		DeletionTimestamp: m.DeletionTimestamp && !announced.DeletionTimestamp,
	}
}

// SatisfiedBy reports whether announced carries every part of m.
func (m WatchMetadata) SatisfiedBy(announced WatchMetadata) bool {
	return m.Missing(announced).IsZero()
}

// Union returns the metadata named by either m or other, preserving the order each names its keys in.
//
// What a resource announces is one allowlist shared by every consumer of it, so a producer registering an
// announcement unions what its consumers read: announcing a key no consumer reads costs only payload size, while
// missing one a consumer does read costs that consumer a read per event.
func (m WatchMetadata) Union(other WatchMetadata) WatchMetadata {
	return WatchMetadata{
		Labels:            appendMissing(m.Labels, other.Labels),
		Annotations:       appendMissing(m.Annotations, other.Annotations),
		Finalizers:        appendMissing(m.Finalizers, other.Finalizers),
		Generation:        m.Generation || other.Generation,
		CreationTimestamp: m.CreationTimestamp || other.CreationTimestamp,
		DeletionTimestamp: m.DeletionTimestamp || other.DeletionTimestamp,
	}
}

// String names the parts of m, for logs and errors.
func (m WatchMetadata) String() string {
	parts := make([]string, 0, 6)
	for _, label := range m.Labels {
		parts = append(parts, "labels."+label)
	}
	for _, annotation := range m.Annotations {
		parts = append(parts, "annotations."+annotation)
	}
	for _, finalizer := range m.Finalizers {
		parts = append(parts, "finalizers."+finalizer)
	}
	if m.Generation {
		parts = append(parts, "generation")
	}
	if m.CreationTimestamp {
		parts = append(parts, "creationTimestamp")
	}
	if m.DeletionTimestamp {
		parts = append(parts, "deletionTimestamp")
	}
	return strings.Join(parts, ", ")
}

func missingValues(needed, announced []string) []string {
	var missing []string
	for _, value := range needed {
		if !slices.Contains(announced, value) {
			missing = append(missing, value)
		}
	}
	return missing
}

func appendMissing(dst, next []string) []string {
	for _, value := range next {
		if !slices.Contains(dst, value) {
			dst = append(dst, value)
		}
	}
	return dst
}
