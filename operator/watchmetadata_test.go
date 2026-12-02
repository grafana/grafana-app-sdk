package operator

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWatchMetadata_Missing(t *testing.T) {
	tests := []struct {
		name      string
		needs     WatchMetadata
		announced WatchMetadata
		want      WatchMetadata
	}{
		{
			name: "nothing needed is always satisfied",
		},
		{
			name:  "nothing announced leaves everything missing",
			needs: WatchMetadata{Labels: []string{"app"}, Generation: true},
			want:  WatchMetadata{Labels: []string{"app"}, Generation: true},
		},
		{
			name:      "an announcement which covers the needs leaves nothing",
			needs:     WatchMetadata{Labels: []string{"app"}, DeletionTimestamp: true},
			announced: WatchMetadata{Labels: []string{"app", "tier"}, Generation: true, DeletionTimestamp: true},
		},
		{
			name: "a partial announcement leaves the uncovered parts",
			needs: WatchMetadata{
				Labels:            []string{"app", "tier"},
				Annotations:       []string{"myapp/paused"},
				Finalizers:        []string{"myapp/finalizer"},
				Generation:        true,
				CreationTimestamp: true,
				DeletionTimestamp: true,
			},
			announced: WatchMetadata{
				Labels:     []string{"app"},
				Finalizers: []string{"myapp/finalizer"},
				Generation: true,
			},
			want: WatchMetadata{
				Labels:            []string{"tier"},
				Annotations:       []string{"myapp/paused"},
				CreationTimestamp: true,
				DeletionTimestamp: true,
			},
		},
		{
			name:      "an announcement of a different finalizer does not cover this one",
			needs:     WatchMetadata{Finalizers: []string{"myapp/finalizer"}},
			announced: WatchMetadata{Finalizers: []string{"otherapp/finalizer"}},
			want:      WatchMetadata{Finalizers: []string{"myapp/finalizer"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			missing := tt.needs.Missing(tt.announced)
			assert.Equal(t, tt.want, missing)
			assert.Equal(t, tt.want.IsZero(), tt.needs.SatisfiedBy(tt.announced))
		})
	}
}

func TestWatchMetadata_Union(t *testing.T) {
	first := WatchMetadata{
		Labels:     []string{"app"},
		Finalizers: []string{"appa/finalizer"},
		Generation: true,
	}
	second := WatchMetadata{
		Labels:            []string{"app", "tier"},
		Annotations:       []string{"appb/paused"},
		Finalizers:        []string{"appb/finalizer"},
		DeletionTimestamp: true,
	}

	assert.Equal(t, WatchMetadata{
		Labels:            []string{"app", "tier"},
		Annotations:       []string{"appb/paused"},
		Finalizers:        []string{"appa/finalizer", "appb/finalizer"},
		Generation:        true,
		DeletionTimestamp: true,
	}, first.Union(second))
}

func TestWatchMetadata_IsZero(t *testing.T) {
	assert.True(t, WatchMetadata{}.IsZero())
	assert.False(t, WatchMetadata{Labels: []string{"app"}}.IsZero())
	assert.False(t, WatchMetadata{Annotations: []string{"a"}}.IsZero())
	assert.False(t, WatchMetadata{Finalizers: []string{"f"}}.IsZero())
	assert.False(t, WatchMetadata{Generation: true}.IsZero())
	assert.False(t, WatchMetadata{CreationTimestamp: true}.IsZero())
	assert.False(t, WatchMetadata{DeletionTimestamp: true}.IsZero())
}

func TestWatchMetadata_String(t *testing.T) {
	assert.Equal(t, "labels.app, annotations.myapp/paused, finalizers.myapp/finalizer, generation, deletionTimestamp",
		WatchMetadata{
			Labels:            []string{"app"},
			Annotations:       []string{"myapp/paused"},
			Finalizers:        []string{"myapp/finalizer"},
			Generation:        true,
			DeletionTimestamp: true,
		}.String())
	assert.Equal(t, "", WatchMetadata{}.String())
}
