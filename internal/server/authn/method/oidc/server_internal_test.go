package oidc

import (
	"context"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.flipt.io/flipt/internal/config"
	"go.flipt.io/flipt/internal/server/authn/method"
	storageauthmemory "go.flipt.io/flipt/internal/storage/authn/memory"
	"go.uber.org/zap/zaptest"
)

func TestCallbackURL(t *testing.T) {
	tests := []struct {
		name string
		host string
		want string
	}{
		{
			name: "plain",
			host: "localhost",
			want: "localhost/auth/v1/method/oidc/foo/callback",
		},
		{
			name: "no trailing slash",
			host: "localhost:8080",
			want: "localhost:8080/auth/v1/method/oidc/foo/callback",
		},
		{
			name: "with trailing slash",
			host: "localhost:8080/",
			want: "localhost:8080/auth/v1/method/oidc/foo/callback",
		},
		{
			name: "with protocol",
			host: "http://localhost:8080",
			want: "http://localhost:8080/auth/v1/method/oidc/foo/callback",
		},
		{
			name: "with protocol and trailing slash",
			host: "http://localhost:8080/",
			want: "http://localhost:8080/auth/v1/method/oidc/foo/callback",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := callbackURL(tt.host, "foo")
			assert.Equal(t, tt.want, got)
		})
	}
}

func Test_Server_SkipsAuthentication(t *testing.T) {
	server := &Server{}
	assert.True(t, server.SkipsAuthentication(context.Background()))
}

func oidcAuthConfig(t *testing.T, emailMatches []string) config.AuthenticationConfig {
	t.Helper()

	return config.AuthenticationConfig{
		Methods: config.AuthenticationMethods{
			OIDC: config.AuthenticationMethod[config.AuthenticationMethodOIDCConfig]{
				Enabled: true,
				Method: config.AuthenticationMethodOIDCConfig{
					EmailMatches: emailMatches,
				},
			},
		},
	}
}

func TestNewServerEmailMatches(t *testing.T) {
	t.Run("no patterns configured allows everyone", func(t *testing.T) {
		server := NewServer(zaptest.NewLogger(t), storageauthmemory.NewStore(), oidcAuthConfig(t, nil))

		assert.Empty(t, server.emailMatches)
		assert.True(t, server.emailAllowed(nil))
		assert.True(t, server.emailAllowed(map[string]string{method.StorageMetadataOIDCEmail: "anyone@example.net"}))
	})

	t.Run("compiles patterns from config when no option is provided", func(t *testing.T) {
		server := NewServer(zaptest.NewLogger(t), storageauthmemory.NewStore(), oidcAuthConfig(t, []string{`^.*@example\.org$`}))

		require.Len(t, server.emailMatches, 1)
		assert.True(t, server.emailAllowed(map[string]string{
			method.StorageMetadataOIDCEmail:         "alice@example.org",
			method.StorageMetadataOIDCEmailVerified: "true",
		}))
		assert.False(t, server.emailAllowed(map[string]string{
			method.StorageMetadataOIDCEmail: "alice@example.com",
		}))
	})

	t.Run("skips invalid patterns from config", func(t *testing.T) {
		server := NewServer(zaptest.NewLogger(t), storageauthmemory.NewStore(), oidcAuthConfig(t, []string{
			`[invalid`,
			`^.*@example\.org$`,
		}))

		require.Len(t, server.emailMatches, 1)
		assert.True(t, server.emailAllowed(map[string]string{
			method.StorageMetadataOIDCEmail: "alice@example.org",
		}))
	})

	t.Run("ignores config patterns when WithEmailMatches is provided", func(t *testing.T) {
		server := NewServer(
			zaptest.NewLogger(t),
			storageauthmemory.NewStore(),
			oidcAuthConfig(t, []string{`^.*@example\.org$`}),
			WithEmailMatches([]*regexp.Regexp{regexp.MustCompile(`^.*@example\.com$`)}),
		)

		require.Len(t, server.emailMatches, 1)
		assert.True(t, server.emailAllowed(map[string]string{
			method.StorageMetadataOIDCEmail: "alice@example.com",
		}))
		assert.False(t, server.emailAllowed(map[string]string{
			method.StorageMetadataOIDCEmail: "alice@example.org",
		}))
	})

	t.Run("WithEmailMatches with empty patterns allows everyone", func(t *testing.T) {
		server := NewServer(
			zaptest.NewLogger(t),
			storageauthmemory.NewStore(),
			oidcAuthConfig(t, []string{`^.*@example\.org$`}),
			WithEmailMatches(nil),
		)

		assert.Empty(t, server.emailMatches)
		assert.True(t, server.emailAllowed(map[string]string{}))
	})
}
