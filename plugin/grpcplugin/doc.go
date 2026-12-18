// Package grpcplugin connects plugin protocol v3 services to go-plugin.
//
// The services and clients are the plugin SDK's (package
// github.com/grafana/grafana-plugin-sdk-go/v3/plugin/grpcplugin), which checks
// each request's API group, version and namespaces against the caller's
// verified access token, and exchanges the caller's token on the host side.
// ServeOpts.PluginSet registers them with go-plugin for a plugin served by
// plugin SDK v0's backend.Manage, whose interceptors verify the token first.
// plugin.Run in this module does not use it: it serves an App with the plugin
// SDK v3's plugin.RunOpts.Run.
// The client functions here call the plugin SDK's, and go fix -inline moves
// callers to them.
//
// Experimental: Plugin protocol v3 is a work in progress. Its APIs and wire
// format may change or be removed without notice. Use it only for
// experimentation.
package grpcplugin
