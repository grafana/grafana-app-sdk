package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	backendapp "github.com/grafana/grafana-plugin-sdk-go/backend/app"
	v0grpcplugin "github.com/grafana/grafana-plugin-sdk-go/backend/grpcplugin"
	"github.com/grafana/grafana-plugin-sdk-go/backend/instancemgmt"
	sdkauth "github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/grafana/grafana-app-sdk/resource"
)

// v2Services returns the plugin SDK v3 RunOpts.RegisterGRPCServices that serve the instances of appFunc
// over plugin protocol v2, with plugin SDK v0, next to the App's grafana.plugin.v3 services.
// Each v2 call reaches the instance for its app settings, as with plugin SDK v0's
// backendapp.Manage. Its access token, when it has one, is checked with the plugin SDK v3's
// authentication (see newCallerMiddleware), and CallResource handlers get the settings as
// resource.RouteRequestInfo (see newSettingsMiddleware).
func v2Services(appFunc backendapp.InstanceFactoryFunc) func(*grpc.Server, sdkauth.Settings) error {
	return func(server *grpc.Server, authentication sdkauth.Settings) error {
		handler := &instanceHandler{instances: backendapp.NewInstanceManager(appFunc)}
		opts, err := backend.GRPCServeOpts(backend.ServeOpts{
			CheckHealthHandler:      handler,
			CallResourceHandler:     handler,
			QueryDataHandler:        handler,
			QueryChunkedDataHandler: handler,
			StreamHandler:           handler,
			HandlerMiddlewares: []backend.HandlerMiddleware{
				newCallerMiddleware(sdkauth.NewRequestAuthenticator(authentication)),
				backend.NewErrorSourceMiddleware(),
				newSettingsMiddleware(),
			},
		})
		if err != nil {
			return fmt.Errorf("serving plugin protocol v2: %w", err)
		}
		services := []goplugin.GRPCPlugin{&v0grpcplugin.DiagnosticsGRPCPlugin{DiagnosticsServer: opts.DiagnosticsServer}}
		if opts.ResourceServer != nil {
			services = append(services, &v0grpcplugin.ResourceGRPCPlugin{ResourceServer: opts.ResourceServer})
		}
		if opts.DataServer != nil {
			services = append(services, &v0grpcplugin.DataGRPCPlugin{DataServer: opts.DataServer})
		}
		if opts.StreamServer != nil {
			services = append(services, &v0grpcplugin.StreamGRPCPlugin{StreamServer: opts.StreamServer})
		}
		for _, s := range services {
			if err := s.GRPCServer(nil, server); err != nil {
				return fmt.Errorf("serving plugin protocol v2: %w", err)
			}
		}
		return nil
	}
}

// instanceHandler passes each plugin protocol v2 call to the instance for its app settings,
// as plugin SDK v0's backendapp.Manage does. A call the instance does not handle is
// unimplemented.
type instanceHandler struct {
	instances instancemgmt.InstanceManager
}

var errUnimplemented = status.Error(codes.Unimplemented, "unimplemented")

func (h *instanceHandler) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	i, err := h.instances.Get(ctx, req.PluginContext)
	if err != nil {
		if refID, source, ok := instanceError(err, req.Queries); ok {
			resp := backend.NewQueryDataResponse()
			resp.Responses[refID] = backend.DataResponse{Error: err, ErrorSource: source}
			return resp, nil
		}
		return nil, err
	}
	if q, ok := i.(backend.QueryDataHandler); ok {
		return q.QueryData(ctx, req)
	}
	return nil, errUnimplemented
}

func (h *instanceHandler) QueryChunkedData(ctx context.Context, req *backend.QueryChunkedDataRequest, w backend.ChunkedDataWriter) error {
	i, err := h.instances.Get(ctx, req.PluginContext)
	if err != nil {
		if refID, _, ok := instanceError(err, req.Queries); ok {
			return w.WriteError(ctx, refID, 0, err)
		}
		return err
	}
	if q, ok := i.(backend.QueryChunkedDataHandler); ok {
		return q.QueryChunkedData(ctx, req, w)
	}
	return errUnimplemented
}

func (h *instanceHandler) CheckHealth(ctx context.Context, req *backend.CheckHealthRequest) (*backend.CheckHealthResult, error) {
	i, err := h.instances.Get(ctx, req.PluginContext)
	if err != nil {
		return &backend.CheckHealthResult{Status: backend.HealthStatusError, Message: err.Error()}, nil
	}
	if c, ok := i.(backend.CheckHealthHandler); ok {
		return c.CheckHealth(ctx, req)
	}
	return nil, errUnimplemented
}

func (h *instanceHandler) CallResource(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender) error {
	i, err := h.instances.Get(ctx, req.PluginContext)
	if err != nil {
		return err
	}
	if c, ok := i.(backend.CallResourceHandler); ok {
		return c.CallResource(ctx, req, sender)
	}
	return errUnimplemented
}

func (h *instanceHandler) SubscribeStream(ctx context.Context, req *backend.SubscribeStreamRequest) (*backend.SubscribeStreamResponse, error) {
	i, err := h.instances.Get(ctx, req.PluginContext)
	if err != nil {
		return nil, err
	}
	if s, ok := i.(backend.StreamHandler); ok {
		return s.SubscribeStream(ctx, req)
	}
	return nil, errUnimplemented
}

func (h *instanceHandler) PublishStream(ctx context.Context, req *backend.PublishStreamRequest) (*backend.PublishStreamResponse, error) {
	i, err := h.instances.Get(ctx, req.PluginContext)
	if err != nil {
		return nil, err
	}
	if s, ok := i.(backend.StreamHandler); ok {
		return s.PublishStream(ctx, req)
	}
	return nil, errUnimplemented
}

func (h *instanceHandler) RunStream(ctx context.Context, req *backend.RunStreamRequest, sender *backend.StreamSender) error {
	i, err := h.instances.Get(ctx, req.PluginContext)
	if err != nil {
		return err
	}
	if s, ok := i.(backend.StreamHandler); ok {
		return s.RunStream(ctx, req, sender)
	}
	return errUnimplemented
}

// instanceError reports the query an instance error is answered on, and its error source,
// when the error has one. Other errors fail the call.
func instanceError(err error, queries []backend.DataQuery) (string, backend.ErrorSource, bool) {
	var withSource backend.ErrorWithSource
	if len(queries) == 0 || !errors.As(err, &withSource) {
		return "", "", false
	}
	return queries[0].RefID, withSource.ErrorSource(), true
}

// Grafana serves an app plugin's settings as a single object, under the plugin
// ID as API group:
//
//	/apis/<plugin ID>/v0alpha1/namespaces/<namespace>/app/instance
//
// Its health and resources subresources reach the plugin as plugin protocol v2
// CheckHealth and CallResource calls.
const (
	settingsVersion  = "v0alpha1"
	settingsKind     = "Settings"
	settingsResource = "app"
	settingsName     = "instance"
)

// newSettingsMiddleware gives CallResource handlers the app instance settings
// as resource.RouteRequestInfo, as v3 custom route handlers get theirs. The
// caller middleware has authenticated the call by then (see newCallerMiddleware), so the
// handler's context carries the caller's AuthInfo when the call had a token.
func newSettingsMiddleware() backend.HandlerMiddleware {
	return backend.HandlerMiddlewareFunc(func(next backend.Handler) backend.Handler {
		return &settingsHandler{BaseHandler: backend.NewBaseHandler(next)}
	})
}

type settingsHandler struct {
	backend.BaseHandler
}

func (h *settingsHandler) CallResource(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender) error {
	if req != nil && resource.RouteRequestInfoFrom(ctx) == nil {
		if info := settingsRouteRequestInfo(req.PluginContext); info != nil {
			ctx = resource.WithRouteRequestInfo(ctx, info)
		}
	}
	return h.BaseHandler.CallResource(ctx, req, sender)
}

// settingsRouteRequestInfo describes the app instance settings a resource
// call is for: the settings object, under the plugin ID as API group, with its
// jsonData as the parent's spec, as Grafana stores an app's Settings, and its
// decrypted secure values. It is nil for a call without app instance settings,
// such as one for a data source.
func settingsRouteRequestInfo(pluginCtx backend.PluginContext) *resource.RouteRequestInfo {
	settings := pluginCtx.AppInstanceSettings
	if settings == nil || pluginCtx.PluginID == "" {
		return nil
	}
	version := pluginCtx.APIVersion
	if version == "" {
		version = settings.APIVersion
	}
	if version == "" {
		version = settingsVersion
	}
	info := &resource.RouteRequestInfo{
		Namespace: pluginCtx.Namespace,
		Name:      settingsName,
		Group:     pluginCtx.PluginID,
		Version:   version,
		Kind:      settingsKind,
		Plural:    settingsResource,
	}

	// Settings carry no resource version; their update time changes with them.
	if !settings.Updated.IsZero() {
		info.ResourceVersion = strconv.FormatInt(settings.Updated.UnixMilli(), 10)
	}

	parent := map[string]any{
		"apiVersion": pluginCtx.PluginID + "/" + version,
		"kind":       settingsKind,
		"metadata":   map[string]any{"name": settingsName, "namespace": pluginCtx.Namespace},
	}
	if len(settings.JSONData) > 0 && json.Valid(settings.JSONData) {
		parent["spec"] = settings.JSONData
	}
	if raw, err := json.Marshal(parent); err == nil {
		info.Parent = raw
	}

	if len(settings.DecryptedSecureJSONData) > 0 {
		info.DecryptedSecureValues = make(resource.DecryptedSecureValues, len(settings.DecryptedSecureJSONData))
		for k, v := range settings.DecryptedSecureJSONData {
			info.DecryptedSecureValues[k] = resource.RawSecureValue(v)
		}
	}
	return info
}
