package resourcebus

import (
	"slices"
	"strings"
	"time"
)

// MetadataSet names label and annotation keys, and the finalizer list, beyond the baseline fields every Metadata
// carries. A watch declares what its predicates read, and a publisher announces what it sends, so the two can be
// compared.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
type MetadataSet struct {
	// Labels are metadata.labels keys.
	Labels []string
	// Annotations are metadata.annotations keys.
	Annotations []string
	// Finalizers is the whole metadata.finalizers list.
	Finalizers bool
}

// DefaultMetadata returns the annotations every kind's notifications carry without listing them in an allowlist.
func DefaultMetadata() MetadataSet {
	return MetadataSet{Annotations: []string{"grafana.app/folder", "grafana.app/managedBy", "grafana.app/managerId"}}
}

// IsZero reports whether s names nothing.
func (s MetadataSet) IsZero() bool {
	return len(s.Labels) == 0 && len(s.Annotations) == 0 && !s.Finalizers
}

// Missing returns what s names that announced does not.
func (s MetadataSet) Missing(announced MetadataSet) MetadataSet {
	return MetadataSet{
		Labels:      missingValues(s.Labels, announced.Labels),
		Annotations: missingValues(s.Annotations, announced.Annotations),
		Finalizers:  s.Finalizers && !announced.Finalizers,
	}
}

// SatisfiedBy reports whether announced names everything s names.
func (s MetadataSet) SatisfiedBy(announced MetadataSet) bool {
	return s.Missing(announced).IsZero()
}

// Union returns what s or other names, in order and without duplicates. A publisher sends one allowlist to every
// subscriber, so it announces the union of what its consumers declare.
func (s MetadataSet) Union(other MetadataSet) MetadataSet {
	return MetadataSet{
		Labels:      appendMissing(slices.Clone(s.Labels), other.Labels),
		Annotations: appendMissing(slices.Clone(s.Annotations), other.Annotations),
		Finalizers:  s.Finalizers || other.Finalizers,
	}
}

// String names what s names, for logs and errors.
func (s MetadataSet) String() string {
	parts := make([]string, 0, len(s.Labels)+len(s.Annotations)+1)
	for _, label := range s.Labels {
		parts = append(parts, "labels."+label)
	}
	for _, annotation := range s.Annotations {
		parts = append(parts, "annotations."+annotation)
	}
	if s.Finalizers {
		parts = append(parts, "finalizers")
	}
	return strings.Join(parts, ", ")
}

// BaselineFields marks baseline fields of a Metadata.
type BaselineFields uint8

const (
	BaselineGeneration BaselineFields = 1 << iota
	BaselineCreationTimestamp
	BaselineDeletionTimestamp

	// BaselineAll is every baseline field.
	BaselineAll = BaselineGeneration | BaselineCreationTimestamp | BaselineDeletionTimestamp
)

// Metadata is the object metadata a publisher sent with an Event: the baseline every kind sends, plus the
// allowlisted keys set on the object.
//
// Experimental: the resource change bus is a work in progress and may change or be removed without notice.
type Metadata struct {
	Generation        int64
	CreationTimestamp time.Time
	// DeletionTimestamp is nil when the object is not being deleted.
	DeletionTimestamp *time.Time
	// Present marks the baseline fields the publisher sent. A field it does not mark is unknown, not zero.
	Present BaselineFields
	// Labels, Annotations and Finalizers hold the allowlisted metadata set on the object. An allowlisted key missing
	// here is not set on the object, unless Cropped names it.
	Labels      map[string]string
	Annotations map[string]string
	Finalizers  []string
	// Allowlist is what the publisher sends for this kind beyond DefaultMetadata.
	Allowlist MetadataSet
	// Cropped names allowlisted keys dropped to fit the publisher's size limit. Their values are unknown.
	Cropped MetadataSet
}

// Knows reports whether m carries every baseline field and the value, or the absence, of everything set names.
// A nil m knows nothing.
func (m *Metadata) Knows(set MetadataSet) bool {
	if m == nil || m.Present != BaselineAll {
		return false
	}
	if !set.SatisfiedBy(m.Allowlist.Union(DefaultMetadata())) {
		return false
	}
	cropped := overlaps(set.Labels, m.Cropped.Labels) || overlaps(set.Annotations, m.Cropped.Annotations) ||
		(set.Finalizers && m.Cropped.Finalizers)
	return !cropped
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
