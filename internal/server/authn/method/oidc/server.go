package oidc

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	capoidc "github.com/hashicorp/cap/oidc"
	"go.flipt.io/flipt/errors"
	"go.flipt.io/flipt/internal/config"
	"go.flipt.io/flipt/internal/server/authn/method"
	storageauth "go.flipt.io/flipt/internal/storage/authn"
	"go.flipt.io/flipt/rpc/flipt/auth"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	storageMetadataOIDCProvider          = "io.flipt.auth.oidc.provider"
	storageMetadataOIDCEmail             = method.StorageMetadataOIDCEmail
	storageMetadataOIDCEmailVerified     = method.StorageMetadataOIDCEmailVerified
	storageMetadataOIDCName              = "io.flipt.auth.oidc.name"
	storageMetadataOIDCProfile           = "io.flipt.auth.oidc.profile"
	storageMetadataOIDCPicture           = "io.flipt.auth.oidc.picture"
	storageMetadataOIDCSub               = "io.flipt.auth.oidc.sub"
	storageMetadataOIDCPreferredUsername = "io.flipt.auth.oidc.preferred_username"
)

// errProviderNotFound is returned when a provider is requested which
// was not configured
var errProviderNotFound = errors.ErrNotFound("provider not found")

type (
	optionFunc func(*options)
	options    struct {
		emailMatches           []*regexp.Regexp
		emailMatchesConfigured bool
	}
)

func (f optionFunc) apply(o *options) { f(o) }

// Option configures the OIDC Server.
type Option interface {
	apply(*options)
}

// WithEmailMatches restricts the users allowed to authenticate to those whose email
// address matches at least one of the provided patterns.
func WithEmailMatches(rgxs []*regexp.Regexp) Option {
	return optionFunc(func(o *options) {
		o.emailMatches = rgxs
		o.emailMatchesConfigured = true
	})
}

// PKCEVerifierFor returns the PKCE code verifier for the login bound to the
// supplied secret (see method.VerifierCookieKey).
func PKCEVerifierFor(secret string) (*capoidc.S256Verifier, error) {
	return capoidc.NewCodeVerifier(capoidc.WithVerifier(deriveFlowValue("pkce", secret)))
}

// NonceFor returns the nonce for the login bound to the supplied secret
// (see method.VerifierCookieKey).
func NonceFor(secret string) string {
	return deriveFlowValue("nonce", secret)
}

// deriveFlowValue derives a separate value for each use of a login secret, so
// the nonce, which is visible in the id_token, never reveals the PKCE verifier.
func deriveFlowValue(label, secret string) string {
	sum := sha256.Sum256([]byte(label + ":" + secret))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Server is the core OIDC server implementation for Flipt.
// It supports two primary operations:
// - AuthorizeURL
// - Callback
// These are two legs of the OIDC/OAuth flow.
// Step 1 is Flipt establishes a URL directed at the delegated authentication service (e.g. Google).
// The URL is configured using the client ID configured for the provided, a state parameter used to
// prevent CSRF attacks and a callback URL directing back to the Callback operation.
// Step 2 the user-agent navigates to the authorizer and establishes authenticity with them.
// Once established they're redirected to the Callback operation with an authenticity code.
// Step 3 the Callback operation uses this "code" and exchanges with the authorization service
// for an ID Token. The validity of the response is checked (signature verified) and then the identity
// details contained in this response are used to create a temporary Flipt client token.
// This client token can be used to access the rest of the Flipt API.
// Given the user-agent is requestin using HTTP the token is instead established as an HTTP cookie.
type Server struct {
	logger *zap.Logger
	store  storageauth.Store
	config config.AuthenticationConfig

	emailMatches []*regexp.Regexp

	auth.UnimplementedAuthenticationMethodOIDCServiceServer
}

func NewServer(
	logger *zap.Logger,
	store storageauth.Store,
	config config.AuthenticationConfig,
	opts ...Option,
) *Server {
	for name, provider := range config.Methods.OIDC.Method.Providers {
		if provider.Nonce != "" {
			logger.Warn("oidc provider nonce is deprecated and ignored: a random nonce is used for every login", zap.String("provider", name))
		}
	}

	o := options{}
	for _, opt := range opts {
		opt.apply(&o)
	}

	emailMatches := o.emailMatches
	if !o.emailMatchesConfigured {
		for _, em := range config.Methods.OIDC.Method.EmailMatches {
			rgx, err := regexp.Compile(em)
			if err != nil {
				logger.Warn("invalid oidc email_matches pattern", zap.String("pattern", em), zap.Error(err))
				continue
			}

			emailMatches = append(emailMatches, rgx)
		}
	}

	return &Server{
		logger:       logger,
		store:        store,
		config:       config,
		emailMatches: emailMatches,
	}
}

// RegisterGRPC registers the server as an Server on the provided grpc server.
func (s *Server) RegisterGRPC(server *grpc.Server) {
	auth.RegisterAuthenticationMethodOIDCServiceServer(server, s)
}

func (s *Server) SkipsAuthentication(ctx context.Context) bool {
	return true
}

// AuthorizeURL constructs and returns a URL directed at the requested OIDC provider
// based on our internal oauth2 client configuration.
// The operation is configured to return a URL which ultimately redirects to the
// callback operation below.
func (s *Server) AuthorizeURL(ctx context.Context, req *auth.AuthorizeURLRequest) (*auth.AuthorizeURLResponse, error) {
	verifier, err := method.FlowVerifier(ctx)
	if err != nil {
		return nil, fmt.Errorf("authorize: %w", err)
	}

	provider, oidcRequest, err := s.providerFor(req.Provider, req.State, verifier)
	if err != nil {
		return nil, fmt.Errorf("authorize: %w", err)
	}

	defer provider.Done()

	// Create an auth URL
	authURL, err := provider.AuthURL(context.Background(), oidcRequest)
	if err != nil {
		return nil, err
	}

	return &auth.AuthorizeURLResponse{AuthorizeUrl: authURL}, nil
}

// Callback attempts to authenticate a callback request from a delegated authorization service.
// The requests metadata is interrogated for the "flipt_client_state" metadata key.
// This entry must exist and the value match the request state.
// The "flipt_client_verifier" metadata key must also exist; the PKCE verifier and nonce
// for the login are derived from it.
// The provided code is exchanged with the associated authorization service provider for an "id_token".
// We verify the retrieved "id_token" is valid and for our client.
// Once verified we extract the users associated email address.
// Given all this completes successfully then we established an associated clientToken in
// the backing authentication store with the identity information retrieved as metadata.
func (s *Server) Callback(ctx context.Context, req *auth.CallbackRequest) (_ *auth.CallbackResponse, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("handling OIDC callback: %w", err)
		}
	}()

	if err := method.CallbackValidateState(ctx, req.State); err != nil {
		return nil, err
	}

	verifier, err := method.FlowVerifier(ctx)
	if err != nil {
		return nil, err
	}

	provider, oidcRequest, err := s.providerFor(req.Provider, req.State, verifier)
	if err != nil {
		return nil, err
	}

	defer provider.Done()

	responseToken, err := provider.Exchange(ctx, oidcRequest, req.State, req.Code)
	if err != nil {
		return nil, err
	}

	metadata := map[string]string{
		storageMetadataOIDCProvider: req.Provider,
	}

	rawClaims := make(map[string]any)
	if err := responseToken.IDToken().Claims(&rawClaims); err != nil {
		return nil, err
	}

	// marshal raw claims to JSON
	rawClaimsJSON, err := json.Marshal(rawClaims)
	if err != nil {
		return nil, err
	}

	if rawClaimsJSON != nil {
		metadata[method.StorageMetadataClaims] = string(rawClaimsJSON)
	}

	// Extract custom claims
	var claims claims
	if err := responseToken.IDToken().Claims(&claims); err != nil {
		return nil, err
	}
	claims.addToMetadata(metadata)

	if !s.emailAllowed(metadata) {
		s.logger.Warn("callback: email is missing, unverified or not allowed", zap.String("provider", req.Provider))
		return nil, status.Error(codes.Unauthenticated, "callback: email is not allowed")
	}

	clientToken, a, err := s.store.CreateAuthentication(ctx, &storageauth.CreateAuthenticationRequest{
		Method:    auth.Method_METHOD_OIDC,
		ExpiresAt: timestamppb.New(time.Now().UTC().Add(s.config.Session.TokenLifetime)),
		Metadata:  metadata,
	})
	if err != nil {
		return nil, err
	}

	return &auth.CallbackResponse{
		ClientToken:    clientToken,
		Authentication: a,
	}, nil
}

func callbackURL(host, provider string) string {
	// strip trailing slash from host
	host = strings.TrimSuffix(host, "/")
	return host + "/auth/v1/method/oidc/" + provider + "/callback"
}

func (s *Server) configFor(provider string) (config.AuthenticationMethodOIDCProvider, error) {
	providerCfg, ok := s.config.Methods.OIDC.Method.Providers[provider]
	if !ok {
		return config.AuthenticationMethodOIDCProvider{}, fmt.Errorf("requested provider %q: %w", provider, errProviderNotFound)
	}

	return providerCfg, nil
}

func (s *Server) providerFor(provider, state, verifier string) (*capoidc.Provider, *capoidc.Req, error) {
	var (
		config   *capoidc.Config
		callback string
	)

	providerCfg, err := s.configFor(provider)
	if err != nil {
		return nil, nil, err
	}

	callback = callbackURL(providerCfg.RedirectAddress, provider)

	config, err = capoidc.NewConfig(
		providerCfg.IssuerURL,
		providerCfg.ClientID,
		capoidc.ClientSecret(providerCfg.ClientSecret),
		[]capoidc.Alg{oidc.RS256},
		[]string{callback},
	)
	if err != nil {
		return nil, nil, err
	}

	p, err := capoidc.NewProvider(config)
	if err != nil {
		return nil, nil, err
	}

	var oidcOpts = []capoidc.Option{
		capoidc.WithState(state),
		capoidc.WithScopes(providerCfg.Scopes...),
		capoidc.WithNonce(NonceFor(verifier)),
	}

	if providerCfg.UsePKCE {
		pkceVerifier, err := PKCEVerifierFor(verifier)
		if err != nil {
			p.Done()
			return nil, nil, err
		}

		oidcOpts = append(oidcOpts, capoidc.WithPKCE(pkceVerifier))
	}

	req, err := capoidc.NewRequest(2*time.Minute, callback,
		oidcOpts...,
	)
	if err != nil {
		p.Done()
		return nil, nil, err
	}

	return p, req, nil
}

type claims struct {
	Email    *string `json:"email"`
	Verified *bool   `json:"email_verified"`
	Name     *string `json:"name"`
	Profile  *string `json:"profile"`
	Picture  *string `json:"picture"`
	Sub      *string `json:"sub"`
}

func (c claims) addToMetadata(m map[string]string) {
	set := func(key string, s *string) {
		if s != nil && *s != "" {
			m[key] = *s
		}
	}

	set(storageMetadataOIDCEmail, c.Email)
	set(storageMetadataOIDCName, c.Name)
	set(storageMetadataOIDCProfile, c.Profile)
	set(storageMetadataOIDCPicture, c.Picture)
	set(storageMetadataOIDCSub, c.Sub)
	// consolidate common fields
	set(method.StorageMetadataEmail, c.Email)
	set(method.StorageMetadataName, c.Name)
	set(method.StorageMetadataPicture, c.Picture)

	if c.Verified != nil {
		m[storageMetadataOIDCEmailVerified] = fmt.Sprintf("%v", *c.Verified)
	}
}

// emailAllowed reports whether the authentication metadata satisfies the configured email_matches
// patterns. When no patterns are configured every user is allowed.
func (s *Server) emailAllowed(md map[string]string) bool {
	if len(s.emailMatches) == 0 {
		return true
	}

	return method.OIDCEmailAllowed(md, s.emailMatches)
}
