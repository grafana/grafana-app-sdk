package plugin

import (
	"os"

	"github.com/grafana/grafana-plugin-sdk-go/v3/env"
)

// Environment variables read by a plugin process. Grafana sets them when it
// starts the plugin. The plugin SDK defines the others (see package
// github.com/grafana/grafana-plugin-sdk-go/v3/env).
const (
	// EnvVarTarget names the environment variable that selects which named runnables
	// of the App Run starts (see WithTarget): a comma-separated list of names, "all",
	// or "none". Unset, empty, or "all" runs everything.
	EnvVarTarget = "GF_APP_TARGET"
)

// legacyEnv maps each API access variable to the older name it replaces, which
// the plugin SDK also reads when the new one is empty.
var legacyEnv = map[string]string{ //nolint:gosec // variable names, not credentials
	env.APIAccessRouterURL:        "API_ACCESS_ROUTER_URL",
	env.APIAccessCAFile:           "API_ACCESS_CA_FILE",
	env.APIAccessInsecureTLS:      "API_ACCESS_INSECURE_TLS",
	env.APIAccessCAPToken:         "API_ACCESS_CAP_TOKEN",
	env.APIAccessTokenExchangeURL: "API_ACCESS_TOKEN_EXCHANGE_URL",
	env.APIAccessBearerToken:      "API_ACCESS_BEARER_TOKEN",
}

// getEnv returns the value of the environment variable name, falling back to
// the legacy name it replaces when it is empty.
func getEnv(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	if old, ok := legacyEnv[name]; ok {
		return os.Getenv(old)
	}
	return ""
}
