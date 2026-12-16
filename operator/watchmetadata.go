package operator

import (
	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/resourcebus"
)

// MetadataSet names the label and annotation keys, and the finalizer list, a watch channel carries or a kind's
// handlers read, on top of the baseline. See resourcebus.MetadataSet.
//
// Experimental: this API may change in a minor release.
type MetadataSet = resourcebus.MetadataSet

// IgnoresIdentity reports whether an identity add or update that carried md can be left out, by Ignore or by
// IgnoreUnchanged against previous. current is the identity object with md applied. Neither runs unless md has the
// whole baseline and knows everything in Metadata, because a missing value means "fetch the object", not "empty".
func (l WatchLiveOptions) IgnoresIdentity(previous, current resource.Object, md *resourcebus.Metadata) bool {
	return ignoresIdentity(l.Metadata, md, l.Ignore, l.IgnoreUnchanged, previous, current)
}

// IgnoresIdentity is WatchLiveOptions.IgnoresIdentity for a resync pass.
func (r WatchResyncOptions) IgnoresIdentity(previous, current resource.Object, md *resourcebus.Metadata) bool {
	return ignoresIdentity(r.Metadata, md, r.Ignore, r.IgnoreUnchanged, previous, current)
}

func ignoresIdentity(declared MetadataSet, md *resourcebus.Metadata, ignore WatchIgnoreFunc,
	unchanged WatchUnchangedFunc, previous, current resource.Object) bool {
	if !md.Knows(declared) {
		return false
	}
	return ignore.Ignores(current) || unchanged.Unchanged(previous, current)
}
