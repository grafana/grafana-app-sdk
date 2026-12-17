// Package v3 defines the clients a host uses to call plugin protocol v3
// services. They are the plugin SDK's clients (package
// github.com/grafana/grafana-plugin-sdk-go/v3/plugin/grpcplugin), and go fix
// -inline moves callers to them.
//
// Unlike protocol v2, v3 requests carry no plugin context (the plugin's
// instance settings), and plugins serve every tenant from one process, so
// implementations must be safe for multi-tenant use.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
package v3

import (
	sdkgrpcplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin/grpcplugin"
)

// AdmissionClient is [sdkgrpcplugin.AdmissionClient].
//
//go:fix inline
type AdmissionClient = sdkgrpcplugin.AdmissionClient

// ConversionClient is [sdkgrpcplugin.ConversionClient].
//
//go:fix inline
type ConversionClient = sdkgrpcplugin.ConversionClient

// RouteClient is [sdkgrpcplugin.RouteClient].
//
//go:fix inline
type RouteClient = sdkgrpcplugin.RouteClient

// DataClient is [sdkgrpcplugin.DataClient].
//
//go:fix inline
type DataClient = sdkgrpcplugin.DataClient

// Client is [sdkgrpcplugin.Client]. It also calls the plugin SDK's health and
// metrics services; embed [sdkgrpcplugin.UnimplementedClient] in an
// implementation that does not serve them.
//
//go:fix inline
type Client = sdkgrpcplugin.Client
