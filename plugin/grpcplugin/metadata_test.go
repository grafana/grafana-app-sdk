package grpcplugin

import (
	"context"
	"net"
	"testing"

	"github.com/grafana/authlib/authn"
	"github.com/grafana/authlib/types"
	plugin "github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

type staticMetadataServer struct {
	plugin *pluginv3.PluginMetadata
}

func (s staticMetadataServer) GetMetadata(context.Context, *pluginv3.GetMetadataRequest) (*pluginv3.GetMetadataResponse, error) {
	resp := &pluginv3.GetMetadataResponse{}
	resp.SetPlugins([]*pluginv3.PluginMetadata{proto.CloneOf(s.plugin)})
	return resp, nil
}

func testPlugin() *pluginv3.PluginMetadata {
	p := &pluginv3.PluginMetadata{}
	p.SetPluginId("my-app")
	p.SetVersion("1.2.3")
	p.SetPluginJson([]byte(`{"id":"my-app"}`))
	p.SetManifests([][]byte{[]byte(`{"kind":"AppManifest"}`)})
	return p
}

// metadataClient serves opts' plugin set, with interceptor in front of it, and
// returns a client for its MetadataService.
func metadataClient(t *testing.T, opts ServeOpts, interceptor grpc.UnaryServerInterceptor) pluginv3.MetadataServiceClient {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(grpc.UnaryInterceptor(interceptor))
	for _, p := range opts.PluginSet() {
		require.NoError(t, p.(plugin.GRPCPlugin).GRPCServer(nil, server))
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return pluginv3.NewMetadataServiceClient(conn)
}

func passThrough(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	return handler(ctx, req)
}

func TestMetadataService(t *testing.T) {
	client := metadataClient(t, ServeOpts{
		RouteServer:                UnimplementedV3Server{},
		MetadataServer:             staticMetadataServer{plugin: testPlugin()},
		InsecureSkipAuthentication: true,
	}, passThrough)

	resp, err := client.GetMetadata(context.Background(), &pluginv3.GetMetadataRequest{})
	require.NoError(t, err)
	require.Len(t, resp.GetPlugins(), 1)
	got := resp.GetPlugins()[0]

	assert.Equal(t, "my-app", got.GetPluginId())
	assert.Equal(t, "1.2.3", got.GetVersion())
	// The services registered on the server, without the metadata service itself.
	assert.Equal(t, []string{
		"grafana.plugin.v3.AdmissionService",
		"grafana.plugin.v3.ConversionService",
		"grafana.plugin.v3.RouteService",
	}, got.GetServices())
	assert.Equal(t, MetadataHash(got), got.GetHash())
	assert.Len(t, got.GetHash(), 64)

	changed := proto.CloneOf(got)
	changed.SetVersion("1.2.4")
	assert.NotEqual(t, got.GetHash(), MetadataHash(changed))
}

func TestMetadataServiceKeepsGivenServices(t *testing.T) {
	p := testPlugin()
	p.SetServices([]string{"pluginv2.Resource"})
	client := metadataClient(t, ServeOpts{
		MetadataServer:             staticMetadataServer{plugin: p},
		InsecureSkipAuthentication: true,
	}, passThrough)

	resp, err := client.GetMetadata(context.Background(), &pluginv3.GetMetadataRequest{})
	require.NoError(t, err)
	assert.Equal(t, []string{"pluginv2.Resource"}, resp.GetPlugins()[0].GetServices())
}

func TestMetadataServiceAuthentication(t *testing.T) {
	authenticator := authn.NewAccessTokenAuthenticator(authn.NewUnsafeAccessTokenVerifier(authn.VerifierConfig{}))
	withCaller := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		info := authn.NewAccessTokenAuthInfo(authn.Claims[authn.AccessTokenClaims]{Subject: "access-policy:plugin-manifests"})
		return handler(types.WithAuthInfo(ctx, info), req)
	}

	for _, tt := range []struct {
		name        string
		opts        ServeOpts
		interceptor grpc.UnaryServerInterceptor
		wantCode    codes.Code
	}{
		{name: "verified caller", opts: ServeOpts{Authenticator: authenticator}, interceptor: withCaller, wantCode: codes.OK},
		{name: "no caller", opts: ServeOpts{Authenticator: authenticator}, interceptor: passThrough, wantCode: codes.Unauthenticated},
		{name: "no authenticator", opts: ServeOpts{}, interceptor: passThrough, wantCode: codes.FailedPrecondition},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.opts.MetadataServer = staticMetadataServer{plugin: testPlugin()}
			client := metadataClient(t, tt.opts, tt.interceptor)
			_, err := client.GetMetadata(context.Background(), &pluginv3.GetMetadataRequest{})
			require.Equal(t, tt.wantCode, status.Code(err), err)
		})
	}
}
