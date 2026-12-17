package grpcplugin

import (
	sdkgrpcplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin/grpcplugin"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

// ClientV3Options is [sdkgrpcplugin.ClientV3Options].
//
//go:fix inline
type ClientV3Options = sdkgrpcplugin.ClientV3Options

// ClientPluginSet calls [sdkgrpcplugin.ClientPluginSet].
//
//go:fix inline
func ClientPluginSet() plugin.PluginSet {
	return sdkgrpcplugin.ClientPluginSet()
}

// NewClientV3 calls [sdkgrpcplugin.NewClientV3].
//
//go:fix inline
func NewClientV3(rpcClient plugin.ClientProtocol, opts sdkgrpcplugin.ClientV3Options) (sdkgrpcplugin.Client, error) {
	return sdkgrpcplugin.NewClientV3(rpcClient, opts)
}

// NewClientV3FromConn calls [sdkgrpcplugin.NewClientV3FromConn].
//
//go:fix inline
func NewClientV3FromConn(conn grpc.ClientConnInterface, opts sdkgrpcplugin.ClientV3Options) (sdkgrpcplugin.Client, error) {
	return sdkgrpcplugin.NewClientV3FromConn(conn, opts)
}

// WithAuthentication calls [sdkgrpcplugin.WithAuthentication].
//
//go:fix inline
func WithAuthentication(next sdkgrpcplugin.Client, opts sdkgrpcplugin.ClientV3Options) (sdkgrpcplugin.Client, error) {
	return sdkgrpcplugin.WithAuthentication(next, opts)
}
