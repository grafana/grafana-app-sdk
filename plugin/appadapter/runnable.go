package appadapter

import (
	"context"
	"errors"
	"fmt"

	sdkplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/health"
)

// Runnable adapts an initialized app-sdk runner for plugin SDK RunOpts.Runnables.
// Use a.Runner() for all of an App's background work, or a named runner such as
// simple.RunnerNameInformers to retain only its watchers and reconcilers.
// The App still owns informer configuration, clients, retries and event delivery.
// The plugin SDK owns startup and cancellation; declare target in its PluginManifest.
// Target names are validated by the plugin SDK when it starts.
func Runnable(target string, runner app.Runnable) sdkplugin.Runnable {
	return &runnableAdapter{target: target, runner: runner}
}

type runnableAdapter struct {
	target string
	runner app.Runnable
}

func (r *runnableAdapter) Target() string { return r.target }

func (r *runnableAdapter) Run(ctx context.Context) error {
	if r.runner == nil {
		return fmt.Errorf("runnable %q has no app-sdk runner", r.target)
	}
	return r.runner.Run(ctx)
}

func (r *runnableAdapter) HealthCheck(ctx context.Context) error {
	if r.runner == nil {
		return fmt.Errorf("runnable %q has no app-sdk runner", r.target)
	}
	if check, ok := r.runner.(interface{ HealthCheck(context.Context) error }); ok {
		return check.HealthCheck(ctx)
	}
	checker, ok := r.runner.(health.Checker)
	if !ok {
		return nil
	}
	var result error
	for _, check := range checker.HealthChecks() {
		if err := check.HealthCheck(ctx); err != nil {
			result = errors.Join(result, fmt.Errorf("%s: %w", check.HealthCheckName(), err))
		}
	}
	return result
}
