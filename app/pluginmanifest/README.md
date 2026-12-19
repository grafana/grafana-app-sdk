# Plugin manifest conversion

This package supports migration between app-sdk AppManifests and plugin SDK v3
PluginManifests. New plugins should declare native PluginManifests.

- `ImportAppManifests(properties, readers...)` reads versioned AppManifest v1alpha2 JSON.
- `FromAppManifests(properties, manifests...)` accepts app-sdk `app.ManifestData` values.
- `ExportAppManifests(manifest)` returns one versioned JSON document per API group.
- `ToAppManifests(manifest)` returns one app-sdk `app.ManifestData` per API group.

Import requires explicit plugin properties, including a valid plugin ID. API groups
must be owned by that plugin. Roles are promoted to the plugin root with explicit
groups. External access grants are unioned across all imported groups because the
process receives a single CAP token. Inputs are not mutated; errors return no result.

Export omits plugin-only properties such as runnables and IAM grants. It is a temporary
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
