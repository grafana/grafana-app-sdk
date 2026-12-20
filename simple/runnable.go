package simple

import (
	"context"
	"errors"
	"fmt"
)

// Target names the informer runnable used by the plugin SDK migration adapter.
// Declare "informers" in the PluginManifest when registering the App as a runnable.
func (*App) Target() string { return RunnerNameInformers }

// Run starts only the configured informers and their watchers and reconcilers
// for the plugin SDK migration adapter. Additional runners are not started.
// Use Runner().Run to run all background work instead; do not run both together.
func (a *App) Run(ctx context.Context) error {
	return a.informerController.Run(ctx)
}

// HealthCheck reports informer health for the plugin SDK migration adapter.
func (a *App) HealthCheck(ctx context.Context) error {
	var result error
	for _, check := range a.informerController.HealthChecks() {
		if err := check.HealthCheck(ctx); err != nil {
			result = errors.Join(result, fmt.Errorf("%s: %w", check.HealthCheckName(), err))
		}
	}
	return result
}
