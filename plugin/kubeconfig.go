package plugin

import (
	"errors"
	"net/http"

	"github.com/grafana/authlib/types"
	"github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	"github.com/grafana/grafana-plugin-sdk-go/v3/env"
	"k8s.io/client-go/rest"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/k8s"
	"github.com/grafana/grafana-app-sdk/logging"
)

const (
	grafanaAudience = "grafana"
)

// KubeConfigOptions configures token exchange for a plugin's resource client.
// The zero value preserves BuildKubeConfig's authentication behavior.
//
// Deprecated: Use with BuildKubeConfigWithOptions, which is deprecated. Prefer the plugin SDK's clients for Grafana's APIs:
// grafanaclient.New and resourceclient.NewClientRegistry in
// github.com/grafana/grafana-plugin-sdk-go/v3. They read the same settings as the rest
// of the plugin, including a --config file and cfg: properties, which a kube config
// built here does not.
type KubeConfigOptions struct {
	// AdditionalTokenAudiences are added to the audiences derived from the manifest.
	// Empty additions and duplicates are ignored. The Cloud Access Policy (CAP) must allow all
	// requested audiences. These values are unused with bearer authentication.
	AdditionalTokenAudiences []string
}

// BuildKubeConfig builds the rest.Config from environment variables.
//
// Picks up configuration for API access from:
// - GF_API_ACCESS_ROUTER_URL
// - GF_API_ACCESS_CA_FILE (optional)
// - GF_API_ACCESS_INSECURE_TLS (optional)
//
// Configures token exchange if the following are set:
// - GF_API_ACCESS_CAP_TOKEN
// - GF_API_ACCESS_TOKEN_EXCHANGE_URL
//
// API calls use the incoming context's caller when present, or the plugin's
// identity for work without a caller. Pass the handler's context to preserve
// its identity and namespace; the SDK manages authentication internally.
// Verified v3 handlers receive the concrete request namespace when available.
// Calls with neither a caller nor a request namespace request all namespaces allowed
// by the plugin's CAP credentials. An explicit request namespace takes precedence.
// Authentication failures never fall back to the plugin's identity.
// k8s.ContextWithIDToken is unsupported and is rejected when no caller exists.
//
// Otherwise falls back to standard auth, using:
// - GF_API_ACCESS_BEARER_TOKEN (deprecated, logs a warning when set)
//
// The legacy names without the GF_ prefix are read when the new names are unset.
//
// Deprecated: It reads only the environment. Prefer the plugin SDK's clients for Grafana's APIs:
// grafanaclient.New and resourceclient.NewClientRegistry in
// github.com/grafana/grafana-plugin-sdk-go/v3. They read the same settings as the rest
// of the plugin, including a --config file and cfg: properties, which a kube config
// built here does not.
// Run still builds the App's kube config when WithKubeConfig is not given.
func BuildKubeConfig(manifestData app.ManifestData) (*rest.Config, error) {
	return BuildKubeConfigWithOptions(manifestData, KubeConfigOptions{})
}

// BuildKubeConfigWithOptions builds the same environment-based configuration as
// BuildKubeConfig, with optional additional token-exchange audiences.
//
// Deprecated: It reads only the environment. Prefer the plugin SDK's clients for Grafana's APIs:
// grafanaclient.New and resourceclient.NewClientRegistry in
// github.com/grafana/grafana-plugin-sdk-go/v3. They read the same settings as the rest
// of the plugin, including a --config file and cfg: properties, which a kube config
// built here does not.
func BuildKubeConfigWithOptions(manifestData app.ManifestData, options KubeConfigOptions) (*rest.Config, error) {
	routerURL := getEnv(env.APIAccessRouterURL)
	if routerURL == "" {
		return nil, errors.New("no url provided: set " + env.APIAccessRouterURL)
	}

	bearerToken := getEnv(env.APIAccessBearerToken)
	if bearerToken != "" {
		logging.DefaultLogger.Warn(env.APIAccessBearerToken + " is deprecated: set " + env.APIAccessTokenExchangeURL + " and " + env.APIAccessCAPToken + " instead")
	}

	// Check if token exchange is configured.
	tokenExchangeURL := getEnv(env.APIAccessTokenExchangeURL)
	capToken := getEnv(env.APIAccessCAPToken)
	if tokenExchangeURL != "" || capToken != "" {
		wrap, err := auth.NewTransportWrapper(auth.TransportConfig{
			Audiences: TokenExchangeAudiences(manifestData, options.AdditionalTokenAudiences...),
		})
		if err != nil {
			return nil, err
		}
		return &rest.Config{
			Host:    routerURL,
			APIPath: "/apis",
			TLSClientConfig: rest.TLSClientConfig{
				Insecure: getEnv(env.APIAccessInsecureTLS) == "true",
				CAFile:   getEnv(env.APIAccessCAFile),
			},
			WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
				return kubeConfigTransport{next: wrap(rt)}
			},
		}, nil
	}

	// Fall back to auth without token exchange: a bearer token.
	if bearerToken != "" {
		return &rest.Config{
			Host:        routerURL,
			APIPath:     "/apis",
			BearerToken: bearerToken,
			TLSClientConfig: rest.TLSClientConfig{
				Insecure: getEnv(env.APIAccessInsecureTLS) == "true",
				CAFile:   getEnv(env.APIAccessCAFile),
			},
		}, nil
	}

	return nil, errors.New("no credentials provided: set " + env.APIAccessTokenExchangeURL + "+" + env.APIAccessCAPToken + " or " + env.APIAccessBearerToken)
}

// TokenExchangeAudiences returns the manifest's API-group audiences followed by
// additional audiences, with duplicates removed. Empty additions are ignored;
// manifest groups retain their existing behavior, including empty values.
// The returned slice is independent of the inputs. Custom transports can use this
// helper to share BuildKubeConfigWithOptions' audience selection.
func TokenExchangeAudiences(manifestData app.ManifestData, additionalAudiences ...string) []string {
	seen := map[string]bool{manifestData.Group: true}
	audiences := []string{manifestData.Group}

	// Always include grafana as an audience.
	seen[grafanaAudience] = true
	audiences = append(audiences, grafanaAudience)

	if manifestData.ExtraPermissions != nil {
		// Delegated access kinds need their groups as audiences too, for tokens on behalf of a caller.
		for _, kinds := range [][]app.KindPermission{manifestData.ExtraPermissions.AccessKinds, manifestData.ExtraPermissions.DelegatedAccessKinds} {
			for _, accessKind := range kinds {
				if !seen[accessKind.Group] {
					seen[accessKind.Group] = true
					audiences = append(audiences, accessKind.Group)
				}
			}
		}
	}
	for _, audience := range additionalAudiences {
		if audience == "" || seen[audience] {
			continue
		}
		seen[audience] = true
		audiences = append(audiences, audience)
	}
	return audiences
}

// errLegacyIDToken is returned for a request whose context has a legacy ID
// token but no caller, which would otherwise act as the plugin.
var errLegacyIDToken = errors.New("k8s.ContextWithIDToken is not supported by BuildKubeConfig: pass on the plugin request's context, which carries its caller")

// kubeConfigTransport preserves background access to all namespaces and rejects
// legacy ID tokens that the plugin SDK would otherwise silently drop.
type kubeConfigTransport struct {
	next http.RoundTripper
}

func (g kubeConfigTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, ok := k8s.IDTokenFromContext(req.Context()); ok {
		if info, ok := types.AuthInfoFrom(req.Context()); !ok || info == nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, errLegacyIDToken
		}
	}
	// Keep the historical scope of background calls. The plugin SDK still gives
	// concrete namespaces precedence and checks the identity of any caller.
	return g.next.RoundTrip(req.Clone(auth.WithAllNamespaces(req.Context())))
}
