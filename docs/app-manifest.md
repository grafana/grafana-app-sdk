# App Manifest

Every app platform app needs a manifest, which describes all the information about your app needed for the platform to run it. 
This data is primarily split into three groups:
* Your app's supported API Versions (including [kinds](./custom-kinds/README.md) for those versions)
* Your app's capabilities
* The extra permissions your app requires to run

The manifest is a kubernetes object, and a complete one looks something like this:
```yaml
apiVersion: apps.grafana.app/v1alpha1
kind: AppManifest
metadata:
  name: issue-tracker-project
spec:
  appName: example
  group: example.ext.grafana.app
  versions:
    - name: v1alpha1
      served: true
      kinds:
        - kind: Issue
          plural: Issues
          scope: Namespaced
          admission:
            validation:
              operations:
                - CREATE
                - UPDATE
            mutation:
              operations:
                - CREATE
                - UPDATE
          schema:
            spec:
              properties:
                firstField:
                  type: string
              required:
                - firstField
              type: object
          conversion: false
  extraPermissions:
    accessKinds:
      - group: playlist.grafana.app
        resource: playlists
        actions:
          - get
          - list
          - watch
  preferredVersion: "v1alpha1"
```
This manifest describes an app which is called `example` (each appName must be unique), with the API group `example.ext.grafana.app`. 
This app has a kind it manages called `Foo`, which is has the capability to **validate** and **mutate**. 
Finally, it requires permissions to get, list, and watch `playlists` from the `playlist.grafana.app` group.

Typically, you do not need to write your app's manifest yourself, it can instead be generated using the `grafana-app-sdk` CLI.

## Generating a Manifest

By default, your manifest is generated alongside code from CUE. In your project, you'll need a `manifest` CUE object. 
If you use `grafana-app-sdk project init` to set up your project, this is automatically generated for you in `kinds/manifest.cue`. 
A standard `manifest` CUE object looks like:
```cue
package kinds

manifest: {
	// appName is the unique name of your app. It is used to reference the app from other config objects,
	// and to generate the group used by your app in the app platform API.
	appName: "example-app"
	// versions is a map of versions supported by your app. Version names should follow the format "v<integer>" or
	// "v<integer>(alpha|beta)<integer>". Each version contains the kinds your app manages for that version.
	// If your app needs access to kinds managed by another app, use permissions.accessKinds to allow your app access.
	versions: {
	    "v1alpha1": v1alpha1
	    "v2alpha1": v2alpha1
	}
	// extraPermissions contains any additional permissions your app may require to function.
	// Your app will always have all permissions for each kind it manages (the items defined in 'kinds').
	extraPermissions: {
		// If your app needs access to additional kinds supplied by other apps, you can list them here
		accessKinds: [
			// Here is an example for your app accessing the playlist kind for reads and watch
			{
				group: "playlist.grafana.app"
				resource: "playlists"
				actions: ["get","list","watch"]
			}
		]
	}
}

// v1alpha1 is the v1alpha1 version of the app's API.
// It includes kinds which the v1alpha1 API serves
v1alpha1: {
    // kinds is the list of kinds served by this version
    kinds: [mykindv1alpha1]
}

v2alpha1: {
    // kinds is the list of kinds served by this version
    kinds: [mykindv2alpha1, otherkindv2alpha1]
}
```
This manifest exposes two versions: `v1alpha1` and `v2alpha1`. Version `v1alpha1` and `v2alpha1` both contain versions 
of `mykind`, with each using a different value as their schema may differ. `v2alpha1` also contains `otherkind`, 
which is not available in `v1alpha1` (see [Writing Kinds](./custom-kinds/writing-kinds.md) for more details on 
different values for each version of the kind).

The default preferred API version for clients to use is whichever is highest, but can be manually specified with the manifest's
`preferredVersion` field.
This manifest uses the API group `exampleapp.ext.grafana.app`, as the default group is automatically determined from the app name. 
If you are working from an app written in a much older version of the app-sdk, or otherwise need to change the group, 
you can add a `groupOverride` field with a fully-qualified group name to keep your current group. 
This manifest also requires the same extra permissions for playlists as the YAML example manifest above.

To generate a manifest JSON, simply run:
```shell
grafana-app-sdk generate
```
For yaml, you can use the `--crdencoding` flag:
```shell
grafana-app-sdk generate --crdencoding=yaml
```
A manifest isn't all that useful in most scenarios without at least one kind that your app exposes, so be sure you're familiar with [custom kinds](./custom-kinds/README.md) and [writing custom kinds](./custom-kinds/writing-kinds.md).

## Plugin proxy routes

Custom routes can declare plugin proxy options in `extensions."x-grafana-proxy"`:

```cue
manifest: {
	appName: "example-app"
	versions: v1: routes: namespaced: "/proxy": GET: {
		operationId: "getProxy"
		extensions: "x-grafana-proxy": {
			url: "{{.URL}}/api"
			reqRole: "Viewer"
			headers: [{
				name: "Authorization"
				content: "Bearer {{.SecureJsonData.token | orEmpty}}"
			}]
		}
	}
}
```

The extension contains `url`, `reqRole`, `reqAction`, `headers`, `urlParams`, `authType`,
`tokenAuth`, `jwtTokenAuth`, and `body`. All are optional; an omitted URL uses the data
source URL. The path and HTTP method come from the route's OpenAPI operation.
Headers and URL parameters contain `name` and `content` strings. Token configurations
contain an optional `url`, a list of string `scopes`, and string-valued `params`.
`body` can be any JSON value.

`reqRole` uses authlib's `types.RoleType`. Canonical names and their lowercase forms
are accepted. An explicitly empty string decodes as `Viewer`; omitting `reqRole`
leaves it unset.

Manifest generation validates these options for CUE custom routes and imported or inline
OpenAPI operations, including unknown fields, field types, basic roles (`None`, `Viewer`,
`Editor`, `Admin`), and authentication types. `azure` requires `tokenAuth`; `gce` and `jwt`
require `jwtTokenAuth`. An omitted authentication type uses the configured token options.
Template syntax is checked during generation, including the proxy's `orEmpty` function.
Templates are only executed at runtime, when settings and secrets are available.

`authType` selects the upstream token provider; `reqRole` and `reqAction` control access
to the route itself. The data source proxy supports these providers:

| `authType` | Provider | Configuration |
| --- | --- | --- |
| Omitted or `""` | Generic token authentication when `tokenAuth` is present; otherwise Google service-account authentication when `jwtTokenAuth` is present; otherwise no token is added. | Generic authentication POSTs `tokenAuth.params` as form data to `tokenAuth.url`. |
| `"azure"` | Azure managed identity or client-secret authentication. | `tokenAuth.scopes` and Azure credential parameters such as `azure_auth_type`, `tenant_id`, `client_id`, and `client_secret`. |
| `"gce"` | Google application default credentials, such as the environment's service account. | `jwtTokenAuth.scopes`; a private key is not required. |
| `"jwt"` | Google service-account authentication. | `jwtTokenAuth.params` containing `client_email`, `private_key`, and `token_uri`, plus `jwtTokenAuth.scopes`. |

There is no `"oauth"` value: leave `authType` unset for generic token authentication.
The data source's nonempty `jsonData.authenticationType` overrides the route's `authType`
at runtime, so its configuration must also supply the options required by that provider.
The compiler checks the declared provider and template syntax; credential availability,
token endpoint responses, and substituted values are checked at runtime.

Go consumers can use `app.OpenAPIExtensionProxy` (also exposed as `routes.ExtensionProxy`),
`routes.ProxyTarget`, and `routes.ProxyTargetFromOperation`. The extension is retained in
the manifest; servers must remove it from publicly served OpenAPI because it contains
upstream URLs and settings templates.

## Long-running routes

The host ends a request after its request timeout, 60 seconds in Grafana, unless the request is
long-running, which by default only a watch is. A custom route that streams its response, such as
a log tail or a large download, or that waits on the app for longer than that, declares
`longRunning: true` on each such method:

```cue
manifest: {
	appName: "example-app"
	versions: v1: routes: namespaced: "/logs/tail": GET: {
		operationId: "tailLogs"
		longRunning: true
	}
}
```

It is emitted as the OpenAPI extension `x-grafana-long-running: true` on the operation, and an
imported or inline OpenAPI operation can declare the extension itself. Its value must be a
boolean: manifest generation fails on any other value, and `routes.Parse` reports it and leaves
the operation out, since a host would otherwise read it as `false`. Hosts read it with
`routes.IsLongRunning`. A GET operation that also serves HEAD requests is long-running for both.

A long-running route should still:

- **Send its response headers as soon as it starts**, as a watch does. A proxy in front of the host
  may bound how long it waits for them; Grafana's router waits 60 seconds.
- **Expect to be ended when the app is replaced or the host shuts down.** Hosts may let a running
  request finish on the old app or end it, so clients should be ready to reconnect.

## Operator and webhook paths

If your app deploys an operator that serves admission (validation, mutation) or conversion webhooks, describe it with the `operator` block. The `url` is used by the platform to route webhook requests, and the `webhooks` paths are appended to that URL when constructing the webhook configurations:

```cue
manifest: {
	appName: "example-app"
	operator: {
		// url is the HTTPS URL of your operator, including port if non-standard (443).
		url: "https://example-app.example-namespace.svc.cluster.local:8443"
		// webhooks lets you override the paths your operator serves webhooks on.
		// Omit any path to use the defaults ("/validate", "/mutate", "/convert").
		webhooks: {
			validationPath: "/validate/example-app.ext.grafana.app/v1"
			mutationPath:   "/mutate"
			conversionPath: "/convert"
		}
	}
	// ...
}
```

The `webhooks` paths are only emitted for the webhook types your kinds actually declare (a validation path is only set if some kind has validation, and so on). Override them when your operator serves webhooks on non-default paths (for example, an operator built on controller-runtime that routes by group/version/kind).

> The deprecated top-level `operatorURL` field is still accepted and is equivalent to `operator.url`. If both are set, they must have the same value. Prefer `operator.url` in new manifests.

> These path overrides configure the generated manifest only. The webhook servers the SDK runs for you (`k8s.WebhookHandler`/`k8s.WebhookServer`, and the `simple` App/Operator runners) always serve at the default `/validate`, `/mutate`, and `/convert` paths. Overriding the paths is intended for apps that serve webhooks with their own HTTP routing.

## Extra permissions

Your app always has access to the kinds it manages. To access kinds from other apps, request them in `extraPermissions`. There are two lists, depending on which identity your app uses for the calls:

```cue
extraPermissions: {
	// Granted to your app's own identity, and delegated on behalf of callers.
	// Use these for work your app does as itself, such as watching or reconciling another app's kinds.
	accessKinds: [{
		group: "playlist.grafana.app"
		resource: "playlists"
		actions: ["get", "list", "watch"]
	}]
	// Delegated on behalf of callers only, and never granted to your app's own identity.
	// Use these for calls your app makes as the user while handling their request.
	delegatedAccessKinds: [{
		group: "dashboard.grafana.app"
		resource: "dashboards"
		actions: ["create", "update"]
	}]
}
```

- **`accessKinds`** are granted outright to your app's own identity (calls made without a caller), in every namespace its token is valid for. They are also delegated on behalf of callers.
- **`delegatedAccessKinds`** apply only to calls made on behalf of a caller. Delegated permissions never add to what the caller may do: a call succeeds only if the caller has the permission too.

Prefer `delegatedAccessKinds` for anything your app only does while serving a user's request. A permission in `accessKinds` lets your app act with no user involved, so request it only when your app needs to.

> Grafana versions without support for `delegatedAccessKinds` ignore it, so calls that rely on it are refused there.

## Roles

`roles` grant users access to your app's kinds, and `roleBindings` assign them to the basic `viewer`, `editor`, and `admin` groups. If you define no roles, a reader, editor, and admin role covering every kind is generated. A role kind is either a kind name, such as `Issue`, or a kind and one of its custom routes, such as `Issue/render`, which grants the access check that route is authorized against: the route's first path segment, or the `subresource` its `authz` declares. The built-in `status` and `scale` subresources are not grantable: `Issue/status` is rejected, as is a kind custom route named `status` or `scale`. `status` is written by your app's own service identity using its permission on the parent resource (for example `issues:update`).

## Versions

Versions exposed by a manifest should adhere to the scheme `v([0-9]+)((alpha|beta)[0-9]+)?`. Examples include:
* `v1alpha1`
* `v1`
* `v2beta3`
* `v42`

Versions without an `alpha` or `beta` component are considered **stable** versions, and breaking changes should not be made to their schemas or behaviors.
This means that fields in the schemas should not have types changed, required fields should not be added, and no fields should be removed. 
Additionally, admission behavior (validation and mutation) should not change in such a way that previously-acceptable requests begin to fail
(bugfixes excluded). Stable versions should also be supported for a longer period of time than unstable versions.

Versions that contain `alpha` or `beta` are **unstable** versions, and are subject to breaking changes and dropped support. 
Generally, an `alpha` version may have changes that break a client, and is not guaranteed to be long-lived. 
A `beta` version should be more stable than an `alpha` one, and should have a lifetime of several months at minimum.

When both stable and unstable versions are present in a manifest, it's good practice to set the `preferredVersion` 
to the latest **stable** version, so that tooling automatically uses that and will not hit breaking changes, 
but consumers can choose to opt into the newer, unstable versions if they wish to.
