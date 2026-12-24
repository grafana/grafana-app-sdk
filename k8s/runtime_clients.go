package k8s

import (
	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/resource"
)

// RuntimeClients returns the Runtime's ClientGenerator. When the runner did not share one, it creates a
// ClientRegistry from the Runtime's KubeConfig, registers its metrics on the Runtime's Registerer, and stores it
// on the Runtime so later calls return the same registry.
//
// Experimental: this API may change in a minor release.
func RuntimeClients(rt *app.Runtime) (resource.ClientGenerator, error) {
	if rt.Clients != nil {
		return rt.Clients, nil
	}
	registry := NewClientRegistry(rt.KubeConfig, DefaultClientConfig())
	if rt.Registerer != nil {
		for _, c := range registry.PrometheusCollectors() {
			if err := rt.Registerer.Register(c); err != nil {
				return nil, err
			}
		}
	}
	rt.Clients = registry
	return registry, nil
}
