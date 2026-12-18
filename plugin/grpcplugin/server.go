package grpcplugin

import (
	"context"

	"github.com/grafana/authlib/authn"
	sdkauth "github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	sdkplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin"
	sdkgrpcplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin/grpcplugin"
	plugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

// ServeOpts contains options for serving plugins. PluginSet registers the
// configured services with the plugin SDK's request checks (see
// [sdkgrpcplugin.RegisterServices]). An omitted service is not registered, and
// calls to it fail with codes.Unimplemented.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
type ServeOpts struct {
	AdmissionServer  pluginproto.AdmissionServiceServer
	ConversionServer pluginproto.ConversionServiceServer
	RouteServer      pluginproto.RouteServiceServer
	DataServer       pluginproto.DataServiceServer

	// HealthServer checks the settings resource supplied on a health request.
	// Without it, a request is answered healthy.
	HealthServer pluginproto.HealthServiceServer

	// Authenticator is the authenticator the plugin SDK verifies each request's
	// access token with (backend.ServeOpts.Authentication in plugin SDK v0):
	// its server rejects a request without a single access token, or
	// with a separate ID token, before it reaches a service. The services then
	// check the requested group and namespaces against the caller's AuthInfo.
	// Handlers remain responsible for resource authorization and object
	// validation. If nil, requests are rejected unless InsecureSkipAuthentication
	// is set.
	Authenticator authn.Authenticator

	// PluginID, when set, is accepted as an access token audience covering every
	// API group the plugin serves. Otherwise a token's audiences must include
	// the request's API group. Namespace checks apply either way.
	PluginID string

	// InsecureSkipAuthentication serves requests without verifying them when
	// Authenticator is nil. A request's access token is parsed without checking
	// its signature, or the request's audience and namespaces, so handlers get
	// the identity the token claims. Requests without a token are served with no
	// identity, and their outbound requests act as the plugin itself.
	// Use it only for local development.
	InsecureSkipAuthentication bool
}

// pluginKeyV3 registers every v3 service. A go-plugin client dispenses them by
// the keys in ClientPluginSet; the server's key only has to be unique.
const pluginKeyV3 = "v3"

// PluginSet returns the go-plugin server registrations configured in opts.
// Pass the result as backend.ServeOpts.ExtraPlugins or
// backend/app.ManageOpts.ExtraPlugins.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
func (opts ServeOpts) PluginSet() plugin.PluginSet {
	if opts.AdmissionServer == nil && opts.ConversionServer == nil && opts.RouteServer == nil && opts.DataServer == nil && opts.HealthServer == nil {
		return plugin.PluginSet{}
	}
	return plugin.PluginSet{pluginKeyV3: &servicesGRPCPlugin{opts: opts}}
}

// servicesGRPCPlugin registers the v3 services on the server go-plugin runs.
type servicesGRPCPlugin struct {
	plugin.NetRPCUnsupportedPlugin
	opts ServeOpts
}

var _ plugin.GRPCPlugin = (*servicesGRPCPlugin)(nil)

func (p *servicesGRPCPlugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	return sdkgrpcplugin.RegisterServices(s, sdkplugin.Handlers{
		Admission:        p.opts.AdmissionServer,
		Conversion:       p.opts.ConversionServer,
		CallRoute:        p.opts.RouteServer,
		QueryChunkedData: p.opts.DataServer,
		CheckHealth:      p.opts.HealthServer,
	}, sdkgrpcplugin.ServiceOptions{
		PluginID: p.opts.PluginID,
		Authentication: sdkauth.Settings{
			Authenticator:              p.opts.Authenticator,
			InsecureSkipAuthentication: p.opts.InsecureSkipAuthentication,
		},
	})
}

// GRPCClient is unused: hosts dispense the services with ClientPluginSet.
func (*servicesGRPCPlugin) GRPCClient(context.Context, *plugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, nil
}

// V3Server is implemented by plugins that serve the grafana.plugin.v3 API — the
// modern successor to the legacy genproto/pluginv2 (backend.proto) contract.
//
// Unlike the legacy services (Data, Resource, Diagnostics, ...), the v3 service
// contracts are the generated gRPC interfaces themselves: there is
// intentionally no hand-written Go wrapper translating between the protobuf
// types and an SDK-native type. Implementations embed UnimplementedV3Server and
// override the RPCs they support.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
type V3Server interface {
	pluginproto.AdmissionServiceServer
	pluginproto.ConversionServiceServer
	pluginproto.RouteServiceServer
	pluginproto.DataServiceServer
}

// UnimplementedV3Server is the stub that plugin authors embed to implement the
// grafana.plugin.v3 API. Embedding it makes the V3 opt-in explicit and supplies
// default (gRPC "Unimplemented") handlers for every V3 RPC, so a plugin only
// needs to override the RPCs it actually serves.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
type UnimplementedV3Server struct {
	pluginproto.UnimplementedAdmissionServiceServer
	pluginproto.UnimplementedConversionServiceServer
	pluginproto.UnimplementedRouteServiceServer
	pluginproto.UnimplementedDataServiceServer
}

// Compile-time assurance that the stub satisfies the V3 contract.
var _ V3Server = UnimplementedV3Server{}

// AuthenticateAccessToken calls [sdkauth.AuthenticateAccessToken].
//
// Deprecated: the plugin SDK authenticates plugin protocol v2 and v3 requests
// itself; use [sdkauth.AuthenticateAccessToken] to verify a token some other way.
//
//go:fix inline
func AuthenticateAccessToken(ctx context.Context, authenticator authn.Authenticator, token string) (context.Context, error) {
	return sdkauth.AuthenticateAccessToken(ctx, authenticator, token)
}
