package plugin

import (
	"context"
	"net/http"
	"testing"

	"github.com/grafana/authlib/authn"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	backendauth "github.com/grafana/grafana-plugin-sdk-go/backend/auth"
	"github.com/grafana/grafana-plugin-sdk-go/v3/auth"
	"github.com/stretchr/testify/require"
)

// TestCallerMiddlewareScopesOutgoingCalls checks what a v2 handler's outgoing
// calls, made with BuildKubeConfig's transport, act as.
func TestCallerMiddlewareScopesOutgoingCalls(t *testing.T) {
	var exchanged []authn.TokenExchangeRequest
	wrap, err := auth.NewTransportWrapper(auth.TransportConfig{Audiences: []string{"grafana"}, Exchanger: v2Exchanger(func(_ context.Context, req authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
		exchanged = append(exchanged, req)
		return &authn.TokenExchangeResponse{Token: "outgoing"}, nil
	})})
	require.NoError(t, err)
	transport := wrap(v2RoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	h, err := backend.HandlerFromMiddlewares(&backend.Handlers{CallResourceHandler: backend.CallResourceHandlerFunc(func(ctx context.Context, _ *backend.CallResourceRequest, _ backend.CallResourceResponseSender) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://grafana.test/api/health", nil)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	})}, newCallerMiddleware(auth.NewRequestAuthenticator(auth.Settings{})))
	require.NoError(t, err)

	t.Run("a call without a token acts as the plugin in its namespace", func(t *testing.T) {
		exchanged = nil
		require.NoError(t, h.CallResource(context.Background(), v2Resource("stacks-1"), nopSender))
		require.Equal(t, []authn.TokenExchangeRequest{{Namespace: "stacks-1", Audiences: []string{"grafana"}}}, exchanged)
	})

	t.Run("a token that cannot be verified never acts as the plugin", func(t *testing.T) {
		exchanged = nil
		req := v2Resource("stacks-1")
		req.SetHTTPHeader(backendauth.AccessTokenHeader, "unverified-access-token")
		require.ErrorIs(t, h.CallResource(context.Background(), req, nopSender), auth.ErrNoCaller)
		require.Empty(t, exchanged)
	})
}

type v2Exchanger func(context.Context, authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error)

func (f v2Exchanger) Exchange(ctx context.Context, req authn.TokenExchangeRequest) (*authn.TokenExchangeResponse, error) {
	return f(ctx, req)
}

type v2RoundTripper func(*http.Request) (*http.Response, error)

func (f v2RoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
