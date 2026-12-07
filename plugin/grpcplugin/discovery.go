package grpcplugin

import (
	"context"

	plugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

const pluginKeyDiscovery = "v3-discovery"

type discoveryGRPCPlugin struct {
	plugin.NetRPCUnsupportedPlugin
	server pluginv3.DiscoveryServiceServer
}

func (p *discoveryGRPCPlugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	pluginv3.RegisterDiscoveryServiceServer(s, p.server)
	return nil
}

func (*discoveryGRPCPlugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return pluginv3.NewDiscoveryServiceClient(c), nil
}
