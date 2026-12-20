# Plugin manifests and incremental v3 migration

Use `app/pluginmanifest` to convert legacy AppManifest v1alpha2 JSON or
`app.ManifestData` into plugin SDK v3 declarations. Supply plugin-level properties
explicitly. Export yields one AppManifest per API group and omits plugin-only
properties; it is not a lossless round trip.

Exports use stable JSON key ordering. Typed import errors identify the input index
and API group. Nil readers return an indexed error without a partial manifest.

Import rejects unknown legacy fields, conflicting permissionSet/verbs grants,
role route lists, and additional bindings. Resolve these declarations before
migration rather than silently dropping them. Preferred-version defaults skip
rewrite aliases. Ordinary ManifestVersion JSON keeps its prior encoding.

The v3 runner integration now forwards complete API declarations through the
converter, so invalid or unsupported declarations fail before the app starts.
Plugin IDs must end in `-app` or `-datasource`.

Existing watchers can run through `plugin.Run(provider)`. Plugins assembling
native `RunOpts` can register an initialized `*simple.App` as the `"informers"`
runnable. Its Run and HealthCheck cover only informers, excluding added runners.
`Runner().Run` still starts all background work. Use `plugin/appadapter.Runnable`
for other app-sdk runners or custom target names. This retains app-sdk's watcher setup and
clients while delegating lifecycle and health checks to the plugin SDK.
See [conversion and adapter examples](../../app/pluginmanifest/README.md).
