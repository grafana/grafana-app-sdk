package plugin

import (
	"context"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	backendauth "github.com/grafana/grafana-plugin-sdk-go/backend/auth"
	"github.com/grafana/grafana-plugin-sdk-go/v3/auth"
)

// newCallerMiddleware checks the access token of each plugin protocol v2 call
// that has one (X-Access-Token) with the plugin SDK v3's auth package, and gives
// the handler the caller, as the grafana.plugin.v3 services get theirs. The
// plugin SDK v3's server checks tokens only on grafana.plugin.v3 calls. A call
// without a token has no caller and acts as the plugin, unless the settings
// require a token, as they do in server mode. A token that does not verify
// fails the call. The call's namespace scopes the handler's outgoing calls,
// such as those made with BuildKubeConfig's transport.
func newCallerMiddleware(a *auth.RequestAuthenticator) backend.HandlerMiddleware {
	return backend.HandlerMiddlewareFunc(func(next backend.Handler) backend.Handler {
		return &callerHandler{BaseHandler: backend.NewBaseHandler(next), auth: a}
	})
}

type callerHandler struct {
	backend.BaseHandler
	auth *auth.RequestAuthenticator
}

func (h *callerHandler) authenticate(ctx context.Context, pluginCtx backend.PluginContext, headers interface{ GetHTTPHeader(string) string }) (context.Context, error) {
	return h.auth.AuthenticateHeader(ctx, pluginCtx.Namespace, headers.GetHTTPHeader(backendauth.AccessTokenHeader))
}

func (h *callerHandler) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	if req != nil {
		var err error
		if ctx, err = h.authenticate(ctx, req.PluginContext, req); err != nil {
			return nil, err
		}
	}
	return h.BaseHandler.QueryData(ctx, req)
}

func (h *callerHandler) QueryChunkedData(ctx context.Context, req *backend.QueryChunkedDataRequest, w backend.ChunkedDataWriter) error {
	if req != nil {
		var err error
		if ctx, err = h.authenticate(ctx, req.PluginContext, req); err != nil {
			return err
		}
	}
	return h.BaseHandler.QueryChunkedData(ctx, req, w)
}

func (h *callerHandler) CallResource(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender) error {
	if req != nil {
		var err error
		if ctx, err = h.authenticate(ctx, req.PluginContext, req); err != nil {
			return err
		}
	}
	return h.BaseHandler.CallResource(ctx, req, sender)
}

func (h *callerHandler) CheckHealth(ctx context.Context, req *backend.CheckHealthRequest) (*backend.CheckHealthResult, error) {
	if req != nil {
		var err error
		if ctx, err = h.authenticate(ctx, req.PluginContext, req); err != nil {
			return nil, err
		}
	}
	return h.BaseHandler.CheckHealth(ctx, req)
}

func (h *callerHandler) SubscribeStream(ctx context.Context, req *backend.SubscribeStreamRequest) (*backend.SubscribeStreamResponse, error) {
	if req != nil {
		var err error
		if ctx, err = h.authenticate(ctx, req.PluginContext, req); err != nil {
			return nil, err
		}
	}
	return h.BaseHandler.SubscribeStream(ctx, req)
}

func (h *callerHandler) PublishStream(ctx context.Context, req *backend.PublishStreamRequest) (*backend.PublishStreamResponse, error) {
	if req != nil {
		var err error
		if ctx, err = h.authenticate(ctx, req.PluginContext, req); err != nil {
			return nil, err
		}
	}
	return h.BaseHandler.PublishStream(ctx, req)
}

func (h *callerHandler) RunStream(ctx context.Context, req *backend.RunStreamRequest, sender *backend.StreamSender) error {
	if req != nil {
		var err error
		if ctx, err = h.authenticate(ctx, req.PluginContext, req); err != nil {
			return err
		}
	}
	return h.BaseHandler.RunStream(ctx, req, sender)
}
