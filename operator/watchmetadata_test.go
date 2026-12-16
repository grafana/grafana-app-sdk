package operator

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

func TestWatchLiveOptions_IgnoresIdentity(t *testing.T) {
	paused := MetadataSet{Annotations: []string{"myapp/paused"}}
	live := WatchLiveOptions{
		Detail:   WatchDetailIdentity,
		Metadata: paused,
		Ignore: func(current resource.Object) bool {
			return current.GetAnnotations()["myapp/paused"] == "true"
		},
	}
	pausedObj := func() *resource.UntypedObject {
		obj := watchIgnoreObj("5", 1)
		obj.SetAnnotations(map[string]string{"myapp/paused": "true"})
		return obj
	}

	assert.True(t, live.IgnoresIdentity(nil, pausedObj(), &resourcebus.Metadata{}))
	assert.False(t, live.IgnoresIdentity(nil, pausedObj(), nil), "unknown metadata is delivered")
	assert.False(t, live.IgnoresIdentity(nil, pausedObj(), &resourcebus.Metadata{Cropped: paused}),
		"a cropped declared key is delivered")
	assert.True(t, live.IgnoresIdentity(nil, pausedObj(),
		&resourcebus.Metadata{Cropped: MetadataSet{Labels: []string{"undeclared"}}}),
		"cropping an undeclared key does not matter")
	assert.False(t, live.IgnoresIdentity(nil, deleting(pausedObj()), &resourcebus.Metadata{}),
		"a deletion is delivered")
}

func TestWatchResyncOptions_IgnoresIdentity(t *testing.T) {
	resync := WatchResyncOptions{Detail: WatchDetailIdentity, IgnoreUnchanged: SameGeneration}
	previous, current := watchIgnoreObj("5", 1), watchIgnoreObj("6", 1)

	assert.True(t, resync.IgnoresIdentity(previous, current, &resourcebus.Metadata{}))
	assert.False(t, resync.IgnoresIdentity(previous, current, nil), "without the baseline, generation is unknown")
}
