package grpcplugin

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"slices"

	plugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

const pluginKeyMetadata = "v3-metadata"

// metadataGRPCPlugin registers a MetadataService that completes each plugin's
// services and hash from the gRPC server it is registered on.
type metadataGRPCPlugin struct {
	plugin.NetRPCUnsupportedPlugin
	server pluginv3.MetadataServiceServer
}

func (p *metadataGRPCPlugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	pluginv3.RegisterMetadataServiceServer(s, &describedMetadataServer{inner: p.server, grpcServer: s})
	return nil
}

func (*metadataGRPCPlugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return pluginv3.NewMetadataServiceClient(c), nil
}

// describedMetadataServer fills in, for each plugin the inner server returns
// with no services, the services registered on grpcServer, and then each
// plugin's hash. The services are read when a call arrives, so they include
// every service registered once the server started.
type describedMetadataServer struct {
	inner      pluginv3.MetadataServiceServer
	grpcServer *grpc.Server
}

func (s *describedMetadataServer) GetMetadata(ctx context.Context, req *pluginv3.GetMetadataRequest) (*pluginv3.GetMetadataResponse, error) {
	resp, err := s.inner.GetMetadata(ctx, req)
	if err != nil || resp == nil {
		return resp, err
	}
	services := servedServices(s.grpcServer)
	for _, p := range resp.GetPlugins() {
		if len(p.GetServices()) == 0 {
			p.SetServices(services)
		}
		p.SetHash(MetadataHash(p))
	}
	return resp, nil
}

// servedServices returns the sorted names of the services on s that serve
// plugin calls: all but the health and metadata services.
func servedServices(s *grpc.Server) []string {
	info := s.GetServiceInfo()
	names := make([]string, 0, len(info))
	for name := range info {
		if name == healthpb.Health_ServiceDesc.ServiceName || name == pluginv3.MetadataService_ServiceDesc.ServiceName {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// MetadataHash returns a hash of p's fields other than its hash, as hex.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func MetadataHash(p *pluginv3.PluginMetadata) string {
	h := sha256.New()
	writeField(h, []byte(p.GetPluginId()))
	writeField(h, []byte(p.GetVersion()))
	writeField(h, p.GetPluginJson())
	writeCount(h, len(p.GetManifests()))
	for _, m := range p.GetManifests() {
		writeField(h, m)
	}
	writeCount(h, len(p.GetServices()))
	for _, svc := range p.GetServices() {
		writeField(h, []byte(svc))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// writeField writes b with its length, so that fields can't run into each other.
func writeField(h hash.Hash, b []byte) {
	writeCount(h, len(b))
	_, _ = h.Write(b)
}

func writeCount(h hash.Hash, n int) {
	_, _ = h.Write(binary.BigEndian.AppendUint64(nil, uint64(n))) //nolint:gosec // lengths and counts are never negative
}

// authenticatedMetadataServer requires an authenticated caller. Metadata names
// no group or namespace, so a valid access token for the plugin is enough.
type authenticatedMetadataServer struct {
	pluginv3.MetadataServiceServer
	auth serverAuth
}

func (s *authenticatedMetadataServer) GetMetadata(ctx context.Context, req *pluginv3.GetMetadataRequest) (*pluginv3.GetMetadataResponse, error) {
	if _, err := s.auth.authenticated(ctx); err != nil {
		return nil, err
	}
	return s.MetadataServiceServer.GetMetadata(ctx, req)
}
