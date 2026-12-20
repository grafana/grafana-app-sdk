# Plugin manifests and incremental v3 migration

Use `app/pluginmanifest` to convert AppManifest v1alpha2 JSON or `app.ManifestData` into plugin
SDK v3 declarations. Supply the plugin-level properties, such as the plugin ID, yourself. Export
yields one AppManifest per API group and omits plugin-only properties; it is not a lossless round
trip. Exported JSON has stable key order, so unchanged declarations produce identical files.

Import rejects declarations a PluginManifest cannot hold rather than dropping them: unknown
fields, a role kind with both `permissionSet` and `verbs`, role route lists, and
`roleBindings.additional`. Resolve these before converting. When no preferred version is set,
the last version that is not a `rewrite` alias is preferred. Errors name the input's index and
API group, and a failed import returns no manifest.

## `plugin.Run`

`plugin.Run(provider)` converts the App's manifest with the same package, so invalid API
declarations stop the plugin before it starts. Roles are left out of that conversion: Grafana
registers them from the plugin's manifest files, and the plugin SDK does not use them at runtime.
The plugin ID must end in `-app` or `-datasource`.

The App's runner reports its health checks to the plugin SDK, which includes them in `/healthz`
while the gRPC server runs.

## Keeping watchers

Existing watchers and reconcilers keep running under `plugin.Run(provider)`. A plugin that
builds its own plugin SDK `RunOpts` can register the initialized `*simple.App` as the
`informers` runnable, which runs and checks only its informers, or wrap any app-sdk runner with
`plugin/appadapter.Runnable`. See [conversion and adapter examples](../../app/pluginmanifest/README.md).
