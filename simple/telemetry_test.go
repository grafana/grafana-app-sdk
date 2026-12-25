package simple

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/k8s"
	"github.com/grafana/grafana-app-sdk/resource"
)

// useTestTracer swaps the package tracer for one backed by a span recorder, and restores the old one on cleanup.
func useTestTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	tracerMux.RLock()
	prev := tracer
	tracerMux.RUnlock()
	SetTracer(tp.Tracer("test"))
	t.Cleanup(func() {
		SetTracer(prev)
		_ = tp.Shutdown(context.Background())
	})
	return rec
}

func spanAttrs(s sdktrace.ReadOnlySpan) map[attribute.Key]string {
	out := make(map[attribute.Key]string)
	for _, kv := range s.Attributes() {
		out[kv.Key] = kv.Value.Emit()
	}
	return out
}

func TestGetTracer(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		tracerMux.RLock()
		prev := tracer
		tracerMux.RUnlock()
		SetTracer(nil)
		t.Cleanup(func() { SetTracer(prev) })
		assert.NotNil(t, GetTracer())
	})
	t.Run("custom", func(t *testing.T) {
		rec := useTestTracer(t)
		_, span := GetTracer().Start(context.Background(), "custom")
		span.End()
		require.Len(t, rec.Ended(), 1)
		assert.Equal(t, "custom", rec.Ended()[0].Name())
	})
}

func TestApp_Validate_Telemetry(t *testing.T) {
	kind := testKind()
	req := &app.AdmissionRequest{
		Action:  resource.AdmissionActionUpdate,
		Group:   kind.Group(),
		Version: kind.Version(),
		Kind:    kind.Kind(),
		Object:  &resource.UntypedObject{},
	}
	expectedAttrs := map[attribute.Key]string{
		attrGroup:   kind.Group(),
		attrVersion: kind.Version(),
		attrKind:    kind.Kind(),
		attrAction:  string(resource.AdmissionActionUpdate),
	}

	t.Run("success", func(t *testing.T) {
		rec := useTestTracer(t)
		var handlerSpan trace.SpanContext
		a := createTestApp(t, AppConfig{ManagedKinds: []AppManagedKind{{
			Kind: kind,
			Validator: &Validator{ValidateFunc: func(ctx context.Context, _ *app.AdmissionRequest) error {
				handlerSpan = trace.SpanContextFromContext(ctx)
				return nil
			}},
		}}})
		require.NoError(t, a.Validate(context.Background(), req))

		spans := rec.Ended()
		require.Len(t, spans, 1)
		assert.Equal(t, spanNameValidate, spans[0].Name())
		assert.Equal(t, codes.Unset, spans[0].Status().Code)
		assert.Empty(t, spans[0].Events())
		assert.Equal(t, expectedAttrs, spanAttrs(spans[0]))
		// The handler runs inside the span, so anything it traces is a child of it
		assert.Equal(t, spans[0].SpanContext().SpanID(), handlerSpan.SpanID())

		assert.Equal(t, 1.0, testutil.ToFloat64(a.admissionTotal.WithLabelValues(
			"validate", kind.Group(), kind.Kind(), kind.Version(), string(req.Action), "success")))
	})

	t.Run("error", func(t *testing.T) {
		rec := useTestTracer(t)
		expectedErr := errors.New("denied")
		a := createTestApp(t, AppConfig{ManagedKinds: []AppManagedKind{{
			Kind: kind,
			Validator: &Validator{ValidateFunc: func(context.Context, *app.AdmissionRequest) error {
				return expectedErr
			}},
		}}})
		require.ErrorIs(t, a.Validate(context.Background(), req), expectedErr)

		spans := rec.Ended()
		require.Len(t, spans, 1)
		assert.Equal(t, spanNameValidate, spans[0].Name())
		assert.Equal(t, codes.Error, spans[0].Status().Code)
		assert.Equal(t, "denied", spans[0].Status().Description)
		require.Len(t, spans[0].Events(), 1)
		assert.Equal(t, "exception", spans[0].Events()[0].Name)

		assert.Equal(t, 1.0, testutil.ToFloat64(a.admissionTotal.WithLabelValues(
			"validate", kind.Group(), kind.Kind(), kind.Version(), string(req.Action), "error")))
	})

	t.Run("not implemented creates no span", func(t *testing.T) {
		rec := useTestTracer(t)
		a := createTestApp(t, AppConfig{ManagedKinds: []AppManagedKind{{Kind: kind}}})
		require.ErrorIs(t, a.Validate(context.Background(), req), app.ErrNotImplemented)
		assert.Empty(t, rec.Ended())
	})
}

func TestApp_Mutate_Telemetry(t *testing.T) {
	kind := testKind()
	req := &app.AdmissionRequest{
		Action:  resource.AdmissionActionCreate,
		Group:   kind.Group(),
		Version: kind.Version(),
		Kind:    kind.Kind(),
		Object:  &resource.UntypedObject{},
	}
	expectedAttrs := map[attribute.Key]string{
		attrGroup:   kind.Group(),
		attrVersion: kind.Version(),
		attrKind:    kind.Kind(),
		attrAction:  string(resource.AdmissionActionCreate),
	}

	t.Run("success", func(t *testing.T) {
		rec := useTestTracer(t)
		var handlerSpan trace.SpanContext
		a := createTestApp(t, AppConfig{ManagedKinds: []AppManagedKind{{
			Kind: kind,
			Mutator: &Mutator{MutateFunc: func(ctx context.Context, _ *app.AdmissionRequest) (*app.MutatingResponse, error) {
				handlerSpan = trace.SpanContextFromContext(ctx)
				return &app.MutatingResponse{}, nil
			}},
		}}})
		_, err := a.Mutate(context.Background(), req)
		require.NoError(t, err)

		spans := rec.Ended()
		require.Len(t, spans, 1)
		assert.Equal(t, spanNameMutate, spans[0].Name())
		assert.Equal(t, codes.Unset, spans[0].Status().Code)
		assert.Empty(t, spans[0].Events())
		assert.Equal(t, expectedAttrs, spanAttrs(spans[0]))
		assert.Equal(t, spans[0].SpanContext().SpanID(), handlerSpan.SpanID())

		assert.Equal(t, 1.0, testutil.ToFloat64(a.admissionTotal.WithLabelValues(
			"mutate", kind.Group(), kind.Kind(), kind.Version(), string(req.Action), "success")))
	})

	t.Run("error", func(t *testing.T) {
		rec := useTestTracer(t)
		expectedErr := errors.New("cannot mutate")
		a := createTestApp(t, AppConfig{ManagedKinds: []AppManagedKind{{
			Kind: kind,
			Mutator: &Mutator{MutateFunc: func(context.Context, *app.AdmissionRequest) (*app.MutatingResponse, error) {
				return nil, expectedErr
			}},
		}}})
		_, err := a.Mutate(context.Background(), req)
		require.ErrorIs(t, err, expectedErr)

		spans := rec.Ended()
		require.Len(t, spans, 1)
		assert.Equal(t, spanNameMutate, spans[0].Name())
		assert.Equal(t, codes.Error, spans[0].Status().Code)
		assert.Equal(t, "cannot mutate", spans[0].Status().Description)
		require.Len(t, spans[0].Events(), 1)
		assert.Equal(t, "exception", spans[0].Events()[0].Name)

		assert.Equal(t, 1.0, testutil.ToFloat64(a.admissionTotal.WithLabelValues(
			"mutate", kind.Group(), kind.Kind(), kind.Version(), string(req.Action), "error")))
	})

	t.Run("not implemented creates no span", func(t *testing.T) {
		rec := useTestTracer(t)
		a := createTestApp(t, AppConfig{})
		_, err := a.Mutate(context.Background(), req)
		require.ErrorIs(t, err, app.ErrNotImplemented)
		assert.Empty(t, rec.Ended())
	})
}

func TestApp_Convert_Telemetry(t *testing.T) {
	req := app.ConversionRequest{
		SourceGVK: schema.GroupVersionKind{Group: "foo", Version: "v1", Kind: "baz"},
		TargetGVK: schema.GroupVersionKind{Group: "foo", Version: "v2", Kind: "baz"},
		Raw:       app.RawObject{},
	}
	expectedAttrs := map[attribute.Key]string{
		attrGroup:         "foo",
		attrKind:          "baz",
		attrSourceVersion: "v1",
		attrTargetVersion: "v2",
	}
	newApp := func(t *testing.T, fn func(k8s.RawKind, string) ([]byte, error)) *App {
		t.Helper()
		return createTestApp(t, AppConfig{Converters: map[schema.GroupKind]Converter{
			{Group: "foo", Kind: "baz"}: &testConverter{fn},
		}})
	}

	t.Run("success", func(t *testing.T) {
		rec := useTestTracer(t)
		a := newApp(t, func(k8s.RawKind, string) ([]byte, error) { return []byte(`{}`), nil })
		_, err := a.Convert(context.Background(), req)
		require.NoError(t, err)

		spans := rec.Ended()
		require.Len(t, spans, 1)
		assert.Equal(t, spanNameConvert, spans[0].Name())
		assert.Equal(t, codes.Unset, spans[0].Status().Code)
		assert.Empty(t, spans[0].Events())
		assert.Equal(t, expectedAttrs, spanAttrs(spans[0]))

		assert.Equal(t, 1.0, testutil.ToFloat64(a.conversionTotal.WithLabelValues("foo", "baz", "v1", "v2", "success")))
	})

	t.Run("error", func(t *testing.T) {
		rec := useTestTracer(t)
		expectedErr := errors.New("cannot convert")
		a := newApp(t, func(k8s.RawKind, string) ([]byte, error) { return nil, expectedErr })
		_, err := a.Convert(context.Background(), req)
		require.ErrorIs(t, err, expectedErr)

		spans := rec.Ended()
		require.Len(t, spans, 1)
		assert.Equal(t, spanNameConvert, spans[0].Name())
		assert.Equal(t, codes.Error, spans[0].Status().Code)
		assert.Equal(t, "cannot convert", spans[0].Status().Description)
		require.Len(t, spans[0].Events(), 1)
		assert.Equal(t, "exception", spans[0].Events()[0].Name)

		assert.Equal(t, 1.0, testutil.ToFloat64(a.conversionTotal.WithLabelValues("foo", "baz", "v1", "v2", "error")))
	})

	t.Run("not implemented creates no span", func(t *testing.T) {
		rec := useTestTracer(t)
		a := createTestApp(t, AppConfig{})
		_, err := a.Convert(context.Background(), req)
		require.ErrorIs(t, err, app.ErrNotImplemented)
		assert.Empty(t, rec.Ended())
	})
}
