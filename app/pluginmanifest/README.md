# Plugin manifest conversion

This package supports migration between app-sdk AppManifests and plugin SDK v3
PluginManifests. New plugins should declare native PluginManifests.

- `ImportAppManifests(properties, readers...)` reads versioned AppManifest v1alpha2 JSON.
- `FromAppManifests(properties, manifests...)` accepts app-sdk `app.ManifestData` values.
- `ExportAppManifests(manifest)` returns one versioned JSON document per API group.
- `ToAppManifests(manifest)` returns one app-sdk `app.ManifestData` per API group.
- `GroupFromAppManifest(manifest)` converts one `app.ManifestData` to the v3 API group it
  declares, without a plugin: a host that serves API groups uses it in place of
  `FromAppManifests`. It keeps a custom route without an `operationId`, which only a
  PluginManifest needs, and converts a manifest that serves no version to a group that serves
  none, without a preferred version.
- `AccessFromAppManifest(manifest)` returns the access one `app.ManifestData` requests and the
  roles it declares, as `FromAppManifests` imports them. Merge them across a plugin's manifests
  with `MergeAccess` and `MergeRoles`.

A kind without a resource gets its lowercased plural, as decoding an AppManifest gives it, so
an `app.ManifestData` built in code converts too. A kind's resource, scope, capabilities and
conversion must agree across its versions. Two
properties may differ: a kind is folder scoped when any version is (an unset value counts as
folder scoped), and admission may be declared by only some versions, which then name the
versions the plugin admits. Admission operations must agree where they are declared.

Both documents use the `apps.grafana.app` API group. A PluginManifest is
`apps.grafana.app/v1alpha1` and an AppManifest `apps.grafana.app/v1alpha2`. The plugin
SDK's `manifestio.Read` still reads PluginManifests with the earlier
`app.grafana.app/v1alpha1`. Regenerate `plugin.api.json` to rewrite it.

Import requires explicit plugin properties, including a valid plugin ID. An app
plugin's properties also hold its settings group, the `Settings` kind in the group named
by its ID: derive them from plugin.json with the plugin SDK's `manifestio.FromPluginJSON`.
API groups must be owned by that plugin. Roles are promoted to the plugin root with explicit
groups. External access grants are unioned across all imported groups because the
process receives a single CAP token. Inputs are not mutated; errors return no result.

Export omits plugin-only properties such as runnables and IAM grants, and a group that
holds only the Settings kind, which Grafana derives from plugin.json. It is a temporary
projection for older consumers, not a lossless round trip. Operator installation
metadata is not imported. Legacy role route lists and additional role bindings fail
with migration instructions rather than being silently dropped.

Import collects each kind in its group's `Kinds` map, with the schema, routes and
other per-version properties under `Versions`. Versions of a kind must agree on its
resource, scope, admission and conversion callback. Legacy admission becomes
`engine: "plugin"` hooks and `conversion: true` a default `engine: "plugin"`
conversion rule. Export uses that default for every version and omits
version-specific rules. It fails if a kind has conversion rules without a plugin
default, or admission hooks other than one plugin callback.

The plugin SDK uses `resource` for API paths. Import prefers an explicit
`resource`, then the lowercase legacy `plural`, then the lowercase kind name
plus `s`. JSON export writes the resource name to both `resource` and `plural`.
Use the UI field `labelPlural` to preserve display text.

Version aliases preserve `name` and `rewrite` without duplicating kind schemas.
This does not add runtime request rewriting.

The plugin SDK serves a kind's query and health routes when the version declares them.
Import leaves out a legacy declaration with `endpoint: false`, and export writes
`endpoint: true`. Health details survive conversion. A PluginManifest's query types
and examples have no AppManifest field, so export leaves them out.

For file migration without an app-sdk dependency, the plugin SDK CLI offers:

```sh
grafana-plugin-sdk manifest --plugin-dir src --app-manifest app-sdk-manifest.json
```

An existing `plugin.api.json` is validated without modification. Pass `--update` to
explicitly replace its matching API groups. The original AppManifest is preserved.

`grafana-plugin-sdk generate` writes only `plugin.api.json`. For hosts that still read an
AppManifest, `grafana-plugin-sdk manifest --plugin-dir src --export-app-manifest` exports
a plugin's one API to `app-sdk-manifest.json`.

## Retaining watchers during migration

For an existing app, `plugin.Run(provider)` continues to initialize and run its
watchers and reconcilers. For a plugin building its own native `RunOpts`, the
initialized `*simple.App` implements the native Runnable interface for informer migration:

```go
// The plugin ID, the server flag and the settings group, from plugin.json.
properties, err := manifestio.FromPluginJSON(bytes.NewReader(pluginJSON))
if err != nil {
    return err
}
properties.Runnables = []sdkmanifest.Runnable{{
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

`a` is an initialized `*simple.App`, and `pluginJSON` the plugin's plugin.json. `sdkmanifest` and
`sdkplugin` are the plugin SDK v3 packages. A plugin that generates `plugin.api.json` declares the runnable there instead and
loads the manifest with `PluginManifest()`. Its target is `"informers"`. Direct `Run` starts only its configured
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

## Route handlers and admission functions

A plugin that builds its handlers without a `*simple.App` can keep its app-sdk route
handlers and admission functions. Add the route maps to an `http.ServeMux` and
serve the kinds' admission with `appadapter.NewKindAdmissionAdapter`:

```go
mux := http.NewServeMux()
appadapter.HandleVersionedRoutes(mux, "example.ext.grafana.app", versionedRoutes) // simple.AppConfig.VersionedCustomRoutes
appadapter.HandleKindRoutes(mux, v1.FooKind(), fooRoutes)                         // simple.AppManagedKind.CustomRoutes
mux.Handle("GET /apis/example.ext.grafana.app/v1/namespaces/{namespace}/other", appadapter.Route(other))

opts := sdkplugin.RunOpts{
    Handlers: sdkplugin.Handlers{
        CallRoute: routes.NewHandler(mux),
        Admission: appadapter.NewKindAdmissionAdapter(appadapter.KindAdmission{
            Kind:         v1.FooKind(),
            ValidateFunc: validateFoo,
            MutateFunc:   mutateFoo,
        }),
    },
}
```

`v1.FooKind()` is a kind the plugin SDK generates, and `routes` the plugin SDK v3
package. Route handlers keep their signature. `appadapter.Route` fills the
`app.CustomRouteRequest` from the call, including the parent resource and its
decrypted secure values, and puts `resource.RouteRequestInfo` in the context. A
returned error becomes a Kubernetes `Status` response.

Admission functions take `*appadapter.AdmissionRequest` and return
`*appadapter.MutatingResponse`. They have the fields of `app.AdmissionRequest` and
`app.MutatingResponse`, but the objects are an `appadapter.Object`: the metadata,
`GetSpec` and `SetSpec`, which the generated kinds implement, so
`req.Object.GetName()` and `req.Object.(*v1.Foo)` work as before. `UserInfo` comes
from the caller in the context. Call `appadapter.Warn(ctx, message)` to add a
warning to the admission response.
