// Package appadapter implements the process-wide grafana.plugin.v3 services
// (admission, conversion, and routes) in terms of an app-sdk App, and binds any
// data and diagnostics services the App implements. These services are
// registered once per plugin process via grpcplugin.ServeOpts.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
package appadapter

import (
	"github.com/grafana/authlib/authn"
	plugin "github.com/hashicorp/go-plugin"

	"github.com/grafana/grafana-app-sdk/app"
	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
	"github.com/grafana/grafana-app-sdk/plugin/grpcplugin"
)

// New creates the app service adapters, binds any data and diagnostics services,
// and returns the plugin.PluginSet for use in the plugin backend ManageOpts.
// The authenticator verifies each request's access token (see
// grpcplugin.ServeOpts.Authenticator). If it is nil, requests other than
// CollectMetrics are rejected.
//
//	ManageOpts{ExtraPlugins: appadapter.New(a, authenticator)}
func New(a app.App, authenticator authn.Authenticator) plugin.PluginSet {
	opts := ServeOpts(a)
	opts.Authenticator = authenticator
	return opts.PluginSet()
}

// ServeOpts returns grpcplugin.ServeOpts serving the admission, conversion, and
// route adapters for a, plus any DataServiceServer or DiagnosticsServiceServer
// implemented by a. Callers must set its Authenticator, or explicitly skip
// authentication. CollectMetrics does not require authentication.
func ServeOpts(a app.App) grpcplugin.ServeOpts {
	opts := grpcplugin.ServeOpts{
		RouteServer:      NewRouteAdapter(a),
		AdmissionServer:  NewAdmissionAdapter(a),
		ConversionServer: NewConversionAdapter(a),
	}
	if data, ok := a.(pluginv3.DataServiceServer); ok {
		opts.DataServer = data
	}
	if diagnostics, ok := a.(pluginv3.DiagnosticsServiceServer); ok {
		opts.DiagnosticsServer = diagnostics
	}
	return opts
}
