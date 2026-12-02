package metricsutil

import (
	"reflect"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
)

// DeduplicateCollectors removes repeated collectors in place, keeping the
// first occurrence. Collectors that cannot be compared are kept as supplied.
func DeduplicateCollectors(collectors []prometheus.Collector) []prometheus.Collector {
	if len(collectors) < 2 {
		return collectors
	}
	seen := make(map[prometheus.Collector]struct{}, len(collectors))
	return slices.DeleteFunc(collectors, func(collector prometheus.Collector) bool {
		if !reflect.ValueOf(collector).Comparable() {
			return false
		}
		_, duplicate := seen[collector]
		seen[collector] = struct{}{}
		return duplicate
	})
}
