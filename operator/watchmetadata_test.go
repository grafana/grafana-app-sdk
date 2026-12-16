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
	known := &resourcebus.Metadata{Present: resourcebus.BaselineAll, Allowlist: paused}

	assert.True(t, live.IgnoresIdentity(nil, pausedObj(), known))
	assert.False(t, live.IgnoresIdentity(nil, pausedObj(), nil), "unknown metadata is delivered")
	assert.False(t, live.IgnoresIdentity(nil, pausedObj(),
		&resourcebus.Metadata{Present: resourcebus.BaselineAll, Allowlist: paused, Cropped: paused}),
		"a cropped declared key is delivered")
	assert.False(t, live.IgnoresIdentity(nil, pausedObj(), &resourcebus.Metadata{Present: resourcebus.BaselineAll}),
		"a declared key outside the allowlist is delivered")
	assert.False(t, live.IgnoresIdentity(nil, pausedObj(), &resourcebus.Metadata{Allowlist: paused}),
		"without the baseline it is delivered")
	assert.False(t, live.IgnoresIdentity(nil, deleting(pausedObj()), known), "a deletion is delivered")
}

func TestWatchResyncOptions_IgnoresIdentity(t *testing.T) {
	resync := WatchResyncOptions{Detail: WatchDetailIdentity, IgnoreUnchanged: SameGeneration}
	previous, current := watchIgnoreObj("5", 1), watchIgnoreObj("6", 1)

	assert.True(t, resync.IgnoresIdentity(previous, current, &resourcebus.Metadata{Present: resourcebus.BaselineAll}))
	assert.False(t, resync.IgnoresIdentity(previous, current,
		&resourcebus.Metadata{Present: resourcebus.BaselineAll &^ resourcebus.BaselineGeneration}),
		"an unknown generation cannot be compared")
}
