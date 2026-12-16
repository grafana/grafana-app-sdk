package operator

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWatchOptions_MissingMetadata(t *testing.T) {
	live := func(detail WatchDetail, metadata MetadataSet) WatchOptions {
		return WatchOptions{Live: &WatchLiveOptions{Detail: detail, Metadata: metadata}}
	}
	paused := MetadataSet{Annotations: []string{"myapp/paused"}, Finalizers: true}

	tests := []struct {
		name     string
		need     WatchOptions
		provided WatchOptions
		want     []string
	}{
		{
			name:     "an identity mechanism announcing what the kind reads has no gap",
			need:     live(WatchDetailIdentity, paused),
			provided: live(WatchDetailIdentity, MetadataSet{Annotations: []string{"myapp/paused", "x"}, Finalizers: true}),
		},
		{
			name:     "an identity mechanism announcing part of it names the rest",
			need:     live(WatchDetailIdentity, paused),
			provided: live(WatchDetailIdentity, MetadataSet{Finalizers: true}),
			want:     []string{"Live: annotations.myapp/paused"},
		},
		{
			name:     "default metadata needs no announcement",
			need:     live(WatchDetailIdentity, MetadataSet{Annotations: []string{"grafana.app/folder"}}),
			provided: live(WatchDetailIdentity, MetadataSet{}),
		},
		{
			name:     "whole metadata carries everything",
			need:     live(WatchDetailIdentity, paused),
			provided: live(WatchDetailMetadata, MetadataSet{}),
		},
		{
			name:     "a whole object carries everything",
			need:     live(WatchDetailIdentity, paused),
			provided: WatchOptions{},
		},
		{
			name: "an identity resync is held to what the live channel declared",
			need: live(WatchDetailIdentity, paused),
			provided: WatchOptions{
				Live:   &WatchLiveOptions{},
				Resync: &WatchResyncOptions{Detail: WatchDetailIdentity},
			},
			want: []string{"Resync: annotations.myapp/paused, finalizers"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.need.MissingMetadata(tt.provided))
		})
	}
}

// A gap is a warning, not a refusal: deliveries still arrive and handlers fetch what they need.
func TestWatchOptions_MetadataGapDoesNotRefuse(t *testing.T) {
	need := WatchOptions{Live: &WatchLiveOptions{
		Detail:   WatchDetailIdentity,
		Metadata: MetadataSet{Annotations: []string{"myapp/paused"}},
	}}
	provided := WatchOptions{Live: &WatchLiveOptions{Detail: WatchDetailIdentity}}

	assert.True(t, need.SatisfiedBy(provided))
	assert.Empty(t, need.RefusedDeliveries(provided))
}

func TestWatchOptions_WithDefaults_Metadata(t *testing.T) {
	metadata := MetadataSet{Labels: []string{"app"}}
	defaulted := WatchOptions{
		Live:   &WatchLiveOptions{Metadata: metadata},
		Resync: &WatchResyncOptions{Metadata: metadata},
	}.WithDefaults()
	assert.Equal(t, metadata, defaulted.Live.Metadata)
	assert.Equal(t, metadata, defaulted.Resync.Metadata)
}

func TestWatchOptions_String_Metadata(t *testing.T) {
	assert.Equal(t, "live=identity/all+(annotations.myapp/paused) resync=none",
		WatchOptions{Live: &WatchLiveOptions{
			Detail:   WatchDetailIdentity,
			Metadata: MetadataSet{Annotations: []string{"myapp/paused"}},
		}}.String())
}
