# Plugin manifests and incremental v3 migration

Use `app/pluginmanifest` to convert AppManifest v1alpha2 JSON or `app.ManifestData` into plugin
SDK v3 declarations. Supply the plugin-level properties, such as the plugin ID, yourself. An app
plugin (ID ending in `-app`) also declares the `Settings` kind in the group named by its ID, which
app-sdk left to Grafana: derive the properties from plugin.json with the plugin SDK's
`plugin.DeriveManifestFromPluginJSON`, which adds that group. Export yields one AppManifest per API
group and omits plugin-only properties. It skips the Settings group and its default resource and proxy
routes when there are no other kinds or routes. Exported JSON has stable key order, so unchanged
declarations produce identical files.

Import rejects declarations a PluginManifest cannot hold rather than dropping them: unknown
fields, a role kind with both `permissionSet` and `verbs`, role route lists, and
`roleBindings.additional`. Each custom route method needs a nonblank `operationId`.
When no preferred version is set,
the last version that is not a `rewrite` alias is preferred. Errors name the input's index and
API group, and a failed import returns no manifest.

## `plugin.Run`

`plugin.Run(provider)` converts the App's manifest with the same package, so invalid API
declarations stop the plugin before it starts. Roles are left out of that conversion: Grafana
registers them from the plugin's manifest files, and the plugin SDK does not use them at runtime.
The plugin ID must end in `-app` or `-datasource`, and an app gets the settings group derived
from its ID.

`plugin.Run` starts through the plugin SDK's `plugin.Run`, which loads the process settings first:
a `--config` INI file, `cfg:` properties and the environment. `--config-check` validates them and
exits without creating the App. An App with process settings of its own declares them as a struct
and starts with `plugin.RunWithConfig(func(cfg Config) app.Provider { ... })`. The plugin SDK loads
`Config` from the `[app]` section and `GF_PLUGIN_APP_*` variables, applies its defaults and
`Validate` method, and the function passes it on, for example as the provider's
`app.SpecificConfig`. A setting the App read with `os.Getenv` before keeps its variable with a
`legacyEnvVar` tag, such as `legacyEnvVar:"AI_GATEWAY_URL"`; the plugin SDK logs a warning
when that variable is used. See the plugin SDK's configuration guide for the names.

Runner selection stays with the App. Use `WithTarget` or `GF_APP_TARGET` to choose named runners.
The App ignores `plugin.target` and `GF_PLUGIN_TARGET` and always serves the API.

The App's kube config still comes from the `GF_API_ACCESS_*` variables only. `BuildKubeConfig` and `WithKubeConfig` are
deprecated: for new clients of Grafana's APIs, use the plugin SDK's `grafanaclient.New` and
`resourceclient.NewClientRegistry`, which read the same settings as the rest of the plugin.

The App's runner reports its health checks to the plugin SDK, which includes them in `/healthz`
while the gRPC server runs.

## Keeping watchers

Existing watchers and reconcilers keep running under `plugin.Run(provider)`. A plugin that
builds its own plugin SDK `RunOpts` can register the initialized `*simple.App` as the
`informers` runnable, which runs and checks only its informers, or wrap any app-sdk runner with
`plugin/appadapter.Runnable`. See [conversion and adapter examples](../../app/pluginmanifest/README.md).
