package plugin

import (
	"context"
	"slices"

	"go.opentelemetry.io/otel/trace"

	"github.com/grafana/grafana-app-sdk/logging"
)

// LevelLogger logs messages at the four levels, with key/value pair arguments.
// The plugin SDK's loggers implement it, in v3 (logging.Logger) and in v0
// (backend/log.Logger).
type LevelLogger interface {
	Debug(msg string, args ...any)
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// NewLogger returns a logging.Logger that writes to l, such as the plugin SDK's
// logging.DefaultLogger, which writes where Grafana reads the plugin's logs.
// Run sets logging.DefaultLogger to NewLogger of the plugin SDK v3's default
// logger.
func NewLogger(l LevelLogger) *PluginLogger {
	return &PluginLogger{
		logger: l,
	}
}

// PluginLogger adapts a plugin SDK logger to logging.Logger. It adds the
// arguments of With, and the trace ID of the context of WithContext, to each
// message.
// nolint:revive
type PluginLogger struct {
	logger LevelLogger
	args   []any
}

func (p *PluginLogger) Debug(msg string, args ...any) { p.logger.Debug(msg, p.with(args)...) }
func (p *PluginLogger) Info(msg string, args ...any)  { p.logger.Info(msg, p.with(args)...) }
func (p *PluginLogger) Warn(msg string, args ...any)  { p.logger.Warn(msg, p.with(args)...) }
func (p *PluginLogger) Error(msg string, args ...any) { p.logger.Error(msg, p.with(args)...) }

func (p *PluginLogger) with(args []any) []any {
	if len(p.args) == 0 {
		return args
	}
	return append(slices.Clip(p.args), args...)
}

// With returns a new Logger with the provided key/value pairs already set
func (p *PluginLogger) With(args ...any) logging.Logger {
	return &PluginLogger{
		logger: p.logger,
		args:   p.with(args),
	}
}

// WithContext returns a new Logger with the trace ID in the provided context as an automatic field.
// If the context does not contain a trace ID, the same logger is returned.
func (p *PluginLogger) WithContext(ctx context.Context) logging.Logger {
	if traceID := trace.SpanFromContext(ctx).SpanContext().TraceID(); traceID.IsValid() {
		return p.With(logging.TraceIDKey, traceID)
	}
	return p
}

// Compile-time interface compliance check
var _ logging.Logger = &PluginLogger{}
