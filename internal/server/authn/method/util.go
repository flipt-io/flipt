package method

import (
	"context"
	"regexp"
	"slices"

	"go.flipt.io/flipt/errors"
	"google.golang.org/grpc/metadata"
)

// CallbackValidateState validates the state for the callback request on both OIDC and GitHub as
// an OAuth provider.
func CallbackValidateState(ctx context.Context, state string) error {
	if len(state) < 1 {
		return errors.ErrUnauthenticatedf("missing state parameter")
	}

	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return errors.ErrUnauthenticatedf("missing metadata parameter")
	}

	fstate, ok := md["flipt_client_state"]
	if !ok || len(fstate) == 0 {
		return errors.ErrUnauthenticatedf("missing client state in metadata")
	}

	if state != fstate[0] {
		return errors.ErrUnauthenticatedf("unexpected state parameter")
	}

	return nil
}

// JWTValidator is a function that validates a JWT token.
// It is the common interface between the JWT and Kubernetes methods.
type JWTValidator interface {
	Validate(ctx context.Context, token string) (map[string]any, error)
}

// OIDCEmailAllowed reports whether the OIDC authentication metadata carries an email which
// matches at least one of the provided patterns. An email the provider explicitly reports as
// unverified (email_verified=false) is never allowed, as it may be attacker-controlled.
// Providers which omit the email_verified claim entirely are trusted to only issue verified emails.
func OIDCEmailAllowed(md map[string]string, rgxs []*regexp.Regexp) bool {
	if verified, ok := md[StorageMetadataOIDCEmailVerified]; ok && verified != "true" {
		return false
	}

	return EmailMatches(md[StorageMetadataOIDCEmail], rgxs)
}

// EmailMatches reports whether the provided email matches at least one of the provided patterns.
// An empty email never matches.
func EmailMatches(email string, rgxs []*regexp.Regexp) bool {
	if email == "" {
		return false
	}

	return slices.ContainsFunc(rgxs, func(rgx *regexp.Regexp) bool {
		return rgx.MatchString(email)
	})
}
