package plugin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"sync"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/grafana/authlib/types"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/instancemgmt"
	"github.com/grafana/grafana-plugin-sdk-go/genproto/pluginv2"
	sdkauth "github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	"github.com/grafana/grafana-plugin-sdk-go/v3/env"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/grafana/grafana-app-sdk/resource"
)

// v2Instance is an app instance made by WithAppFunc's factory. It records what its calls got.
type v2Instance struct {
	mu       sync.Mutex
	info     *resource.RouteRequestInfo
	caller   string
	settings backend.AppInstanceSettings
}

func (i *v2Instance) CallResource(ctx context.Context, _ *backend.CallResourceRequest, sender backend.CallResourceResponseSender) error {
	i.mu.Lock()
	i.info = resource.RouteRequestInfoFrom(ctx)
	i.caller = ""
	if user, ok := types.AuthInfoFrom(ctx); ok {
		i.caller = user.GetSubject()
	}
	i.mu.Unlock()
	return sender.Send(&backend.CallResourceResponse{Status: 200, Body: []byte("ok")})
}

func (i *v2Instance) CheckHealth(context.Context, *backend.CheckHealthRequest) (*backend.CheckHealthResult, error) {
	return &backend.CheckHealthResult{Status: backend.HealthStatusOk, Message: "instance ok"}, nil
}

// serveV2 runs Run with WithAppFunc and serves the RegisterGRPCServices it gives the plugin SDK on an in-memory
// gRPC server, with the authentication the plugin SDK resolves from the environment.
func serveV2(t *testing.T, opts ...RunOption) (*grpc.ClientConn, *int, *v2Instance) {
	t.Helper()
	call := stubRunPlugin(t, nil)
	instance := &v2Instance{}
	created := 0
	factory := func(_ context.Context, settings backend.AppInstanceSettings) (instancemgmt.Instance, error) {
		created++
		instance.settings = settings
		return instance, nil
	}
	require.NoError(t, Run(newFakeProvider(v2TestPluginID), append(opts, WithAppFunc(factory))...))
	require.NotNil(t, call.config.RegisterGRPCServices)

	settings, err := sdkauth.Settings{Audiences: []string{"my-app.ext.grafana.app"}}.Resolve(call.config.Manifest.ID)
	require.NoError(t, err)
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	require.NoError(t, call.config.RegisterGRPCServices(server, settings))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); _ = listener.Close() })
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, &created, instance
}

func v2PluginContext() *pluginv2.PluginContext {
	return &pluginv2.PluginContext{
		PluginId:  v2TestPluginID,
		Namespace: "stacks-1",
		AppInstanceSettings: &pluginv2.AppInstanceSettings{
			JsonData:                []byte(`{"message":"hello"}`),
			DecryptedSecureJsonData: map[string]string{"apiKey": "s3cret"},
			LastUpdatedMS:           1700000000000,
		},
	}
}

func callResource(ctx context.Context, conn *grpc.ClientConn, token string) error {
	req := &pluginv2.CallResourceRequest{PluginContext: v2PluginContext(), Path: "clients", Method: "GET"}
	if token != "" {
		req.Headers = map[string]*pluginv2.StringList{"X-Access-Token": {Values: []string{token}}}
	}
	stream, err := pluginv2.NewResourceClient(conn).CallResource(ctx, req)
	if err != nil {
		return err
	}
	for {
		if _, err := stream.Recv(); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func TestRunWithAppFunc(t *testing.T) {
	t.Run("without WithAppFunc, no v2 services", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		require.NoError(t, Run(newFakeProvider(v2TestPluginID)))
		require.Nil(t, call.config.RegisterGRPCServices)
	})

	t.Run("v2 calls reach the instance for the app settings", func(t *testing.T) {
		t.Setenv(string(env.InsecureSkipAuthentication), "true")
		t.Setenv(string(env.JWKS), "")
		t.Setenv(string(env.JWKSURL), "")
		conn, created, instance := serveV2(t)

		health, err := pluginv2.NewDiagnosticsClient(conn).CheckHealth(t.Context(), &pluginv2.CheckHealthRequest{PluginContext: v2PluginContext()})
		require.NoError(t, err)
		require.Equal(t, pluginv2.CheckHealthResponse_OK, health.GetStatus())
		require.Equal(t, "instance ok", health.GetMessage())

		require.NoError(t, callResource(t.Context(), conn, ""))
		require.Equal(t, 1, *created, "both calls reach the same instance")
		require.JSONEq(t, `{"message":"hello"}`, string(instance.settings.JSONData))
		require.NotNil(t, instance.info)
		require.Equal(t, v2TestPluginID, instance.info.Group)
		require.Equal(t, "stacks-1", instance.info.Namespace)
		require.Equal(t, resource.RawSecureValue("s3cret"), instance.info.DecryptedSecureValues["apiKey"])
		require.Empty(t, instance.caller, "a call without a token has no caller")
	})

	t.Run("v2 access tokens are checked with the plugin's signing keys", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		t.Setenv(string(env.InsecureSkipAuthentication), "")
		t.Setenv(string(env.JWKSURL), "")
		t.Setenv(string(env.JWKS), testJWKS(t, jose.JSONWebKey{Key: &key.PublicKey, KeyID: "k1", Algorithm: string(jose.ES256), Use: "sig"}))
		conn, _, instance := serveV2(t)

		require.NoError(t, callResource(t.Context(), conn, signTestToken(t, key, "k1", v2TestPluginID)))
		require.Equal(t, "access-policy:grafana", instance.caller)

		other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		err = callResource(t.Context(), conn, signTestToken(t, other, "k1", v2TestPluginID))
		require.Error(t, err, "a token that does not verify fails the call")
	})
}
