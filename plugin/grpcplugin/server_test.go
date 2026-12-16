package grpcplugin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/grafana/authlib/authn"
	"github.com/grafana/authlib/types"
	"github.com/grafana/grafana-plugin-sdk-go/backend/auth"
	sdkauth "github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	sdkgrpcplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin/grpcplugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const testGroup = "example.grafana.app"

func TestServeOptsPluginSet(t *testing.T) {
	require.Empty(t, (ServeOpts{}).PluginSet())
	require.Len(t, (ServeOpts{RouteServer: UnimplementedV3Server{}}).PluginSet(), 1)
	require.NotEmpty(t, sdkgrpcplugin.ClientPluginSet())
}

// TestServeOptsOnPluginSDKServer serves PluginSet behind the interceptors of
// backend.Manage, which verify the access token, and calls it with the plugin
// SDK's client. The services check the request's namespace against the token,
// and scope the handler's outgoing API calls to it.
func TestServeOptsOnPluginSDKServer(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	keys := testSigningKey{key: &jose.JSONWebKey{Key: &key.PublicKey, KeyID: "test"}}
	authenticator := authn.NewAccessTokenAuthenticator(authn.NewAccessTokenVerifier(authn.VerifierConfig{AllowedAudiences: []string{testGroup}}, keys))

	for _, tt := range []struct {
		name      string
		opts      ServeOpts
		caller    string // the namespace of the host's caller and of the plugin's token
		namespace string
		want      codes.Code
	}{
		{name: "verified", opts: ServeOpts{Authenticator: authenticator}, caller: "stacks-1", namespace: "stacks-1"},
		// Outgoing calls are scoped to the request's namespace, not the token's.
		{name: "wildcard token", opts: ServeOpts{Authenticator: authenticator}, caller: "*", namespace: "stacks-1"},
		{name: "no authenticator", caller: "stacks-1", namespace: "stacks-1", want: codes.FailedPrecondition},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pluginToken := signAccessToken(t, key, testGroup, tt.caller)
			var outgoing []authn.TokenExchangeRequest
			handled := false
			tt.opts.RouteServer = &testRouteServer{call: func(ctx context.Context) error {
				handled = true
				info, ok := types.AuthInfoFrom(ctx)
				require.True(t, ok)
				require.Equal(t, tt.caller, info.GetNamespace())
				return callAPI(ctx, tokenExchangerFunc(func(_ context.Context, req authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
					outgoing = append(outgoing, req)
					return &authn.TokenExchangeResponse{Token: "outgoing"}, nil
				}))
			}}
			client := serve(t, tt.opts, tokenExchangerFunc(func(_ context.Context, req authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
				require.Equal(t, tt.namespace, req.Namespace)
				return &authn.TokenExchangeResponse{Token: pluginToken}, nil
			}))

			ctx := types.WithAuthInfo(context.Background(), &testCaller{access: "caller-access-token", namespace: tt.caller})
			stream, err := client.CallRoute(ctx, pluginproto.CallRouteRequest_builder{Group: new(testGroup), Version: new("v1"), Namespace: new(tt.namespace)}.Build())
			if err == nil {
				_, err = stream.Recv()
			}
			require.Equal(t, tt.want, status.Code(err), err)
			require.Equal(t, tt.want == codes.OK, handled)
			if tt.want == codes.OK {
				require.Equal(t, []authn.TokenExchangeRequest{{Namespace: "stacks-1", Audiences: []string{"grafana"}, SubjectToken: pluginToken}}, outgoing)
			}
		})
	}

	t.Run("omitted service", func(t *testing.T) {
		client := serve(t, ServeOpts{RouteServer: UnimplementedV3Server{}, InsecureSkipAuthentication: true}, nil)
		stream, err := client.QueryChunkedData(context.Background(), pluginproto.QueryChunkedDataRequest_builder{
			Resource: pluginproto.ResourceObject_builder{Group: new(testGroup), Version: new("v1"), Namespace: new("stacks-1")}.Build(),
		}.Build())
		if err == nil {
			_, err = stream.Recv()
		}
		require.Equal(t, codes.Unimplemented, status.Code(err))
	})
}

// serve registers opts.PluginSet on a gRPC server with the interceptors
// backend.Manage adds, and returns the plugin SDK's client for it.
func serve(t *testing.T, opts ServeOpts, exchanger authn.TokenExchanger) sdkgrpcplugin.Client {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	authenticator := auth.NewRequestAuthenticator(auth.Settings{Authenticator: opts.Authenticator, InsecureSkipAuthentication: opts.InsecureSkipAuthentication})
	server := grpc.NewServer(
		grpc.UnaryInterceptor(authenticator.UnaryServerInterceptor()),
		grpc.StreamInterceptor(authenticator.StreamServerInterceptor()),
	)
	for _, p := range opts.PluginSet() {
		require.NoError(t, p.(*servicesGRPCPlugin).GRPCServer(nil, server))
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); _ = listener.Close() })
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	clientOpts := sdkgrpcplugin.ClientV3Options{}
	if exchanger != nil {
		clientOpts = sdkgrpcplugin.ClientV3Options{TokenExchanger: exchanger, Groups: []string{testGroup}}
	}
	client, err := sdkgrpcplugin.NewClientV3FromConn(conn, clientOpts)
	require.NoError(t, err)
	return client
}

// callAPI makes a Grafana API call with the plugin SDK's transport, which
// BuildKubeConfig uses, so that exchanger sees the call's scope.
func callAPI(ctx context.Context, exchanger authn.TokenExchanger) error {
	wrap, err := sdkauth.NewTransportWrapper(sdkauth.TransportConfig{Audiences: []string{"grafana"}, Exchanger: exchanger})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://grafana.test/api/health", nil)
	if err != nil {
		return err
	}
	resp, err := wrap(roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})).RoundTrip(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

type testRouteServer struct {
	UnimplementedV3Server
	call func(context.Context) error
}

func (s *testRouteServer) CallRoute(_ *pluginproto.CallRouteRequest, stream grpc.ServerStreamingServer[pluginproto.CallRouteResponse]) error {
	if err := s.call(stream.Context()); err != nil {
		return err
	}
	return stream.Send(&pluginproto.CallRouteResponse{})
}

type testCaller struct {
	types.AuthInfo
	access, namespace string
}

func (c *testCaller) GetAccessToken() string { return c.access }
func (c *testCaller) GetIDToken() string     { return "" }
func (c *testCaller) GetNamespace() string   { return c.namespace }

type tokenExchangerFunc func(context.Context, authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error)

func (f tokenExchangerFunc) Exchange(ctx context.Context, req authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
	return f(ctx, req)
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type testSigningKey struct{ key *jose.JSONWebKey }

func (k testSigningKey) Get(context.Context, string) (*jose.JSONWebKey, error) { return k.key, nil }

func signAccessToken(t *testing.T, key *ecdsa.PrivateKey, audience, namespace string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType(jose.ContentType(authn.TokenTypeAccess)).WithHeader("kid", "test"))
	require.NoError(t, err)
	token, err := jwt.Signed(signer).Claims(jwt.Claims{Subject: "access-policy:grafana", Audience: jwt.Audience{audience}, Expiry: jwt.NewNumericDate(time.Now().Add(time.Hour))}).
		Claims(authn.AccessTokenClaims{Namespace: namespace}).Serialize()
	require.NoError(t, err)
	return token
}

// TestServeOptsChecksPluginTokenNamespace sends a token that does not cover the
// request's namespace, as a host whose caller covers every namespace might.
func TestServeOptsChecksPluginTokenNamespace(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	keys := testSigningKey{key: &jose.JSONWebKey{Key: &key.PublicKey, KeyID: "test"}}
	authenticator := authn.NewAccessTokenAuthenticator(authn.NewAccessTokenVerifier(authn.VerifierConfig{AllowedAudiences: []string{testGroup}}, keys))
	pluginToken := signAccessToken(t, key, testGroup, "stacks-1")
	client := serve(t, ServeOpts{Authenticator: authenticator, RouteServer: &testRouteServer{call: func(context.Context) error {
		t.Error("the request must not reach the handler")
		return nil
	}}}, tokenExchangerFunc(func(context.Context, authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
		return &authn.TokenExchangeResponse{Token: pluginToken}, nil
	}))
	ctx := types.WithAuthInfo(context.Background(), &testCaller{access: "caller-access-token", namespace: "*"})
	stream, err := client.CallRoute(ctx, pluginproto.CallRouteRequest_builder{Group: new(testGroup), Version: new("v1"), Namespace: new("stacks-2")}.Build())
	if err == nil {
		_, err = stream.Recv()
	}
	require.Equal(t, codes.PermissionDenied, status.Code(err), err)
}
