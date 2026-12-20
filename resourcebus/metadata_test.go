package resourcebus

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMetadataSet_Missing(t *testing.T) {
	tests := []struct {
		name      string
		needs     MetadataSet
		announced MetadataSet
		want      MetadataSet
	}{
		{
			name: "nothing needed is always satisfied",
		},
		{
			name:  "nothing announced leaves everything missing",
			needs: MetadataSet{Labels: []string{"app"}, Finalizers: true},
			want:  MetadataSet{Labels: []string{"app"}, Finalizers: true},
		},
		{
			name:      "an announcement covering the needs leaves nothing",
			needs:     MetadataSet{Labels: []string{"app"}, Finalizers: true},
			announced: MetadataSet{Labels: []string{"app", "tier"}, Finalizers: true},
		},
		{
			name: "a partial announcement leaves the uncovered keys",
			needs: MetadataSet{
				Labels:      []string{"app", "tier"},
				Annotations: []string{"myapp/paused"},
				Finalizers:  true,
			},
			announced: MetadataSet{Labels: []string{"app"}},
			want:      MetadataSet{Labels: []string{"tier"}, Annotations: []string{"myapp/paused"}, Finalizers: true},
		},
		{
			name:      "a label key does not cover the same annotation key",
			needs:     MetadataSet{Annotations: []string{"app"}},
			announced: MetadataSet{Labels: []string{"app"}},
			want:      MetadataSet{Annotations: []string{"app"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.needs.Missing(tt.announced))
			assert.Equal(t, tt.want.IsZero(), tt.needs.SatisfiedBy(tt.announced))
		})
	}
}

func TestMetadataSet_Union(t *testing.T) {
	first := MetadataSet{Labels: []string{"app"}}
	second := MetadataSet{Labels: []string{"app", "tier"}, Annotations: []string{"appb/paused"}, Finalizers: true}

	assert.Equal(t, MetadataSet{
		Labels:      []string{"app", "tier"},
		Annotations: []string{"appb/paused"},
		Finalizers:  true,
	}, first.Union(second))
	assert.Equal(t, []string{"app"}, first.Labels, "the receiver is not modified")
}

func TestMetadataSet_String(t *testing.T) {
	assert.Equal(t, "labels.app, annotations.myapp/paused, finalizers", MetadataSet{
		Labels:      []string{"app"},
		Annotations: []string{"myapp/paused"},
		Finalizers:  true,
	}.String())
	assert.Empty(t, MetadataSet{}.String())
}

func TestMetadata_Knows(t *testing.T) {
	paused := MetadataSet{Annotations: []string{"myapp/paused"}}
	withBaseline := func(md Metadata) *Metadata {
		md.Present = BaselineAll
		return &md
	}

	assert.False(t, (*Metadata)(nil).Knows(MetadataSet{}), "no metadata means even the baseline is unknown")
	assert.True(t, withBaseline(Metadata{}).Knows(MetadataSet{}), "the baseline alone")
	assert.False(t, (&Metadata{Present: BaselineGeneration | BaselineDeletionTimestamp}).Knows(MetadataSet{}),
		"a baseline field not marked present is unknown, not zero")

	assert.True(t, withBaseline(Metadata{Allowlist: paused}).Knows(paused), "allowlisted and absent: known unset")
	assert.True(t, withBaseline(Metadata{Allowlist: paused, Annotations: map[string]string{"myapp/paused": "true"}}).
		Knows(paused))
	assert.False(t, withBaseline(Metadata{}).Knows(paused), "a key outside the allowlist is unknown")
	assert.True(t, withBaseline(Metadata{}).Knows(MetadataSet{Annotations: []string{"grafana.app/folder"}}),
		"default metadata needs no allowlist")
	assert.False(t, withBaseline(Metadata{Allowlist: paused, Cropped: paused}).Knows(paused), "cropped is unknown")
	assert.True(t, withBaseline(Metadata{Allowlist: paused, Cropped: MetadataSet{Labels: []string{"myapp/paused"}}}).
		Knows(paused), "cropping a label does not hide the annotation of the same name")

	finalizers := MetadataSet{Finalizers: true}
	assert.True(t, withBaseline(Metadata{Allowlist: finalizers}).Knows(finalizers))
	assert.False(t, withBaseline(Metadata{}).Knows(finalizers), "finalizers are sent only when the kind opts in")
	assert.False(t, withBaseline(Metadata{Allowlist: finalizers, Cropped: finalizers}).Knows(finalizers))
}
