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

	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

const testManifest = `{"apiVersion":"apps.grafana.app/v1alpha2","kind":"AppManifest","metadata":{"name":"myapp.ext.grafana.app"},"spec":{}}`

type staticDiscoveryServer struct{}

func (staticDiscoveryServer) ListManifests(context.Context, *pluginv3.ListManifestsRequest) (*pluginv3.ListManifestsResponse, error) {
	resp := &pluginv3.ListManifestsResponse{}
	resp.SetManifests([][]byte{[]byte(testManifest)})
	return resp, nil
}

// discoveryClient serves opts' plugin set, with interceptor in front of it, and
// returns a client for its DiscoveryService.
func discoveryClient(t *testing.T, opts ServeOpts, interceptor grpc.UnaryServerInterceptor) pluginv3.DiscoveryServiceClient {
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
	return pluginv3.NewDiscoveryServiceClient(conn)
}

func passThrough(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	return handler(ctx, req)
}

func TestDiscoveryServiceIsRegisteredOnItsOwn(t *testing.T) {
	plugins := ServeOpts{DiscoveryServer: staticDiscoveryServer{}}.PluginSet()
	require.Len(t, plugins, 1)
	require.Contains(t, plugins, pluginKeyDiscovery)
}

func TestDiscoveryServiceAuthentication(t *testing.T) {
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
		{name: "insecure, no caller", opts: ServeOpts{InsecureSkipAuthentication: true}, interceptor: passThrough, wantCode: codes.OK},
		{name: "no caller", opts: ServeOpts{Authenticator: authenticator}, interceptor: passThrough, wantCode: codes.Unauthenticated},
		{name: "no authenticator", opts: ServeOpts{}, interceptor: passThrough, wantCode: codes.FailedPrecondition},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.opts.DiscoveryServer = staticDiscoveryServer{}
			resp, err := discoveryClient(t, tt.opts, tt.interceptor).ListManifests(context.Background(), &pluginv3.ListManifestsRequest{})
			require.Equal(t, tt.wantCode, status.Code(err), err)
			if err == nil {
				require.Len(t, resp.GetManifests(), 1)
				assert.JSONEq(t, testManifest, string(resp.GetManifests()[0]))
			}
		})
	}
}
