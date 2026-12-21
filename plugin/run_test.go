package plugin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/grafana/authlib/authn"
	sdkauth "github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	"github.com/grafana/grafana-plugin-sdk-go/v3/buildinfo"
	"github.com/grafana/grafana-plugin-sdk-go/v3/env"
	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	sdkplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin"
	sdkgrpcplugin "github.com/grafana/grafana-plugin-sdk-go/v3/plugin/grpcplugin"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"k8s.io/client-go/rest"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/health"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/grafana-app-sdk/plugin/appadapter"
	"github.com/grafana/grafana-app-sdk/resource"
)

// fakeApp is a minimal app.App which records the Config it was created with and
// exposes a Runnable whose lifecycle the test can observe.
type fakeApp struct {
	cfg    app.Config
	runner app.Runnable
	named  map[string]app.Runnable
}

func (a *fakeApp) NamedRunners() map[string]app.Runnable { return a.named }

func (*fakeApp) PrometheusCollectors() []prometheus.Collector          { return nil }
func (*fakeApp) HealthChecks() []health.Check                          { return nil }
func (*fakeApp) Validate(context.Context, *app.AdmissionRequest) error { return nil }
func (*fakeApp) Mutate(context.Context, *app.AdmissionRequest) (*app.MutatingResponse, error) {
	return nil, app.ErrNotImplemented
}
func (*fakeApp) Convert(context.Context, app.ConversionRequest) (*app.RawObject, error) {
	return nil, app.ErrNotImplemented
}
func (*fakeApp) CallCustomRoute(context.Context, app.CustomRouteResponseWriter, *app.CustomRouteRequest) error {
	return app.ErrCustomRouteNotFound
}
func (*fakeApp) ManagedKinds() []resource.Kind { return nil }
func (a *fakeApp) Runner() app.Runnable        { return a.runner }

var _ app.App = (*fakeApp)(nil)

// fakeRunner records that it was run, and blocks until its context is cancelled.
type fakeRunner struct {
	started chan struct{}
	done    chan struct{}
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{started: make(chan struct{}), done: make(chan struct{})}
}

func (r *fakeRunner) Run(ctx context.Context) error {
	close(r.started)
	defer close(r.done)
	<-ctx.Done()
	return ctx.Err()
}

// fakeProvider is a minimal app.Provider.
type fakeProvider struct {
	manifest       app.Manifest
	specificConfig app.SpecificConfig
	app            *fakeApp
	newAppErr      error
}

func (p *fakeProvider) Manifest() app.Manifest             { return p.manifest }
func (p *fakeProvider) SpecificConfig() app.SpecificConfig { return p.specificConfig }
func (p *fakeProvider) NewApp(cfg app.Config) (app.App, error) {
	if p.newAppErr != nil {
		return nil, p.newAppErr
	}
	p.app.cfg = cfg
	return p.app, nil
}

var _ app.Provider = (*fakeProvider)(nil)

func newFakeProvider(appName string) *fakeProvider {
	return &fakeProvider{
		manifest: app.Manifest{
			ManifestData: &app.ManifestData{AppName: appName, Group: appName + ".ext.grafana.app"},
			Location:     app.ManifestLocation{Type: app.ManifestLocationEmbedded},
		},
		app: &fakeApp{runner: newFakeRunner()},
	}
}

// stubRunPlugin replaces the package-level runPlugin for the duration of the
// test, recording the plugin SDK RunOpts Run passed to it and returning err. It fails the test if
// the plugin SDK would reject the manifest or its runnables.
type runCall struct {
	called bool
	config sdkplugin.RunOpts
}

func stubRunPlugin(t *testing.T, err error) *runCall {
	t.Helper()
	call := &runCall{}
	orig := runPlugin
	runPlugin = func(config sdkplugin.RunOpts) error {
		if err := config.Manifest.Validate(); err != nil {
			t.Errorf("the plugin SDK rejects the manifest: %v", err)
		}
		if len(config.Manifest.Runnables) != len(config.Runnables) {
			t.Errorf("expected the manifest to declare each runnable, got %v for %v", config.Manifest.Runnables, config.Runnables)
		}
		for i, r := range config.Runnables {
			if i < len(config.Manifest.Runnables) && config.Manifest.Runnables[i].Target != r.Target() {
				t.Errorf("expected the manifest to declare runnable %q, got %q", r.Target(), config.Manifest.Runnables[i].Target)
			}
		}
		call.called = true
		call.config = config
		return err
	}
	t.Cleanup(func() { runPlugin = orig })
	return call
}

// runRunners runs the plugin SDK runners in config as the plugin SDK does, then
// stops them and waits for them to return.
func runRunners(t *testing.T, config sdkplugin.RunOpts) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, r := range config.Runnables {
			go func() { _ = r.Run(ctx) }()
		}
	}()
	<-done
	// Give the runners a moment to start before stopping them.
	time.Sleep(10 * time.Millisecond)
	cancel()
}

func started(r *fakeRunner) bool {
	select {
	case <-r.started:
		return true
	case <-time.After(time.Second):
		return false
	}
}

func notStarted(r *fakeRunner) bool {
	select {
	case <-r.started:
		return false
	default:
		return true
	}
}

var testKubeConfig = rest.Config{Host: "https://example.com"}

func TestRun(t *testing.T) {
	t.Run("serves the app with the plugin SDK, using the manifest app name", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")

		if err := Run(p); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}

		if call.config.Manifest.ID != "my-app" {
			t.Errorf("expected pluginID %q, got %q", "my-app", call.config.Manifest.ID)
		}
		h := call.config.Handlers
		if h.Admission == nil || h.Conversion == nil || h.CallRoute == nil {
			t.Errorf("expected the app's admission, conversion and route handlers, got %+v", h)
		}
		if len(call.config.Manifest.APIs) != 2 || apiGroup(call.config.Manifest, "my-app.ext.grafana.app") == nil {
			t.Errorf("expected the settings group and the manifest's API group for authentication, got %+v", call.config.Manifest)
		}
		settings := apiGroup(call.config.Manifest, "my-app")
		if settings == nil || len(settings.Versions) != 1 || len(settings.KindNamesForVersion(settings.Versions[0].Name)) != 1 ||
			settings.Kinds["Settings"].Resource != "app" {
			t.Errorf("expected the app's Settings kind in the group named by its ID, got %+v", settings)
		}
		if !call.config.Manifest.Server {
			t.Error("expected the manifest to declare the plugin's gRPC server")
		}
		if _, ok := logging.DefaultLogger.(*PluginLogger); !ok {
			t.Errorf("expected logging.DefaultLogger to write to the plugin SDK's logger, got %T", logging.DefaultLogger)
		}
	})

	t.Run("passes manifest data, kube config and specific config to NewApp", func(t *testing.T) {
		stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		p.specificConfig = "specific"

		if err := Run(p, WithKubeConfig(testKubeConfig)); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}

		got := p.app.cfg
		if got.KubeConfig.Host != testKubeConfig.Host {
			t.Errorf("expected kube config host %q, got %q", testKubeConfig.Host, got.KubeConfig.Host)
		}
		if got.ManifestData.AppName != "my-app" {
			t.Errorf("expected manifest data to be passed through, got %+v", got.ManifestData)
		}
		if got.SpecificConfig != "specific" {
			t.Errorf("expected specific config to be passed through, got %v", got.SpecificConfig)
		}
	})

	t.Run("serves an app made from plugin SDK handlers with those handlers", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		handlers := sdkplugin.Handlers{Admission: &admitAll{}}
		p := newFakeProvider("my-app")
		provider := &handlersProvider{fakeProvider: p, app: appadapter.NewApp(handlers, nil)}

		if err := Run(provider); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if call.config.Handlers != handlers {
			t.Errorf("expected the app's own handlers, got %+v", call.config.Handlers)
		}
	})

	t.Run("passes API declarations through the converter", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		p.manifest.ManifestData.Versions = []app.ManifestVersion{{Name: "v1", Served: true, Kinds: []app.ManifestVersionKind{{Kind: "Widget", Plural: "Widgets", Resource: "widgets", Scope: "Namespaced"}}}}
		if err := Run(p); err != nil {
			t.Fatal(err)
		}
		api := apiGroup(call.config.Manifest, "my-app.ext.grafana.app")
		if api == nil {
			t.Fatalf("missing the app's API group: %+v", call.config.Manifest.APIs)
		}
		versions := api.Versions
		if len(versions) != 1 || len(api.KindNamesForVersion(versions[0].Name)) != 1 || api.Kinds["Widget"].Resource != "widgets" {
			t.Fatalf("missing API declarations: %+v", versions)
		}
	})

	t.Run("gives the plugin SDK the manifest's extra permissions", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		p.manifest.ManifestData.ExtraPermissions = &app.Permissions{AccessKinds: []app.KindPermission{{
			Group: "folder.grafana.app", Resource: "folders", Actions: []app.KindPermissionAction{"get"},
		}}}

		if err := Run(p); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		got := call.config.Manifest.Access
		want := sdkmanifest.PluginAccess{Kinds: []sdkmanifest.KindPermission{{
			Group: "folder.grafana.app", Resource: "folders", Actions: []sdkmanifest.KindPermissionAction{"get"},
		}}}
		if gotJSON, wantJSON := mustJSON(t, got), mustJSON(t, want); gotJSON != wantJSON {
			t.Errorf("expected extra permissions %s, got %s", wantJSON, gotJSON)
		}
	})

	t.Run("starts apps whose roles a PluginManifest cannot express", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		p.manifest.ManifestData.Roles = map[string]app.ManifestRole{"reader": {Title: "Reader", Routes: []string{"getHello"}}}
		p.manifest.ManifestData.RoleBindings = &app.ManifestRoleBindings{Additional: map[string][]string{"team:1": {"reader"}}}

		if err := Run(p); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if roles := call.config.Manifest.Roles; len(roles.Declare) != 0 || roles.Bindings != nil {
			t.Errorf("expected no roles in the runtime manifest, got %+v", roles)
		}
		if p.manifest.ManifestData.Roles == nil || p.manifest.ManifestData.RoleBindings == nil {
			t.Error("Run modified the provider's manifest")
		}
	})

	t.Run("runs the app runner with the plugin", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		runner := p.app.runner.(*fakeRunner)

		if err := Run(p, WithKubeConfig(testKubeConfig)); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if len(call.config.Runnables) != 1 || call.config.Runnables[0].Target() != appRunnerTarget {
			t.Fatalf("expected the app runner, got %v", call.config.Runnables)
		}
		runRunners(t, call.config)
		if !started(runner) {
			t.Error("expected the app runner to have been started")
		}
	})

	t.Run("runs only the targeted named runner", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		all := p.app.runner.(*fakeRunner)
		named := newFakeRunner()
		other := newFakeRunner()
		p.app.named = map[string]app.Runnable{"one": named, "two": other}

		if err := Run(p, WithKubeConfig(testKubeConfig), WithTarget("one")); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		runRunners(t, call.config)
		if !started(named) {
			t.Error("expected the targeted runner to have been started")
		}
		if !notStarted(all) || !notStarted(other) {
			t.Error("expected only the targeted runner to be started")
		}
	})

	t.Run("reads the target from the environment", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		t.Setenv(EnvVarTarget, "one")
		p := newFakeProvider("my-app")
		named := newFakeRunner()
		p.app.named = map[string]app.Runnable{"one": named}

		if err := Run(p, WithKubeConfig(testKubeConfig)); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		runRunners(t, call.config)
		if !started(named) {
			t.Error("expected the targeted runner to have been started")
		}
	})

	t.Run("runs multiple targets from a comma-separated environment variable", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		t.Setenv(EnvVarTarget, " one, two ,one")
		p := newFakeProvider("my-app")
		one, two, three := newFakeRunner(), newFakeRunner(), newFakeRunner()
		p.app.named = map[string]app.Runnable{"one": one, "two": two, "three": three}

		if err := Run(p, WithKubeConfig(testKubeConfig)); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		runRunners(t, call.config)
		if !started(one) || !started(two) {
			t.Error("expected runners one and two to have been started")
		}
		if !notStarted(three) {
			t.Error("expected runner three not to be started")
		}
	})

	t.Run("target none serves the plugin without runners", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")

		if err := Run(p, WithKubeConfig(testKubeConfig), WithTarget(TargetNone)); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if !call.called {
			t.Error("expected the plugin to be served")
		}
		if len(call.config.Runnables) != 0 {
			t.Errorf("expected no runners, got %v", call.config.Runnables)
		}
	})

	t.Run("all and none cannot be combined", func(t *testing.T) {
		stubRunPlugin(t, nil)
		for _, targets := range [][]string{{"all", "one"}, {"one", "none"}} {
			p := newFakeProvider("my-app")
			p.app.named = map[string]app.Runnable{"one": newFakeRunner()}
			if err := Run(p, WithTarget(targets...)); err == nil {
				t.Errorf("expected an error for targets %v", targets)
			}
		}
	})

	t.Run("target all runs the whole app runner", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		all := p.app.runner.(*fakeRunner)

		if err := Run(p, WithKubeConfig(testKubeConfig), WithTarget(TargetAll)); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		runRunners(t, call.config)
		if !started(all) {
			t.Error("expected the app runner to have been started")
		}
	})

	t.Run("returns an error for an unknown target", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		p.app.named = map[string]app.Runnable{"one": newFakeRunner()}

		err := Run(p, WithTarget("nope"))
		if err == nil || !strings.Contains(err.Error(), `unknown target "nope"`) || !strings.Contains(err.Error(), "one") {
			t.Fatalf("expected unknown target error listing targets, got %v", err)
		}
		if call.called {
			t.Error("expected the plugin not to be served")
		}
	})

	t.Run("does not run the app runner without a kube config", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		// BuildKubeConfig needs a router URL.
		t.Setenv(env.APIAccessRouterURL, "")
		t.Setenv(legacyEnv[env.APIAccessRouterURL], "")

		if err := Run(newFakeProvider("my-app")); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if len(call.config.Runnables) != 0 {
			t.Errorf("expected no runners, got %v", call.config.Runnables)
		}
	})

	t.Run("honours WithPluginID", func(t *testing.T) {
		call := stubRunPlugin(t, nil)

		if err := Run(newFakeProvider("my-app"), WithPluginID("override-app")); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if call.config.Manifest.ID != "override-app" {
			t.Errorf("expected pluginID %q, got %q", "override-app", call.config.Manifest.ID)
		}
	})

	t.Run("defaults the plugin ID to the plugin.json ID from the build", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		orig := buildinfo.GetBuildInfo
		buildinfo.GetBuildInfo = func() (buildinfo.Info, error) { return buildinfo.Info{PluginID: "my-plugin-json-app"}, nil }
		t.Cleanup(func() { buildinfo.GetBuildInfo = orig })

		if err := Run(newFakeProvider("my-app")); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if call.config.Manifest.ID != "my-plugin-json-app" {
			t.Errorf("expected pluginID %q, got %q", "my-plugin-json-app", call.config.Manifest.ID)
		}
	})

	t.Run("requests are authenticated with the plugin ID and the API group as audiences", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(env.JWKS, testJWKS(t, jose.JSONWebKey{Key: &key.PublicKey, KeyID: "test", Algorithm: string(jose.ES256), Use: "sig"}))

		if err := Run(newFakeProvider("my-app")); err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		admission := serveAdmission(t, call.config)

		for _, tt := range []struct {
			audience string
			want     codes.Code
		}{
			// The API group is accepted for requests to that group.
			{audience: "my-app.ext.grafana.app", want: codes.OK},
			// The plugin ID covers every API group the plugin serves.
			{audience: "my-app", want: codes.OK},
			{audience: "other-app", want: codes.Unauthenticated},
		} {
			ctx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-access-token", signTestToken(t, key, "test", tt.audience)))
			req := pluginproto.AdmissionReviewRequest_builder{
				Kind:        pluginproto.GroupVersionKind_builder{Group: new("my-app.ext.grafana.app"), Version: new("v1")}.Build(),
				ObjectBytes: []byte(`{"metadata":{"namespace":"stacks-1"}}`),
			}.Build()
			_, err := admission.AdmissionReview(ctx, req)
			if got := status.Code(err); got != tt.want {
				t.Errorf("audience %q: expected %v, got %v (%v)", tt.audience, tt.want, got, err)
			}
		}
	})

	t.Run("errors", func(t *testing.T) {
		newAppErr := errors.New("new app failed")
		runErr := errors.New("run failed")

		for _, tt := range []struct {
			name     string
			provider app.Provider
			runErr   error
			wantErr  error
			wantMsg  string
		}{
			{
				name:    "nil provider",
				wantMsg: "provider cannot be nil",
			},
			{
				name:     "manifest without embedded data",
				provider: &fakeProvider{manifest: app.Manifest{Location: app.ManifestLocation{Type: app.ManifestLocationFilePath, Path: "manifest.json"}}},
				wantMsg:  "embedded manifest required",
			},
			{
				name:     "NewApp fails",
				provider: &fakeProvider{manifest: newFakeProvider("my-app").manifest, newAppErr: newAppErr},
				wantErr:  newAppErr,
			},
			{
				name:     "the plugin SDK fails",
				provider: newFakeProvider("my-app"),
				runErr:   runErr,
				wantErr:  runErr,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				stubRunPlugin(t, tt.runErr)

				err := Run(tt.provider)
				if err == nil {
					t.Fatal("expected an error")
				}
				if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
					t.Errorf("expected error %v, got %v", tt.wantErr, err)
				}
				if tt.wantMsg != "" && err.Error() != tt.wantMsg {
					t.Errorf("expected error %q, got %q", tt.wantMsg, err.Error())
				}
			})
		}
	})
}

type admitAll struct {
	pluginproto.UnimplementedAdmissionServiceServer
}

// handlersProvider is a provider whose App is app, such as one made by appadapter.NewApp.
type handlersProvider struct {
	*fakeProvider
	app app.App
}

func (p *handlersProvider) NewApp(app.Config) (app.App, error) { return p.app, nil }

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// serveAdmission serves config's handlers over an in-memory gRPC connection,
// authenticated as the plugin SDK's RunOpts.Run does: with the signing keys from
// the environment, and the manifests' API groups and the plugin ID as audiences.
func serveAdmission(t *testing.T, config sdkplugin.RunOpts) pluginproto.AdmissionServiceClient {
	t.Helper()
	var groups []string
	for _, m := range config.Manifest.APIs {
		groups = append(groups, m.Group)
	}
	settings, err := sdkauth.Settings{Audiences: groups}.Resolve(config.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	listener := bufconn.Listen(1024 * 1024)
	authenticator := sdkauth.NewRequestAuthenticator(settings)
	server := grpc.NewServer(
		grpc.UnaryInterceptor(authenticator.UnaryServerInterceptor()),
		grpc.StreamInterceptor(authenticator.StreamServerInterceptor()),
	)
	if err := sdkgrpcplugin.RegisterServices(server, config.Handlers, sdkgrpcplugin.ServiceOptions{PluginID: config.Manifest.ID, Authentication: settings}); err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); _ = listener.Close() })
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return pluginproto.NewAdmissionServiceClient(conn)
}

func testJWKS(t *testing.T, keys ...jose.JSONWebKey) string {
	t.Helper()
	raw, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func signTestToken(t *testing.T, key *ecdsa.PrivateKey, keyID, audience string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType(jose.ContentType(authn.TokenTypeAccess)).WithHeader("kid", keyID))
	if err != nil {
		t.Fatal(err)
	}
	token, err := jwt.Signed(signer).Claims(jwt.Claims{Subject: "access-policy:grafana", Audience: jwt.Audience{audience}, Expiry: jwt.NewNumericDate(time.Now().Add(time.Hour))}).
		Claims(authn.AccessTokenClaims{Namespace: "stacks-1"}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// apiGroup returns the manifest's API group named group, or nil.
func apiGroup(m sdkmanifest.PluginManifest, group string) *sdkmanifest.GroupDefinition {
	for i := range m.APIs {
		if m.APIs[i].Group == group {
			return &m.APIs[i]
		}
	}
	return nil
}

// testSettings is an App's process settings, loaded by the plugin SDK.
type testSettings struct {
	GatewayURL string        `default:"http://gateway"`
	Timeout    time.Duration `default:"30s"`
}

func TestRunWithConfig(t *testing.T) {
	t.Run("creates the App from the loaded settings", func(t *testing.T) {
		call := stubRunPlugin(t, nil)
		p := newFakeProvider("my-app")
		var got testSettings
		err := RunWithConfig(func(cfg testSettings) app.Provider {
			got = cfg
			p.specificConfig = cfg
			return p
		})
		if err != nil {
			t.Fatalf("RunWithConfig returned error: %v", err)
		}
		if !call.called {
			t.Fatal("expected the plugin SDK to run the plugin")
		}
		if want := (testSettings{GatewayURL: "http://gateway", Timeout: 30 * time.Second}); got != want {
			t.Errorf("expected settings %+v, got %+v", want, got)
		}
		if p.app.cfg.SpecificConfig != got {
			t.Errorf("expected the App's SpecificConfig to be the settings, got %#v", p.app.cfg.SpecificConfig)
		}
	})

	t.Run("rejects a nil provider function", func(t *testing.T) {
		stubRunPlugin(t, nil)
		if err := RunWithConfig[testSettings](nil); err == nil {
			t.Fatal("expected an error")
		}
	})
}
