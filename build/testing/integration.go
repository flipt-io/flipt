package testing

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	jjwt "github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/hashicorp/cap/jwt"
	"go.flipt.io/build/internal/dagger"
	"go.flipt.io/stew/config"
	"golang.org/x/sync/errgroup"
	"gopkg.in/yaml.v3"
)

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

var (
	protocolPorts = map[string]int{"http": 8080, "grpc": 9000}
	replacer      = strings.NewReplacer(" ", "-", "/", "-")
	sema          = make(chan struct{}, 6)

	// AllCases are the top-level filterable integration test cases.
	AllCases = map[string]testCaseFn{
		"authn/token":   authn(tokenAuthn),
		"authn/k8s":     authn(k8sAuthn),
		"authn/jwt":     authn(jwtAuthn),
		"authz":         authz(),
		"envs":          envsAPI(""),
		"envs/dir":      envsAPI("root"),
		"ofrep":         ofrepAPI(),
		"signing/vault": signingAPI(vaultSecretProvider),
		"signing/file":  signingAPI(fileSecretProvider),
		"signing/gcp":   signingAPI(gcpSecretProvider),
		"signing/aws":   signingAPI(awsSecretProvider),
		"signing/azure": signingAPI(azureSecretProvider),
		"snapshot":      snapshotAPI(),
	}
)

type testConfig struct {
	name    string
	address string
	port    int
}

type testCaseFn func(_ context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error

func filterCases(caseNames ...string) (map[string]testCaseFn, error) {
	if len(caseNames) == 0 {
		return AllCases, nil
	}

	cases := map[string]testCaseFn{}
	for _, filter := range caseNames {
		if _, ok := AllCases[filter]; !ok {
			return nil, fmt.Errorf("unexpected test case filter: %q", filter)
		}

		cases[filter] = AllCases[filter]
	}

	return cases, nil
}

type IntegrationOptions func(*integrationOptions)

type integrationOptions struct {
	// The test cases to run. If empty, all test cases are run.
	cases []string
	// Whether to output coverage data as a file (for CI artifacts)
	outputCoverage bool
}

func WithTestCases(cases ...string) func(*integrationOptions) {
	return func(opts *integrationOptions) {
		opts.cases = cases
	}
}

func WithCoverageOutput() func(*integrationOptions) {
	return func(opts *integrationOptions) {
		opts.outputCoverage = true
	}
}

func Integration(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, opts ...IntegrationOptions) (*dagger.Directory, error) {
	var options integrationOptions

	for _, opt := range opts {
		opt(&options)
	}

	cases, err := filterCases(options.cases...)
	if err != nil {
		return nil, err
	}

	var configs []testConfig

	for protocol, port := range protocolPorts {
		config := testConfig{
			name:    strings.ToUpper(protocol),
			address: fmt.Sprintf("%s://flipt:%d", protocol, port),
			port:    port,
		}

		configs = append(configs, config)
	}

	// Always create a coverage volume since binaries are built with -cover flag
	// In CI, each job runs in its own VM so we can use a static name
	coverageVolume := client.CacheVolume("integration-coverage")

	var g errgroup.Group

	for _, fn := range cases {
		for _, config := range configs {
			var (
				fn     = fn
				config = config
				flipt  = flipt
				base   = base
			)

			g.Go(take(func() error {
				// Always configure the Flipt container for coverage collection since binaries have -cover
				// Ensure coverage directory exists and has correct permissions for flipt user
				flipt = flipt.
					WithEnvVariable("CI", os.Getenv("CI")).
					WithEnvVariable("GOCOVERDIR", "/tmp/coverage").
					WithMountedCache("/tmp/coverage", coverageVolume).
					WithUser("root").
					WithExec([]string{"mkdir", "-p", "/tmp/coverage"}).
					WithExec([]string{"chmod", "777", "/tmp/coverage"}).
					WithExec([]string{"chown", "flipt:flipt", "/tmp/coverage"}).
					WithUser("flipt").
					WithExposedPort(config.port)

				// Run the test function which will start services and execute tests
				return fn(ctx, client, base, flipt, config)()
			}))
		}
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	// If coverage output is requested, extract coverage data and return as a directory
	if options.outputCoverage {
		// Create a container to extract coverage data from the cache volume
		// We need to copy from cache to a regular directory since cache volumes can't be directly exported
		coverageContainer := client.Container().
			From("golang:1.27-alpine").
			WithMountedCache("/tmp/coverage", coverageVolume).
			WithExec([]string{"mkdir", "-p", "/output"}).
			WithExec([]string{"sh", "-c", "cp -r /tmp/coverage/* /output/ 2>/dev/null || true"})

		return coverageContainer.Directory("/output"), nil
	}

	return nil, nil
}

func take(fn func() error) func() error {
	return func() error {
		// insert into semaphore channel to maintain
		// a max concurrency
		sema <- struct{}{}
		defer func() { <-sema }()

		return fn()
	}
}

const (
	testdataDir             = "build/testing/integration/testdata"
	environmentsTestdataDir = testdataDir + "/environments"
	namespacesTestdataDir   = testdataDir + "/namespaces"
)

func envsAPI(directory string) testCaseFn {
	return withGitea(func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		flipt = flipt.
			WithEnvVariable("FLIPT_LOG_LEVEL", "WARN").
			WithEnvVariable("FLIPT_ENVIRONMENTS_DEFAULT_STORAGE", "default").
			WithEnvVariable("FLIPT_ENVIRONMENTS_DEFAULT_DIRECTORY", directory).
			WithEnvVariable("FLIPT_ENVIRONMENTS_DEFAULT_DEFAULT", "true").
			WithEnvVariable("FLIPT_ENVIRONMENTS_PRODUCTION_STORAGE", "production").
			WithEnvVariable("FLIPT_ENVIRONMENTS_PRODUCTION_DIRECTORY", directory).
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_REMOTE", "http://gitea:3000/root/features.git").
			WithEnvVariable("FLIPT_STORAGE_PRODUCTION_REMOTE", "http://gitea:3000/root/production.git").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BRANCH", "main").
			WithEnvVariable("FLIPT_STORAGE_PRODUCTION_BRANCH", "main").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_CREDENTIALS", "default").
			WithEnvVariable("FLIPT_STORAGE_PRODUCTION_CREDENTIALS", "default").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_TYPE", "basic").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_USERNAME", "root").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_PASSWORD", "password").
			WithEnvVariable("UNIQUE", uuid.New().String())

		return suite(ctx, "environments", base, flipt, conf)
	}, environmentsTestdataDir)
}

type secretProvider string

const (
	vaultSecretProvider = "vault"
	fileSecretProvider  = "file"
	gcpSecretProvider   = "gcp"
	awsSecretProvider   = "aws"
	azureSecretProvider = "azure"
)

func signingAPI(provider secretProvider) testCaseFn {
	baseTestFn := func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		// Common signing configuration
		flipt = flipt.
			WithEnvVariable("FLIPT_LOG_LEVEL", "WARN").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BACKEND_TYPE", "local").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BACKEND_PATH", "/tmp/flipt-repo").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BRANCH", "main").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_ENABLED", "true").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_TYPE", "gpg").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_NAME", "Flipt Test Bot").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_EMAIL", "test-bot@flipt.io").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_ID", "test-bot@flipt.io").
			WithEnvVariable("UNIQUE", uuid.New().String())

		switch provider {
		case fileSecretProvider:
			// Configure for file-based secrets using our simplified syntax
			flipt = flipt.
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PROVIDER", "file").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PATH", "signing-key").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_KEY", "signing-key").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_FILE_ENABLED", "true").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_FILE_BASE_PATH", "/home/flipt/secrets")
		case vaultSecretProvider:
			// Configure for Vault secrets
			flipt = flipt.
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PROVIDER", "vault").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PATH", "flipt/signing-key").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_KEY", "private_key").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_VAULT_ENABLED", "true").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_VAULT_ADDRESS", "http://vault:8200").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_VAULT_AUTH_METHOD", "token").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_VAULT_TOKEN", "test-root-token").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_VAULT_MOUNT", "secret")
		case gcpSecretProvider:
			// Configure for GCP Secret Manager secrets
			flipt = flipt.
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PROVIDER", "gcp").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PATH", "flipt-signing-key").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_KEY", "value").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_GCP_ENABLED", "true").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_GCP_PROJECT", "test-project").
				WithEnvVariable("SECRET_MANAGER_EMULATOR_HOST", "gcp-secretmanager:9090")
		case awsSecretProvider:
			// Configure for AWS Secrets Manager secrets
			flipt = flipt.
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PROVIDER", "aws").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PATH", "flipt-signing-key").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_KEY", "value").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_AWS_ENABLED", "true").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_AWS_ENDPOINT_URL", "http://localstack:4566")
		case azureSecretProvider:
			// Configure for Azure Key Vault secrets
			flipt = flipt.
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PROVIDER", "azure").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_PATH", "flipt-signing-key").
				WithEnvVariable("FLIPT_STORAGE_DEFAULT_SIGNATURE_KEY_REF_KEY", "value").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_AZURE_ENABLED", "true").
				WithEnvVariable("FLIPT_SECRETS_PROVIDERS_AZURE_VAULT_URL", "https://lowkey-vault:8443")
		}

		return suite(ctx, "signing", base, flipt, conf)
	}

	switch provider {
	case fileSecretProvider:
		// File secrets need GPG key setup
		return withFileSecrets(baseTestFn)
	case vaultSecretProvider:
		// Vault secrets need the Vault service
		return withVaultSecrets(baseTestFn)
	case gcpSecretProvider:
		// GCP secrets need the Secret Manager emulator service
		return withGCPSecrets(baseTestFn)
	case awsSecretProvider:
		// AWS secrets need the LocalStack service
		return withAWSSecrets(baseTestFn)
	case azureSecretProvider:
		// Azure secrets need the Lowkey Vault emulator service
		return withAzureSecrets(baseTestFn)
	}

	panic("unknown secretProvider: " + string(provider))
}

type authnMethod string

const (
	k8sAuthn   authnMethod = "k8s"
	tokenAuthn authnMethod = "token"
	jwtAuthn   authnMethod = "jwt"
)

func authn(method authnMethod) testCaseFn {
	return withGitea(func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		flipt = flipt.
			WithEnvVariable("FLIPT_LOG_LEVEL", "WARN").
			WithEnvVariable("FLIPT_ENVIRONMENTS_DEFAULT_STORAGE", "default").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_REMOTE", "http://gitea:3000/root/features.git").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BRANCH", "main").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_CREDENTIALS", "default").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_TYPE", "basic").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_USERNAME", "root").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_PASSWORD", "password").
			WithEnvVariable("FLIPT_AUTHENTICATION_REQUIRED", "true").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_ENABLED", "true").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_BOOTSTRAP_CREDENTIAL", "s3cr3t").
			WithEnvVariable("UNIQUE", uuid.New().String())

		switch method {
		case k8sAuthn:
			// K8s auth configuration
			flipt = flipt.
				WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_KUBERNETES_ENABLED", "true")

			var (
				priv []byte
				err  error
			)
			// run an OIDC server which exposes a JWKS url and returns
			// the associated private key bytes
			flipt, priv, err = serveOIDC(ctx, client, base, flipt)
			if err != nil {
				return func() error { return err }
			}

			// mount service account token into base on expected k8s sa token path
			base = base.WithNewFile("/var/run/secrets/flipt/k8s.pem", string(priv))
		case jwtAuthn:
			// JWT auth configuration
			bytes, err := x509.MarshalPKIXPublicKey(priv.Public())
			if err != nil {
				return func() error { return err }
			}

			bytes = pem.EncodeToMemory(&pem.Block{
				Type:  "public key",
				Bytes: bytes,
			})

			flipt = flipt.
				WithNewFile("/etc/flipt/jwt.pem", string(bytes)).
				WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_JWT_ENABLED", "true").
				WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_JWT_PUBLIC_KEY_FILE", "/etc/flipt/jwt.pem").
				WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_JWT_VALIDATE_CLAIMS_ISSUER", "https://flipt.io")

			privBytes := pem.EncodeToMemory(&pem.Block{
				Type:  "RSA PRIVATE KEY",
				Bytes: x509.MarshalPKCS1PrivateKey(priv),
			})

			base = base.WithNewFile("/var/run/secrets/flipt/jwt.pem", string(privBytes))
		}

		return suite(ctx, "authn/"+string(method), base, flipt, conf)
	}, namespacesTestdataDir)
}

func authz() testCaseFn {
	return withAuthz(withGitea(func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		flipt = flipt.
			WithEnvVariable("FLIPT_LOG_LEVEL", "WARN").
			WithEnvVariable("FLIPT_ENVIRONMENTS_DEFAULT_STORAGE", "default").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_REMOTE", "http://gitea:3000/root/features.git").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BRANCH", "main").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_CREDENTIALS", "default").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_TYPE", "basic").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_USERNAME", "root").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_PASSWORD", "password").
			WithEnvVariable("FLIPT_AUTHENTICATION_REQUIRED", "true").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_ENABLED", "true").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_BOOTSTRAP_CREDENTIAL", "s3cr3t").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_ADMIN_CREDENTIAL", "admin123").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_ADMIN_METADATA_ROLE", "admin").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_EDITOR_CREDENTIAL", "editor456").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_EDITOR_METADATA_ROLE", "editor").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_VIEWER_CREDENTIAL", "viewer789").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_VIEWER_METADATA_ROLE", "viewer").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_DEFAULT_VIEWER_CREDENTIAL", "default_viewer1111").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_DEFAULT_VIEWER_METADATA_ROLE", "default_viewer").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_ALTERNATIVE_VIEWER_CREDENTIAL", "alternative_viewer2222").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_TOKEN_STORAGE_TOKENS_ALTERNATIVE_VIEWER_METADATA_ROLE", "alternative_viewer").
			WithEnvVariable("FLIPT_AUTHORIZATION_REQUIRED", "true").
			WithEnvVariable("UNIQUE", uuid.New().String())

		// JWT auth configuration
		bytes, err := x509.MarshalPKIXPublicKey(priv.Public())
		if err != nil {
			return func() error { return err }
		}

		bytes = pem.EncodeToMemory(&pem.Block{
			Type:  "public key",
			Bytes: bytes,
		})

		flipt = flipt.
			WithNewFile("/etc/flipt/jwt.pem", string(bytes)).
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_JWT_ENABLED", "true").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_JWT_PUBLIC_KEY_FILE", "/etc/flipt/jwt.pem").
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_JWT_VALIDATE_CLAIMS_ISSUER", "https://flipt.io")

		privBytes := pem.EncodeToMemory(&pem.Block{
			Type:  "RSA PRIVATE KEY",
			Bytes: x509.MarshalPKCS1PrivateKey(priv),
		})

		base = base.WithNewFile("/var/run/secrets/flipt/jwt.pem", string(privBytes))

		return suite(ctx, "authz", base, flipt, conf)
	}, namespacesTestdataDir))
}

func snapshotAPI() testCaseFn {
	return withGitea(func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		flipt = flipt.
			WithEnvVariable("FLIPT_LOG_LEVEL", "DEBUG").
			WithEnvVariable("FLIPT_ENVIRONMENTS_DEFAULT_STORAGE", "default").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_REMOTE", "http://gitea:3000/root/features.git").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BRANCH", "main").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_CREDENTIALS", "default").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_TYPE", "basic").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_USERNAME", "root").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_PASSWORD", "password").
			WithEnvVariable("UNIQUE", uuid.New().String())

		return suite(ctx, "snapshot", base, flipt, conf)
	}, namespacesTestdataDir)
}

func ofrepAPI() testCaseFn {
	return withGitea(func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		flipt = flipt.
			WithEnvVariable("FLIPT_LOG_LEVEL", "WARN").
			WithEnvVariable("FLIPT_ENVIRONMENTS_DEFAULT_STORAGE", "default").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_REMOTE", "http://gitea:3000/root/features.git").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_BRANCH", "main").
			WithEnvVariable("FLIPT_STORAGE_DEFAULT_CREDENTIALS", "default").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_TYPE", "basic").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_USERNAME", "root").
			WithEnvVariable("FLIPT_CREDENTIALS_DEFAULT_BASIC_PASSWORD", "password").
			WithEnvVariable("UNIQUE", uuid.New().String())

		return suite(ctx, "ofrep", base, flipt, conf)
	}, namespacesTestdataDir)
}

func withGitea(fn testCaseFn, dataDir string) testCaseFn {
	return func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		giteaService := client.Container().
			From("gitea/gitea:1.23.3").
			WithExposedPort(3000).
			WithEnvVariable("UNIQUE", time.Now().String()).
			AsService()

		// Explicitly start the Gitea service
		giteaService, err := giteaService.Start(ctx)
		if err != nil {
			return func() error { return fmt.Errorf("failed to start Gitea service: %w", err) }
		}

		stew := config.Config{
			URL: "http://gitea:3000",
			Admin: struct {
				Username string "json:\"username\""
				Email    string "json:\"email\""
				Password string "json:\"password\""
			}{
				Username: "root",
				Password: "password",
				Email:    "dev@flipt.io",
			},
			Repositories: []config.Repository{
				{
					Name: "features",
					Contents: []config.Content{
						{
							// we always at-least create "main"
							Branch:  "main",
							Path:    "/work/default",
							Message: "feat: add directory contents",
						},
					},
				},
				{
					Name: "production",
					Contents: []config.Content{
						{
							Branch:  "main",
							Path:    "/work/production",
							Message: "feat: add directory contents",
						},
					},
				},
			},
		}

		contents, err := yaml.Marshal(&stew)
		if err != nil {
			return func() error { return err }
		}

		_, err = client.Container().
			From("ghcr.io/flipt-io/stew:latest").
			WithWorkdir("/work").
			WithDirectory("/work/default", base.Directory(dataDir)).
			WithDirectory("/work/production", base.Directory(dataDir)).
			WithNewFile("/etc/stew/config.yml", string(contents)).
			WithServiceBinding("gitea", giteaService).
			WithExec([]string{"/usr/local/bin/stew", "-config", "/etc/stew/config.yml"}).
			Sync(ctx)
		if err != nil {
			return func() error { return err }
		}

		return fn(
			ctx,
			client,
			base,
			flipt.WithServiceBinding("gitea", giteaService),
			conf,
		)
	}
}

func withAuthz(fn testCaseFn) testCaseFn {
	return func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		var (
			policyPath = "/etc/flipt/authz/policy.rego"
			policyData = "/etc/flipt/authz/data.json"
		)

		policy := `
package flipt.authz.v2

import rego.v1

default allow := false

# Allow if any matching rule grants permission
allow if {
    some rule in has_rules
    allow_rule(rule)
}

# Helper to check if a rule allows the request
allow_rule(rule) if {
    # For admin role, grant all permissions
    input.authentication.metadata["io.flipt.auth.role"] == "admin"
}

allow_rule(rule) if {
    # For admin role, grant all permissions
    input.authentication.metadata["role"] == "admin"
}

# Helper to check if a rule allows the request with specific permissions
allow_rule(rule) if {
    # Check scope
    permit_string(rule.scope, input.request.scope)
    # Check environment if specified
    check_environment(rule)
    # Check namespace if specified
    check_namespace(rule)
    # Check actions
    permit_slice(rule.actions, input.request.action)
}

# Check if environment matches or is not specified
check_environment(rule) if {
    not rule.environment
}

check_environment(rule) if {
    rule.environment
    permit_string(rule.environment, input.request.environment)
}

# Check if namespace matches or is not specified
check_namespace(rule) if {
    not rule.namespace
}

check_namespace(rule) if {
    rule.namespace
    permit_string(rule.namespace, input.request.namespace)
}

has_rules contains rules if {
    some role in data.roles
    role.name == input.authentication.metadata["io.flipt.auth.role"]
    rules := role.rules[_]
}

has_rules contains rules if {
    some role in data.roles
    role.name == input.authentication.metadata["role"]
    rules := role.rules[_]
}

permit_string(allowed, _) if {
    allowed == "*"
}

permit_string(allowed, requested) if {
    allowed == requested
}

permit_slice(allowed, _) if {
    allowed[_] = "*"
}

permit_slice(allowed, requested) if {
    allowed[_] = requested
}
`

		data := `
{
    "version": "0.1.0",
    "roles": [
        {
            "name": "admin",
            "rules": [
                {
                    "scope": "*",
                    "actions": ["*"]
                }
            ]
        },
        {
            "name": "editor",
            "rules": [
                {
                    "scope": "*",
                    "actions": ["read"]
                },
                {
                    "scope": "namespace",
                    "actions": ["create", "read", "update", "delete"]
                }
            ]
        },
        {
            "name": "viewer",
            "rules": [
                {
                    "scope": "*",
                    "actions": ["read"]
                }
            ]
        },
        {
            "name": "default_viewer",
            "rules": [
                {
                    "scope": "*",
                    "actions": ["read"],
                    "namespace": "default"
                }
            ]
        },
        {
            "name": "alternative_viewer",
            "rules": [
                {
                    "scope": "*",
                    "actions": ["read"],
                    "namespace": "alternative"
                }
            ]
        }
    ]
}
`

		return fn(
			ctx, client, base, flipt.
				WithEnvVariable("FLIPT_AUTHORIZATION_BACKEND", "local").
				WithEnvVariable("FLIPT_AUTHORIZATION_LOCAL_POLICY_PATH", policyPath).
				WithNewFile(policyPath, string(policy)).
				WithEnvVariable("FLIPT_AUTHORIZATION_LOCAL_DATA_PATH", policyData).
				WithNewFile(policyData, string(data)),
			conf,
		)
	}
}

const gpgKeyGenerationScript string = `
cat > /tmp/gpg-gen <<EOF
%echo Generating test GPG key
Key-Type: RSA
Key-Length: 2048
Subkey-Type: RSA
Subkey-Length: 2048
Name-Real: Flipt Test Bot
Name-Email: test-bot@flipt.io
Expire-Date: 0
%no-protection
%commit
%echo done
EOF
mkdir -p /tmp/gpg
chmod 700 /tmp/gpg
gpg --homedir /tmp/gpg --batch --generate-key /tmp/gpg-gen`

func withFileSecrets(fn testCaseFn) testCaseFn {
	return func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		// Generate GPG key and store it in the file system
		// First install gnupg as root, then switch back to user for key generation
		flipt = flipt.
			WithUser("root").
			WithExec([]string{"apk", "add", "--no-cache", "gnupg"}).
			WithUser("flipt").
			WithExec([]string{"sh", "-c", `
			mkdir -p /home/flipt/secrets` +
				gpgKeyGenerationScript + `
			gpg --homedir /tmp/gpg --armor --export-secret-keys test-bot@flipt.io > /home/flipt/secrets/signing-key
			chmod 600 /home/flipt/secrets/signing-key
		`})

		return fn(ctx, client, base, flipt, conf)
	}
}

// withSeededSigningService keeps the same emulator alive from seeding through
// the signing test. An implicit binding alone can stop it after setup exits.
func withSeededSigningService(ctx context.Context, alias string, emulator, setup *dagger.Container, script string, run func(*dagger.Service) error) func() error {
	return func() error {
		// HTTP and gRPC run concurrently. Give each its own emulator and prevent
		// Dagger from reusing the result of a previous seed operation.
		id := uuid.New().String()
		service, err := emulator.WithEnvVariable("UNIQUE", id).AsService().Start(ctx)
		if err != nil {
			return fmt.Errorf("start %s signing emulator: %w", alias, err)
		}
		defer func() { _, _ = service.Stop(ctx) }()

		if _, err := setup.
			WithEnvVariable("UNIQUE", id).
			WithServiceBinding(alias, service).
			WithExec([]string{"sh", "-ec", script}).
			Sync(ctx); err != nil {
			return fmt.Errorf("seed %s signing emulator: %w", alias, err)
		}

		return run(service)
	}
}

func withVaultSecrets(fn testCaseFn) testCaseFn {
	return func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		// Create Vault service container
		vault := client.Container().
			From("hashicorp/vault:1.17.5").
			WithEnvVariable("VAULT_DEV_ROOT_TOKEN_ID", "test-root-token").
			WithEnvVariable("VAULT_DEV_LISTEN_ADDRESS", "0.0.0.0:8200").
			WithExposedPort(8200).
			WithDefaultArgs([]string{"vault", "server", "-dev"})

		// Setup container to generate GPG key and store it in Vault
		setup := client.Container().
			From("hashicorp/vault:1.17.5").
			WithEnvVariable("VAULT_ADDR", "http://vault:8200").
			WithEnvVariable("VAULT_TOKEN", "test-root-token").
			WithExec([]string{"apk", "add", "--no-cache", "gnupg"})

		return withSeededSigningService(ctx, "vault", vault, setup, gpgKeyGenerationScript+`
				gpg --homedir /tmp/gpg --armor --export-secret-keys test-bot@flipt.io > /tmp/private-key.asc
				
				sleep 10
				for i in $(seq 1 30); do
					vault status > /dev/null 2>&1 && break
					sleep 1
				done
				
				vault kv put secret/flipt/signing-key private_key="$(cat /tmp/private-key.asc)"
				
				if ! vault kv get secret/flipt/signing-key > /dev/null 2>&1; then
					echo "ERROR: Failed to store key in Vault"
					exit 1
				fi
			`, func(service *dagger.Service) error {
			return fn(ctx, client, base, flipt.WithServiceBinding("vault", service), conf)()
		})
	}
}

func withGCPSecrets(fn testCaseFn) testCaseFn {
	return func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		// Use pre-built GCP Secret Manager emulator image
		gcpEmulator := client.Container().
			From("ghcr.io/blackwell-systems/gcp-secret-manager-emulator:1.3").
			WithExposedPort(9090).
			WithDefaultArgs([]string{"/app/server", "--port", "9090"})

		// Setup container to generate GPG key and store it in the emulator via gRPC
		setup := client.Container().
			From("golang:1.27-alpine").
			WithExec([]string{"apk", "add", "--no-cache", "gnupg"})

		return withSeededSigningService(ctx, "gcp-secretmanager", gcpEmulator, setup, gpgKeyGenerationScript+`
				gpg --homedir /tmp/gpg --armor --export-secret-keys test-bot@flipt.io > /tmp/private-key.asc

				# Use a Go program to create the secret via the emulator gRPC API
				mkdir -p /tmp/setup && cat > /tmp/setup/main.go << 'GOEOF'
package main

import (
	"context"
	"fmt"
	"os"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	ctx := context.Background()
	client, err := secretmanager.NewClient(ctx,
		option.WithEndpoint("gcp-secretmanager:9090"),
		option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "client: %v\n", err)
		os.Exit(1)
	}
	defer client.Close()

	keyData, err := os.ReadFile("/tmp/private-key.asc")
	if err != nil {
		fmt.Fprintf(os.Stderr, "read key: %v\n", err)
		os.Exit(1)
	}

	secret, err := client.CreateSecret(ctx, &secretmanagerpb.CreateSecretRequest{
		Parent:   "projects/test-project",
		SecretId: "flipt-signing-key",
		Secret: &secretmanagerpb.Secret{
			Replication: &secretmanagerpb.Replication{
				Replication: &secretmanagerpb.Replication_Automatic_{
					Automatic: &secretmanagerpb.Replication_Automatic{},
				},
			},
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "create secret: %v\n", err)
		os.Exit(1)
	}

	_, err = client.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  secret.Name,
		Payload: &secretmanagerpb.SecretPayload{Data: keyData},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "add version: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Secret stored successfully in GCP emulator")
}
GOEOF
				cd /tmp/setup && go mod init setup && go mod tidy && go run main.go
			`, func(service *dagger.Service) error {
			return fn(ctx, client, base, flipt.WithServiceBinding("gcp-secretmanager", service), conf)()
		})
	}
}

func withAWSSecrets(fn testCaseFn) testCaseFn {
	return func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		// LocalStack container for AWS Secrets Manager emulation
		localstack := client.Container().
			From("localstack/localstack:4.4").
			WithEnvVariable("SERVICES", "secretsmanager").
			WithEnvVariable("DEFAULT_REGION", "us-east-1").
			WithExposedPort(4566)

		// Setup container to generate GPG key and store it in LocalStack
		setup := client.Container().
			From("amazon/aws-cli:latest").
			WithExec([]string{"yum", "install", "-y", "--allowerasing", "gnupg2"}).
			WithEnvVariable("AWS_ACCESS_KEY_ID", "test").
			WithEnvVariable("AWS_SECRET_ACCESS_KEY", "test").
			WithEnvVariable("AWS_DEFAULT_REGION", "us-east-1")

		return withSeededSigningService(ctx, "localstack", localstack, setup, gpgKeyGenerationScript+`
				gpg --homedir /tmp/gpg --armor --export-secret-keys test-bot@flipt.io > /tmp/private-key.asc

				# Wait for LocalStack to be ready
				for i in $(seq 1 30); do
					aws --endpoint-url=http://localstack:4566 secretsmanager list-secrets > /dev/null 2>&1 && break
					sleep 1
				done

				aws --endpoint-url=http://localstack:4566 secretsmanager create-secret \
					--name flipt-signing-key \
					--secret-string "$(cat /tmp/private-key.asc)"

				# Verify
				aws --endpoint-url=http://localstack:4566 secretsmanager get-secret-value \
					--secret-id flipt-signing-key > /dev/null 2>&1 || {
					echo "ERROR: Failed to store key in LocalStack"
					exit 1
				}
				echo "Secret stored successfully in LocalStack"
			`, func(service *dagger.Service) error {
			flipt = flipt.
				WithServiceBinding("localstack", service).
				WithEnvVariable("AWS_ACCESS_KEY_ID", "test").
				WithEnvVariable("AWS_SECRET_ACCESS_KEY", "test").
				WithEnvVariable("AWS_DEFAULT_REGION", "us-east-1")
			return fn(ctx, client, base, flipt, conf)()
		})
	}
}

func withAzureSecrets(fn testCaseFn) testCaseFn {
	return func(ctx context.Context, client *dagger.Client, base, flipt *dagger.Container, conf testConfig) func() error {
		// Generate the signing key as a Lowkey Vault import file. Dagger services
		// can restart from the base container, so seeding via a one-off request is
		// not durable across subsequent service starts.
		lowkeyImport := client.Container().
			From("golang:1.27-alpine").
			WithExec([]string{"apk", "add", "--no-cache", "gnupg"}).
			WithExec([]string{
				"sh", "-c",
				gpgKeyGenerationScript + `
				gpg --homedir /tmp/gpg --armor --export-secret-keys test-bot@flipt.io > /tmp/private-key.asc

				mkdir -p /tmp/setup && cat > /tmp/setup/main.go << 'GOEOF'
package main

import (
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	keyData, err := os.ReadFile("/tmp/private-key.asc")
	if err != nil {
		fmt.Fprintf(os.Stderr, "read key: %v\n", err)
		os.Exit(1)
	}

	const vaultURI = "https://{{host}}:{{port}}"

	backup := map[string]any{
		"vaults": []map[string]any{{
			"attributes": map[string]any{
				"baseUri":         vaultURI,
				"created":         1781906166,
				"deleted":         nil,
				"recoverableDays": 90,
				"recoveryLevel":   "Recoverable",
			},
			"certificates": map[string]any{},
			"keys":         map[string]any{},
			"secrets": map[string]any{
				"flipt-signing-key": map[string]any{
					"versions": []map[string]any{{
						"attributes": map[string]any{
							"created":         1781906396,
							"enabled":         true,
							"recoverableDays": 90,
							"recoveryLevel":   "Recoverable",
							"updated":         1781906396,
						},
						"entityId":     "flipt-signing-key",
						"entityVersion": "00000000000000000000000000000001",
						"managed":       false,
						"tags":          map[string]string{},
						"value":         string(keyData),
						"vaultBaseUri":  vaultURI,
					}},
				},
			},
		}},
	}

	contents, err := json.Marshal(backup)
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal import: %v\n", err)
		os.Exit(1)
	}

	if err := os.WriteFile("/tmp/lowkey-import.json", contents, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "write import: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("Lowkey Vault import file generated")
}
GOEOF
				cd /tmp/setup && go mod init setup && go run main.go
			`,
			}).
			File("/tmp/lowkey-import.json")

		// Lowkey Vault container for Azure Key Vault emulation.
		// Uses assumed identity mode which accepts any bearer token.
		lowkeyVault := client.Container().
			From("nagyesta/lowkey-vault:7.2.18").
			WithFile("/import/backup.json", lowkeyImport).
			WithEnvVariable("LOWKEY_ARGS", "--LOWKEY_VAULT_NAMES=default").
			WithEnvVariable("LOWKEY_IMPORT_LOCATION", "/import/backup.json").
			WithEnvVariable("LOWKEY_IMPORT_TEMPLATE_HOST", "lowkey-vault").
			WithEnvVariable("LOWKEY_IMPORT_TEMPLATE_PORT", "8443").
			WithExposedPort(8443).
			AsService()

		// Use a helper container bound to the service to extract the cert
		caCert := client.Container().
			From("alpine/openssl").
			WithServiceBinding("lowkey-vault", lowkeyVault).
			WithExec([]string{
				"sh", "-c",
				`for i in $(seq 1 30); do
					if openssl s_client -connect lowkey-vault:8443 -showcerts </dev/null 2>/dev/null | openssl x509 -outform PEM > /ca.crt 2>/dev/null && [ -s /ca.crt ]; then
						exit 0
					fi
					sleep 1
				done
				echo "ERROR: failed to extract Lowkey Vault certificate"
				exit 1`,
			}).
			File("/ca.crt")

		var err error
		flipt, err = flipt.WithFile("/usr/local/share/ca-certificates/lowkey-vault.crt", caCert).
			WithUser("root").
			WithExec([]string{
				"sh", "-c",
				"/sbin/apk --no-cache add ca-certificates && /usr/sbin/update-ca-certificates",
			}).
			Sync(ctx)
		if err != nil {
			return func() error { return err }
		}

		flipt = flipt.WithUser("flipt")

		return func() error {
			return fn(
				ctx,
				client,
				base,
				flipt.
					WithServiceBinding("lowkey-vault", lowkeyVault).
					WithEnvVariable("AZURE_KEYVAULT_EMULATOR", "true"),
				conf,
			)()
		}
	}
}

func suite(ctx context.Context, dir string, base, flipt *dagger.Container, conf testConfig) func() error {
	return func() (err error) {
		flags := []string{"--flipt-addr", conf.address}

		// Create service but don't start it automatically
		fliptService := flipt.AsService()

		// Explicitly start the service
		fliptService, err = fliptService.Start(ctx)
		if err != nil {
			return fmt.Errorf("failed to start Flipt service: %w", err)
		}

		// Ensure we stop the service properly to allow coverage flush
		defer func() {
			// Give time for any final operations to complete
			time.Sleep(2 * time.Second)

			// Explicitly stop the service to trigger graceful shutdown
			_, _ = fliptService.Stop(ctx)
		}()

		_, err = base.
			WithWorkdir(path.Join("build/testing/integration", dir)).
			WithEnvVariable("UNIQUE", uuid.New().String()).
			WithServiceBinding("flipt", fliptService).
			WithExec([]string{"sh", "-c", fmt.Sprintf("go test -v -timeout=10m %s .", strings.Join(flags, " "))}).
			Sync(ctx)

		return err
	}
}

func signJWT(key crypto.PrivateKey, claims interface{}) string {
	sig, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.SignatureAlgorithm(string(jwt.RS256)), Key: key},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		panic(err)
	}

	raw, err := jjwt.Signed(sig).
		Claims(claims).Serialize()
	if err != nil {
		panic(err)
	}

	return raw
}

// serveOIDC runs a mini OIDC-style key provider and mounts it as a service onto Flipt.
// This provider is designed to mimic how kubernetes exposes JWKS endpoints for its service account tokens.
// The function creates signing keys and TLS CA certificates which is shares with the provider and
// with Flipt itself. This is to facilitate Flipt using the custom CA to authenticate the provider.
// The function generates two JWTs, one for Flipt to identify itself and one which is returned to the caller.
// The caller can use this as the service account token identity to be mounted into the container with the
// client used for running the test and authenticating with Flipt.
func serveOIDC(_ context.Context, _ *dagger.Client, base, flipt *dagger.Container) (*dagger.Container, []byte, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return nil, nil, err
	}

	rsaSigningKey := &bytes.Buffer{}
	if err := pem.Encode(rsaSigningKey, &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(priv),
	}); err != nil {
		return nil, nil, err
	}

	// generate a SA style JWT for identifying the Flipt service
	fliptSAToken := signJWT(priv, map[string]any{
		"exp": time.Now().Add(24 * time.Hour).Unix(),
		"iss": "https://discover.svc",
		"kubernetes.io": map[string]any{
			"namespace": "flipt",
			"pod": map[string]any{
				"name": "flipt-7d26f049-kdurb",
				"uid":  "bd8299f9-c50f-4b76-af33-9d8e3ef2b850",
			},
			"serviceaccount": map[string]any{
				"name": "flipt",
				"uid":  "4f18914e-f276-44b2-aebd-27db1d8f8def",
			},
		},
	})

	// generate a CA certificate to share between Flipt and the mini OIDC server
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(2019),
		Subject: pkix.Name{
			Organization:  []string{"Flipt, INC."},
			Country:       []string{"US"},
			Province:      []string{""},
			Locality:      []string{"North Carolina"},
			StreetAddress: []string{""},
			PostalCode:    []string{""},
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IsCA:                  true,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		DNSNames:              []string{"discover.svc"},
	}

	caPrivKey, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return nil, nil, err
	}

	caBytes, err := x509.CreateCertificate(rand.Reader, ca, ca, &caPrivKey.PublicKey, caPrivKey)
	if err != nil {
		return nil, nil, err
	}

	var caCert bytes.Buffer
	if err := pem.Encode(&caCert, &pem.Block{
		Type:  "CERTIFICATE",
		Bytes: caBytes,
	}); err != nil {
		return nil, nil, err
	}

	var caPrivKeyPEM bytes.Buffer
	_ = pem.Encode(&caPrivKeyPEM, &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(caPrivKey),
	})

	return flipt.
			WithEnvVariable("FLIPT_AUTHENTICATION_METHODS_KUBERNETES_DISCOVERY_URL", "https://discover.svc").
			WithServiceBinding("discover.svc", base.
				WithNewFile("/server.crt", caCert.String()).
				WithNewFile("/server.key", caPrivKeyPEM.String()).
				WithNewFile("/priv.pem", rsaSigningKey.String()).
				WithExposedPort(443).
				WithDefaultArgs([]string{
					"sh",
					"-c",
					"go run ./build/internal/cmd/discover/... --private-key /priv.pem",
				}).
				AsService()).
			WithNewFile("/var/run/secrets/kubernetes.io/serviceaccount/token", fliptSAToken).
			WithNewFile("/var/run/secrets/kubernetes.io/serviceaccount/ca.crt", caCert.String()),
		rsaSigningKey.Bytes(), nil
}
