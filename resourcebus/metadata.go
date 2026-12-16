package resourcebus

import (
	"slices"
	"strings"
	"time"
)

// MetadataSet names label, annotation and finalizer keys beyond the baseline that every Metadata carries. A watch
// declares the keys its predicates read, and a publisher announces the keys it sends, so the two can be compared.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
type MetadataSet struct {
	// Labels are metadata.labels keys.
	Labels []string
	// Annotations are metadata.annotations keys.
	Annotations []string
	// Finalizers are metadata.finalizers values.
	Finalizers []string
}

// IsZero reports whether s names no keys.
func (s MetadataSet) IsZero() bool {
	return len(s.Labels) == 0 && len(s.Annotations) == 0 && len(s.Finalizers) == 0
}

// Missing returns the keys of s that announced does not name.
func (s MetadataSet) Missing(announced MetadataSet) MetadataSet {
	return MetadataSet{
		Labels:      missingValues(s.Labels, announced.Labels),
		Annotations: missingValues(s.Annotations, announced.Annotations),
		Finalizers:  missingValues(s.Finalizers, announced.Finalizers),
	}
}

// SatisfiedBy reports whether announced names every key of s.
func (s MetadataSet) SatisfiedBy(announced MetadataSet) bool {
	return s.Missing(announced).IsZero()
}

// Union returns the keys named by s or other, in order and without duplicates. A publisher sends one allowlist to
// every subscriber, so it announces the union of what its consumers declare.
func (s MetadataSet) Union(other MetadataSet) MetadataSet {
	return MetadataSet{
		Labels:      appendMissing(slices.Clone(s.Labels), other.Labels),
		Annotations: appendMissing(slices.Clone(s.Annotations), other.Annotations),
		Finalizers:  appendMissing(slices.Clone(s.Finalizers), other.Finalizers),
	}
}

// String names the keys of s, for logs and errors.
func (s MetadataSet) String() string {
	parts := make([]string, 0, len(s.Labels)+len(s.Annotations)+len(s.Finalizers))
	for _, label := range s.Labels {
		parts = append(parts, "labels."+label)
	}
	for _, annotation := range s.Annotations {
		parts = append(parts, "annotations."+annotation)
	}
	for _, finalizer := range s.Finalizers {
		parts = append(parts, "finalizers."+finalizer)
	}
	return strings.Join(parts, ", ")
}

// Metadata is the object metadata a publisher sent with an Event: the baseline every kind sends, plus the
// allowlisted keys set on the object. A publisher that cannot send the whole baseline sends no Metadata.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
type Metadata struct {
	Generation        int64
	CreationTimestamp time.Time
	// DeletionTimestamp is nil when the object is not being deleted.
	DeletionTimestamp *time.Time
	// Labels, Annotations and Finalizers hold the allowlisted keys set on the object. An allowlisted key that is
	// missing here is not set on the object, unless Cropped names it.
	Labels      map[string]string
	Annotations map[string]string
	Finalizers  []string
	// Cropped names allowlisted keys dropped to fit the publisher's size limit. Their values are unknown.
	Cropped MetadataSet
}

// Knows reports whether m carries the value, or the absence, of every key in set. A nil m knows nothing.
// It trusts that set is within the publisher's allowlist, which watch selection checks at startup.
func (m *Metadata) Knows(set MetadataSet) bool {
	if m == nil {
		return false
	}
	return !overlaps(set.Labels, m.Cropped.Labels) &&
		!overlaps(set.Annotations, m.Cropped.Annotations) &&
		!overlaps(set.Finalizers, m.Cropped.Finalizers)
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

func overlaps(a, b []string) bool {
	return slices.ContainsFunc(a, func(value string) bool { return slices.Contains(b, value) })
}
