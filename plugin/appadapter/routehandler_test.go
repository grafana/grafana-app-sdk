package appadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	"github.com/grafana/grafana-plugin-sdk-go/v3/plugin/plugintest"
	"github.com/grafana/grafana-plugin-sdk-go/v3/routes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/resource"
	"github.com/grafana/grafana-app-sdk/simple"
)

// echoRoute writes what the handler got.
func echoRoute(ctx context.Context, w app.CustomRouteResponseWriter, r *app.CustomRouteRequest) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	info := resource.RouteRequestInfoFrom(ctx)
	parent := ""
	if r.Parent != nil {
		parent = string(r.Parent.Raw)
	}
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusAccepted)
	_, err = fmt.Fprintf(w, "%s %s path=%q ns=%q name=%q body=%q parent=%v secret=%q info=%v q=%s",
		r.Method, r.ResourceIdentifier.Group, r.Path, r.ResourceIdentifier.Namespace, r.ResourceIdentifier.Name,
		body, parent != "", string(r.DecryptedSecureValues["token"]), info != nil, r.URL.Query().Get("q"))
	return err
}

func callRoute(t *testing.T, mux http.Handler, method, target string, opts ...plugintest.RouteOption) *plugintest.RouteResponse {
	t.Helper()
	req, err := plugintest.NewRouteRequest(method, target, []byte("hi"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	rsp, err := plugintest.CallRoute(t.Context(), routes.NewHandler(mux), req)
	if err != nil {
		t.Fatal(err)
	}
	return rsp
}

func TestHandleVersionedRoutes(t *testing.T) {
	mux := http.NewServeMux()
	HandleVersionedRoutes(mux, "test.grafana.app", map[string]simple.AppVersionRouteHandlers{
		"v1alpha1": {
			{Namespaced: true, Path: "/hello", Method: "POST"}: echoRoute,
			{Namespaced: false, Path: "status", Method: "get"}: echoRoute,
		},
	})

	rsp := callRoute(t, mux, "POST", "/apis/test.grafana.app/v1alpha1/namespaces/default/hello?q=1")
	want := `POST test.grafana.app path="hello" ns="default" name="" body="hi" parent=false secret="" info=true q=1`
	if rsp.Code != http.StatusAccepted || string(rsp.Body) != want {
		t.Errorf("got %d %s\nwant %s", rsp.Code, rsp.Body, want)
	}
	rsp = callRoute(t, mux, "GET", "/apis/test.grafana.app/v1alpha1/status")
	if want := `GET test.grafana.app path="status" ns="" name="" body="hi" parent=false secret="" info=true q=`; string(rsp.Body) != want {
		t.Errorf("got %s\nwant %s", rsp.Body, want)
	}
	if rsp = callRoute(t, mux, "GET", "/apis/test.grafana.app/v1alpha1/namespaces/default/hello"); rsp.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET on a POST route: %d", rsp.Code)
	}
}

func TestHandleKindRoutes(t *testing.T) {
	mux := http.NewServeMux()
	HandleKindRoutes(mux, testKindV3(), simple.AppCustomRouteHandlers{
		{Method: "POST", Path: "describe"}: echoRoute,
	})
	parent := `{"metadata":{"name":"a","namespace":"default","resourceVersion":"7"}}`
	rsp := callRoute(t, mux, "POST", "/apis/test.grafana.app/v1alpha1/namespaces/default/foos/a/describe",
		plugintest.WithParent([]byte(parent)), withSecureValue("token", "s3cret"))
	want := `POST test.grafana.app path="describe" ns="default" name="a" body="hi" parent=true secret="s3cret" info=true q=`
	if rsp.Code != http.StatusAccepted || string(rsp.Body) != want {
		t.Errorf("got %d %s\nwant %s", rsp.Code, rsp.Body, want)
	}
}

// withSecureValue adds a decrypted secure value to the request's parent object.
func withSecureValue(key, value string) plugintest.RouteOption {
	return func(req *pluginproto.CallRouteRequest) error {
		parent := req.GetResource()
		values := parent.GetDecryptedSecureValues()
		if values == nil {
			values = map[string]string{}
		}
		values[key] = value
		parent.SetDecryptedSecureValues(values)
		return nil
	}
}

func TestRouteErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		code   int32
		reason metav1.StatusReason
	}{
		"not found":     {app.ErrCustomRouteNotFound, http.StatusNotFound, metav1.StatusReasonNotFound},
		"api status":    {apierrors.NewConflict(schema.GroupResource{Resource: "foos"}, "a", fmt.Errorf("busy")), http.StatusConflict, metav1.StatusReasonConflict},
		"other error":   {fmt.Errorf("boom"), http.StatusInternalServerError, metav1.StatusReasonInternalError},
		"wrapped error": {fmt.Errorf("call: %w", apierrors.NewBadRequest("no")), http.StatusBadRequest, metav1.StatusReasonBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.Handle("GET /apis/test.grafana.app/v1alpha1/fail", Route(func(context.Context, app.CustomRouteResponseWriter, *app.CustomRouteRequest) error {
				return tc.err
			}))
			rsp := callRoute(t, mux, "GET", "/apis/test.grafana.app/v1alpha1/fail")
			var st metav1.Status
			if err := json.Unmarshal(rsp.Body, &st); err != nil {
				t.Fatalf("%s: %v", rsp.Body, err)
			}
			if rsp.Code != int(tc.code) || st.Code != tc.code || st.Reason != tc.reason || st.Status != metav1.StatusFailure {
				t.Errorf("got %d %+v", rsp.Code, st)
			}
		})
	}
}

func TestRouteWithoutRouteCall(t *testing.T) {
	// Served by a plain http.Server, without routes.NewHandler: the identifier comes from the
	// mux's path values.
	mux := http.NewServeMux()
	mux.Handle("GET /x/namespaces/{namespace}/foos/{name}", Route(echoRoute))
	req, err := http.NewRequestWithContext(t.Context(), "GET", "/x/namespaces/default/foos/a", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{header: http.Header{}}
	mux.ServeHTTP(rec, req)
	if want := `GET  path="" ns="default" name="a" body="" parent=false secret="" info=false q=`; rec.body != want {
		t.Errorf("got %s\nwant %s", rec.body, want)
	}
}

type recorder struct {
	header http.Header
	code   int
	body   string
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(code int)        { r.code = code }
func (r *recorder) Write(b []byte) (int, error) { r.body += string(b); return len(b), nil }
