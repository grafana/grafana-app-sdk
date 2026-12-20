# Plugin manifest conversion

This package supports migration between app-sdk AppManifests and plugin SDK v3
PluginManifests. New plugins should declare native PluginManifests.

- `ImportAppManifests(properties, readers...)` reads versioned AppManifest v1alpha2 JSON.
- `FromAppManifests(properties, manifests...)` accepts app-sdk `app.ManifestData` values.
- `ExportAppManifests(manifest)` returns one versioned JSON document per API group.
- `ToAppManifests(manifest)` returns one app-sdk `app.ManifestData` per API group.

Import requires explicit plugin properties, including a valid plugin ID. An app
plugin's properties also hold its settings group, the `Settings` kind in the group named
by its ID: derive them from plugin.json with the plugin SDK's `plugin.DeriveManifestFromPluginJSON`.
API groups must be owned by that plugin. Roles are promoted to the plugin root with explicit
groups. External access grants are unioned across all imported groups because the
process receives a single CAP token. Inputs are not mutated; errors return no result.

Export omits plugin-only properties such as runnables and IAM grants, and a group that
holds only the Settings kind, which Grafana derives from plugin.json. It is a temporary
projection for older consumers, not a lossless round trip. Operator installation
metadata is not imported. Legacy role route lists and additional role bindings fail
with migration instructions rather than being silently dropped.

Version aliases preserve `name` and `rewrite` without duplicating kind schemas.
This does not add runtime request rewriting. Health and query declarations also
survive conversion through the canonical v1alpha2 wire schema.

For file migration without an app-sdk dependency, the plugin SDK CLI offers:

```sh
grafana-plugin-sdk manifest --plugin-dir src --app-manifest app-sdk-manifest.json
```

An existing `plugin.api.json` is validated without modification. Pass `--update` to
explicitly replace its matching API groups. The original AppManifest is preserved.

## Retaining watchers during migration

For an existing app, `plugin.Run(provider)` continues to initialize and run its
watchers and reconcilers. For a plugin building its own native `RunOpts`, the
initialized `*simple.App` implements the native Runnable interface for informer migration:

```go
// The plugin ID, the server flag and the settings group, from plugin.json.
properties, err := sdkplugin.DeriveManifestFromPluginJSON(bytes.NewReader(pluginJSON))
if err != nil {
    return err
}
properties.Runnables = []sdkapp.Runnable{{
    Target: a.Target(), Description: "Existing app-sdk watchers and reconcilers",
}}
manifest, err := pluginmanifest.FromAppManifests(properties, *provider.Manifest().ManifestData)
if err != nil {
    return err
}
opts := sdkplugin.RunOpts{
    Manifest:  manifest,
    Handlers:  appadapter.Handlers(a),
    Runnables: []sdkplugin.Runnable{a},
}
```

`a` is an initialized `*simple.App`, and `pluginJSON` the plugin's plugin.json. `sdkapp` and
`sdkplugin` are the plugin SDK v3 packages. A plugin that generates `plugin.api.json` declares the runnable there instead and
loads the manifest with `LocalPluginManifest()`. Its target is `"informers"`. Direct `Run` starts only its configured
informers and their watchers and reconcilers; `HealthCheck` checks only those
informers. Runners added through `AddRunnable` or `AddNamedRunnable` are excluded.
Keep the original watcher registrations and API client configuration.

`Runner().Run` retains its existing behavior of running all background work.
Use `appadapter.Runnable(target, runner)` when adapting a different app-sdk runner
or choosing another target. Do not start the App's informer runnable alongside
its whole runner or the named informer runner, which would start informers twice.
Match each target in the native manifest to the runnable's target.

Keep the adapted watcher implementation and its app-sdk resource types unchanged.
Do not apply the native source rewriter to those packages; use explicit package
patterns for the code being ported. Using app-sdk `plugin.Run` requires no native
source rewrite of the existing App.

This compatibility path keeps app-sdk and its watch clients in the binary. It does
not introduce native watches or leader election into the plugin SDK.
