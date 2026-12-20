// Package appadapter connects app-sdk Apps and grafana.plugin.v3 handlers.
//
// [Handlers] and [ServeOpts] serve an App over the v3 services (admission,
// conversion and routes), and bind any data and health services the App
// implements. [NewApp] goes the other way: it serves v3 handlers as an App,
// for hosts that install apps as app-sdk Apps, such as Grafana's embedded API
// server.
//
// [Runnable] adapts an App runner, including configured watchers and reconcilers,
// for the plugin SDK's RunOpts.Runnables. The app-sdk owns the watch clients; the
// plugin SDK owns startup, cancellation and health checks.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
package appadapter

import (
	"github.com/grafana/authlib/authn"
	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	sdkplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin"
	plugin "github.com/hashicorp/go-plugin"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/plugin/grpcplugin"
)

// New creates the app service adapters, binds the data and health services if
// the App implements them, and returns the plugin.PluginSet for use in the
// plugin backend ManageOpts. The authenticator verifies each request's access
// token (see grpcplugin.ServeOpts.Authenticator). If it is nil, requests are
// rejected.
//
//	ManageOpts{ExtraPlugins: appadapter.New(a, authenticator)}
func New(a app.App, authenticator authn.Authenticator) plugin.PluginSet {
	opts := ServeOpts(a)
	opts.Authenticator = authenticator
	return opts.PluginSet()
}

// Handlers returns the admission, conversion and route adapters for a, plus a's
// DataServiceServer and HealthServiceServer if it implements them. A host that
// serves grafana-plugin-sdk-go/v3 handlers, such as
// grpcplugin.NewInProcessClient in that module, serves a with them.
//
// If a was made by [NewApp], Handlers returns the handlers it was made from, so
// a host serves them directly: requests do not pass through a's Mutate,
// Validate, Convert or CallCustomRoute.
func Handlers(a app.App) sdkplugin.Handlers {
	if h, ok := a.(*handlersApp); ok {
		return h.handlers
	}
	handlers := sdkplugin.Handlers{
		CallRoute:  NewRouteAdapter(a),
		Admission:  NewAdmissionAdapter(a),
		Conversion: NewConversionAdapter(a),
	}
	if data, ok := a.(pluginproto.DataServiceServer); ok {
		handlers.QueryChunkedData = data
	}
	if health, ok := a.(pluginproto.HealthServiceServer); ok {
		handlers.CheckHealth = health
	}
	return handlers
}

// ServeOpts returns grpcplugin.ServeOpts serving the services of [Handlers],
// which are a's own handlers if a was made by [NewApp].
// Callers must set its Authenticator, or explicitly skip authentication.
func ServeOpts(a app.App) grpcplugin.ServeOpts {
	handlers := Handlers(a)
	return grpcplugin.ServeOpts{
		RouteServer:      handlers.CallRoute,
		AdmissionServer:  handlers.Admission,
		ConversionServer: handlers.Conversion,
		DataServer:       handlers.QueryChunkedData,
		HealthServer:     handlers.CheckHealth,
	}
}
