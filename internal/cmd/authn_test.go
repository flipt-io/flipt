package cmd

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/fullstorydev/grpchan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.flipt.io/flipt/internal/config"
	"go.uber.org/zap/zaptest"
)

func oidcAuthConfigForTest(t *testing.T, emailMatches []string) *config.Config {
	t.Helper()

	cfg := config.Default()
	cfg.Database.URL = "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "flipt.db"))
	cfg.Authentication.Methods.OIDC.Enabled = true
	cfg.Authentication.Methods.OIDC.Method.EmailMatches = emailMatches

	return cfg
}

func TestAuthenticationGRPCOIDCEmailMatches(t *testing.T) {
	ctx := t.Context()
	logger := zaptest.NewLogger(t)

	// getDB caches its connection in package-level state. Reset it so other
	// tests in this package initialize their own database.
	t.Cleanup(func() {
		dbOnce = sync.Once{}
		db = nil
		dbErr = nil
	})

	t.Run("valid patterns compile and register email matching interceptor", func(t *testing.T) {
		cfg := oidcAuthConfigForTest(t, []string{`^.*@example\.org$`})
		cfg.Authentication.Required = true

		handlers := &grpchan.HandlerMap{}
		interceptors, shutdown, err := authenticationGRPC(ctx, logger, cfg, handlers, true, false)
		require.NoError(t, err)
		t.Cleanup(func() { _ = shutdown(ctx) })

		// client token authentication, email matching, and authentication required
		assert.Len(t, interceptors, 3)
	})

	t.Run("valid patterns register oidc server when authentication not required", func(t *testing.T) {
		cfg := oidcAuthConfigForTest(t, []string{`^.*@example\.org$`})

		handlers := &grpchan.HandlerMap{}
		interceptors, shutdown, err := authenticationGRPC(ctx, logger, cfg, handlers, true, false)
		require.NoError(t, err)
		t.Cleanup(func() { _ = shutdown(ctx) })

		assert.Empty(t, interceptors)
	})

	t.Run("no patterns does not register email matching interceptor", func(t *testing.T) {
		cfg := oidcAuthConfigForTest(t, nil)
		cfg.Authentication.Required = true

		handlers := &grpchan.HandlerMap{}
		interceptors, shutdown, err := authenticationGRPC(ctx, logger, cfg, handlers, true, false)
		require.NoError(t, err)
		t.Cleanup(func() { _ = shutdown(ctx) })

		// client token authentication and authentication required
		assert.Len(t, interceptors, 2)
	})

	t.Run("invalid pattern returns error", func(t *testing.T) {
		cfg := oidcAuthConfigForTest(t, []string{`[invalid`})

		handlers := &grpchan.HandlerMap{}
		interceptors, shutdown, err := authenticationGRPC(ctx, logger, cfg, handlers, true, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed compiling string for pattern: [invalid")
		assert.Nil(t, interceptors)
		assert.Nil(t, shutdown)
	})
}
