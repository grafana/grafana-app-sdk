package hooks

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/resource"
)

var barKind = resource.Kind{
	Schema: resource.NewSimpleSchema("example.grafana.app", "v1", &resource.UntypedObject{}, &resource.UntypedList{},
		resource.WithKind("Bar"), resource.WithPlural("bars")),
}

func TestRegistry_CustomRoutes(t *testing.T) {
	reg, err := NewRegistry(&app.Runtime{})
	require.NoError(t, err)
	called := ""
	route := func(name string) RouteFunc {
		return func(context.Context, app.CustomRouteResponseWriter, *app.CustomRouteRequest) error {
			called = name
			return nil
		}
	}
	reg.ForKind(barKind).CustomRoute("get", "/status", route("kind"))
	reg.VersionRoute("example.grafana.app", "v1", true, "GET", "search", route("version"))

	tests := []struct {
		name string
		id   resource.FullIdentifier
		path string
		want string
	}{
		{"by kind", resource.FullIdentifier{Group: "example.grafana.app", Version: "v1", Kind: "Bar"}, "status", "kind"},
		{"by plural", resource.FullIdentifier{Group: "example.grafana.app", Version: "v1", Plural: "bars"}, "/status", "kind"},
		{"version route", resource.FullIdentifier{Group: "example.grafana.app", Version: "v1", Namespace: "default"}, "search", "version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called = ""
			err := reg.CallCustomRoute(context.Background(), httptest.NewRecorder(),
				&app.CustomRouteRequest{ResourceIdentifier: tt.id, Method: "GET", Path: tt.path})
			require.NoError(t, err)
			assert.Equal(t, tt.want, called)
		})
	}

	err = reg.CallCustomRoute(context.Background(), httptest.NewRecorder(), &app.CustomRouteRequest{
		ResourceIdentifier: resource.FullIdentifier{Group: "example.grafana.app", Version: "v1", Kind: "Bar"},
		Method:             "POST", Path: "status",
	})
	assert.ErrorIs(t, err, app.ErrCustomRouteNotFound)
}

func TestRegistry_Coverage(t *testing.T) {
	reg, err := NewRegistry(&app.Runtime{})
	require.NoError(t, err)
	reg.ForKind(barKind).
		Mutate(func(context.Context, *app.AdmissionRequest) (*app.MutatingResponse, error) { return nil, nil }).
		Convert(func(context.Context, app.ConversionRequest) (*app.RawObject, error) { return nil, nil })

	gvk := barKind.GroupVersionKind()
	assert.False(t, reg.Validates(gvk))
	assert.True(t, reg.Mutates(gvk))
	assert.True(t, reg.Converts(gvk.GroupKind()))
	assert.False(t, reg.Converts(schema.GroupKind{Group: "example.grafana.app", Kind: "Other"}))
}
