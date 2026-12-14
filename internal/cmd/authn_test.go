package cmd

import (
	"context"
	"testing"

	"github.com/fullstorydev/grpchan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	errs "go.flipt.io/flipt/errors"
	"go.flipt.io/flipt/internal/config"
	middlewaregrpc "go.flipt.io/flipt/internal/server/middleware/grpc"
	storageauth "go.flipt.io/flipt/internal/storage/authn"
	"go.flipt.io/flipt/internal/storage/authn/memory"
	authrpc "go.flipt.io/flipt/rpc/flipt/auth"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type testServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *testServerStream) Context() context.Context { return s.ctx }

// TestAuthenticationGRPC_OIDCEmailMatches verifies that the interceptor chains built by
// authenticationGRPCWithStore enforce authentication.methods.oidc.email_matches on both
// unary and streaming RPCs for client tokens resolved from the store.
func TestAuthenticationGRPC_OIDCEmailMatches(t *testing.T) {
	var (
		logger = zaptest.NewLogger(t)
		store  = memory.NewStore(logger)
		cfg    = &config.Config{
			Authentication: config.AuthenticationConfig{
				Required: true,
				Methods: config.AuthenticationMethodsConfig{
					OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
						Enabled: true,
						Method: config.AuthenticationMethodOIDCConfig{
							EmailMatches: []string{"^.*@flipt.io$"},
						},
					},
				},
			},
		}
	)

	createToken := func(t *testing.T, method authrpc.Method, md map[string]string) string {
		t.Helper()

		token, _, err := store.CreateAuthentication(t.Context(), &storageauth.CreateAuthenticationRequest{
			Method:   method,
			Metadata: md,
		})
		require.NoError(t, err)

		return token
	}

	unary, stream, _, err := authenticationGRPCWithStore(t.Context(), logger, cfg, &grpchan.HandlerMap{}, store)
	require.NoError(t, err)
	require.NotEmpty(t, unary)
	require.NotEmpty(t, stream)

	var (
		unaryChain  = middlewaregrpc.ChainUnaryServer(unary)
		streamChain = middlewaregrpc.ChainStreamServer(stream)
	)

	for _, tt := range []struct {
		name    string
		token   string
		allowed bool
	}{
		{
			name: "allowed email",
			token: createToken(t, authrpc.Method_METHOD_OIDC, map[string]string{
				"io.flipt.auth.oidc.email":          "foo@flipt.io",
				"io.flipt.auth.oidc.email_verified": "true",
			}),
			allowed: true,
		},
		{
			name: "allowed email without email_verified claim",
			token: createToken(t, authrpc.Method_METHOD_OIDC, map[string]string{
				"io.flipt.auth.oidc.email": "foo@flipt.io",
			}),
			allowed: true,
		},
		{
			name: "disallowed email",
			token: createToken(t, authrpc.Method_METHOD_OIDC, map[string]string{
				"io.flipt.auth.oidc.email": "foo@example.com",
			}),
		},
		{
			name: "unverified email",
			token: createToken(t, authrpc.Method_METHOD_OIDC, map[string]string{
				"io.flipt.auth.oidc.email":          "foo@flipt.io",
				"io.flipt.auth.oidc.email_verified": "false",
			}),
		},
		{
			name:  "missing email",
			token: createToken(t, authrpc.Method_METHOD_OIDC, map[string]string{}),
		},
		{
			name:    "non oidc token",
			token:   createToken(t, authrpc.Method_METHOD_TOKEN, map[string]string{}),
			allowed: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+tt.token))

			t.Run("unary", func(t *testing.T) {
				var called bool
				_, err := unaryChain(ctx, nil, &grpc.UnaryServerInfo{Server: struct{}{}, FullMethod: "/test/Unary"},
					func(context.Context, any) (any, error) {
						called = true
						return nil, nil
					})

				assertAllowed(t, tt.allowed, called, err)
			})

			t.Run("stream", func(t *testing.T) {
				var called bool
				err := streamChain(struct{}{}, &testServerStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: "/test/Stream", IsServerStream: true},
					func(any, grpc.ServerStream) error {
						called = true
						return nil
					})

				assertAllowed(t, tt.allowed, called, err)
			})
		})
	}
}

func assertAllowed(t *testing.T, allowed, called bool, err error) {
	t.Helper()

	assert.Equal(t, allowed, called, "handler called")
	if allowed {
		assert.NoError(t, err)
		return
	}

	assert.True(t, errs.AsMatch[errs.ErrUnauthenticated](err), "expected unauthenticated error, got %v", err)
}
