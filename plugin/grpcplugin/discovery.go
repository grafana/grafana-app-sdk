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

// authenticatedDiscoveryServer requires an authenticated caller. Listing the
// manifests names no group or namespace, so a valid access token for the
// plugin is enough.
type authenticatedDiscoveryServer struct {
	pluginv3.DiscoveryServiceServer
	auth serverAuth
}

func (s *authenticatedDiscoveryServer) ListManifests(ctx context.Context, req *pluginv3.ListManifestsRequest) (*pluginv3.ListManifestsResponse, error) {
	if _, err := s.auth.authenticated(ctx); err != nil {
		return nil, err
	}
	return s.DiscoveryServiceServer.ListManifests(ctx, req)
}
