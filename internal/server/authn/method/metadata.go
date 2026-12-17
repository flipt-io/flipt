package method

const (
	StorageMetadataClaims  = "io.flipt.auth.claims"
	StorageMetadataEmail   = "io.flipt.auth.email"
	StorageMetadataName    = "io.flipt.auth.name"
	StorageMetadataPicture = "io.flipt.auth.picture"

	// StorageMetadataOIDCEmail is the metadata key for the email claim of an OIDC authentication.
	StorageMetadataOIDCEmail = "io.flipt.auth.oidc.email"
	// StorageMetadataOIDCEmailVerified is the metadata key for the email_verified claim of an OIDC authentication.
	StorageMetadataOIDCEmailVerified = "io.flipt.auth.oidc.email_verified"
)
