package operator

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWatchOptions_SatisfiedBy_Metadata(t *testing.T) {
	needs := func(detail WatchDetail, metadata WatchMetadata) WatchOptions {
		return WatchOptions{Live: &WatchLiveOptions{Detail: detail, Metadata: metadata}}
	}
	paused := WatchMetadata{Annotations: []string{"myapp/paused"}, Generation: true}

	tests := []struct {
		name     string
		need     WatchOptions
		provided WatchOptions
		want     bool
	}{
		{
			name:     "an identity mechanism announcing what the predicate reads satisfies it",
			need:     needs(WatchDetailIdentity, paused),
			provided: needs(WatchDetailIdentity, WatchMetadata{Annotations: []string{"myapp/paused", "x"}, Generation: true}),
			want:     true,
		},
		{
			name:     "an identity mechanism announcing nothing does not",
			need:     needs(WatchDetailIdentity, paused),
			provided: needs(WatchDetailIdentity, WatchMetadata{}),
			want:     false,
		},
		{
			name:     "an identity mechanism announcing only part of it does not",
			need:     needs(WatchDetailIdentity, paused),
			provided: needs(WatchDetailIdentity, WatchMetadata{Generation: true}),
			want:     false,
		},
		{
			name:     "whole metadata carries every key without announcing any",
			need:     needs(WatchDetailIdentity, paused),
			provided: needs(WatchDetailMetadata, WatchMetadata{}),
			want:     true,
		},
		{
			name:     "a whole object carries every key without announcing any",
			need:     needs(WatchDetailIdentity, paused),
			provided: WatchOptions{},
			want:     true,
		},
		{
			name:     "a need which reads no metadata is satisfied by an identity mechanism",
			need:     needs(WatchDetailIdentity, WatchMetadata{}),
			provided: needs(WatchDetailIdentity, WatchMetadata{}),
			want:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.need.SatisfiedBy(tt.provided))
		})
	}
}

func TestWatchOptions_RefusedDeliveries_Metadata(t *testing.T) {
	need := WatchOptions{Live: &WatchLiveOptions{
		Detail:   WatchDetailIdentity,
		Metadata: WatchMetadata{Annotations: []string{"myapp/paused"}, Finalizers: []string{"myapp/finalizer"}},
	}}

	t.Run("a shared identity mechanism announcing less is refused, naming the keys", func(t *testing.T) {
		refused := need.RefusedDeliveries(WatchOptions{Live: &WatchLiveOptions{
			Detail:   WatchDetailIdentity,
			Metadata: WatchMetadata{Finalizers: []string{"myapp/finalizer"}},
		}})
		assert.Equal(t, []string{"Live deliveries which do not announce annotations.myapp/paused"}, refused)
	})

	t.Run("a mechanism carrying whole objects is not refused", func(t *testing.T) {
		assert.Empty(t, need.RefusedDeliveries(WatchOptions{}))
	})

	t.Run("a resync carrying whole objects is not refused", func(t *testing.T) {
		assert.Empty(t, need.RefusedDeliveries(WatchOptions{Resync: &WatchResyncOptions{}}))
	})

	t.Run("an identity resync announcing nothing is held to what the live channel declared", func(t *testing.T) {
		refused := need.RefusedDeliveries(WatchOptions{Resync: &WatchResyncOptions{Detail: WatchDetailIdentity}})
		assert.Equal(t,
			[]string{"Resync deliveries which do not announce annotations.myapp/paused, finalizers.myapp/finalizer"},
			refused)
	})
}

func TestWatchOptions_SatisfiedBy_ResyncMetadata(t *testing.T) {
	need := WatchOptions{Resync: &WatchResyncOptions{
		Detail:   WatchDetailIdentity,
		Metadata: WatchMetadata{Labels: []string{"app"}},
	}}

	t.Run("an identity resync announcing the key satisfies it", func(t *testing.T) {
		assert.True(t, need.SatisfiedBy(WatchOptions{Resync: &WatchResyncOptions{
			Detail:   WatchDetailIdentity,
			Metadata: WatchMetadata{Labels: []string{"app"}},
		}}))
	})

	t.Run("an identity resync announcing nothing does not", func(t *testing.T) {
		assert.False(t, need.SatisfiedBy(WatchOptions{Resync: &WatchResyncOptions{Detail: WatchDetailIdentity}}))
	})

	t.Run("a resync listing whole objects does", func(t *testing.T) {
		assert.True(t, need.SatisfiedBy(WatchOptions{Resync: &WatchResyncOptions{}}))
	})
}

func TestWatchOptions_WithDefaults_Metadata(t *testing.T) {
	metadata := WatchMetadata{Labels: []string{"app"}}
	defaulted := WatchOptions{
		Live:   &WatchLiveOptions{Metadata: metadata},
		Resync: &WatchResyncOptions{Metadata: metadata},
	}.WithDefaults()
	assert.Equal(t, metadata, defaulted.Live.Metadata)
	assert.Equal(t, metadata, defaulted.Resync.Metadata)
}

func TestWatchOptions_String_Metadata(t *testing.T) {
	assert.Equal(t, "live=identity/all+(annotations.myapp/paused, generation) resync=none",
		WatchOptions{Live: &WatchLiveOptions{
			Detail:   WatchDetailIdentity,
			Metadata: WatchMetadata{Annotations: []string{"myapp/paused"}, Generation: true},
		}}.String())
}
