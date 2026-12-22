package oidc_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/go-cmp/cmp"
	"github.com/hashicorp/cap/oidc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.flipt.io/flipt/internal/config"
	authoidc "go.flipt.io/flipt/internal/server/authn/method/oidc"
	oidctesting "go.flipt.io/flipt/internal/server/authn/method/oidc/testing"
	"go.flipt.io/flipt/internal/storage"
	storageauth "go.flipt.io/flipt/internal/storage/authn"
	"go.flipt.io/flipt/internal/storage/authn/memory"
	"go.flipt.io/flipt/rpc/flipt/auth"
	"go.uber.org/zap/zaptest"
	"golang.org/x/net/html"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func Test_Server_ImplicitFlow(t *testing.T) {
	var (
		router = chi.NewRouter()
		// httpServer is the test server used for hosting
		// Flipts oidc authorize and callback handles
		httpServer = httptest.NewServer(router)
		// rewriting http server to use localhost as it is a domain and
		// the <=go1.18 implementation will propagate cookies on it.
		// From go1.19+ cookiejar support IP addresses as cookie domains.
		clientAddress = strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)

		id, secret = "client_id", "client_secret"
		nonce      = "static"

		logger = zaptest.NewLogger(t)
		ctx    = t.Context()
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n\n", err)
		return
	}

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		CustomClaims: map[string]any{},
		SubjectInfo: map[string]*oidc.TestSubject{
			"mark": {
				Password: "phelps",
				CustomClaims: map[string]any{
					"email": "mark@flipt.io",
					"name":  "Mark Phelps",
					"roles": []string{"admin"},
				},
			},
			"george": {
				Password: "macrorie",
				CustomClaims: map[string]any{
					"email": "george@flipt.io",
					"name":  "George MacRorie",
					"roles": []string{"editor"},
				},
			},
		},
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		AllowedRedirectURIs: []string{
			fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
		},
		ClientID:      &id,
		ClientSecret:  &secret,
		ExpectedNonce: &nonce,
	}))

	defer tp.Stop()

	var (
		authConfig = config.AuthenticationConfig{
			Session: config.AuthenticationSessionConfig{
				Domain:        "localhost",
				Secure:        false,
				TokenLifetime: 1 * time.Hour,
				StateLifetime: 10 * time.Minute,
			},
			Methods: config.AuthenticationMethodsConfig{
				OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
					Enabled: true,
					Method: config.AuthenticationMethodOIDCConfig{
						Providers: map[string]config.AuthenticationMethodOIDCProvider{
							"google": {
								IssuerURL:       tp.Addr(),
								ClientID:        id,
								ClientSecret:    secret,
								RedirectAddress: clientAddress,
							},
						},
					},
				},
			},
		}
		server = oidctesting.StartHTTPServer(t, ctx, logger, authConfig, router)
	)

	t.Cleanup(func() { _ = server.Stop() })

	jar, err := cookiejar.New(&cookiejar.Options{})
	require.NoError(t, err)

	client := &http.Client{
		// skip redirects
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		// establish a cookie jar
		Jar: jar,
	}

	testOIDCFlow(t, ctx, tp.Addr(), clientAddress, client, server, nil)
}

func Test_Server_PKCE(t *testing.T) {
	var (
		router        = chi.NewRouter()
		httpServer    = httptest.NewServer(router)
		clientAddress = strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)

		id, secret = "client_id", "client_secret"
		nonce      = "ljS3QGtxta4HGU6Zjv8qXwEP7eQNGqewc32SUPKhf3A"

		logger = zaptest.NewLogger(t)
		ctx    = t.Context()
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n\n", err)
		return
	}
	PKCEVerifier, _ := oidc.NewCodeVerifier(oidc.WithVerifier(nonce))

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		CustomClaims: map[string]any{},
		SubjectInfo: map[string]*oidc.TestSubject{
			"mark": {
				Password: "phelps",
				CustomClaims: map[string]any{
					"email": "mark@flipt.io",
					"name":  "Mark Phelps",
					"roles": []string{"admin"},
				},
			},
			"george": {
				Password: "macrorie",
				CustomClaims: map[string]any{
					"email": "george@flipt.io",
					"name":  "George MacRorie",
					"roles": []string{"editor"},
				},
			},
		},
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		AllowedRedirectURIs: []string{
			fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
		},
		ClientID:      &id,
		ClientSecret:  &secret,
		ExpectedNonce: &nonce,
		PKCEVerifier:  PKCEVerifier,
	}))

	defer tp.Stop()

	var (
		authConfig = config.AuthenticationConfig{
			Session: config.AuthenticationSessionConfig{
				Domain:        "localhost",
				Secure:        false,
				TokenLifetime: 1 * time.Hour,
				StateLifetime: 10 * time.Minute,
			},
			Methods: config.AuthenticationMethodsConfig{
				OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
					Enabled: true,
					Method: config.AuthenticationMethodOIDCConfig{
						Providers: map[string]config.AuthenticationMethodOIDCProvider{
							"google": {
								IssuerURL:       tp.Addr(),
								ClientID:        id,
								ClientSecret:    secret,
								RedirectAddress: clientAddress,
								UsePKCE:         true,
							},
						},
					},
				},
			},
		}
		server = oidctesting.StartHTTPServer(t, ctx, logger, authConfig, router, authoidc.WithNonceGenerator(func() string { return nonce }))
	)

	t.Cleanup(func() { _ = server.Stop() })

	jar, err := cookiejar.New(&cookiejar.Options{})
	require.NoError(t, err)

	client := &http.Client{
		// skip redirects
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		// establish a cookie jar
		Jar: jar,
	}

	testOIDCFlow(t, ctx, tp.Addr(), clientAddress, client, server, nil)
}

func Test_Server_Nonce(t *testing.T) {
	var (
		router        = chi.NewRouter()
		httpServer    = httptest.NewServer(router)
		clientAddress = strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)

		id, secret = "client_id", "client_secret"
		nonce      = "random-nonce"

		logger = zaptest.NewLogger(t)
		ctx    = t.Context()
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		CustomClaims: map[string]any{},
		SubjectInfo: map[string]*oidc.TestSubject{
			"mark": {
				Password: "phelps",
				CustomClaims: map[string]any{
					"email": "mark@flipt.io",
					"name":  "Mark Phelps",
					"roles": []string{"admin"},
				},
			},
			"george": {
				Password: "macrorie",
				CustomClaims: map[string]any{
					"email": "george@flipt.io",
					"name":  "George MacRorie",
					"roles": []string{"editor"},
				},
			},
		},
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		AllowedRedirectURIs: []string{
			fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
		},
		ClientID:      &id,
		ClientSecret:  &secret,
		ExpectedNonce: &nonce,
	}))

	defer tp.Stop()

	var (
		authConfig = config.AuthenticationConfig{
			Session: config.AuthenticationSessionConfig{
				Domain:        "localhost",
				Secure:        false,
				TokenLifetime: 1 * time.Hour,
				StateLifetime: 10 * time.Minute,
			},
			Methods: config.AuthenticationMethodsConfig{
				OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
					Enabled: true,
					Method: config.AuthenticationMethodOIDCConfig{
						Providers: map[string]config.AuthenticationMethodOIDCProvider{
							"google": {
								IssuerURL:       tp.Addr(),
								ClientID:        id,
								ClientSecret:    secret,
								RedirectAddress: clientAddress,
							},
						},
					},
				},
			},
		}
		server = oidctesting.StartHTTPServer(t, ctx, logger, authConfig, router)
	)

	t.Cleanup(func() { _ = server.Stop() })

	jar, err := cookiejar.New(&cookiejar.Options{})
	require.NoError(t, err)

	client := &http.Client{
		// skip redirects
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		// establish a cookie jar
		Jar: jar,
	}

	testOIDCFlow(t, ctx, tp.Addr(), clientAddress, client, server, nil)
}

func Test_Server_AuthorizeParameters(t *testing.T) {
	var (
		id, secret = "client_id", "client_secret"
		nonce      = "static"

		logger = zaptest.NewLogger(t)
		ctx    = t.Context()
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)

	type testCase struct {
		name   string
		params map[string]string
		checks func(t *testing.T, q url.Values)
	}

	tests := []testCase{
		{
			name:   "custom authorize parameters",
			params: map[string]string{"audience": "my-api", "prompt": "login"},
			checks: func(t *testing.T, q url.Values) {
				assert.Equal(t, "my-api", q.Get("audience"))
				assert.Equal(t, "login", q.Get("prompt"))
			},
		},
		{
			name:   "no authorize parameters",
			params: nil,
			checks: func(t *testing.T, q url.Values) {
				assert.NotEmpty(t, q.Get("response_type"))
				assert.NotEmpty(t, q.Get("client_id"))
				assert.Empty(t, q.Get("audience"))
				assert.Empty(t, q.Get("prompt"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := chi.NewRouter()
			httpServer := httptest.NewServer(router)
			clientAddress := strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)
			t.Cleanup(httpServer.Close)

			tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
				CustomClaims: map[string]any{},
				SubjectInfo: map[string]*oidc.TestSubject{
					"mark": {
						Password: "phelps",
					},
				},
				SigningKey: &oidc.TestSigningKey{
					PrivKey: priv,
					PubKey:  priv.Public(),
					Alg:     oidc.RS256,
				},
				AllowedRedirectURIs: []string{
					fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
				},
				ClientID:      &id,
				ClientSecret:  &secret,
				ExpectedNonce: &nonce,
			}))
			t.Cleanup(tp.Stop)

			authConfig := config.AuthenticationConfig{
				Session: config.AuthenticationSessionConfig{
					Domain:        "localhost",
					Secure:        false,
					TokenLifetime: 1 * time.Hour,
					StateLifetime: 10 * time.Minute,
				},
				Methods: config.AuthenticationMethodsConfig{
					OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
						Enabled: true,
						Method: config.AuthenticationMethodOIDCConfig{
							Providers: map[string]config.AuthenticationMethodOIDCProvider{
								"google": {
									IssuerURL:           tp.Addr(),
									ClientID:            id,
									ClientSecret:        secret,
									RedirectAddress:     clientAddress,
									Nonce:               nonce,
									AuthorizeParameters: tt.params,
								},
							},
						},
					},
				},
			}

			grpcServer := oidctesting.StartGRPCServer(t, ctx, logger, authConfig)
			t.Cleanup(func() { _ = grpcServer.Stop() })

			resp, err := grpcServer.Client().AuthorizeURL(ctx, &auth.AuthorizeURLRequest{
				Provider: "google",
				State:    "random-state",
			})
			require.NoError(t, err)
			require.NotEmpty(t, resp.AuthorizeUrl)

			u, err := url.Parse(resp.AuthorizeUrl)
			require.NoError(t, err)

			tt.checks(t, u.Query())
		})
	}
}

func Test_Server_FetchExtraUserInfoClaims(t *testing.T) {
	var (
		id, secret = "client_id", "client_secret"
		nonce      = "static"

		logger = zaptest.NewLogger(t)
		ctx    = t.Context()
	)

	groupsFromToken := []string{"platform", "admins", "qa"}
	groupsFromUserInfo := []string{
		"platform", "admins", "qa", "security", "infra",
		"frontend", "backend", "data", "mobile", "support",
	}

	claimGroups := func(groups []string) map[string]any {
		values := make([]any, 0, len(groups))
		for _, group := range groups {
			values = append(values, group)
		}
		return map[string]any{"groups": values}
	}

	run := func(t *testing.T, fetchExtra bool, expectedGroups []string) {
		router := chi.NewRouter()
		httpServer := httptest.NewServer(router)
		clientAddress := strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)
		t.Cleanup(httpServer.Close)

		priv, err := rsa.GenerateKey(rand.Reader, 4096)
		require.NoError(t, err)

		tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
			CustomClaims: map[string]any{},
			SubjectInfo: map[string]*oidc.TestSubject{
				"mark": {
					Password: "phelps",
					UserInfo: map[string]any{
						"email":  "mark@flipt.io",
						"name":   "Mark Phelps",
						"groups": groupsFromUserInfo,
					},
					CustomClaims: map[string]any{
						"email":  "mark@flipt.io",
						"name":   "Mark Phelps",
						"groups": groupsFromToken,
					},
				},
			},
			SigningKey: &oidc.TestSigningKey{
				PrivKey: priv,
				PubKey:  priv.Public(),
				Alg:     oidc.RS256,
			},
			AllowedRedirectURIs: []string{
				fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
			},
			ClientID:      &id,
			ClientSecret:  &secret,
			ExpectedNonce: &nonce,
		}))
		t.Cleanup(func() { tp.Stop() })

		authConfig := config.AuthenticationConfig{
			Session: config.AuthenticationSessionConfig{
				Domain:        "localhost",
				Secure:        false,
				TokenLifetime: 1 * time.Hour,
				StateLifetime: 10 * time.Minute,
			},
			Methods: config.AuthenticationMethodsConfig{
				OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
					Enabled: true,
					Method: config.AuthenticationMethodOIDCConfig{
						Providers: map[string]config.AuthenticationMethodOIDCProvider{
							"google": {
								IssuerURL:          tp.Addr(),
								ClientID:           id,
								ClientSecret:       secret,
								RedirectAddress:    clientAddress,
								Nonce:              nonce,
								FetchExtraUserInfo: fetchExtra,
							},
						},
					},
				},
			},
		}

		server := oidctesting.StartHTTPServer(t, ctx, logger, authConfig, router)
		t.Cleanup(func() { _ = server.Stop() })

		jar, err := cookiejar.New(&cookiejar.Options{})
		require.NoError(t, err)

		client := &http.Client{
			// skip redirects
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Jar: jar,
		}

		testOIDCFlow(t, ctx, tp.Addr(), clientAddress, client, server, claimGroups(expectedGroups))
	}

	t.Run("FetchExtraUserInfo enabled", func(t *testing.T) {
		run(t, true, groupsFromUserInfo)
	})
	t.Run("FetchExtraUserInfo disabled", func(t *testing.T) {
		run(t, false, groupsFromToken)
	})
}

func testOIDCFlow(t *testing.T, ctx context.Context, tpAddr, clientAddress string, client *http.Client, server *oidctesting.HTTPServer, expectedUserInfoClaims map[string]any) {
	var authURL *url.URL

	t.Run("AuthorizeURL", func(t *testing.T) {
		authorizeURL := clientAddress + "/auth/v1/method/oidc/google/authorize"

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, authorizeURL, nil)
		require.NoError(t, err)

		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.StatusOK, resp.StatusCode)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		var authorize auth.AuthorizeURLResponse
		err = protojson.Unmarshal(body, &authorize)
		require.NoError(t, err)

		authURL, err = url.Parse(authorize.AuthorizeUrl)
		require.NoError(t, err)
	})

	t.Log("Navigating to authorize URL:", authURL.String())

	var location string
	t.Run("Login as Mark", func(t *testing.T) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL.String(), nil)
		require.NoError(t, err)

		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		values, err := parseLoginFormHiddenValues(resp.Body)
		require.NoError(t, err)

		// add login credentials
		values.Set("uname", "mark")
		values.Set("psw", "phelps")

		req, err = http.NewRequestWithContext(ctx, http.MethodPost, tpAddr+"/login", strings.NewReader(values.Encode()))
		require.NoError(t, err)

		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		resp, err = client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.StatusFound, resp.StatusCode)

		location = resp.Header.Get("Location")
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	require.NoError(t, err)

	t.Run("Callback (missing state)", func(t *testing.T) {
		// using the default client which has no state cookie
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})

	t.Run("Callback (invalid state)", func(t *testing.T) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
		require.NoError(t, err)

		req.Header.Set("Cookie", "flipt_client_state=abcdef")
		// using the default client which has no state cookie
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})

	t.Run("Callback", func(t *testing.T) {
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		var response auth.CallbackResponse
		if !assert.NoError(t, protojson.Unmarshal(data, &response)) {
			t.Log("Unexpected response", string(data))
			t.FailNow()
		}

		assert.Empty(t, response.ClientToken) // middleware moves it to cookie
		assert.Equal(t, auth.Method_METHOD_OIDC, response.Authentication.Method)

		claims := response.Authentication.Metadata["io.flipt.auth.claims"]
		delete(response.Authentication.Metadata, "io.flipt.auth.claims")

		assert.Equal(t, map[string]string{
			"io.flipt.auth.oidc.provider": "google",
			"io.flipt.auth.oidc.email":    "mark@flipt.io",
			"io.flipt.auth.email":         "mark@flipt.io",
			"io.flipt.auth.oidc.name":     "Mark Phelps",
			"io.flipt.auth.name":          "Mark Phelps",
			"io.flipt.auth.oidc.sub":      "mark",
		}, response.Authentication.Metadata)

		assert.NotEmpty(t, claims)
		if expectedUserInfoClaims != nil {
			var claimSet map[string]any
			require.NoError(t, json.Unmarshal([]byte(claims), &claimSet))
			for key, expected := range expectedUserInfoClaims {
				assert.Equal(t, expected, claimSet[key])
			}
		}

		// ensure expiry is set
		assert.NotNil(t, response.Authentication.ExpiresAt)

		// obtain returned cookie
		cookie, err := (&http.Request{
			Header: http.Header{"Cookie": resp.Header["Set-Cookie"]},
		}).Cookie("flipt_client_token")
		require.NoError(t, err)

		// check authentication in store matches
		storedAuth, err := server.GRPCServer.Store.GetAuthenticationByClientToken(ctx, cookie.Value)
		require.NoError(t, err)

		// ensure stored auth can be retrieved by cookie abd matches response body auth
		if diff := cmp.Diff(storedAuth, response.Authentication, protocmp.Transform()); err != nil {
			t.Errorf("-exp/+got:\n%s", diff)
		}
	})
}

// parseLoginFormHiddenValues parses the contents of the supplied reader as HTML.
// It descends into the document looking for the hidden values associated
// with the login form.
// It collecs the hidden values into a url.Values so that we can post the form
// using our Go client.
func parseLoginFormHiddenValues(r io.Reader) (url.Values, error) {
	values := url.Values{}

	doc, err := html.Parse(r)
	if err != nil {
		return nil, err
	}

	findNode := func(visit func(*html.Node), name string, attrs ...html.Attribute) func(*html.Node) {
		var f func(*html.Node)
		f = func(n *html.Node) {
			var hasAttrs bool
			if n.Type == html.ElementNode && n.Data == name {
				hasAttrs = true
				for _, want := range attrs {
					for _, has := range n.Attr {
						if has.Key == want.Key {
							hasAttrs = hasAttrs && (want.Val == has.Val)
						}
					}
				}
			}

			if hasAttrs {
				visit(n)
				return
			}

			for c := n.FirstChild; c != nil; c = c.NextSibling {
				f(c)
			}
		}

		return f
	}

	findNode(func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findNode(func(n *html.Node) {
				var (
					name  string
					value string
				)
				for _, a := range n.Attr {
					switch a.Key {
					case "name":
						name = a.Val
					case "value":
						value = a.Val
					}
				}

				values.Set(name, value)
			}, "input", html.Attribute{Key: "type", Val: "hidden"})(c)
		}
	}, "form", html.Attribute{Key: "action", Val: "/login"})(doc)

	return values, nil
}

func Test_Server_Callback_StoresSIDWhenPresent(t *testing.T) {
	var (
		router        = chi.NewRouter()
		httpServer    = httptest.NewServer(router)
		clientAddress = strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)

		id, secret = "client_id", "client_secret"
		nonce      = "static"

		logger = zaptest.NewLogger(t)
		ctx    = t.Context()
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		CustomClaims: map[string]any{
			"sid": "test-session-456",
		},
		SubjectInfo: map[string]*oidc.TestSubject{
			"mark": {
				Password: "phelps",
				CustomClaims: map[string]any{
					"email": "mark@flipt.io",
					"name":  "Mark Phelps",
					"roles": []string{"admin"},
				},
			},
		},
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		AllowedRedirectURIs: []string{
			fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
		},
		ClientID:      &id,
		ClientSecret:  &secret,
		ExpectedNonce: &nonce,
	}))
	t.Cleanup(func() { tp.Stop() })

	authConfig := config.AuthenticationConfig{
		Session: config.AuthenticationSessionConfig{
			Domain:        "localhost",
			Secure:        false,
			TokenLifetime: 1 * time.Hour,
			StateLifetime: 10 * time.Minute,
		},
		Methods: config.AuthenticationMethodsConfig{
			OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
				Enabled: true,
				Method: config.AuthenticationMethodOIDCConfig{
					Providers: map[string]config.AuthenticationMethodOIDCProvider{
						"google": {
							IssuerURL:             tp.Addr(),
							ClientID:              id,
							ClientSecret:          secret,
							RedirectAddress:       clientAddress,
							UseEndSessionEndpoint: true,
						},
					},
				},
			},
		},
	}

	server := oidctesting.StartHTTPServer(t, ctx, logger, authConfig, router, authoidc.WithNonceGenerator(func() string { return nonce }))
	t.Cleanup(func() { _ = server.Stop() })

	jar, err := cookiejar.New(&cookiejar.Options{})
	require.NoError(t, err)

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Jar: jar,
	}

	testOIDCFlow(t, ctx, tp.Addr(), clientAddress, client, server, nil)

	storedAuth, err := server.GRPCServer.Store.ListAuthentications(ctx, &storage.ListRequest[storageauth.ListAuthenticationsPredicate]{
		Predicate: storageauth.ListAuthenticationsPredicate{
			Method:   new(auth.Method_METHOD_OIDC),
			Provider: new("google"),
			Sid:      new("test-session-456"),
		},
	})
	require.NoError(t, err)
	require.Len(t, storedAuth.Results, 1)
}

func Test_Server_Callback_DoesStoreSIDWhenEmpty(t *testing.T) {
	var (
		router        = chi.NewRouter()
		httpServer    = httptest.NewServer(router)
		clientAddress = strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)

		id, secret = "client_id", "client_secret"
		nonce      = "static"

		logger = zaptest.NewLogger(t)
		ctx    = t.Context()
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		CustomClaims: map[string]any{},
		SubjectInfo: map[string]*oidc.TestSubject{
			"mark": {
				Password: "phelps",
				CustomClaims: map[string]any{
					"email": "mark@flipt.io",
					"name":  "Mark Phelps",
					"roles": []string{"admin"},
				},
			},
		},
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		AllowedRedirectURIs: []string{
			fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
		},
		ClientID:      &id,
		ClientSecret:  &secret,
		ExpectedNonce: &nonce,
	}))
	t.Cleanup(func() { tp.Stop() })

	authConfig := config.AuthenticationConfig{
		Session: config.AuthenticationSessionConfig{
			Domain:        "localhost",
			Secure:        false,
			TokenLifetime: 1 * time.Hour,
			StateLifetime: 10 * time.Minute,
		},
		Methods: config.AuthenticationMethodsConfig{
			OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
				Enabled: true,
				Method: config.AuthenticationMethodOIDCConfig{
					Providers: map[string]config.AuthenticationMethodOIDCProvider{
						"google": {
							IssuerURL:             tp.Addr(),
							ClientID:              id,
							ClientSecret:          secret,
							RedirectAddress:       clientAddress,
							UseEndSessionEndpoint: true,
						},
					},
				},
			},
		},
	}

	server := oidctesting.StartHTTPServer(t, ctx, logger, authConfig, router, authoidc.WithNonceGenerator(func() string { return nonce }))
	t.Cleanup(func() { _ = server.Stop() })

	jar, err := cookiejar.New(&cookiejar.Options{})
	require.NoError(t, err)

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Jar: jar,
	}

	testOIDCFlow(t, ctx, tp.Addr(), clientAddress, client, server, nil)

	storedAuth, err := server.GRPCServer.Store.ListAuthentications(ctx, &storage.ListRequest[storageauth.ListAuthenticationsPredicate]{
		Predicate: storageauth.ListAuthenticationsPredicate{
			Method:   new(auth.Method_METHOD_OIDC),
			Provider: new("google"),
			Sid:      new(""),
		},
	})
	require.NoError(t, err)
	require.Len(t, storedAuth.Results, 1)
}

func Test_Server_RevokeBackChannel(t *testing.T) {
	var (
		id, secret = "client_id", "client_secret"
		nonce      = "static"

		logger = zaptest.NewLogger(t)
		ctx    = metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-http-method", http.MethodPost))
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		CustomClaims: map[string]any{},
		SubjectInfo: map[string]*oidc.TestSubject{
			"alice": {
				Password: "wonder",
				CustomClaims: map[string]any{
					"email": "alice@example.com",
					"name":  "Alice Wonder",
				},
			},
		},
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		ClientID:      &id,
		ClientSecret:  &secret,
		ExpectedNonce: &nonce,
	}))
	t.Cleanup(func() { tp.Stop() })

	authConfig := config.AuthenticationConfig{
		Session: config.AuthenticationSessionConfig{
			TokenLifetime: 1 * time.Hour,
			StateLifetime: 10 * time.Minute,
		},
		Methods: config.AuthenticationMethodsConfig{
			OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
				Enabled: true,
				Method: config.AuthenticationMethodOIDCConfig{
					Providers: map[string]config.AuthenticationMethodOIDCProvider{
						"google": {
							IssuerURL:       tp.Addr(),
							ClientID:        id,
							ClientSecret:    secret,
							RedirectAddress: "http://localhost:8080",
							Nonce:           nonce,
							Scopes:          []string{"openid"},
						},
					},
				},
			},
		},
	}

	grpcServer := oidctesting.StartGRPCServer(t, ctx, logger, authConfig)
	t.Cleanup(func() { _ = grpcServer.Stop() })

	type testCase struct {
		name      string
		sid       string
		sub       *string
		setupAuth func(t *testing.T) *auth.Authentication
		verify    func(t *testing.T, created *auth.Authentication)
		expectErr bool
	}

	tests := []testCase{
		{
			name: "empty sid and sub",
			sid:  "",
			verify: func(t *testing.T, _ *auth.Authentication) {
			},
			expectErr: true,
		},
		{
			name: "sid found and auth deleted",
			sid:  "known-session",
			sub:  new("alice"),
			setupAuth: func(t *testing.T) *auth.Authentication {
				_, created, err := grpcServer.Store.CreateAuthentication(ctx, &storageauth.CreateAuthenticationRequest{
					Method:    auth.Method_METHOD_OIDC,
					ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)),
					Provider:  "google",
					Sid:       "known-session",
					Sub:       "alice",
					IDToken:   "id-token-jwt",
				})
				require.NoError(t, err)
				return created
			},
			verify: func(t *testing.T, created *auth.Authentication) {
				_, err := grpcServer.Store.GetAuthenticationByID(ctx, created.Id)
				require.Error(t, err)
				storedAuth, err := grpcServer.Store.ListAuthentications(ctx, &storage.ListRequest[storageauth.ListAuthenticationsPredicate]{
					Predicate: storageauth.ListAuthenticationsPredicate{
						Method:   new(auth.Method_METHOD_OIDC),
						Provider: new("google"),
						Sid:      new("known-session"),
						Sub:      new("alice"),
					},
				})
				require.NoError(t, err)
				require.Empty(t, storedAuth.Results)
			},
		},
		{
			name: "no matching authentications",
			sid:  "unknown-session",
			sub:  new("alice"),
			verify: func(t *testing.T, _ *auth.Authentication) {
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var created *auth.Authentication
			if tt.setupAuth != nil {
				created = tt.setupAuth(t)
			}

			now := time.Now()
			claims := jwt.MapClaims{
				"iss": tp.Addr(),
				"aud": id,
				"exp": now.Add(time.Hour).Unix(),
				"iat": now.Unix(),
				"jti": "logout-token-" + tt.name,
				"sid": tt.sid,
				"events": map[string]any{
					"http://schemas.openid.net/event/backchannel-logout": struct{}{},
				},
			}
			if tt.sub != nil {
				claims["sub"] = *tt.sub
			}
			logoutToken := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
			logoutTokenString, err := logoutToken.SignedString(priv)
			require.NoError(t, err)

			resp, err := grpcServer.Client().Revoke(ctx, &auth.RevokeOIDCRequest{
				Provider:    "google",
				LogoutToken: logoutTokenString,
			})
			if tt.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, resp)

			tt.verify(t, created)
		})
	}
}

func Test_Server_RevokeFrontChannel(t *testing.T) {
	var (
		id, secret = "client_id", "client_secret"

		logger = zaptest.NewLogger(t)
		ctx    = metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-http-method", http.MethodGet))
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		ClientID:     &id,
		ClientSecret: &secret,
	}))
	t.Cleanup(func() { tp.Stop() })

	authConfig := config.AuthenticationConfig{
		Session: config.AuthenticationSessionConfig{
			TokenLifetime: 1 * time.Hour,
			StateLifetime: 10 * time.Minute,
		},
		Methods: config.AuthenticationMethodsConfig{
			OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
				Enabled: true,
				Method: config.AuthenticationMethodOIDCConfig{
					Providers: map[string]config.AuthenticationMethodOIDCProvider{
						"google": {
							IssuerURL:               tp.Addr(),
							ClientID:                id,
							ClientSecret:            secret,
							RedirectAddress:         "http://localhost:8080",
							Scopes:                  []string{"openid"},
							AllowFrontChannelLogout: true,
						},
						"disabled": {
							IssuerURL:               tp.Addr(),
							ClientID:                id,
							ClientSecret:            secret,
							RedirectAddress:         "http://localhost:8080",
							Scopes:                  []string{"openid"},
							AllowFrontChannelLogout: false,
						},
					},
				},
			},
		},
	}

	grpcServer := oidctesting.StartGRPCServer(t, ctx, logger, authConfig)
	t.Cleanup(func() { _ = grpcServer.Stop() })

	tests := []struct {
		name      string
		provider  string
		sid       *string
		iss       *string
		setupAuth func(t *testing.T) *auth.Authentication
		verify    func(t *testing.T, created *auth.Authentication)
		expectErr bool
		checkErr  func(t *testing.T, err error)
	}{
		{
			name:     "operation disabled",
			provider: "disabled",
			checkErr: func(t *testing.T, err error) {
				st, ok := status.FromError(err)
				require.True(t, ok)
				assert.Equal(t, codes.InvalidArgument, st.Code())
				assert.Equal(t, "revoke: operation disabled", st.Message())
			},
			expectErr: true,
		},
		{
			name:     "no sid or iss",
			provider: "google",
		},
		{
			name:      "nil sid with wrong iss errors",
			provider:  "google",
			iss:       new("http://evil.example.com"),
			expectErr: true,
			checkErr: func(t *testing.T, err error) {
				st, ok := status.FromError(err)
				require.True(t, ok)
				assert.Equal(t, codes.InvalidArgument, st.Code())
				assert.Equal(t, "revoke: issuer mismatch", st.Message())
			},
		},
		{
			name:      "mismatched issuer",
			provider:  "google",
			sid:       new("some-session"),
			iss:       new("http://evil.example.com"),
			expectErr: true,
			checkErr: func(t *testing.T, err error) {
				st, ok := status.FromError(err)
				require.True(t, ok)
				assert.Equal(t, codes.InvalidArgument, st.Code())
				assert.Equal(t, "revoke: issuer mismatch", st.Message())
			},
		},
		{
			name:     "sid found and auth deleted",
			provider: "google",
			sid:      new("known-session"),
			iss:      new(tp.Addr()),
			setupAuth: func(t *testing.T) *auth.Authentication {
				_, created, err := grpcServer.Store.CreateAuthentication(ctx, &storageauth.CreateAuthenticationRequest{
					Method:    auth.Method_METHOD_OIDC,
					ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)),
					Provider:  "google",
					Sid:       "known-session",
					Sub:       "alice",
					IDToken:   "id-token-jwt",
				})
				require.NoError(t, err)
				return created
			},
			verify: func(t *testing.T, created *auth.Authentication) {
				_, err := grpcServer.Store.GetAuthenticationByID(ctx, created.Id)
				require.Error(t, err)
				storedAuth, err := grpcServer.Store.ListAuthentications(ctx, &storage.ListRequest[storageauth.ListAuthenticationsPredicate]{
					Predicate: storageauth.ListAuthenticationsPredicate{
						Method:   new(auth.Method_METHOD_OIDC),
						Provider: new("google"),
						Sid:      new("known-session"),
					},
				})
				require.NoError(t, err)
				require.Empty(t, storedAuth.Results)
			},
		},
		{
			name:     "no matching authentications",
			provider: "google",
			sid:      new("unknown-session"),
			iss:      new(tp.Addr()),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var created *auth.Authentication
			if tt.setupAuth != nil {
				created = tt.setupAuth(t)
			}

			resp, err := grpcServer.Client().Revoke(ctx, &auth.RevokeOIDCRequest{
				Provider: tt.provider,
				Sid:      tt.sid,
				Iss:      tt.iss,
			})
			if tt.expectErr {
				require.Error(t, err)
				if tt.checkErr != nil {
					tt.checkErr(t, err)
				}
				return
			}
			require.NoError(t, err)
			require.NotNil(t, resp)

			if tt.verify != nil {
				tt.verify(t, created)
			}
		})
	}
}

type errorStore struct {
	storageauth.Store
}

func (s *errorStore) ListAuthentications(_ context.Context, _ *storage.ListRequest[storageauth.ListAuthenticationsPredicate]) (storage.ResultSet[*auth.Authentication], error) {
	return storage.ResultSet[*auth.Authentication]{}, fmt.Errorf("storage connection failed")
}

func Test_Server_Revoke_StorageError(t *testing.T) {
	var (
		id, secret = "client_id", "client_secret"
		logger     = zaptest.NewLogger(t)
	)

	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)

	tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
		SigningKey: &oidc.TestSigningKey{
			PrivKey: priv,
			PubKey:  priv.Public(),
			Alg:     oidc.RS256,
		},
		ClientID:     &id,
		ClientSecret: &secret,
	}))
	t.Cleanup(func() { tp.Stop() })

	authConfig := config.AuthenticationConfig{
		Methods: config.AuthenticationMethodsConfig{
			OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
				Enabled: true,
				Method: config.AuthenticationMethodOIDCConfig{
					Providers: map[string]config.AuthenticationMethodOIDCProvider{
						"google": {
							IssuerURL:       tp.Addr(),
							ClientID:        id,
							ClientSecret:    secret,
							RedirectAddress: "http://localhost:8080",
							Scopes:          []string{"openid"},
						},
					},
				},
			},
		},
	}

	store := &errorStore{Store: memory.NewStore(logger)}
	oidcServer := authoidc.NewServer(logger, store, authoidc.NewRegistry(authConfig), authConfig)

	now := time.Now()
	logoutToken, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": tp.Addr(),
		"aud": id,
		"exp": now.Add(time.Hour).Unix(),
		"iat": now.Unix(),
		"jti": "logout-token-storage-error",
		"sid": "any-session",
		"sub": "alice",
		"events": map[string]any{
			"http://schemas.openid.net/event/backchannel-logout": struct{}{},
		},
	}).SignedString(priv)
	require.NoError(t, err)

	revokeCtx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-http-method", http.MethodPost))
	_, err = oidcServer.Revoke(revokeCtx, &auth.RevokeOIDCRequest{Provider: "google", LogoutToken: logoutToken})
	require.Error(t, err)

	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.Internal, st.Code())
}

func Test_Server_Callback_EmailMatches(t *testing.T) {
	for _, tt := range []struct {
		name         string
		claims       map[string]any
		emailMatches []string
		allowed      bool
	}{
		{name: "no patterns configured", allowed: true},
		{name: "email matches pattern", emailMatches: []string{"^.*@flipt.io$"}, allowed: true},
		{name: "email matches one of many patterns", emailMatches: []string{"^.*@example.com$", "^mark@flipt.io$"}, allowed: true},
		{name: "email does not match pattern", emailMatches: []string{"^.*@example.com$"}, allowed: false},
		{
			name:         "verified email matches pattern",
			claims:       map[string]any{"email": "mark@flipt.io", "email_verified": true},
			emailMatches: []string{"^.*@flipt.io$"},
			allowed:      true,
		},
		{
			name:         "unverified email matches pattern",
			claims:       map[string]any{"email": "mark@flipt.io", "email_verified": false},
			emailMatches: []string{"^.*@flipt.io$"},
			allowed:      false,
		},
		{
			name:    "unverified email without patterns configured",
			claims:  map[string]any{"email": "mark@flipt.io", "email_verified": false},
			allowed: true,
		},
		{
			name:         "email not provided",
			claims:       map[string]any{"name": "Mark Phelps"},
			emailMatches: []string{"^.*@flipt.io$"},
			allowed:      false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				router        = chi.NewRouter()
				httpServer    = httptest.NewServer(router)
				clientAddress = strings.Replace(httpServer.URL, "127.0.0.1", "localhost", 1)

				id, secret = "client_id", "client_secret"
				nonce      = "static"

				logger = zaptest.NewLogger(t)
				ctx    = t.Context()
			)
			t.Cleanup(httpServer.Close)

			claims := tt.claims
			if claims == nil {
				claims = map[string]any{"email": "mark@flipt.io"}
			}

			priv, err := rsa.GenerateKey(rand.Reader, 2048)
			require.NoError(t, err)

			tp := oidc.StartTestProvider(t, oidc.WithNoTLS(), oidc.WithTestDefaults(&oidc.TestProviderDefaults{
				SubjectInfo: map[string]*oidc.TestSubject{
					"mark": {
						Password:     "phelps",
						CustomClaims: claims,
					},
				},
				SigningKey: &oidc.TestSigningKey{
					PrivKey: priv,
					PubKey:  priv.Public(),
					Alg:     oidc.RS256,
				},
				AllowedRedirectURIs: []string{
					fmt.Sprintf("%s/auth/v1/method/oidc/google/callback", clientAddress),
				},
				ClientID:      &id,
				ClientSecret:  &secret,
				ExpectedNonce: &nonce,
			}))
			t.Cleanup(func() { tp.Stop() })

			authConfig := config.AuthenticationConfig{
				Session: config.AuthenticationSessionConfig{
					Domain:        "localhost",
					TokenLifetime: 1 * time.Hour,
					StateLifetime: 10 * time.Minute,
				},
				Methods: config.AuthenticationMethodsConfig{
					OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
						Enabled: true,
						Method: config.AuthenticationMethodOIDCConfig{
							EmailMatches: tt.emailMatches,
							Providers: map[string]config.AuthenticationMethodOIDCProvider{
								"google": {
									IssuerURL:       tp.Addr(),
									ClientID:        id,
									ClientSecret:    secret,
									RedirectAddress: clientAddress,
								},
							},
						},
					},
				},
			}

			rgxs := make([]*regexp.Regexp, 0, len(tt.emailMatches))
			for _, em := range tt.emailMatches {
				rgxs = append(rgxs, regexp.MustCompile(em))
			}

			server := oidctesting.StartHTTPServer(t, ctx, logger, authConfig, router,
				authoidc.WithNonceGenerator(func() string { return nonce }),
				authoidc.WithEmailMatches(rgxs),
			)
			t.Cleanup(func() { _ = server.Stop() })

			jar, err := cookiejar.New(&cookiejar.Options{})
			require.NoError(t, err)

			client := &http.Client{
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
				Jar: jar,
			}

			// obtain the authorize URL (sets the state cookie)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientAddress+"/auth/v1/method/oidc/google/authorize", nil)
			require.NoError(t, err)
			resp, err := client.Do(req)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)

			var authorize auth.AuthorizeURLResponse
			require.NoError(t, protojson.Unmarshal(body, &authorize))

			// log in with the provider
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, authorize.AuthorizeUrl, nil)
			require.NoError(t, err)
			resp, err = client.Do(req)
			require.NoError(t, err)
			values, err := parseLoginFormHiddenValues(resp.Body)
			resp.Body.Close()
			require.NoError(t, err)

			values.Set("uname", "mark")
			values.Set("psw", "phelps")

			req, err = http.NewRequestWithContext(ctx, http.MethodPost, tp.Addr()+"/login", strings.NewReader(values.Encode()))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp, err = client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			require.Equal(t, http.StatusFound, resp.StatusCode)

			// callback into flipt
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, resp.Header.Get("Location"), nil)
			require.NoError(t, err)
			resp, err = client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			var tokenCookieSet bool
			for _, c := range resp.Cookies() {
				if c.Name == "flipt_client_token" && c.Value != "" {
					tokenCookieSet = true
				}
			}

			stored, err := server.GRPCServer.Store.ListAuthentications(ctx, &storage.ListRequest[storageauth.ListAuthenticationsPredicate]{})
			require.NoError(t, err)

			if tt.allowed {
				assert.Equal(t, http.StatusFound, resp.StatusCode)
				assert.True(t, tokenCookieSet, "expected client token cookie to be set")
				require.Len(t, stored.Results, 1)
				assert.Equal(t, claims["email"], stored.Results[0].Metadata["io.flipt.auth.oidc.email"])
				return
			}

			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			assert.False(t, tokenCookieSet, "expected no client token cookie")
			assert.Empty(t, stored.Results, "expected no authentication to be created")
		})
	}
}
