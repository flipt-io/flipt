package grpc_middleware

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"regexp"
	"testing"
	"time"

	jjwt "github.com/go-jose/go-jose/v4/jwt"
	"github.com/hashicorp/cap/jwt"
	"github.com/hashicorp/cap/oidc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.flipt.io/flipt/internal/containers"
	"go.flipt.io/flipt/internal/server/authn/method"
	authjwt "go.flipt.io/flipt/internal/server/authn/method/jwt"
	"go.flipt.io/flipt/internal/storage/authn"
	"go.flipt.io/flipt/internal/storage/authn/memory"
	authrpc "go.flipt.io/flipt/rpc/flipt/auth"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// mockServer is used to test skipping authn
type mockServer struct {
	skipsAuthn bool
}

func (s *mockServer) SkipsAuthentication(ctx context.Context) bool {
	return s.skipsAuthn
}

type mockStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (m *mockStream) Context() context.Context { return m.ctx }

var priv *rsa.PrivateKey

func init() {
	// Generate a key to sign JWTs with throughout most test cases.
	// It can be slow sometimes to generate a 4096-bit RSA key, so we only do it once.
	var err error
	priv, err = rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		panic(err)
	}
}

func TestAuthenticationRequiredUnaryInterceptor(t *testing.T) {
	logger := zaptest.NewLogger(t)

	for _, tt := range []struct {
		name         string
		ctx          context.Context
		server       any
		expectErr    error
		expectCalled bool
	}{
		{
			name:         "authenticated context",
			ctx:          ContextWithAuthentication(t.Context(), &authrpc.Authentication{Method: authrpc.Method_METHOD_TOKEN}),
			expectErr:    nil,
			expectCalled: true,
		},
		{
			name:         "unauthenticated context",
			ctx:          t.Context(),
			expectErr:    errUnauthenticated,
			expectCalled: false,
		},
		{
			name:         "skipped server",
			ctx:          t.Context(),
			server:       &mockServer{skipsAuthn: true},
			expectErr:    nil,
			expectCalled: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(ctx context.Context, req any) (any, error) {
				called = true
				return "ok", nil
			}
			info := &grpc.UnaryServerInfo{Server: tt.server}
			resp, err := AuthenticationRequiredUnaryInterceptor(logger)(tt.ctx, nil, info, handler)
			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectCalled, called)
			if tt.expectCalled {
				assert.Equal(t, "ok", resp)
			}
		})
	}
}

func TestAuthenticationRequiredUnaryInterceptorWithSkippedOption(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tests := []struct {
		name          string
		hasAuth       bool
		skipServer    bool
		useSkipOption bool
		expectHandled bool
		expectErr     error
	}{
		{
			name:          "server skips authentication via interface",
			hasAuth:       false,
			skipServer:    true,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "server skips authentication via option",
			hasAuth:       false,
			skipServer:    false,
			useSkipOption: true,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "authenticated without skip",
			hasAuth:       true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "unauthenticated without skip",
			hasAuth:       false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(ctx context.Context, req any) (any, error) {
				called = true
				return "success", nil
			}

			mockSrv := &mockServer{skipsAuthn: tt.skipServer}
			info := &grpc.UnaryServerInfo{Server: mockSrv}

			ctx := t.Context()
			if tt.hasAuth {
				ctx = ContextWithAuthentication(ctx, &authrpc.Authentication{Method: authrpc.Method_METHOD_TOKEN})
			}

			var opts []containers.Option[InterceptorOptions]
			if tt.useSkipOption {
				opts = append(opts, WithServerSkipsAuthentication(mockSrv))
			}

			interceptor := AuthenticationRequiredUnaryInterceptor(logger, opts...)
			result, err := interceptor(ctx, nil, info, handler)

			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectHandled, called)
			if tt.expectHandled {
				assert.Equal(t, "success", result)
			}
		})
	}
}

func TestAuthenticationRequiredStreamInterceptor(t *testing.T) {
	logger := zaptest.NewLogger(t)

	for _, tt := range []struct {
		name         string
		ctx          context.Context
		server       any
		expectErr    error
		expectCalled bool
	}{
		{
			name:         "authenticated context",
			ctx:          ContextWithAuthentication(t.Context(), &authrpc.Authentication{Method: authrpc.Method_METHOD_TOKEN}),
			expectErr:    nil,
			expectCalled: true,
		},
		{
			name:         "unauthenticated context",
			ctx:          t.Context(),
			expectErr:    errUnauthenticated,
			expectCalled: false,
		},
		{
			name:         "skipped server",
			ctx:          t.Context(),
			server:       &mockServer{skipsAuthn: true},
			expectErr:    nil,
			expectCalled: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				return nil
			}
			info := &grpc.StreamServerInfo{}
			stream := &mockStream{ctx: tt.ctx}
			err := AuthenticationRequiredStreamInterceptor(logger)(tt.server, stream, info, handler)
			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectCalled, called)
		})
	}
}

func TestAuthenticationRequiredStreamInterceptorWithSkippedOption(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tests := []struct {
		name          string
		hasAuth       bool
		skipServer    bool
		useSkipOption bool
		expectHandled bool
		expectErr     error
	}{
		{
			name:          "server skips authentication via interface",
			hasAuth:       false,
			skipServer:    true,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "server skips authentication via option",
			hasAuth:       false,
			skipServer:    false,
			useSkipOption: true,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "authenticated without skip",
			hasAuth:       true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "unauthenticated without skip",
			hasAuth:       false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				return nil
			}

			mockSrv := &mockServer{skipsAuthn: tt.skipServer}
			info := &grpc.StreamServerInfo{}

			ctx := t.Context()
			if tt.hasAuth {
				ctx = ContextWithAuthentication(ctx, &authrpc.Authentication{Method: authrpc.Method_METHOD_TOKEN})
			}
			stream := &mockStream{ctx: ctx}

			var opts []containers.Option[InterceptorOptions]
			if tt.useSkipOption {
				opts = append(opts, WithServerSkipsAuthentication(mockSrv))
			}

			interceptor := AuthenticationRequiredStreamInterceptor(logger, opts...)
			err := interceptor(mockSrv, stream, info, handler)

			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectHandled, called)
		})
	}
}

func TestJWTAuthenticationUnaryInterceptor(t *testing.T) {
	var (
		now        = time.Now()
		nowUnix    = float64(now.Unix())
		futureUnix = float64(now.Add(2 * jjwt.DefaultLeeway).Unix())
		pub        = []crypto.PublicKey{priv.Public()}
	)

	for _, tt := range []struct {
		name             string
		metadataFunc     func() metadata.MD
		server           any
		expectedJWT      jwt.Expected
		expectedErr      error
		expectedMetadata map[string]string
	}{
		{
			name: "successful authentication",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "flipt.io",
					"aud": "flipt",
					"sub": "sunglasses",
					"iat": nowUnix,
					"exp": futureUnix,
				}

				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer:    "flipt.io",
				Audiences: []string{"flipt"},
				Subject:   "sunglasses",
			},
		},
		{
			name: "successful authentication (with custom user claims)",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "flipt.io",
					"aud": "flipt",
					"iat": nowUnix,
					"exp": futureUnix,
					"user": map[string]string{
						"sub":   "sub",
						"email": "email",
						"image": "image",
						"name":  "name",
					},
				}

				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer:    "flipt.io",
				Audiences: []string{"flipt"},
			},
			expectedMetadata: map[string]string{
				"io.flipt.auth.jwt.sub":     "sub",
				"io.flipt.auth.jwt.email":   "email",
				"io.flipt.auth.jwt.picture": "image",
				"io.flipt.auth.jwt.name":    "name",
				"io.flipt.auth.jwt.issuer":  "flipt.io",
				method.StorageMetadataClaims: fmt.Sprintf(
					`{"aud":"flipt","exp":%.0f,"iat":%.0f,"iss":"flipt.io","user":{"email":"email","image":"image","name":"name","sub":"sub"}}`,
					futureUnix, nowUnix,
				),
			},
		},
		{
			name: "successful authentication (with custom user claims and arbitrary role)",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "flipt.io",
					"aud": "flipt",
					"iat": nowUnix,
					"exp": futureUnix,
					"user": map[string]string{
						"sub":   "sub",
						"email": "email",
						"image": "image",
						"name":  "name",
					},
					"io.flipt.auth.role": "admin",
				}

				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer:    "flipt.io",
				Audiences: []string{"flipt"},
			},
			expectedMetadata: map[string]string{
				"io.flipt.auth.jwt.sub":     "sub",
				"io.flipt.auth.jwt.email":   "email",
				"io.flipt.auth.jwt.picture": "image",
				"io.flipt.auth.jwt.name":    "name",
				"io.flipt.auth.jwt.issuer":  "flipt.io",
				"io.flipt.auth.role":        "admin",
				method.StorageMetadataClaims: fmt.Sprintf(
					`{"aud":"flipt","exp":%.0f,"iat":%.0f,"io.flipt.auth.role":"admin","iss":"flipt.io","user":{"email":"email","image":"image","name":"name","sub":"sub"}}`,
					futureUnix, nowUnix,
				),
			},
		},
		{
			name: "invalid issuer",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "foo.com",
					"iat": nowUnix,
					"exp": futureUnix,
				}

				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer: "flipt.io",
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "invalid subject",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "flipt.io",
					"iat": nowUnix,
					"exp": futureUnix,
					"sub": "bar",
				}

				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer:  "flipt.io",
				Subject: "flipt",
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "invalid audience",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "flipt.io",
					"iat": nowUnix,
					"exp": futureUnix,
					"aud": "bar",
				}

				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer:    "flipt.io",
				Audiences: []string{"flipt"},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "successful authentication (skipped)",
			server: &mockServer{
				skipsAuthn: true,
			},
		},
		{
			name: "client token missing JWT prefix",
			metadataFunc: func() metadata.MD {
				return metadata.MD{
					"Authorization": []string{"blah"},
				}
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "authorization header not set",
			metadataFunc: func() metadata.MD {
				return metadata.MD{}
			},
			expectedErr: errUnauthenticated,
		},
		{
			name:        "no metadata on context",
			expectedErr: errUnauthenticated,
		},
	} {

		t.Run(fmt.Sprintf("%s/static", tt.name), func(t *testing.T) {
			ks, err := jwt.NewStaticKeySet(pub)
			require.NoError(t, err)

			validator, err := jwt.NewValidator(ks)
			require.NoError(t, err)

			jwtValidator := authjwt.NewValidator(validator, tt.expectedJWT)

			var (
				logger = zaptest.NewLogger(t)

				ctx     = t.Context()
				handler = func(ctx context.Context, req any) (any, error) {
					if tt.expectedMetadata != nil {
						authentication := GetAuthenticationFrom(ctx)

						// assert the whole map so that only the expected claims are stored
						assert.Equal(t, tt.expectedMetadata, authentication.Metadata)
					}
					return nil, nil
				}
				srv = &grpc.UnaryServerInfo{Server: &mockServer{}}
			)

			if tt.metadataFunc != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.metadataFunc())
			}

			if tt.server != nil {
				srv.Server = tt.server
			}

			_, err = JWTAuthenticationUnaryInterceptor(logger, jwtValidator, nil)(
				ctx,
				nil,
				srv,
				handler,
			)
			assert.Equal(t, tt.expectedErr, err)
		})

		t.Run(fmt.Sprintf("%s/remote", tt.name), func(t *testing.T) {
			tp := oidc.StartTestProvider(t, oidc.WithNoTLS())
			tp.SetSigningKeys(priv, priv.Public(), oidc.RS256, "test-key")

			ks, err := jwt.NewJSONWebKeySet(t.Context(), tp.Addr()+"/.well-known/jwks.json", "")
			require.NoError(t, err)

			validator, err := jwt.NewValidator(ks)
			require.NoError(t, err)

			jwtValidator := authjwt.NewValidator(validator, tt.expectedJWT)

			var (
				logger = zaptest.NewLogger(t)

				ctx     = t.Context()
				handler = func(ctx context.Context, req any) (any, error) {
					if tt.expectedMetadata != nil {
						authentication := GetAuthenticationFrom(ctx)

						// assert the whole map so that only the expected claims are stored
						assert.Equal(t, tt.expectedMetadata, authentication.Metadata)
					}
					return nil, nil
				}
				srv = &grpc.UnaryServerInfo{Server: &mockServer{}}
			)

			if tt.metadataFunc != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.metadataFunc())
			}

			if tt.server != nil {
				srv.Server = tt.server
			}

			_, err = JWTAuthenticationUnaryInterceptor(logger, jwtValidator, nil)(
				ctx,
				nil,
				srv,
				handler,
			)
			assert.Equal(t, tt.expectedErr, err)
		})
	}
}

func TestJWTAuthenticationStreamInterceptor(t *testing.T) {
	var (
		now        = time.Now()
		nowUnix    = float64(now.Unix())
		futureUnix = float64(now.Add(2 * jjwt.DefaultLeeway).Unix())
		pub        = []crypto.PublicKey{priv.Public()}
	)

	for _, tt := range []struct {
		name             string
		metadataFunc     func() metadata.MD
		server           any
		expectedJWT      jwt.Expected
		expectedErr      error
		expectedMetadata map[string]string
	}{
		{
			name: "successful authentication",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "flipt.io",
					"aud": "flipt",
					"sub": "sunglasses",
					"iat": nowUnix,
					"exp": futureUnix,
				}
				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer:    "flipt.io",
				Audiences: []string{"flipt"},
				Subject:   "sunglasses",
			},
		},
		{
			name: "invalid issuer",
			metadataFunc: func() metadata.MD {
				claims := map[string]any{
					"iss": "foo.com",
					"iat": nowUnix,
					"exp": futureUnix,
				}
				token := oidc.TestSignJWT(t, priv, string(jwt.RS256), claims, []byte("test-key"))
				return metadata.MD{
					"Authorization": []string{"JWT " + token},
				}
			},
			expectedJWT: jwt.Expected{
				Issuer: "flipt.io",
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "authorization header not set",
			metadataFunc: func() metadata.MD {
				return metadata.MD{}
			},
			expectedErr: errUnauthenticated,
		},
		{
			name:        "no metadata on context",
			expectedErr: errUnauthenticated,
		},
		{
			name:   "skipped server",
			server: &mockServer{skipsAuthn: true},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ks, err := jwt.NewStaticKeySet(pub)
			require.NoError(t, err)

			validator, err := jwt.NewValidator(ks)
			require.NoError(t, err)

			jwtValidator := authjwt.NewValidator(validator, tt.expectedJWT)

			logger := zaptest.NewLogger(t)

			ctx := t.Context()
			if tt.metadataFunc != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.metadataFunc())
			}

			stream := &mockStream{ctx: ctx}
			called := false
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				if tt.expectedMetadata != nil {
					authentication := GetAuthenticationFrom(stream.Context())
					for k, v := range tt.expectedMetadata {
						assert.Equal(t, v, authentication.Metadata[k])
					}
				}
				return nil
			}
			info := &grpc.StreamServerInfo{}

			var server any = &mockServer{}
			if tt.server != nil {
				server = tt.server
			}

			err = JWTAuthenticationStreamInterceptor(logger, jwtValidator, nil)(server, stream, info, handler)
			assert.Equal(t, tt.expectedErr, err)
			if tt.expectedErr == nil || tt.server != nil {
				assert.True(t, called)
			} else {
				assert.False(t, called)
			}
		})
	}
}

func TestJWTAuthenticationUnaryInterceptorWithSkippedOption(t *testing.T) {
	var (
		logger     = zaptest.NewLogger(t)
		now        = time.Now()
		nowUnix    = float64(now.Unix())
		futureUnix = float64(now.Add(2 * jjwt.DefaultLeeway).Unix())
		pub        = []crypto.PublicKey{priv.Public()}
	)

	// Create a valid JWT token
	validClaims := map[string]any{
		"iss": "flipt.io",
		"aud": "flipt",
		"sub": "test",
		"iat": nowUnix,
		"exp": futureUnix,
	}
	validToken := oidc.TestSignJWT(t, priv, string(jwt.RS256), validClaims, []byte("test-key"))

	// Create an invalid JWT token (wrong issuer)
	invalidClaims := map[string]any{
		"iss": "wrong.io",
		"aud": "flipt",
		"sub": "test",
		"iat": nowUnix,
		"exp": futureUnix,
	}
	invalidToken := oidc.TestSignJWT(t, priv, string(jwt.RS256), invalidClaims, []byte("test-key"))

	tests := []struct {
		name          string
		token         string
		hasToken      bool
		skipServer    bool
		useSkipOption bool
		expectHandled bool
		expectErr     error
	}{
		{
			name:          "server skips authentication via interface",
			hasToken:      false,
			skipServer:    true,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "server skips authentication via option",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: true,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "valid JWT without skip",
			token:         validToken,
			hasToken:      true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "invalid JWT without skip",
			token:         invalidToken,
			hasToken:      true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
		{
			name:          "no JWT without skip",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ks, err := jwt.NewStaticKeySet(pub)
			require.NoError(t, err)

			validator, err := jwt.NewValidator(ks)
			require.NoError(t, err)

			jwtValidator := authjwt.NewValidator(validator, jwt.Expected{
				Issuer:    "flipt.io",
				Audiences: []string{"flipt"},
			})

			called := false
			handler := func(ctx context.Context, req any) (any, error) {
				called = true
				return "success", nil
			}

			mockSrv := &mockServer{skipsAuthn: tt.skipServer}
			info := &grpc.UnaryServerInfo{Server: mockSrv}

			ctx := t.Context()
			if tt.hasToken {
				md := metadata.MD{
					"Authorization": []string{"JWT " + tt.token},
				}
				ctx = metadata.NewIncomingContext(ctx, md)
			}

			var opts []containers.Option[InterceptorOptions]
			if tt.useSkipOption {
				opts = append(opts, WithServerSkipsAuthentication(mockSrv))
			}

			interceptor := JWTAuthenticationUnaryInterceptor(logger, jwtValidator, nil, opts...)
			result, err := interceptor(ctx, nil, info, handler)

			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectHandled, called)
			if tt.expectHandled {
				assert.Equal(t, "success", result)
			}
		})
	}
}

func TestJWTAuthenticationStreamInterceptorWithSkippedOption(t *testing.T) {
	var (
		logger     = zaptest.NewLogger(t)
		now        = time.Now()
		nowUnix    = float64(now.Unix())
		futureUnix = float64(now.Add(2 * jjwt.DefaultLeeway).Unix())
		pub        = []crypto.PublicKey{priv.Public()}
	)

	// Create a valid JWT token
	validClaims := map[string]any{
		"iss": "flipt.io",
		"aud": "flipt",
		"sub": "test",
		"iat": nowUnix,
		"exp": futureUnix,
	}
	validToken := oidc.TestSignJWT(t, priv, string(jwt.RS256), validClaims, []byte("test-key"))

	// Create an invalid JWT token (wrong issuer)
	invalidClaims := map[string]any{
		"iss": "wrong.io",
		"aud": "flipt",
		"sub": "test",
		"iat": nowUnix,
		"exp": futureUnix,
	}
	invalidToken := oidc.TestSignJWT(t, priv, string(jwt.RS256), invalidClaims, []byte("test-key"))

	tests := []struct {
		name          string
		token         string
		hasToken      bool
		skipServer    bool
		useSkipOption bool
		expectHandled bool
		expectErr     error
	}{
		{
			name:          "server skips authentication via interface",
			hasToken:      false,
			skipServer:    true,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "server skips authentication via option",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: true,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "valid JWT without skip",
			token:         validToken,
			hasToken:      true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "invalid JWT without skip",
			token:         invalidToken,
			hasToken:      true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
		{
			name:          "no JWT without skip",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ks, err := jwt.NewStaticKeySet(pub)
			require.NoError(t, err)

			validator, err := jwt.NewValidator(ks)
			require.NoError(t, err)

			jwtValidator := authjwt.NewValidator(validator, jwt.Expected{
				Issuer:    "flipt.io",
				Audiences: []string{"flipt"},
			})

			called := false
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				return nil
			}

			mockSrv := &mockServer{skipsAuthn: tt.skipServer}
			info := &grpc.StreamServerInfo{}

			ctx := t.Context()
			if tt.hasToken {
				md := metadata.MD{
					"Authorization": []string{"JWT " + tt.token},
				}
				ctx = metadata.NewIncomingContext(ctx, md)
			}
			stream := &mockStream{ctx: ctx}

			var opts []containers.Option[InterceptorOptions]
			if tt.useSkipOption {
				opts = append(opts, WithServerSkipsAuthentication(mockSrv))
			}

			interceptor := JWTAuthenticationStreamInterceptor(logger, jwtValidator, nil, opts...)
			err = interceptor(mockSrv, stream, info, handler)

			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectHandled, called)
		})
	}
}

func TestClientTokenAuthenticationUnaryInterceptor(t *testing.T) {
	authenticator := memory.NewStore(zaptest.NewLogger(t))

	clientToken, storedAuth, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{Method: authrpc.Method_METHOD_TOKEN},
	)

	require.NoError(t, err)

	// expired auth
	expiredToken, _, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{
			Method:    authrpc.Method_METHOD_TOKEN,
			ExpiresAt: timestamppb.New(time.Now().UTC().Add(-time.Hour)),
		},
	)

	require.NoError(t, err)

	for _, tt := range []struct {
		name         string
		metadata     metadata.MD
		server       any
		expectedErr  error
		expectedAuth *authrpc.Authentication
	}{
		{
			name: "successful authentication (authorization header)",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + clientToken},
			},
			expectedAuth: storedAuth,
		},
		{
			name: "successful authentication (cookie header)",
			metadata: metadata.MD{
				"grpcgateway-cookie": []string{"flipt_client_token=" + clientToken},
			},
			expectedAuth: storedAuth,
		},
		{
			name:     "successful authentication (skipped)",
			metadata: metadata.MD{},
			server: &mockServer{
				skipsAuthn: true,
			},
		},
		{
			name: "token has expired",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + expiredToken},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "client token not found in store",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer unknowntoken"},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "client token missing Bearer prefix",
			metadata: metadata.MD{
				"Authorization": []string{clientToken},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "authorization header empty",
			metadata: metadata.MD{
				"Authorization": []string{},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "cookie header with no flipt_client_token",
			metadata: metadata.MD{
				"grpcgateway-cookie": []string{"blah"},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name:        "authorization header not set",
			metadata:    metadata.MD{},
			expectedErr: errUnauthenticated,
		},
		{
			name:        "no metadata on context",
			metadata:    nil,
			expectedErr: errUnauthenticated,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				logger = zaptest.NewLogger(t)

				ctx          = t.Context()
				retrievedCtx = ctx
				handler      = func(ctx context.Context, req any) (any, error) {
					// update retrievedCtx to the one delegated to the handler
					retrievedCtx = ctx
					return nil, nil
				}
				srv = &grpc.UnaryServerInfo{Server: &mockServer{}}
			)

			if tt.metadata != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.metadata)
			}

			if tt.server != nil {
				srv.Server = tt.server
			}

			_, err := ClientTokenAuthenticationUnaryInterceptor(logger, authenticator)(
				ctx,
				nil,
				srv,
				handler,
			)
			assert.Equal(t, tt.expectedErr, err)
			assert.Equal(t, tt.expectedAuth, GetAuthenticationFrom(retrievedCtx))
		})
	}
}

func TestClientTokenAuthenticationStreamInterceptor(t *testing.T) {
	authenticator := memory.NewStore(zaptest.NewLogger(t))

	clientToken, storedAuth, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{Method: authrpc.Method_METHOD_TOKEN},
	)
	require.NoError(t, err)

	// expired auth
	expiredToken, _, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{
			Method:    authrpc.Method_METHOD_TOKEN,
			ExpiresAt: timestamppb.New(time.Now().UTC().Add(-time.Hour)),
		},
	)
	require.NoError(t, err)

	for _, tt := range []struct {
		name         string
		metadata     metadata.MD
		server       any
		expectedErr  error
		expectedAuth *authrpc.Authentication
	}{
		{
			name: "successful authentication (authorization header)",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + clientToken},
			},
			expectedAuth: storedAuth,
		},
		{
			name: "successful authentication (cookie header)",
			metadata: metadata.MD{
				"grpcgateway-cookie": []string{"flipt_client_token=" + clientToken},
			},
			expectedAuth: storedAuth,
		},
		{
			name:     "successful authentication (skipped)",
			metadata: metadata.MD{},
			server:   &mockServer{skipsAuthn: true},
		},
		{
			name: "token has expired",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + expiredToken},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "client token not found in store",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer unknowntoken"},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "client token missing Bearer prefix",
			metadata: metadata.MD{
				"Authorization": []string{clientToken},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "authorization header empty",
			metadata: metadata.MD{
				"Authorization": []string{},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name: "cookie header with no flipt_client_token",
			metadata: metadata.MD{
				"grpcgateway-cookie": []string{"blah"},
			},
			expectedErr: errUnauthenticated,
		},
		{
			name:        "authorization header not set",
			metadata:    metadata.MD{},
			expectedErr: errUnauthenticated,
		},
		{
			name:        "no metadata on context",
			metadata:    nil,
			expectedErr: errUnauthenticated,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logger := zaptest.NewLogger(t)

			ctx := t.Context()
			if tt.metadata != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.metadata)
			}

			stream := &mockStream{ctx: ctx}
			var retrievedAuth *authrpc.Authentication
			called := false
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				retrievedAuth = GetAuthenticationFrom(stream.Context())
				return nil
			}
			info := &grpc.StreamServerInfo{}

			var server any = &mockServer{}
			if tt.server != nil {
				server = tt.server
			}

			err := ClientTokenStreamInterceptor(logger, authenticator)(server, stream, info, handler)
			assert.Equal(t, tt.expectedErr, err)
			if tt.expectedErr == nil || tt.server != nil {
				assert.True(t, called)
			} else {
				assert.False(t, called)
			}
			assert.Equal(t, tt.expectedAuth, retrievedAuth)
		})
	}
}

func TestClientTokenAuthenticationUnaryInterceptorWithSkippedOption(t *testing.T) {
	var (
		logger        = zaptest.NewLogger(t)
		authenticator = memory.NewStore(logger)
	)

	clientToken, _, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{Method: authrpc.Method_METHOD_TOKEN},
	)
	require.NoError(t, err)

	tests := []struct {
		name          string
		hasToken      bool
		validToken    bool
		skipServer    bool
		useSkipOption bool
		expectHandled bool
		expectErr     error
	}{
		{
			name:          "server skips authentication via interface",
			hasToken:      false,
			skipServer:    true,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "server skips authentication via option",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: true,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "valid token without skip",
			hasToken:      true,
			validToken:    true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "invalid token without skip",
			hasToken:      true,
			validToken:    false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
		{
			name:          "no token without skip",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(ctx context.Context, req any) (any, error) {
				called = true
				return "success", nil
			}

			mockSrv := &mockServer{skipsAuthn: tt.skipServer}
			info := &grpc.UnaryServerInfo{Server: mockSrv}

			ctx := t.Context()
			if tt.hasToken {
				token := clientToken
				if !tt.validToken {
					token = "invalid-token"
				}
				md := metadata.MD{
					"Authorization": []string{"Bearer " + token},
				}
				ctx = metadata.NewIncomingContext(ctx, md)
			}

			var opts []containers.Option[InterceptorOptions]
			if tt.useSkipOption {
				opts = append(opts, WithServerSkipsAuthentication(mockSrv))
			}

			interceptor := ClientTokenAuthenticationUnaryInterceptor(logger, authenticator, opts...)
			result, err := interceptor(ctx, nil, info, handler)

			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectHandled, called)
			if tt.expectHandled {
				assert.Equal(t, "success", result)
			}
		})
	}
}

func TestClientTokenStreamInterceptorWithSkippedOption(t *testing.T) {
	var (
		logger        = zaptest.NewLogger(t)
		authenticator = memory.NewStore(logger)
	)

	clientToken, _, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{Method: authrpc.Method_METHOD_TOKEN},
	)
	require.NoError(t, err)

	tests := []struct {
		name          string
		hasToken      bool
		validToken    bool
		skipServer    bool
		useSkipOption bool
		expectHandled bool
		expectErr     error
	}{
		{
			name:          "server skips authentication via interface",
			hasToken:      false,
			skipServer:    true,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "server skips authentication via option",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: true,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "valid token without skip",
			hasToken:      true,
			validToken:    true,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: true,
			expectErr:     nil,
		},
		{
			name:          "invalid token without skip",
			hasToken:      true,
			validToken:    false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
		{
			name:          "no token without skip",
			hasToken:      false,
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
			expectErr:     errUnauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				return nil
			}

			mockSrv := &mockServer{skipsAuthn: tt.skipServer}
			info := &grpc.StreamServerInfo{}

			ctx := t.Context()
			if tt.hasToken {
				token := clientToken
				if !tt.validToken {
					token = "invalid-token"
				}
				md := metadata.MD{
					"Authorization": []string{"Bearer " + token},
				}
				ctx = metadata.NewIncomingContext(ctx, md)
			}
			stream := &mockStream{ctx: ctx}

			var opts []containers.Option[InterceptorOptions]
			if tt.useSkipOption {
				opts = append(opts, WithServerSkipsAuthentication(mockSrv))
			}

			interceptor := ClientTokenStreamInterceptor(logger, authenticator, opts...)
			err := interceptor(mockSrv, stream, info, handler)

			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectHandled, called)
		})
	}
}

func TestEmailMatchingUnaryInterceptorWithNoAuth(t *testing.T) {
	var (
		logger = zaptest.NewLogger(t)

		ctx     = t.Context()
		handler = func(ctx context.Context, req any) (any, error) {
			return nil, nil
		}
	)

	_, err := EmailMatchingUnaryInterceptor(logger, []*regexp.Regexp{regexp.MustCompile("^.*@flipt.io$")})(
		ctx,
		nil,
		&grpc.UnaryServerInfo{Server: &mockServer{}},
		handler,
	)

	require.Equal(t, errUnauthenticated, err)
}

func TestEmailMatchingUnaryInterceptor(t *testing.T) {
	var (
		logger = zaptest.NewLogger(t)

		authenticator = memory.NewStore(logger)
	)

	clientToken, storedAuth, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{
			Method: authrpc.Method_METHOD_OIDC,
			Metadata: map[string]string{
				"io.flipt.auth.oidc.email": "foo@flipt.io",
			},
		},
	)
	require.NoError(t, err)

	nonEmailClientToken, nonEmailStoredAuth, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{
			Method:   authrpc.Method_METHOD_OIDC,
			Metadata: map[string]string{},
		},
	)
	require.NoError(t, err)

	staticClientToken, staticStoreAuth, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{
			Method:   authrpc.Method_METHOD_TOKEN,
			Metadata: map[string]string{},
		},
	)
	require.NoError(t, err)

	for _, tt := range []struct {
		name         string
		metadata     metadata.MD
		auth         *authrpc.Authentication
		emailMatches []string
		expectedErr  error
	}{
		{
			name: "successful email match (regular string)",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + clientToken},
			},
			emailMatches: []string{
				"foo@flipt.io",
			},
			auth: storedAuth,
		},
		{
			name: "successful email match (regex)",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + clientToken},
			},
			emailMatches: []string{
				"^.*@flipt.io$",
			},
			auth: storedAuth,
		},
		{
			name: "successful token was not generated via OIDC method",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + staticClientToken},
			},
			emailMatches: []string{
				"foo@flipt.io",
			},
			auth: staticStoreAuth,
		},
		{
			name: "email does not match (regular string)",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + clientToken},
			},
			emailMatches: []string{
				"bar@flipt.io",
			},
			auth:        storedAuth,
			expectedErr: errUnauthenticated,
		},
		{
			name: "email does not match (regex)",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + clientToken},
			},
			emailMatches: []string{
				"^.*@gmail.com$",
			},
			auth:        storedAuth,
			expectedErr: errUnauthenticated,
		},
		{
			name: "email not provided by oidc provider",
			metadata: metadata.MD{
				"Authorization": []string{"Bearer " + nonEmailClientToken},
			},
			emailMatches: []string{
				"foo@flipt.io",
			},
			auth:        nonEmailStoredAuth,
			expectedErr: errUnauthenticated,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				ctx     = ContextWithAuthentication(t.Context(), tt.auth)
				handler = func(ctx context.Context, req any) (any, error) {
					return nil, nil
				}
				srv = &grpc.UnaryServerInfo{Server: &mockServer{}}
			)

			if tt.metadata != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.metadata)
			}

			rgxs := make([]*regexp.Regexp, 0, len(tt.emailMatches))

			for _, em := range tt.emailMatches {
				rgx, err := regexp.Compile(em)
				require.NoError(t, err)

				rgxs = append(rgxs, rgx)
			}

			_, err := EmailMatchingUnaryInterceptor(logger, rgxs)(
				ctx,
				nil,
				srv,
				handler,
			)
			assert.Equal(t, tt.expectedErr, err)
		})
	}
}

func TestEmailMatchingUnaryInterceptorWithSkippedServers(t *testing.T) {
	var (
		logger = zaptest.NewLogger(t)
		called = false

		authenticator = memory.NewStore(logger)
	)

	clientToken, storedAuth, err := authenticator.CreateAuthentication(
		context.TODO(),
		&authn.CreateAuthenticationRequest{
			Method: authrpc.Method_METHOD_OIDC,
			Metadata: map[string]string{
				"io.flipt.auth.oidc.email": "foo@example.com", // email that won't match
			},
		},
	)
	require.NoError(t, err)

	tests := []struct {
		name          string
		skipServer    bool
		useSkipOption bool
		expectHandled bool
	}{
		{
			name:          "server skips authentication via interface",
			skipServer:    true,
			useSkipOption: false,
			expectHandled: true,
		},
		{
			name:          "server skips authentication via option",
			skipServer:    false,
			useSkipOption: true,
			expectHandled: true,
		},
		{
			name:          "server does not skip authentication",
			skipServer:    false,
			useSkipOption: false,
			expectHandled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called = false

			var (
				mockSrv = &mockServer{skipsAuthn: tt.skipServer}
				ctx     = ContextWithAuthentication(t.Context(), storedAuth)
				handler = func(ctx context.Context, req any) (any, error) {
					called = true
					return "success", nil
				}
				srv = &grpc.UnaryServerInfo{Server: mockSrv}
			)

			ctx = metadata.NewIncomingContext(ctx, metadata.MD{
				"Authorization": []string{"Bearer " + clientToken},
			})

			// Create interceptor with option to skip specific servers
			var opts []containers.Option[InterceptorOptions]
			if tt.useSkipOption {
				opts = append(opts, WithServerSkipsAuthentication(mockSrv))
			}

			interceptor := EmailMatchingUnaryInterceptor(logger, []*regexp.Regexp{
				regexp.MustCompile("^.*@flipt.io$"), // email pattern that doesn't match
			}, opts...)

			result, err := interceptor(ctx, nil, srv, handler)

			if tt.expectHandled {
				// When skipped, handler should be called despite email not matching
				require.NoError(t, err)
				require.True(t, called)
				require.Equal(t, "success", result)
			} else {
				// When not skipped, should fail authentication due to email mismatch
				require.Equal(t, errUnauthenticated, err)
				require.False(t, called)
			}
		})
	}
}

func TestJwtClaimsToMetadata(t *testing.T) {
	tests := []struct {
		name     string
		claims   map[string]any
		expected map[string]string
	}{
		{
			name:   "empty claims",
			claims: map[string]any{},
			expected: map[string]string{
				method.StorageMetadataClaims: `{}`,
			},
		},
		{
			name: "issuer claim",
			claims: map[string]any{
				"iss": "flipt.io",
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.issuer":   "flipt.io",
				method.StorageMetadataClaims: `{"iss":"flipt.io"}`,
			},
		},
		{
			name: "flipt auth prefixed claims",
			claims: map[string]any{
				"io.flipt.auth.role":   "admin",
				"io.flipt.auth.tenant": "acme",
			},
			expected: map[string]string{
				"io.flipt.auth.role":         "admin",
				"io.flipt.auth.tenant":       "acme",
				method.StorageMetadataClaims: `{"io.flipt.auth.role":"admin","io.flipt.auth.tenant":"acme"}`,
			},
		},
		{
			name: "user claims",
			claims: map[string]any{
				"user": map[string]any{
					"email": "user@example.com",
					"sub":   "12345",
					"image": "https://example.com/avatar.jpg",
					"name":  "John Doe",
					"role":  "user",
				},
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.email":    "user@example.com",
				"io.flipt.auth.jwt.sub":      "12345",
				"io.flipt.auth.jwt.picture":  "https://example.com/avatar.jpg",
				"io.flipt.auth.jwt.name":     "John Doe",
				"io.flipt.auth.jwt.role":     "user",
				method.StorageMetadataClaims: `{"user":{"email":"user@example.com","image":"https://example.com/avatar.jpg","name":"John Doe","role":"user","sub":"12345"}}`,
			},
		},
		{
			name: "combined claims",
			claims: map[string]any{
				"iss":                 "flipt.io",
				"io.flipt.auth.scope": "read",
				"user": map[string]any{
					"email": "admin@flipt.io",
					"name":  "Admin User",
				},
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.issuer":   "flipt.io",
				"io.flipt.auth.scope":        "read",
				"io.flipt.auth.jwt.email":    "admin@flipt.io",
				"io.flipt.auth.jwt.name":     "Admin User",
				method.StorageMetadataClaims: `{"io.flipt.auth.scope":"read","iss":"flipt.io","user":{"email":"admin@flipt.io","name":"Admin User"}}`,
			},
		},
		{
			name: "non-string issuer ignored",
			claims: map[string]any{
				"iss": 12345,
			},
			expected: map[string]string{
				method.StorageMetadataClaims: `{"iss":12345}`,
			},
		},
		{
			name: "user claim not a map",
			claims: map[string]any{
				"user": "not-a-map",
			},
			expected: map[string]string{
				method.StorageMetadataClaims: `{"user":"not-a-map"}`,
			},
		},
		{
			name: "mixed user claim types",
			claims: map[string]any{
				"user": map[string]any{
					"email":   "test@example.com",
					"sub":     123,
					"name":    "Test User",
					"unknown": "ignored",
					"picture": nil,
				},
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.email":    "test@example.com",
				"io.flipt.auth.jwt.sub":      "123",
				"io.flipt.auth.jwt.name":     "Test User",
				method.StorageMetadataClaims: `{"user":{"email":"test@example.com","name":"Test User","picture":null,"sub":123,"unknown":"ignored"}}`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := jwtClaimsToMetadata(tt.claims, nil)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestJwtClaimsToMetadataRawClaims(t *testing.T) {
	claims := map[string]any{
		"iss":       "https://idp.example.com",
		"sub":       "user-123",
		"client_id": "app-client-456",
		"scope":     "read:flags",
		"token_use": "access",
	}

	result, err := jwtClaimsToMetadata(claims, nil)
	require.NoError(t, err)

	// the issuer is promoted to a named key as normal
	assert.Equal(t, "https://idp.example.com", result["io.flipt.auth.jwt.issuer"])

	// all claims are also available as raw JSON so that authorization policies can
	// access fields which are not promoted by the standard mappings
	rawJSON, ok := result[method.StorageMetadataClaims]
	require.True(t, ok, "expected %q key in metadata", method.StorageMetadataClaims)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(rawJSON), &parsed))
	assert.Equal(t, claims, parsed)
}

func TestJwtClaimsToMetadataRawClaimsNotSpoofable(t *testing.T) {
	// a token carrying the reserved key must not be able to dictate the metadata
	// which authorization policies are evaluated against
	claims := map[string]any{
		"iss":                        "https://idp.example.com",
		method.StorageMetadataClaims: "{\"role\":\"admin\"}",
	}

	result, err := jwtClaimsToMetadata(claims, nil)
	require.NoError(t, err)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(result[method.StorageMetadataClaims]), &parsed))
	assert.Equal(t, claims, parsed)
}

func TestJwtClaimsToMetadataMarshalError(t *testing.T) {
	// a channel cannot be encoded as JSON, which exercises the marshal failure path
	_, err := jwtClaimsToMetadata(map[string]any{"unmarshalable": make(chan int)}, nil)
	require.Error(t, err)
}

// unmarshalableClaimsValidator validates successfully but returns claims which
// cannot be encoded as JSON, so that the metadata mapping failure can be tested.
type unmarshalableClaimsValidator struct{}

func (unmarshalableClaimsValidator) Validate(context.Context, string) (map[string]any, error) {
	return map[string]any{"unmarshalable": make(chan int)}, nil
}

func TestAuthenticateJWTFailsClosedOnMetadataError(t *testing.T) {
	ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{
		"Authorization": []string{"JWT token-is-not-inspected-by-the-stub-validator"},
	})

	// the token itself is valid, but the resulting claims cannot be mapped to
	// metadata, so authentication must fail rather than proceed without it
	_, err := authenticateJWT(ctx, zaptest.NewLogger(t), nil, unmarshalableClaimsValidator{})
	assert.Equal(t, errUnauthenticated, err)
}

func TestJwtClaimsToMetadataWithClaimsMapping(t *testing.T) {
	tests := []struct {
		name          string
		claimsJSON    string
		claimsMapping map[string]string
		expected      map[string]string
	}{
		{
			name:          "empty claims mapping uses defaults",
			claimsJSON:    `{"user": {"email": "test@example.com"}}`,
			claimsMapping: map[string]string{},
			expected: map[string]string{
				"io.flipt.auth.jwt.email":    "test@example.com",
				method.StorageMetadataClaims: `{"user":{"email":"test@example.com"}}`,
			},
		},
		{
			name: "simple JSON pointer mapping",
			claimsJSON: `{
                                "user": {
                                        "email": "user@example.com",
                                        "name": "John Doe"
                                }
                        }`,
			claimsMapping: map[string]string{
				"email": "/user/email",
				"name":  "/user/name",
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.email":    "user@example.com",
				"io.flipt.auth.jwt.name":     "John Doe",
				method.StorageMetadataClaims: `{"user":{"email":"user@example.com","name":"John Doe"}}`,
			},
		},
		{
			name: "nested JSON pointer mapping",
			claimsJSON: `{
                                "profile": {
                                        "personal": {
                                                "email": "deep@example.com"
                                        }
                                },
                                "sub": "123456"
                        }`,
			claimsMapping: map[string]string{
				"email": "/profile/personal/email",
				"sub":   "/sub",
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.email":    "deep@example.com",
				"io.flipt.auth.jwt.sub":      "123456",
				method.StorageMetadataClaims: `{"profile":{"personal":{"email":"deep@example.com"}},"sub":"123456"}`,
			},
		},
		{
			name: "invalid JSON pointer ignored",
			claimsJSON: `{
                                "user": {
                                        "email": "valid@example.com"
                                }
                        }`,
			claimsMapping: map[string]string{
				"email": "/user/email",
				"name":  "/user/nonexistent",
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.email":    "valid@example.com",
				method.StorageMetadataClaims: `{"user":{"email":"valid@example.com"}}`,
			},
		},
		{
			name: "preserve flipt auth prefixed claims",
			claimsJSON: `{
                                "io.flipt.auth.role": "admin",
                                "user": {
                                        "email": "admin@example.com"
                                }
                        }`,
			claimsMapping: map[string]string{
				"email": "/user/email",
			},
			expected: map[string]string{
				"io.flipt.auth.role":         "admin",
				"io.flipt.auth.jwt.email":    "admin@example.com",
				method.StorageMetadataClaims: `{"io.flipt.auth.role":"admin","user":{"email":"admin@example.com"}}`,
			},
		},
		{
			name: "preserve issuer claim",
			claimsJSON: `{
                                "iss": "flipt.io",
                                "user": {
                                        "email": "user@flipt.io"
                                }
                        }`,
			claimsMapping: map[string]string{
				"email": "/user/email",
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.issuer":   "flipt.io",
				"io.flipt.auth.jwt.email":    "user@flipt.io",
				method.StorageMetadataClaims: `{"iss":"flipt.io","user":{"email":"user@flipt.io"}}`,
			},
		},
		{
			name: "custom mapping merged with defaults",
			claimsJSON: `{
                                "user": {
                                        "email": "user@example.com",
                                        "name": "John Doe"
                                },
                                "name": "Custom Name"
                        }`,
			claimsMapping: map[string]string{
				"name": "/name", // Override default path for name
			},
			expected: map[string]string{
				"io.flipt.auth.jwt.email":    "user@example.com", // From default path
				"io.flipt.auth.jwt.name":     "Custom Name",      // From custom path
				method.StorageMetadataClaims: `{"name":"Custom Name","user":{"email":"user@example.com","name":"John Doe"}}`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var claims map[string]any
			err := json.Unmarshal([]byte(tt.claimsJSON), &claims)
			require.NoError(t, err)

			result, err := jwtClaimsToMetadata(claims, tt.claimsMapping)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestEmailMatchingStreamInterceptor(t *testing.T) {
	var (
		logger = zaptest.NewLogger(t)
		rgxs   = []*regexp.Regexp{regexp.MustCompile("^.*@flipt.io$")}

		oidcAuth = func(email string) *authrpc.Authentication {
			md := map[string]string{}
			if email != "" {
				md["io.flipt.auth.oidc.email"] = email
			}
			return &authrpc.Authentication{Method: authrpc.Method_METHOD_OIDC, Metadata: md}
		}
	)

	for _, tt := range []struct {
		name          string
		auth          *authrpc.Authentication
		server        any
		expectErr     error
		expectHandled bool
	}{
		{name: "email matches", auth: oidcAuth("foo@flipt.io"), server: &mockServer{}, expectHandled: true},
		{name: "email does not match", auth: oidcAuth("foo@example.com"), server: &mockServer{}, expectErr: errUnauthenticated},
		{name: "email not provided", auth: oidcAuth(""), server: &mockServer{}, expectErr: errUnauthenticated},
		{name: "no authentication", server: &mockServer{}, expectErr: errUnauthenticated},
		{
			name:          "non oidc authentication",
			auth:          &authrpc.Authentication{Method: authrpc.Method_METHOD_TOKEN},
			server:        &mockServer{},
			expectHandled: true,
		},
		{name: "server skips authentication via interface", auth: oidcAuth("foo@example.com"), server: &mockServer{skipsAuthn: true}, expectHandled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.auth != nil {
				ctx = ContextWithAuthentication(ctx, tt.auth)
			}

			var called bool
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				return nil
			}

			err := EmailMatchingStreamInterceptor(logger, rgxs)(tt.server, &mockStream{ctx: ctx}, &grpc.StreamServerInfo{}, handler)

			assert.Equal(t, tt.expectErr, err)
			assert.Equal(t, tt.expectHandled, called)
		})
	}

	t.Run("server skips authentication via option", func(t *testing.T) {
		srv := &mockServer{}
		ctx := ContextWithAuthentication(t.Context(), oidcAuth("foo@example.com"))

		var called bool
		handler := func(srv any, stream grpc.ServerStream) error {
			called = true
			return nil
		}

		err := EmailMatchingStreamInterceptor(logger, rgxs, WithServerSkipsAuthentication(srv))(srv, &mockStream{ctx: ctx}, &grpc.StreamServerInfo{}, handler)
		require.NoError(t, err)
		assert.True(t, called)
	})
}
