package grpcplugin

import (
	"context"
	"io"
	"testing"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/grafana/authlib/authn"
	"github.com/grafana/authlib/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

type dataDiagnosticsTestServer struct {
	UnimplementedV3Server
	query   func(*pluginv3.QueryChunkedDataRequest, grpc.ServerStreamingServer[pluginv3.QueryChunkedDataResponse]) error
	health  func(context.Context, *pluginv3.CheckHealthRequest) (*pluginv3.CheckHealthResponse, error)
	metrics func(context.Context, *pluginv3.CollectMetricsRequest) (*pluginv3.CollectMetricsResponse, error)
}

func (s *dataDiagnosticsTestServer) QueryChunkedData(req *pluginv3.QueryChunkedDataRequest, stream grpc.ServerStreamingServer[pluginv3.QueryChunkedDataResponse]) error {
	return s.query(req, stream)
}

func (s *dataDiagnosticsTestServer) CheckHealth(ctx context.Context, req *pluginv3.CheckHealthRequest) (*pluginv3.CheckHealthResponse, error) {
	return s.health(ctx, req)
}

func (s *dataDiagnosticsTestServer) CollectMetrics(ctx context.Context, req *pluginv3.CollectMetricsRequest) (*pluginv3.CollectMetricsResponse, error) {
	return s.metrics(ctx, req)
}

func TestDataDiagnosticsRoundTrip(t *testing.T) {
	obj := pluginv3.ResourceObject_builder{
		Group: new(delegationGroup), Version: new("v1"), Kind: new("Settings"), Resource: new("datasources"),
		Namespace: new("stacks-1"), Name: new("instance"), Rv: new("42"),
		Raw:                   []byte(`{"kind":"Settings","metadata":{"name":"instance","namespace":"stacks-1"}}`),
		DecryptedSecureValues: map[string]string{"token": "secret"},
	}.Build()
	headers := map[string]*pluginv3.StringList{"X-Test": pluginv3.StringList_builder{Values: []string{"a", "b"}}.Build()}
	query := pluginv3.QueryChunkedDataRequest_builder{
		Resource: obj, Headers: headers, Format: new(pluginv3.DataFrameFormat_DATA_FRAME_FORMAT_JSON),
		Queries: []*pluginv3.DataQuery{pluginv3.DataQuery_builder{
			RefId: new("A"), Json: []byte(`{"query":"test"}`),
			TimeRange: pluginv3.TimeRange_builder{FromEpochMs: new(int64(1)), ToEpochMs: new(int64(2))}.Build(),
		}.Build()},
	}.Build()
	health := pluginv3.CheckHealthRequest_builder{Resource: obj, Headers: headers}.Build()
	healthResponse := pluginv3.CheckHealthResponse_builder{Status: new(pluginv3.CheckHealthResponse_HEALTH_STATUS_OK), Message: new("healthy"), JsonDetails: []byte(`{"ok":true}`)}.Build()
	chunks := []*pluginv3.QueryChunkedDataResponse{
		pluginv3.QueryChunkedDataResponse_builder{RefId: new("A"), FrameId: new("frame-1"), Frame: []byte(`{"schema":{},"data":{}}`), Format: new(pluginv3.DataFrameFormat_DATA_FRAME_FORMAT_JSON)}.Build(),
		pluginv3.QueryChunkedDataResponse_builder{RefId: new("A"), FrameId: new("frame-1"), Frame: []byte(`{"data":{}}`), Status: new(int32(200))}.Build(),
	}
	for _, fromConn := range []bool{false, true} {
		t.Run(map[bool]string{false: "dispensed", true: "connection"}[fromConn], func(t *testing.T) {
			server := &dataDiagnosticsTestServer{
				query: func(req *pluginv3.QueryChunkedDataRequest, stream grpc.ServerStreamingServer[pluginv3.QueryChunkedDataResponse]) error {
					require.True(t, proto.Equal(query, req), "all resource and query fields survive transport")
					for _, chunk := range chunks {
						if err := stream.Send(chunk); err != nil {
							return err
						}
					}
					return nil
				},
				health: func(_ context.Context, req *pluginv3.CheckHealthRequest) (*pluginv3.CheckHealthResponse, error) {
					require.True(t, proto.Equal(health, req))
					return healthResponse, nil
				},
			}
			protocol := delegationProtocol(t, ServeOpts{DataServer: server, DiagnosticsServer: server, InsecureSkipAuthentication: true})
			client, err := NewClientV3(protocol, ClientV3Options{})
			if fromConn {
				client, err = NewClientV3FromConn(protocol.conn, ClientV3Options{})
			}
			require.NoError(t, err)
			stream, err := client.QueryChunkedData(context.Background(), query)
			require.NoError(t, err)
			for _, want := range chunks {
				got, err := stream.Recv()
				require.NoError(t, err)
				require.True(t, proto.Equal(want, got))
			}
			_, err = stream.Recv()
			require.ErrorIs(t, err, io.EOF)
			got, err := client.CheckHealth(context.Background(), health)
			require.NoError(t, err)
			require.True(t, proto.Equal(healthResponse, got))
		})
	}
}

func TestDataDiagnosticsResourceScope(t *testing.T) {
	for _, method := range []string{pluginKeyData, pluginKeyDiagnostics} {
		for _, tc := range []struct {
			name, group, namespace string
			want                   codes.Code
		}{
			{name: "same tenant", group: delegationGroup, namespace: "stacks-1"},
			{name: "wrong tenant", group: delegationGroup, namespace: "stacks-2", want: codes.PermissionDenied},
			{name: "cluster resource needs wildcard", group: delegationGroup, want: codes.PermissionDenied},
			{name: "wrong group", group: "other.app", namespace: "stacks-1", want: codes.PermissionDenied},
			{name: "missing group", namespace: "stacks-1", want: codes.InvalidArgument},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				called := false
				server := &authenticationTestServer{check: func(context.Context) error { called = true; return nil }}
				authenticator := authenticatorFunc(func(context.Context, authn.TokenProvider) (types.AuthInfo, error) {
					return authn.NewAccessTokenAuthInfo(authn.Claims[authn.AccessTokenClaims]{Claims: jwt.Claims{Audience: jwt.Audience{delegationGroup}}, Rest: authn.AccessTokenClaims{Namespace: "stacks-1"}}), nil
				})
				protocol := delegationProtocol(t, ServeOpts{DataServer: server, DiagnosticsServer: server, Authenticator: authenticator})
				ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("x-access-token", "token"))
				obj := pluginv3.ResourceObject_builder{Group: new(tc.group), Namespace: new(tc.namespace)}.Build()
				var err error
				if method == pluginKeyData {
					stream, callErr := protocol.plugins[method].(pluginv3.DataServiceClient).QueryChunkedData(ctx, pluginv3.QueryChunkedDataRequest_builder{Resource: obj}.Build())
					err = callErr
					if err == nil {
						_, err = stream.Recv()
					}
				} else {
					_, err = protocol.plugins[method].(pluginv3.DiagnosticsServiceClient).CheckHealth(ctx, pluginv3.CheckHealthRequest_builder{Resource: obj}.Build())
				}
				require.Equal(t, tc.want, status.Code(err))
				require.Equal(t, tc.want == codes.OK, called)
			})
		}
	}
}

func TestMetricsNeedsNoAuthentication(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(map[bool]string{false: "no authenticator", true: "authenticator configured"}[configured], func(t *testing.T) {
			want := pluginv3.CollectMetricsResponse_builder{Metrics: []byte("test_total 1\n")}.Build()
			server := &dataDiagnosticsTestServer{metrics: func(context.Context, *pluginv3.CollectMetricsRequest) (*pluginv3.CollectMetricsResponse, error) {
				return want, nil
			}}
			opts := ServeOpts{DiagnosticsServer: server}
			if configured {
				opts.Authenticator = authenticatorFunc(func(context.Context, authn.TokenProvider) (types.AuthInfo, error) {
					t.Error("metrics must not invoke authentication")
					return nil, authn.ErrMissingRequiredToken
				})
			}
			protocol := delegationProtocol(t, opts)
			client, err := NewClientV3(protocol, ClientV3Options{PluginID: "test-plugin", TokenExchanger: tokenExchangerFunc(func(context.Context, authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
				t.Error("metrics must not exchange tokens")
				return nil, authn.ErrMissingRequiredToken
			})})
			require.NoError(t, err)
			got, err := client.CollectMetrics(context.Background(), &pluginv3.CollectMetricsRequest{})
			require.NoError(t, err)
			require.True(t, proto.Equal(want, got))

			// The public metrics registration must not exempt health or data calls.
			_, err = protocol.plugins[pluginKeyDiagnostics].(pluginv3.DiagnosticsServiceClient).CheckHealth(context.Background(), &pluginv3.CheckHealthRequest{})
			if configured {
				require.Equal(t, codes.Unauthenticated, status.Code(err))
			} else {
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
			}
		})
	}
}

func TestMetricsRecoversPanics(t *testing.T) {
	server := &dataDiagnosticsTestServer{metrics: func(context.Context, *pluginv3.CollectMetricsRequest) (*pluginv3.CollectMetricsResponse, error) {
		panic("test panic")
	}}
	protocol := delegationProtocol(t, ServeOpts{DiagnosticsServer: server})
	_, err := protocol.plugins[pluginKeyDiagnostics].(pluginv3.DiagnosticsServiceClient).CollectMetrics(context.Background(), &pluginv3.CollectMetricsRequest{})
	require.Equal(t, codes.Internal, status.Code(err))
}

func TestOmittedDataDiagnosticsServices(t *testing.T) {
	protocol := delegationProtocol(t, ServeOpts{AdmissionServer: UnimplementedV3Server{}, InsecureSkipAuthentication: true})
	client, err := NewClientV3(protocol, ClientV3Options{})
	require.NoError(t, err)
	stream, err := client.QueryChunkedData(context.Background(), &pluginv3.QueryChunkedDataRequest{})
	require.NoError(t, err)
	_, err = stream.Recv()
	require.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = client.CheckHealth(context.Background(), &pluginv3.CheckHealthRequest{})
	require.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = client.CollectMetrics(context.Background(), &pluginv3.CollectMetricsRequest{})
	require.Equal(t, codes.Unimplemented, status.Code(err))
}
