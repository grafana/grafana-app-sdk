# Unreleased: plugin API authentication

`plugin.BuildKubeConfig` and `plugin.BuildKubeConfigWithOptions` now use the
Grafana plugin SDK's authentication transport for token exchange. These changes
apply when `GF_API_ACCESS_CAP_TOKEN` and `GF_API_ACCESS_TOKEN_EXCHANGE_URL` are
configured. Bearer-token authentication is unchanged.

## Preserve the handler's context

Pass the incoming handler context to API clients. Its `AuthInfo` supplies the
caller's access token, or its ID token if no access token is available. Failed
authentication or token exchange never falls back to the plugin's identity.

Previously, a context containing only `k8s.ContextWithIDToken` could make calls
as that caller. These clients now reject such contexts. Use the authenticated
handler context instead; do not remove the identity or substitute
`context.Background()` to bypass the error.

Integrations that still need to exchange a standalone legacy ID token can use
`k8s.NewTokenExchangeRestConfig` or `k8s.NewTokenExchangeRemoteRestConfig`, which
continue to support `k8s.ContextWithIDToken`. This migration does not change those
lower-level APIs.

## Scope outgoing calls from wildcard callers

A caller token with namespace `*` covers multiple namespaces. Previously,
`BuildKubeConfig` could exchange that caller's token for namespace `*`. The new
transport requires a concrete namespace for outgoing calls with a caller.

For verified plugin protocol v3 requests, admission, conversion, and route
adapters attach the request's concrete namespace to the handler context. Passing
that context to a client is sufficient. Requests without a single concrete
namespace, such as cluster-wide routes or admission requests with objects in
different namespaces, need the handler to scope individual outgoing calls:

```go
import "github.com/grafana/grafana-plugin-sdk-go/backend/auth"

scopedCtx, err := auth.WithRequestNamespace(ctx, "stacks-123")
if err != nil {
    return err
}
// Pass scopedCtx to the API client for work in stacks-123.
```

Scoping preserves the caller's identity and cancellation. The caller must cover
the selected namespace. A caller whose token already specifies one concrete
namespace uses that namespace when no explicit request namespace is present.
An unscoped wildcard caller receives `auth.ErrNamespace` before any token is
exchanged. `auth.WithAllNamespaces` does not relax this requirement for callers.

## Background work and requests without a caller

Background work with neither a caller nor a request namespace continues to act
as the plugin across the namespaces allowed by its CAP credentials. The
`BuildKubeConfig` transport opts into this with `auth.WithAllNamespaces`.

A concrete request namespace takes precedence, including on plugin protocol v2
requests without a caller token. This narrows those exchanges from `*` to the
request's namespace. A supplied caller token that could not be authenticated is
not treated as background work: outgoing calls fail instead of using the
plugin's identity. Configure the plugin's signing keys so it can authenticate
incoming caller tokens.

## Upgrade checks

1. Replace legacy ID-token-only contexts used with `BuildKubeConfig` clients.
2. Scope outgoing calls from wildcard callers when the incoming request has no
   single concrete namespace. Keep the incoming caller identity attached.
3. Test caller requests, cross-namespace handlers, and background runners.
