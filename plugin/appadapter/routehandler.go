package appadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	resourcev3 "github.com/grafana/grafana-plugin-sdk-go/v3/resource"
	"github.com/grafana/grafana-plugin-sdk-go/v3/routes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/simple"
)

// RouteHandler is an app-sdk custom route handler, such as a [simple.AppCustomRouteHandler].
type RouteHandler = func(context.Context, app.CustomRouteResponseWriter, *app.CustomRouteRequest) error

// Route adapts an app-sdk custom route handler to an http.Handler, for an http.ServeMux that
// [routes.NewHandler] serves as RunOpts.Handlers.CallRoute. The handler gets its request as
// app-sdk passes it: the resource identifier, the route's path, the URL, method, headers and
// body, and for a route on an object, the object and its decrypted secure values. The request
// info is also in the context, for [resource.RouteRequestInfoFrom]. An error from the handler is
// written as a Kubernetes Status, as app-sdk's API server writes it.
//
// [HandleVersionedRoutes] and [HandleKindRoutes] add app-sdk's route maps to a mux with Route.
func Route(h RouteHandler) http.Handler {
	return route(h, "")
}

// route is Route for a route registered at path. An empty path is the path of the route call.
func route(h RouteHandler, path string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		req := &app.CustomRouteRequest{
			Path:    path,
			URL:     r.URL,
			Method:  r.Method,
			Headers: r.Header,
			Body:    r.Body,
		}
		if call := routes.RequestFromContext(ctx); call != nil {
			info := routeRequestInfo(call)
			req.ResourceIdentifier = info.FullIdentifier
			req.DecryptedSecureValues = info.DecryptedSecureValues
			if info.Parent != nil {
				req.Parent = &app.RawObject{Raw: info.Parent}
			}
			if req.Path == "" {
				req.Path = call.GetPath()
			}
			ctx = resource.WithRouteRequestInfo(ctx, info)
		} else {
			req.ResourceIdentifier = resource.FullIdentifier{Namespace: r.PathValue("namespace"), Name: r.PathValue("name")}
		}
		if err := h(ctx, w, req); err != nil {
			// Name the declared route, not the requested URL: the mux pattern, or the route's path.
			route := r.Pattern
			if route == "" {
				route = req.Path
			}
			logging.FromContext(ctx).Error("custom route handler returned error", "error", err, "route", route)
			writeRouteError(w, r, err)
		}
	})
}

// HandleVersionedRoutes adds the routes of simple.AppConfig.VersionedCustomRoutes to mux, with
// [Route], under the patterns that [routes.NewHandler] dispatches:
// "<METHOD> /apis/<group>/<version>/<path>", and for a namespaced route
// "<METHOD> /apis/<group>/<version>/namespaces/{namespace}/<path>". It panics, as
// http.ServeMux.Handle does, if two routes have the same pattern.
func HandleVersionedRoutes(mux *http.ServeMux, group string, versions map[string]simple.AppVersionRouteHandlers) {
	for version, handlers := range versions {
		for r, h := range handlers {
			prefix := "/apis/" + group + "/" + version
			if r.Namespaced {
				prefix += "/namespaces/{namespace}"
			}
			path := strings.TrimPrefix(r.Path, "/")
			mux.Handle(routePattern(string(r.Method), prefix, path), route(h, path))
		}
	}
}

// HandleKindRoutes adds the routes of a simple.AppManagedKind's CustomRoutes to mux, with
// [Route], under the patterns that [routes.NewHandler] dispatches for routes on an object of
// kind: "<METHOD> /apis/<group>/<version>/namespaces/{namespace}/<resource>/{name}/<path>", or
// without the namespace for a cluster-scoped kind. It panics, as http.ServeMux.Handle does, if
// two routes have the same pattern.
func HandleKindRoutes(mux *http.ServeMux, kind resourcev3.Kind, handlers simple.AppCustomRouteHandlers) {
	prefix := "/apis/" + kind.Group() + "/" + kind.Version()
	if kind.Namespaced() {
		prefix += "/namespaces/{namespace}"
	}
	prefix += "/" + kind.Resource() + "/{name}"
	for r, h := range handlers {
		path := strings.TrimPrefix(r.Path, "/")
		mux.Handle(routePattern(string(r.Method), prefix, path), route(h, path))
	}
}

func routePattern(method, prefix, path string) string {
	return strings.ToUpper(method) + " " + prefix + "/" + path
}

// writeRouteError writes err as a Kubernetes Status: app.ErrCustomRouteNotFound as 404, an
// apierrors error with its code and reason, and any other error as an internal error.
func writeRouteError(w http.ResponseWriter, r *http.Request, err error) {
	code := int32(http.StatusInternalServerError)
	reason := metav1.StatusReasonInternalError
	message := err.Error()
	if errors.Is(err, app.ErrCustomRouteNotFound) {
		code, reason = http.StatusNotFound, metav1.StatusReasonNotFound
		message = fmt.Sprintf("custom route %s %s not found", r.Method, r.URL.Path)
	} else if apiStatus := apierrors.APIStatus(nil); errors.As(err, &apiStatus) {
		st := apiStatus.Status()
		if st.Code != 0 {
			code = st.Code
		}
		if st.Reason != "" {
			reason = st.Reason
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(int(code))
	_ = json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure,
		Code:     code,
		Reason:   reason,
		Message:  message,
	})
}
