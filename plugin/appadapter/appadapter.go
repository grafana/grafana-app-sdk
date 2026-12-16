// Package appadapter implements the process-wide grafana.plugin.v3 services
// (admission, conversion, and routes) in terms of an app-sdk App, and binds the
// data service if the App implements it. These services are
// registered once per plugin process via grpcplugin.ServeOpts.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
package appadapter

import (
	"github.com/grafana/authlib/authn"
	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	plugin "github.com/hashicorp/go-plugin"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/plugin/grpcplugin"
)

// New creates the app service adapters, binds the data service if the App
// implements it, and returns the plugin.PluginSet for use in the plugin backend ManageOpts.
// The authenticator verifies each request's access token (see
// grpcplugin.ServeOpts.Authenticator). If it is nil, requests are rejected.
//
//	ManageOpts{ExtraPlugins: appadapter.New(a, authenticator)}
func New(a app.App, authenticator authn.Authenticator) plugin.PluginSet {
	opts := ServeOpts(a)
	opts.Authenticator = authenticator
	return opts.PluginSet()
}

// ServeOpts returns grpcplugin.ServeOpts serving the admission, conversion, and
// route adapters for a, plus a's DataServiceServer if it implements one.
// Callers must set its Authenticator, or explicitly skip authentication.
func ServeOpts(a app.App) grpcplugin.ServeOpts {
	opts := grpcplugin.ServeOpts{
		RouteServer:      NewRouteAdapter(a),
		AdmissionServer:  NewAdmissionAdapter(a),
		ConversionServer: NewConversionAdapter(a),
	}
	if data, ok := a.(pluginproto.DataServiceServer); ok {
		opts.DataServer = data
	}
	return opts
}
