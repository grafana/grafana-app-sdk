package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/grafana/grafana-app-sdk/health"
	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

func TestRunServesMetadata(t *testing.T) {
	call := stubManage(t, nil)
	pluginJSON := []byte(`{"id":"my-app","type":"app"}`)
	require.NoError(t, Run(newFakeProvider("my-app"), WithInsecureSkipAuthentication(), WithPluginJSON(pluginJSON)))

	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	for _, p := range call.opts.ExtraPlugins {
		require.NoError(t, p.(goplugin.GRPCPlugin).GRPCServer(nil, server))
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	resp, err := pluginv3.NewMetadataServiceClient(conn).GetMetadata(context.Background(), &pluginv3.GetMetadataRequest{})
	require.NoError(t, err)
	require.Len(t, resp.GetPlugins(), 1)
	got := resp.GetPlugins()[0]
	assert.Equal(t, "my-app", got.GetPluginId())
	assert.JSONEq(t, string(pluginJSON), string(got.GetPluginJson()))
	assert.Contains(t, got.GetServices(), "grafana.plugin.v3.RouteService")
	assert.NotEmpty(t, got.GetHash())

	require.Len(t, got.GetManifests(), 1)
	var manifest struct {
		APIVersion string            `json:"apiVersion"`
		Kind       string            `json:"kind"`
		Metadata   map[string]string `json:"metadata"`
		Spec       struct {
			AppName string `json:"appName"`
			Group   string `json:"group"`
		} `json:"spec"`
	}
	require.NoError(t, json.Unmarshal(got.GetManifests()[0], &manifest))
	assert.Equal(t, "apps.grafana.app/v1alpha2", manifest.APIVersion)
	assert.Equal(t, "AppManifest", manifest.Kind)
	assert.Equal(t, "my-app", manifest.Metadata["name"])
	assert.Equal(t, "my-app.grafana.app", manifest.Spec.Group)

	require.NotNil(t, call.opts.ReadinessCheck)
	assert.NoError(t, call.opts.ReadinessCheck(context.Background()))
}

type namedCheck struct {
	name string
	err  error
}

func (c namedCheck) HealthCheck(context.Context) error { return c.err }
func (c namedCheck) HealthCheckName() string           { return c.name }

type checkedRunner struct {
	*fakeRunner
	checks []health.Check
}

func (r checkedRunner) HealthChecks() []health.Check { return r.checks }

func TestReadinessCheck(t *testing.T) {
	a := &fakeApp{}
	notSynced := checkedRunner{newFakeRunner(), []health.Check{namedCheck{name: "informer", err: errors.New("not synced")}}}

	// With no runner started, only the app's checks count.
	assert.NoError(t, readinessCheck(a, nil)(context.Background()))
	assert.EqualError(t, readinessCheck(a, notSynced)(context.Background()), "informer: not synced")
}
