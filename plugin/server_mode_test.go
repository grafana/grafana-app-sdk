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
	"github.com/grafana/grafana-app-sdk/plugin/appadapter"
	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

func TestRunServesDiscovery(t *testing.T) {
	call := stubManage(t, nil)
	p := newFakeProvider("my-app")
	require.NoError(t, Run(p, WithInsecureSkipAuthentication()))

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

	resp, err := pluginv3.NewDiscoveryServiceClient(conn).ListManifests(context.Background(), &pluginv3.ListManifestsRequest{})
	require.NoError(t, err)
	want, err := appadapter.ManifestListJSON(*p.manifest.ManifestData)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(resp.GetManifestList()))

	var list struct {
		Kind  string `json:"kind"`
		Items []struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(resp.GetManifestList(), &list))
	assert.Equal(t, "AppManifestList", list.Kind)
	require.Len(t, list.Items, 1)
	assert.Equal(t, "my-app.grafana.app", list.Items[0].Metadata["name"])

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
