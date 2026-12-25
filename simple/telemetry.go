package simple

import (
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/grafana/grafana-app-sdk/app"
)

const (
	spanNameValidate = "simple-app-validate"
	spanNameMutate   = "simple-app-mutate"
	spanNameConvert  = "simple-app-convert"

	attrGroup         = attribute.Key("app_sdk.group")
	attrVersion       = attribute.Key("app_sdk.version")
	attrKind          = attribute.Key("app_sdk.kind")
	attrAction        = attribute.Key("app_sdk.admission.action")
	attrSourceVersion = attribute.Key("app_sdk.conversion.source_version")
	attrTargetVersion = attribute.Key("app_sdk.conversion.target_version")
)

var (
	tracer    trace.Tracer
	tracerMux sync.RWMutex
)

// SetTracer sets the tracer used for generating spans for this package
func SetTracer(t trace.Tracer) {
	tracerMux.Lock()
	defer tracerMux.Unlock()
	tracer = t
}

// GetTracer returns the trace.Tracer set by SetTracer, or a tracer generated from
// otel.GetTracerProvider().Tracer("sdk-simple") if none has been set.
func GetTracer() trace.Tracer {
	tracerMux.RLock()
	t := tracer
	tracerMux.RUnlock()
	if t != nil {
		return t
	}

	tracerMux.Lock()
	defer tracerMux.Unlock()
	if tracer == nil {
		tracer = otel.GetTracerProvider().Tracer("sdk-simple")
	}
	return tracer
}

// endSpan records err on the span and marks it as failed if err is non-nil, then ends the span.
func endSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

func admissionAttributes(req *app.AdmissionRequest) []attribute.KeyValue {
	return []attribute.KeyValue{
		attrGroup.String(req.Group),
		attrVersion.String(req.Version),
		attrKind.String(req.Kind),
		attrAction.String(string(req.Action)),
	}
}
