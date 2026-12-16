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
			needs: MetadataSet{Labels: []string{"app"}},
			want:  MetadataSet{Labels: []string{"app"}},
		},
		{
			name:      "an announcement covering the needs leaves nothing",
			needs:     MetadataSet{Labels: []string{"app"}},
			announced: MetadataSet{Labels: []string{"app", "tier"}},
		},
		{
			name: "a partial announcement leaves the uncovered keys",
			needs: MetadataSet{
				Labels:      []string{"app", "tier"},
				Annotations: []string{"myapp/paused"},
				Finalizers:  []string{"myapp/finalizer"},
			},
			announced: MetadataSet{Labels: []string{"app"}, Finalizers: []string{"myapp/finalizer"}},
			want:      MetadataSet{Labels: []string{"tier"}, Annotations: []string{"myapp/paused"}},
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
	first := MetadataSet{Labels: []string{"app"}, Finalizers: []string{"appa/finalizer"}}
	second := MetadataSet{
		Labels:      []string{"app", "tier"},
		Annotations: []string{"appb/paused"},
		Finalizers:  []string{"appb/finalizer"},
	}

	assert.Equal(t, MetadataSet{
		Labels:      []string{"app", "tier"},
		Annotations: []string{"appb/paused"},
		Finalizers:  []string{"appa/finalizer", "appb/finalizer"},
	}, first.Union(second))
	assert.Equal(t, []string{"app"}, first.Labels, "the receiver is not modified")
}

func TestMetadataSet_String(t *testing.T) {
	assert.Equal(t, "labels.app, annotations.myapp/paused, finalizers.myapp/finalizer", MetadataSet{
		Labels:      []string{"app"},
		Annotations: []string{"myapp/paused"},
		Finalizers:  []string{"myapp/finalizer"},
	}.String())
	assert.Empty(t, MetadataSet{}.String())
}

func TestMetadata_Knows(t *testing.T) {
	paused := MetadataSet{Annotations: []string{"myapp/paused"}}

	assert.False(t, (*Metadata)(nil).Knows(MetadataSet{}), "no metadata means even the baseline is unknown")
	assert.True(t, (&Metadata{}).Knows(MetadataSet{}), "the baseline alone")
	assert.True(t, (&Metadata{}).Knows(paused), "allowlisted and not cropped: known to be unset")
	assert.True(t, (&Metadata{Annotations: map[string]string{"myapp/paused": "true"}}).Knows(paused))
	assert.False(t, (&Metadata{Cropped: paused}).Knows(paused), "cropped is unknown")
	assert.True(t, (&Metadata{Cropped: MetadataSet{Labels: []string{"myapp/paused"}}}).Knows(paused),
		"cropping a label does not hide the annotation of the same name")
}
