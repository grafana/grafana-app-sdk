package plugin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/grafana/authlib/authn"
	backendapp "github.com/grafana/grafana-plugin-sdk-go/backend/app"
	"github.com/grafana/grafana-plugin-sdk-go/backend/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"

	"github.com/grafana/grafana-app-sdk/app"
)

// signAccessToken returns an access token, as a token exchange signs one, with
// the given permissions.
func signAccessToken(t *testing.T, permissions, delegated []string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType(jose.ContentType(authn.TokenTypeAccess)))
	require.NoError(t, err)
	token, err := jwt.Signed(signer).Claims(jwt.Claims{
		Subject: "access-policy:my-app",
		Expiry:  jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).Claims(authn.AccessTokenClaims{
		Namespace:            "*",
		Permissions:          permissions,
		DelegatedPermissions: delegated,
	}).Serialize()
	require.NoError(t, err)
	return token
}

type fakeExchanger struct {
	token string
	err   error
	calls int
	req   authn.TokenExchangeRequest
}

func (e *fakeExchanger) Exchange(_ context.Context, req authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
	e.calls++
	e.req = req
	if e.err != nil {
		return nil, e.err
	}
	return &authn.TokenExchangeResponse{Token: e.token}, nil
}

func folders(actions ...app.KindPermissionAction) app.KindPermission {
	return app.KindPermission{Group: "folder.grafana.app", Resource: "folders", Actions: actions}
}

func dashboards(actions ...app.KindPermissionAction) app.KindPermission {
	return app.KindPermission{Group: "dashboard.grafana.app", Resource: "dashboards", Actions: actions}
}

func agents(actions ...app.KindPermissionAction) app.KindPermission {
	return app.KindPermission{Group: "agenthub.ext.grafana.app", Resource: "agents", Actions: actions}
}

func manifestWith(p *app.Permissions) app.ManifestData {
	return app.ManifestData{AppName: "my-app", Group: "myapp.ext.grafana.app", ExtraPermissions: p}
}

func testAPIAccessCheck(manifest app.ManifestData, exchanger authn.TokenExchanger) *apiAccessCheck {
	return &apiAccessCheck{manifest: manifest, audiences: TokenExchangeAudiences(manifest), exchanger: exchanger, now: time.Now}
}

func TestNewAPIAccessCheckWithoutPermissions(t *testing.T) {
	// No CAP token is needed for a manifest that requests nothing.
	assert.Nil(t, newAPIAccessCheck(manifestWith(nil)))
	assert.Nil(t, newAPIAccessCheck(manifestWith(&app.Permissions{})))
	assert.Nil(t, newAPIAccessCheck(manifestWith(&app.Permissions{
		AccessKinds:          []app.KindPermission{folders()},
		DelegatedAccessKinds: []app.KindPermission{dashboards()},
	})), "kinds without actions request nothing")
	assert.NotNil(t, newAPIAccessCheck(manifestWith(&app.Permissions{DelegatedAccessKinds: []app.KindPermission{dashboards("get")}})))
}

func TestNewAPIAccessCheckConfiguration(t *testing.T) {
	manifest := manifestWith(&app.Permissions{AccessKinds: []app.KindPermission{folders("get")}})

	t.Run("no CAP token", func(t *testing.T) {
		t.Setenv(auth.EnvVarAPIAccessTokenExchangeURL, "https://exchange.example")
		t.Setenv(auth.EnvVarAPIAccessBearerToken, "a-bearer-token") //nolint:staticcheck // a bearer token is not enough
		err := newAPIAccessCheck(manifest).HealthCheck(context.Background())
		assert.ErrorContains(t, err, auth.EnvVarAPIAccessCAPToken+" is not set")
	})
	t.Run("no token exchange URL", func(t *testing.T) {
		t.Setenv(auth.EnvVarAPIAccessCAPToken, "a-cap-token")
		err := newAPIAccessCheck(manifest).HealthCheck(context.Background())
		assert.ErrorContains(t, err, auth.EnvVarAPIAccessTokenExchangeURL+" is not set")
	})
	t.Run("configured", func(t *testing.T) {
		t.Setenv(auth.EnvVarAPIAccessCAPToken, "a-cap-token")
		t.Setenv(auth.EnvVarAPIAccessTokenExchangeURL, "https://exchange.example")
		check, ok := newAPIAccessCheck(manifest).(*apiAccessCheck)
		require.True(t, ok)
		assert.NoError(t, check.configErr)
		assert.NotNil(t, check.exchanger)
		assert.Equal(t, apiAccessCheckName, check.HealthCheckName())
	})
}

func TestAPIAccessCheck(t *testing.T) {
	for _, tt := range []struct {
		name        string
		permissions *app.Permissions
		granted     []string
		delegated   []string
		wantErr     string
	}{
		{
			name:        "every action granted",
			permissions: &app.Permissions{AccessKinds: []app.KindPermission{folders("get", "list")}},
			granted:     []string{"folder.grafana.app/folders:get"},
		},
		{
			name:        "the policy may grant more than requested",
			permissions: &app.Permissions{AccessKinds: []app.KindPermission{folders("get")}},
			granted:     []string{"folder.grafana.app/folders:get", "folder.grafana.app/folders:create", "dashboard.grafana.app:*"},
		},
		{
			name:        "granted by wildcards",
			permissions: &app.Permissions{AccessKinds: []app.KindPermission{folders("get", "create"), dashboards("delete")}},
			granted:     []string{"folder.grafana.app/folders:*", "dashboard.grafana.app:*"},
		},
		{
			name:        "missing actions",
			permissions: &app.Permissions{AccessKinds: []app.KindPermission{folders("get", "create"), dashboards("get")}},
			granted:     []string{"folder.grafana.app/folders:get"},
			wantErr:     "the access policy does not grant folder.grafana.app/folders:create, dashboard.grafana.app/dashboards:get",
		},
		{
			name:        "delegation is not checked without delegated access kinds",
			permissions: &app.Permissions{AccessKinds: []app.KindPermission{folders("get")}},
			granted:     []string{"folder.grafana.app/folders:get"},
		},
		{
			name: "delegates access kinds and delegated access kinds",
			permissions: &app.Permissions{
				AccessKinds:          []app.KindPermission{folders("get")},
				DelegatedAccessKinds: []app.KindPermission{dashboards("get", "update")},
			},
			granted:   []string{"folder.grafana.app/folders:get"},
			delegated: []string{"folder.grafana.app/folders:get", "dashboard.grafana.app/dashboards:*"},
		},
		{
			name: "delegation missing",
			permissions: &app.Permissions{
				AccessKinds:          []app.KindPermission{folders("get")},
				DelegatedAccessKinds: []app.KindPermission{dashboards("get", "update")},
			},
			granted:   []string{"folder.grafana.app/folders:get"},
			delegated: []string{"dashboard.grafana.app/dashboards:get"},
			wantErr:   "the access policy does not delegate folder.grafana.app/folders:get, dashboard.grafana.app/dashboards:update",
		},
		{
			name: "delegation into an app plugin's group needs app access",
			permissions: &app.Permissions{
				DelegatedAccessKinds: []app.KindPermission{agents("get")},
			},
			delegated: []string{"agenthub.ext.grafana.app/agents:get"},
			wantErr:   "the access policy does not delegate plugins.app:access",
		},
		{
			name: "delegated app access",
			permissions: &app.Permissions{
				AccessKinds:          []app.KindPermission{agents("get")},
				DelegatedAccessKinds: []app.KindPermission{dashboards("get")},
			},
			granted:   []string{"agenthub.ext.grafana.app/agents:get"},
			delegated: []string{"agenthub.ext.grafana.app:*", "dashboard.grafana.app/dashboards:*", "plugins.app:access", "folder.grafana.app/folders:get"},
		},
		{
			name: "app access is matched exactly",
			permissions: &app.Permissions{
				DelegatedAccessKinds: []app.KindPermission{agents("get")},
			},
			delegated: []string{"agenthub.ext.grafana.app/agents:get", "plugins.app:*"},
			wantErr:   "the access policy does not delegate plugins.app:access",
		},
		{
			name:        "app access is not needed without delegation",
			permissions: &app.Permissions{AccessKinds: []app.KindPermission{agents("get")}},
			granted:     []string{"agenthub.ext.grafana.app/agents:get"},
		},
		{
			name: "only delegated access kinds",
			permissions: &app.Permissions{
				DelegatedAccessKinds: []app.KindPermission{dashboards("get")},
			},
			wantErr: "the access policy does not delegate dashboard.grafana.app/dashboards:get",
		},
		{
			name: "grant and delegation missing",
			permissions: &app.Permissions{
				AccessKinds:          []app.KindPermission{folders("get")},
				DelegatedAccessKinds: []app.KindPermission{dashboards("get")},
			},
			wantErr: "the access policy does not grant folder.grafana.app/folders:get; the access policy does not delegate folder.grafana.app/folders:get, dashboard.grafana.app/dashboards:get",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manifest := manifestWith(tt.permissions)
			exchanger := &fakeExchanger{token: signAccessToken(t, tt.granted, tt.delegated)}
			err := testAPIAccessCheck(manifest, exchanger).HealthCheck(context.Background())
			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.EqualError(t, err, tt.wantErr)
			}
			// A token of the app's own, for the audiences its clients request.
			assert.Equal(t, authn.TokenExchangeRequest{Namespace: "*", Audiences: TokenExchangeAudiences(manifest)}, exchanger.req)
		})
	}
}

func TestAPIAccessCheckExchangeFailure(t *testing.T) {
	manifest := manifestWith(&app.Permissions{AccessKinds: []app.KindPermission{folders("get")}})
	exchanger := &fakeExchanger{err: errors.New("audience not allowed")}
	check := testAPIAccessCheck(manifest, exchanger)
	now := time.Now()
	check.now = func() time.Time { return now }

	err := check.HealthCheck(context.Background())
	assert.ErrorContains(t, err, "exchanging the "+auth.EnvVarAPIAccessCAPToken+" for audiences myapp.ext.grafana.app, grafana, folder.grafana.app: audience not allowed")

	// The failure is reported, without another exchange, until the retry interval passes.
	assert.Equal(t, err, check.HealthCheck(context.Background()))
	assert.Equal(t, 1, exchanger.calls)

	exchanger.err, exchanger.token = nil, signAccessToken(t, []string{"folder.grafana.app/folders:get"}, nil)
	now = now.Add(apiAccessRetryInterval)
	assert.NoError(t, check.HealthCheck(context.Background()))
	assert.Equal(t, 2, exchanger.calls)
}

func TestAPIAccessCheckCanceledProbeIsNotCached(t *testing.T) {
	manifest := manifestWith(&app.Permissions{AccessKinds: []app.KindPermission{folders("get")}})
	exchanger := &fakeExchanger{err: context.Canceled}
	check := testAPIAccessCheck(manifest, exchanger)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, check.HealthCheck(ctx))

	exchanger.err, exchanger.token = nil, signAccessToken(t, []string{"folder.grafana.app/folders:get"}, nil)
	assert.NoError(t, check.HealthCheck(context.Background()))
	assert.Equal(t, 2, exchanger.calls)
}

func TestAPIAccessCheckInvalidToken(t *testing.T) {
	manifest := manifestWith(&app.Permissions{AccessKinds: []app.KindPermission{folders("get")}})
	err := testAPIAccessCheck(manifest, &fakeExchanger{token: "not-a-jwt"}).HealthCheck(context.Background())
	assert.ErrorContains(t, err, "reading the exchanged access token")
}

func TestRunChecksAPIAccess(t *testing.T) {
	permissions := &app.Permissions{AccessKinds: []app.KindPermission{folders("get")}}

	t.Run("readiness requires a CAP token", func(t *testing.T) {
		call := stubManage(t, nil)
		p := newFakeProvider("my-app")
		p.manifest.ManifestData.ExtraPermissions = permissions
		require.NoError(t, Run(p, WithInsecureSkipAuthentication()))
		require.NotNil(t, call.opts.ReadinessCheck)
		err := call.opts.ReadinessCheck(context.Background())
		assert.ErrorContains(t, err, apiAccessCheckName+": the manifest requests permissions")
	})
	t.Run("checked with WithKubeConfig", func(t *testing.T) {
		// A kube config built from the same environment, as BuildKubeConfig
		// builds one, needs the same access policy.
		call := stubManage(t, nil)
		p := newFakeProvider("my-app")
		p.manifest.ManifestData.ExtraPermissions = permissions
		require.NoError(t, Run(p, WithInsecureSkipAuthentication(), WithKubeConfig(rest.Config{Host: "https://api.example"})))
		require.NotNil(t, call.opts.ReadinessCheck)
		assert.ErrorContains(t, call.opts.ReadinessCheck(context.Background()), apiAccessCheckName+": ")
	})
	t.Run("replaced by ManageOpts.ReadinessCheck", func(t *testing.T) {
		call := stubManage(t, nil)
		p := newFakeProvider("my-app")
		p.manifest.ManifestData.ExtraPermissions = permissions
		require.NoError(t, Run(p, WithInsecureSkipAuthentication(), WithManageOpts(backendapp.ManageOpts{
			ReadinessCheck: func(context.Context) error { return nil },
		})))
		assert.NoError(t, call.opts.ReadinessCheck(context.Background()))
	})
	t.Run("not checked without extra permissions", func(t *testing.T) {
		call := stubManage(t, nil)
		require.NoError(t, Run(newFakeProvider("my-app"), WithInsecureSkipAuthentication()))
		require.NotNil(t, call.opts.ReadinessCheck)
		assert.NoError(t, call.opts.ReadinessCheck(context.Background()))
	})
}
