package method

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.flipt.io/flipt/internal/config"
	"go.flipt.io/flipt/rpc/flipt/auth"
)

func TestForwardCookies(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com/foo", nil)
	req.AddCookie(&http.Cookie{Name: stateCookieKey, Value: "state-value"})
	req.AddCookie(&http.Cookie{Name: tokenCookieKey, Value: "token-value"})

	md := ForwardCookies(t.Context(), req)

	assert.Equal(t, []string{"state-value"}, md.Get(stateCookieKey))
	assert.Equal(t, []string{"token-value"}, md.Get(tokenCookieKey))
}

func TestForwardResponseOptionHostOnlyCookie(t *testing.T) {
	m := NewHTTPMiddleware(config.AuthenticationSessionConfig{TokenLifetime: time.Minute})
	w := httptest.NewRecorder()

	require.NoError(t, m.ForwardResponseOption(t.Context(), w, &auth.CallbackResponse{ClientToken: "token-value"}))

	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, tokenCookieKey, cookies[0].Name)
	assert.True(t, cookies[0].Expires.After(time.Now()))
	assert.NotContains(t, w.Header().Get("Set-Cookie"), "Domain=")
}

func TestHandlerStateCookieDomain(t *testing.T) {
	const (
		oidcAuthorizePath   = "/auth/v1/method/oidc/google/authorize"
		githubAuthorizePath = "/auth/v1/method/github/authorize"
	)

	tests := []struct {
		name       string
		domain     string
		path       string
		wantDomain string
	}{
		{"empty domain is host-only", "", oidcAuthorizePath, ""},
		{"localhost is host-only", "localhost", githubAuthorizePath, ""},
		{"custom domain is set", "example.com", oidcAuthorizePath, "example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewHTTPMiddleware(config.AuthenticationSessionConfig{
				Domain:        tt.domain,
				StateLifetime: time.Minute,
			})
			h := m.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com"+tt.path, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			cookies := w.Result().Cookies()
			require.Len(t, cookies, 1)
			assert.Equal(t, stateCookieKey, cookies[0].Name)
			assert.Equal(t, tt.wantDomain, cookies[0].Domain)
			assert.True(t, cookies[0].Expires.After(time.Now()))

			if tt.wantDomain == "" {
				assert.NotContains(t, w.Header().Get("Set-Cookie"), "Domain=")
			}
		})
	}
}

func TestForwardPrefix(t *testing.T) {
	tests := []struct {
		name     string
		headers  map[string]string
		expected []string
	}{
		{"forward", map[string]string{"X-Forwarded-Prefix": "/my-prefix"}, []string{"/my-prefix"}},
		{"none", map[string]string{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), "GET", "http://example.com/foo", nil)
			for k, v := range tt.headers {
				req.Header.Add(k, v)
			}
			md := ForwardPrefix(t.Context(), req)
			assert.Equal(t, tt.expected, md.Get(ForwardedPrefixKey))
		})
	}
}
