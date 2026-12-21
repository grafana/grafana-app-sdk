package plugin

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	backendapp "github.com/grafana/grafana-plugin-sdk-go/backend/app"
	sdkauth "github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	"github.com/grafana/grafana-plugin-sdk-go/v3/buildinfo"
	sdklogging "github.com/grafana/grafana-plugin-sdk-go/v3/logging"
	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	"github.com/grafana/grafana-plugin-sdk-go/v3/manifest/manifestio"
	sdkplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin"
	"google.golang.org/grpc"
	"k8s.io/client-go/rest"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/app/pluginmanifest"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/grafana-app-sdk/plugin/appadapter"
)

// Run serves an App as a Grafana plugin with the plugin SDK v3
// (github.com/grafana/grafana-plugin-sdk-go/v3/plugin.Run). It creates
// the App from provider, serves its admission, conversion, routes and any data
// and health services over the grafana.plugin.v3 protocol (see
// appadapter.Handlers), and runs its runner.
//
//	func main() {
//		if err := plugin.Run(myapp.Provider()); err != nil {
//			logging.DefaultLogger.Error(err.Error())
//			os.Exit(1)
//		}
//	}
//
// Run sets logging.DefaultLogger to the plugin SDK's logger, so the App's logs
// are written where Grafana reads the plugin's logs.
//
// The plugin SDK loads its process settings before Run creates the App: a file
// given with --config, cfg: properties, and the environment. --config-check
// validates them and exits without creating the App. To give the App typed
// settings of its own, use RunWithConfig.
//
// The plugin ID must be a lowercase DNS subdomain ending in "-app" or "-datasource".
// The App's API group must equal it, end in ".ext.grafana.app", or equal
// "<pluginID>.datasource.grafana.app". The plugin SDK checks both before startup.
//
// The plugin SDK verifies each request's access token with the signing keys in
// GF_JWKS_URL or GF_JWKS. Tokens must have the plugin ID or the manifest's API
// group as an audience. Without signing keys, requests are rejected, unless
// GF_PLUGIN_INSECURE_SKIP_AUTHENTICATION=true, which Grafana sets from
// insecure_skip_authentication = true in the plugin's [plugin.<id>] settings,
// skips verification for local development. The plugin still starts without
// either.
//
// Run gives the App a kube config built from the GF_API_ACCESS_* variables
// (see BuildKubeConfig), or the one from WithKubeConfig, both deprecated. Without
// one, the App's runner is not started, since its informers and other runnables
// have no API server to talk to. New code that calls Grafana's APIs uses the
// plugin SDK's grafanaclient and resourceclient instead.
//
// An App that implements app.NamedRunnerProvider (simple.App does, see
// simple.App.AddNamedRunnable) can run just some of its named runnables, for
// example to split its informers from its other background work across
// deployments. Select them with WithTarget or GF_APP_TARGET, as a
// comma-separated list of names. The default, "all", runs the whole App runner,
// and "none" runs no runnables. The plugin server, including the API and
// diagnostics such as metrics, always runs. For example, to split an App across
// two deployments:
//
//	GF_APP_TARGET=none ./my-plugin       # serves the API only
//	GF_APP_TARGET=informers ./my-plugin  # also runs the informers (reconcilers and watchers)
//
// simple.App registers its informers as "informers". Any other name is one the
// App registered itself, for example with AddNamedRunnable("my-task", runnable),
// and several names can be selected with GF_APP_TARGET=informers,my-task.
//
// Run serves the grafana.plugin.v3 services. A plugin that also answers plugin
// protocol v2 calls (plugin SDK v0's query, stream, health and resource calls),
// for example on a Grafana that sends them, passes their instance factory with
// WithAppFunc:
//
//	err := plugin.Run(
//		myapp.Provider(),
//		plugin.WithPluginID("my-existing-app"),
//		plugin.WithAppFunc(newInstance),
//	)
//
// Each v2 call reaches the instance for its app settings. When it carries the
// caller's access token (X-Access-Token), the token is checked with the same
// signing keys, and the handler's outgoing calls act on behalf of the caller. A
// token that does not verify fails the call. A call without a token has no
// caller and acts as the plugin. CallResource handlers also get the app
// instance settings as resource.RouteRequestInfo (see
// resource.RouteRequestInfoFrom).
func Run(provider app.Provider, opts ...RunOption) error {
	return RunWithConfig(func(sdkplugin.StandardConfig) app.Provider { return provider }, opts...)
}

// RunWithConfig is Run for an App with process settings of its own. The plugin SDK
// loads T from the [app] section of the --config file, cfg:app.* properties and
// GF_PLUGIN_APP_* or GF_PLUGIN_<PLUGIN_ID>_APP_* variables, applies its defaults
// and Validate method, and then RunWithConfig creates the App from provider(cfg).
// Pass the result to app.SpecificConfig, for example, to reach the App's factory:
//
//	type Config struct {
//		GatewayURL string        `required:"true" legacyEnvVar:"AI_GATEWAY_URL"`
//		Timeout    time.Duration `default:"30s"`
//	}
//
//	func main() {
//		err := plugin.RunWithConfig(func(cfg Config) app.Provider {
//			return simple.NewAppProvider(manifestdata.LocalManifest(), cfg, newApp)
//		})
//		...
//	}
//
// GatewayURL is read from GF_PLUGIN_APP_GATEWAY_URL. Its legacyEnvVar tag also reads
// AI_GATEWAY_URL, the variable an App read with os.Getenv before, and logs a warning
// when it is used, so deployments can rename the variable later.
//
// T is a struct with exported fields, or the type generated from plugin.config in CUE.
// See the plugin SDK's configuration guide (docs/configuration.md) for the field tags and
// how Grafana's [plugin.<id>] settings map to them. These are settings for the whole
// process; settings that differ per app instance stay in the app's settings resource.
func RunWithConfig[T any](provider func(T) app.Provider, opts ...RunOption) error {
	var cfg runConfig
	for _, o := range opts {
		o(&cfg)
	}
	if provider == nil {
		return errors.New("provider cannot be nil")
	}
	return start(func(settings T) (sdkplugin.RunOpts, error) {
		return cfg.configure(provider(settings))
	})
}

// configure creates the App from provider and returns the plugin SDK options that serve it.
func (cfg *runConfig) configure(provider app.Provider) (sdkplugin.RunOpts, error) {
	// Forward logs into the plugin logger stream so they appear cleanly in Grafana logs.
	logging.DefaultLogger = NewLogger(sdklogging.DefaultLogger)

	if provider == nil {
		return sdkplugin.RunOpts{}, errors.New("provider cannot be nil")
	}
	manifestData := provider.Manifest().ManifestData
	if manifestData == nil {
		return sdkplugin.RunOpts{}, errors.New("embedded manifest required")
	}

	// If the pluginID was not given, use the plugin.json ID that the plugin SDK
	// build compiles in, or else the manifest's app name. The authenticator
	// accepts it as a token audience, and Grafana sets that to the plugin.json ID.
	if cfg.pluginID == "" {
		if info, err := buildinfo.GetBuildInfo(); err == nil && info.PluginID != "" {
			cfg.pluginID = info.PluginID
		} else {
			cfg.pluginID = manifestData.AppName
		}
	}

	if len(cfg.targets) == 0 {
		cfg.targets = parseTargets(os.Getenv(EnvVarTarget))
	}
	runnerTargets, err := resolveTargets(cfg.targets)
	if err != nil {
		return sdkplugin.RunOpts{}, err
	}

	// The plugin SDK does not use roles at runtime: Grafana registers them from the
	// plugin's manifest files. Leaving them out keeps role route lists and additional
	// bindings, which a PluginManifest cannot express, from stopping the app.
	runtimeData := *manifestData
	runtimeData.Roles, runtimeData.RoleBindings = nil, nil
	properties, err := pluginProperties(cfg.pluginID)
	if err != nil {
		return sdkplugin.RunOpts{}, err
	}
	sdkManifest, err := pluginmanifest.FromAppManifests(properties, runtimeData)
	if err != nil {
		return sdkplugin.RunOpts{}, err
	}

	if cfg.kubeConfig == nil {
		kubeConfig, err := BuildKubeConfig(*manifestData)
		if err != nil {
			logging.DefaultLogger.Warn("no kube config for api access", "error", err)
		} else {
			cfg.kubeConfig = kubeConfig
		}
	}

	var kubeConfig rest.Config
	if cfg.kubeConfig != nil {
		kubeConfig = *cfg.kubeConfig
	}

	appConfig := app.Config{
		KubeConfig:     kubeConfig,
		ManifestData:   *manifestData,
		SpecificConfig: provider.SpecificConfig(),
	}
	a, err := provider.NewApp(appConfig)
	if err != nil {
		return sdkplugin.RunOpts{}, err
	}

	runner, err := selectRunner(a, runnerTargets)
	if err != nil {
		return sdkplugin.RunOpts{}, err
	}

	runners := cfg.runners(runner)
	return sdkplugin.RunOpts{
		Manifest: pluginManifest(sdkManifest, runners),
		Handlers: appadapter.Handlers(a),
		// RegisterGRPCServices is deprecated in the plugin SDK: it exists only for WithAppFunc.
		RegisterGRPCServices: cfg.services(), //nolint:staticcheck
		Runnables:            runners,
	}, nil
}

// pluginManifest returns the plugin SDK manifest: the plugin's ID, the App's API group, a gRPC
// server, and the App's runner if Run starts it.
func pluginManifest(manifest sdkmanifest.PluginManifest, runners []sdkplugin.Runnable) sdkmanifest.PluginManifest {
	for _, r := range runners {
		manifest.Runnables = append(manifest.Runnables, sdkmanifest.Runnable{
			Target:      r.Target(),
			Description: "The App's runner, with the runnables selected by GF_APP_TARGET",
		})
	}
	return manifest
}

// services returns the plugin SDK RunOpts.RegisterGRPCServices that serve plugin protocol v2 calls
// with the instances from WithAppFunc, or nil without it.
func (cfg *runConfig) services() func(*grpc.Server, sdkauth.Settings) error {
	if cfg.appFunc == nil {
		return nil
	}
	return v2Services(cfg.appFunc)
}

// start runs configure with the plugin SDK. Run selects the App's runnables itself from
// GF_APP_TARGET, and always serves the API, so it launches every target: the plugin SDK would
// otherwise read GF_APP_TARGET as its own runner names.
func start[T any](configure func(T) (sdkplugin.RunOpts, error)) error {
	if runPlugin != nil {
		opts, err := sdkplugin.ConfigureDefaults(configure)
		if err != nil {
			return err
		}
		return runPlugin(opts)
	}
	return sdkplugin.Run(configure, sdkplugin.WithTargets(sdkplugin.TargetAll))
}

// runPlugin, when tests set it, receives the options built from T's defaults instead of the
// plugin SDK starting them, so that tests can run Run without a plugin host.
var runPlugin func(opts sdkplugin.RunOpts) error

// appRunnerTarget names the App's runner for the plugin SDK, which runs and stops it with the plugin.
const appRunnerTarget = "app"

// runners returns the plugin SDK runner for the App's runner, if there is one and it can reach the
// API server. Without a kube config, its runnables would only fail repeatedly.
func (cfg *runConfig) runners(runner app.Runnable) []sdkplugin.Runnable {
	if runner == nil {
		return nil
	}
	if cfg.kubeConfig == nil {
		logging.DefaultLogger.Info("not starting the app runner: no kube config for api access", "pluginId", cfg.pluginID)
		return nil
	}
	return []sdkplugin.Runnable{appadapter.Runnable(appRunnerTarget, runner)}
}

const (
	// TargetAll is the target which runs all of the App's runnables. It is the default.
	TargetAll = "all"
	// TargetNone is the target which runs none of the App's runnables.
	TargetNone = "none"
)

// resolveTargets validates targets and returns the named runnable targets: nil for the App's
// whole Runner(), and empty for no runnables. TargetAll and TargetNone cannot be combined with other targets.
func resolveTargets(targets []string) ([]string, error) {
	for _, t := range targets {
		if (t == TargetAll || t == TargetNone) && len(targets) > 1 {
			return nil, fmt.Errorf("target %q cannot be combined with other targets", t)
		}
	}
	switch {
	case len(targets) == 0, targets[0] == TargetAll:
		return nil, nil
	case targets[0] == TargetNone:
		return []string{}, nil
	}
	return targets, nil
}

// selectRunner returns the Runnable for the named runnable targets from resolveTargets: the App's
// whole Runner() for nil, nil for none, or else the named runnables from app.NamedRunnerProvider.
func selectRunner(a app.App, targets []string) (app.Runnable, error) {
	if targets == nil {
		return a.Runner(), nil
	}
	if len(targets) == 0 {
		return nil, nil
	}
	provider, ok := a.(app.NamedRunnerProvider)
	if !ok {
		return nil, fmt.Errorf("targets %v requested, but the app does not provide named runners", targets)
	}
	named := provider.NamedRunners()
	multi := app.NewMultiRunner()
	for _, t := range targets {
		r, ok := named[t]
		if !ok {
			names := make([]string, 0, len(named))
			for n := range named {
				names = append(names, n)
			}
			slices.Sort(names)
			return nil, fmt.Errorf("unknown target %q: must be %q, %q, or one or more of [%s]", t, TargetAll, TargetNone, strings.Join(names, ", "))
		}
		multi.AddRunnable(r)
	}
	return multi, nil
}

// parseTargets splits a comma-separated target list, dropping blanks and duplicates.
func parseTargets(v string) []string {
	var out []string
	seen := map[string]bool{}
	for t := range strings.SplitSeq(v, ",") {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

// ErrNoSigningKeys means neither GF_JWKS_URL nor GF_JWKS is set. Run then starts the plugin, and the
// plugin SDK rejects its requests unless authentication is skipped for local development.
var ErrNoSigningKeys = sdkauth.ErrNoSigningKeys

// WithKubeConfig sets the rest.Config used to communicate with the Kubernetes API server.
// If not provided, Run will attempt to build one via BuildKubeConfig, and
// without either, the App's runner is not started.
//
// Deprecated: Run builds the App's kube config from the GF_API_ACCESS_* variables
// without it. For other clients, prefer the plugin SDK's clients for Grafana's APIs:
// grafanaclient.New and resourceclient.NewClientRegistry in
// github.com/grafana/grafana-plugin-sdk-go/v3. They read the same settings as the rest
// of the plugin, including a --config file and cfg: properties, which a kube config
// built here does not.
func WithKubeConfig(kubeConfig rest.Config) RunOption {
	return func(cfg *runConfig) {
		cfg.kubeConfig = &kubeConfig
	}
}

// WithTarget selects which of the App's named runnables (see app.NamedRunnerProvider) Run starts,
// instead of the whole App runner. "all" (the default) selects everything and "none" selects nothing,
// and neither can be combined with other names. The plugin server, including the API, always runs.
// Without WithTarget, the targets are read from the comma-separated GF_APP_TARGET.
// Run returns an error if a target does not exist.
func WithTarget(targets ...string) RunOption {
	return func(cfg *runConfig) {
		cfg.targets = targets
	}
}

// WithPluginID overrides the plugin ID, which otherwise defaults to the App's manifest AppName.
func WithPluginID(pluginID string) RunOption {
	return func(cfg *runConfig) {
		cfg.pluginID = pluginID
	}
}

// WithAppFunc serves plugin protocol v2 calls (plugin SDK v0's query, stream, health
// and resource calls) with the instances appFunc creates, one for each app's settings,
// next to the App's grafana.plugin.v3 services. Without it, Run serves no v2 calls.
func WithAppFunc(appFunc backendapp.InstanceFactoryFunc) RunOption {
	return func(cfg *runConfig) {
		cfg.appFunc = appFunc
	}
}

type RunOption func(cfg *runConfig)

type runConfig struct {
	kubeConfig *rest.Config
	pluginID   string
	targets    []string
	appFunc    backendapp.InstanceFactoryFunc
}

// pluginProperties returns the plugin's properties for the plugin SDK's manifest. Every app
// plugin declares the Settings kind in the group named by its ID, which an AppManifest does not
// hold, so an app gets the one Grafana derives from plugin.json.
func pluginProperties(id string) (sdkmanifest.PluginManifest, error) {
	if !strings.HasSuffix(id, "-app") {
		return sdkmanifest.PluginManifest{ID: id, Server: true}, nil
	}
	pluginJSON, err := json.Marshal(map[string]any{"id": id, "type": "app", "backend": true})
	if err != nil {
		return sdkmanifest.PluginManifest{}, err
	}
	return manifestio.FromPluginJSON(bytes.NewReader(pluginJSON))
}
