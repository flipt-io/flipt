package method

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEmailMatches(t *testing.T) {
	orgRegex := regexp.MustCompile(`^.*@example\.org$`)
	exampleRegex := regexp.MustCompile(`^.*@example\.com$`)

	for _, tt := range []struct {
		name     string
		email    string
		patterns []*regexp.Regexp
		expected bool
	}{
		{
			name:     "empty email never matches",
			email:    "",
			patterns: []*regexp.Regexp{orgRegex},
			expected: false,
		},
		{
			name:     "no patterns never matches",
			email:    "alice@example.org",
			patterns: nil,
			expected: false,
		},
		{
			name:     "email matches pattern",
			email:    "alice@example.org",
			patterns: []*regexp.Regexp{orgRegex},
			expected: true,
		},
		{
			name:     "email does not match pattern",
			email:    "alice@example.com",
			patterns: []*regexp.Regexp{orgRegex},
			expected: false,
		},
		{
			name:     "email matches one of multiple patterns",
			email:    "alice@example.org",
			patterns: []*regexp.Regexp{exampleRegex, orgRegex},
			expected: true,
		},
		{
			name:     "email does not match any of multiple patterns",
			email:    "alice@example.org",
			patterns: []*regexp.Regexp{exampleRegex, regexp.MustCompile(`^.*@github\.com$`)},
			expected: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, EmailMatches(tt.email, tt.patterns))
		})
	}
}

func TestOIDCEmailAllowed(t *testing.T) {
	orgRegex := regexp.MustCompile(`^.*@example\.org$`)

	for _, tt := range []struct {
		name     string
		metadata map[string]string
		patterns []*regexp.Regexp
		expected bool
	}{
		{
			name: "verified email matches",
			metadata: map[string]string{
				StorageMetadataOIDCEmail:         "alice@example.org",
				StorageMetadataOIDCEmailVerified: "true",
			},
			patterns: []*regexp.Regexp{orgRegex},
			expected: true,
		},
		{
			name: "verified email does not match",
			metadata: map[string]string{
				StorageMetadataOIDCEmail:         "alice@example.com",
				StorageMetadataOIDCEmailVerified: "true",
			},
			patterns: []*regexp.Regexp{orgRegex},
			expected: false,
		},
		{
			name: "unverified email does not match and is rejected",
			metadata: map[string]string{
				StorageMetadataOIDCEmail:         "alice@example.com",
				StorageMetadataOIDCEmailVerified: "false",
			},
			patterns: []*regexp.Regexp{orgRegex},
			expected: false,
		},
		{
			name: "unverified email matches but is rejected",
			metadata: map[string]string{
				StorageMetadataOIDCEmail:         "alice@example.org",
				StorageMetadataOIDCEmailVerified: "false",
			},
			patterns: []*regexp.Regexp{orgRegex},
			expected: false,
		},
		{
			name: "non-true email_verified value is rejected",
			metadata: map[string]string{
				StorageMetadataOIDCEmail:         "alice@example.org",
				StorageMetadataOIDCEmailVerified: "1",
			},
			patterns: []*regexp.Regexp{orgRegex},
			expected: false,
		},
		{
			name: "omitted email_verified claim is trusted when email matches",
			metadata: map[string]string{
				StorageMetadataOIDCEmail: "alice@example.org",
			},
			patterns: []*regexp.Regexp{orgRegex},
			expected: true,
		},
		{
			name: "missing email is rejected",
			metadata: map[string]string{
				StorageMetadataOIDCEmailVerified: "true",
			},
			patterns: []*regexp.Regexp{orgRegex},
			expected: false,
		},
		{
			name: "no patterns never allows an email",
			metadata: map[string]string{
				StorageMetadataOIDCEmail: "alice@example.org",
			},
			patterns: nil,
			expected: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, OIDCEmailAllowed(tt.metadata, tt.patterns))
		})
	}
}
