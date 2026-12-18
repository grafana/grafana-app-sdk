package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/health"
	"github.com/grafana/grafana-app-sdk/hooks"
	"github.com/grafana/grafana-app-sdk/resource"
)

var fooKind = resource.Kind{
	Schema: resource.NewSimpleSchema("example.grafana.app", "v1", &resource.UntypedObject{}, &resource.UntypedList{},
		resource.WithKind("Foo"), resource.WithPlural("foos")),
}

func manifestWithValidation() app.ManifestData {
	return app.ManifestData{
		AppName: "example",
		Group:   "example.grafana.app",
		Versions: []app.ManifestVersion{{
			Name: "v1",
			Kinds: []app.ManifestVersionKind{{
				Kind: "Foo",
				Admission: &app.AdmissionCapabilities{Validation: &app.ValidationCapability{
					Operations: []app.AdmissionOperation{app.AdmissionOperationCreate},
				}},
			}},
		}},
	}
}

func newApp(t *testing.T, def app.Definition, cfg app.Config) (app.App, error) {
	t.Helper()
	cfg.ManifestData = manifestWithValidation()
	return app.FromDefinition(def, nil).NewApp(cfg)
}

func hooksOnly(validate hooks.ValidateFunc) func(rt *app.Runtime) (*app.Parts, error) {
	return func(rt *app.Runtime) (*app.Parts, error) {
		reg, err := hooks.NewRegistry(rt)
		if err != nil {
			return nil, err
		}
		k := reg.ForKind(fooKind)
		if validate != nil {
			k.Validate(validate)
		}
		return &app.Parts{Kinds: reg.Kinds(), Admission: reg}, nil
	}
}

func TestFromDefinition_DispatchesToHooks(t *testing.T) {
	errInvalid := errors.New("invalid")
	a, err := newApp(t, app.Definition{Build: hooksOnly(func(context.Context, *app.AdmissionRequest) error {
		return errInvalid
	})}, app.Config{})
	require.NoError(t, err)

	err = a.Validate(context.Background(), &app.AdmissionRequest{Group: "example.grafana.app", Version: "v1", Kind: "Foo"})
	assert.ErrorIs(t, err, errInvalid)
	_, err = a.Mutate(context.Background(), &app.AdmissionRequest{Group: "example.grafana.app", Version: "v1", Kind: "Foo"})
	assert.ErrorIs(t, err, app.ErrNotImplemented)
	_, err = a.Convert(context.Background(), app.ConversionRequest{})
	assert.ErrorIs(t, err, app.ErrNotImplemented)
}

func TestFromDefinition_ValidatesPartsAgainstManifest(t *testing.T) {
	_, err := newApp(t, app.Definition{Build: hooksOnly(nil)}, app.Config{})
	assert.ErrorContains(t, err, "supports validation but has no validator")

	_, err = newApp(t, app.Definition{Build: func(*app.Runtime) (*app.Parts, error) { return nil, nil }}, app.Config{})
	assert.ErrorContains(t, err, "not in the app's parts")
}

func TestFromDefinition_RequiredCapabilities(t *testing.T) {
	const bus app.Capability = "bus"
	def := app.Definition{
		Needs: app.Needs{Required: []app.Capability{bus}},
		Build: hooksOnly(func(context.Context, *app.AdmissionRequest) error { return nil }),
	}

	_, err := newApp(t, def, app.Config{})
	assert.ErrorContains(t, err, "does not provide required capabilities [bus]")

	_, err = newApp(t, def, app.Config{Capabilities: map[app.Capability]any{bus: struct{}{}}})
	assert.NoError(t, err)
}

func TestRuntime_Undeclared(t *testing.T) {
	rt := &app.Runtime{}
	rt.Provide("bus", 1)
	v, ok := app.Lookup[int](rt, "bus")
	assert.True(t, ok)
	assert.Equal(t, 1, v)
	_, ok = app.Lookup[string](rt, "bus")
	assert.False(t, ok)
	assert.Equal(t, []app.Capability{"bus"}, rt.Undeclared())
}

func TestFromDefinition_Metrics(t *testing.T) {
	def := app.Definition{Build: hooksOnly(func(context.Context, *app.AdmissionRequest) error { return nil })}

	t.Run("runner without a registerer collects them", func(t *testing.T) {
		a, err := newApp(t, def, app.Config{})
		require.NoError(t, err)
		assert.NotEmpty(t, a.PrometheusCollectors())
	})

	t.Run("runner with a registerer gets them registered", func(t *testing.T) {
		reg := prometheus.NewPedanticRegistry()
		a, err := newApp(t, def, app.Config{Registerer: reg})
		require.NoError(t, err)
		assert.Empty(t, a.PrometheusCollectors())

		require.NoError(t, a.Validate(context.Background(),
			&app.AdmissionRequest{Group: "example.grafana.app", Version: "v1", Kind: "Foo"}))
		families, err := reg.Gather()
		require.NoError(t, err)
		assert.NotEmpty(t, families)
	})
}

func TestFromDefinition_RunnableReadiness(t *testing.T) {
	release := make(chan struct{})
	def := app.Definition{Build: func(rt *app.Runtime) (*app.Parts, error) {
		parts, err := hooksOnly(func(context.Context, *app.AdmissionRequest) error { return nil })(rt)
		if err != nil {
			return nil, err
		}
		parts.Runnables = map[string]app.ReadyRunnable{
			"loop": app.ReadyRunnableFunc(func(ctx context.Context, ready func()) error {
				<-release
				ready()
				<-ctx.Done()
				return nil
			}),
		}
		return parts, nil
	}}
	a, err := newApp(t, def, app.Config{})
	require.NoError(t, err)
	named := a.(app.NamedRunnerProvider).NamedRunners()
	require.Contains(t, named, "loop")
	check := findCheck(t, a.HealthChecks(), "example/loop")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- a.Runner().Run(ctx) }()

	assert.ErrorIs(t, check.HealthCheck(ctx), app.ErrNotReady)
	close(release)
	assert.Eventually(t, func() bool { return check.HealthCheck(ctx) == nil }, time.Second, time.Millisecond)

	cancel()
	require.NoError(t, <-done)
	assert.ErrorIs(t, check.HealthCheck(context.Background()), app.ErrNotReady)
}

func findCheck(t *testing.T, checks []health.Check, name string) health.Check {
	t.Helper()
	for _, c := range checks {
		if c.HealthCheckName() == name {
			return c
		}
	}
	t.Fatalf("no health check named %q", name)
	return nil
}
