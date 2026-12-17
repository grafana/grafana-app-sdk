package plugin

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/grafana/grafana-app-sdk/logging"
)

type recordedLog struct {
	level string
	msg   string
	args  []any
}

type recordingLogger struct{ logs []recordedLog }

func (r *recordingLogger) record(level, msg string, args []any) {
	r.logs = append(r.logs, recordedLog{level: level, msg: msg, args: args})
}
func (r *recordingLogger) Debug(msg string, args ...any) { r.record("debug", msg, args) }
func (r *recordingLogger) Info(msg string, args ...any)  { r.record("info", msg, args) }
func (r *recordingLogger) Warn(msg string, args ...any)  { r.record("warn", msg, args) }
func (r *recordingLogger) Error(msg string, args ...any) { r.record("error", msg, args) }

func TestPluginLogger(t *testing.T) {
	sink := &recordingLogger{}
	l := NewLogger(sink)

	l.Info("plain", "k", "v")
	withArgs := l.With("app", "test")
	withArgs.Warn("with", "k", "v")
	withArgs.With("more", 1).Error("nested")
	l.Debug("unchanged by With")

	traceID := trace.TraceID{1}
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID}))
	withArgs.WithContext(ctx).Info("traced")
	require.Same(t, l, l.WithContext(context.Background()), "a context without a trace adds nothing")

	require.Equal(t, []recordedLog{
		{level: "info", msg: "plain", args: []any{"k", "v"}},
		{level: "warn", msg: "with", args: []any{"app", "test", "k", "v"}},
		{level: "error", msg: "nested", args: []any{"app", "test", "more", 1}},
		{level: "debug", msg: "unchanged by With"},
		{level: "info", msg: "traced", args: []any{"app", "test", logging.TraceIDKey, traceID}},
	}, sink.logs)
}
