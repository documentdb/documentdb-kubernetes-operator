// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package product defines the product-neutral seam the operator reconciles
// against. A ProductProfile captures the identity, image defaults, and CNPG
// plugin/secret conventions that vary between operator products, and an Adapter
// translates a product-specific custom resource into that neutral model. The
// reconciler consumes the profile and a ClusterIntent, so it carries no
// product-branding logic. Products using the shared API configure its existing
// adapter with a declarative Definition; integrations with a different API can
// still provide an adapter without changing the reconciler.
package product

// ProductProfile captures the product-varying identity and defaults for an
// operator product. Values are sourced from the canonical operator constants so
// existing behavior is preserved exactly.
type ProductProfile struct {
	// Name is the human-readable product name.
	Name string

	// ExtensionImageRepo and GatewayImageRepo are the image repositories used
	// when resolving an image from a bare version string.
	ExtensionImageRepo string
	GatewayImageRepo   string

	// DefaultTag is the image tag used when neither an explicit image nor a
	// version is supplied. It is composed onto the (possibly overridden)
	// repository so a registry override flows through to the default image.
	DefaultTag string

	// DefaultCredentialSecret is the credential secret name used when the custom
	// resource does not specify one.
	DefaultCredentialSecret string

	// SidecarInjectorPlugin and WALReplicaPlugin are the CNPG plugin names the
	// operator wires onto the rendered Cluster.
	SidecarInjectorPlugin string
	WALReplicaPlugin      string

	// Postgres is the product's PostgreSQL contract: extension, libraries,
	// bootstrap SQL, host-based auth, and operator-forced GUCs.
	Postgres PostgresProfile

	// Gateway is the product's gateway sidecar contract. Zero values keep the
	// sidecar injector's DocumentDB gateway defaults.
	Gateway GatewayProfile

	// Naming is the product's label/annotation/finalizer domain and resource
	// naming conventions used by the shared reconcilers.
	Naming NamingProfile
}

// GatewayProfile describes how the sidecar injector runs the product gateway.
// Every field is optional; an empty value is not sent to the plugin so the
// injector falls back to its DocumentDB gateway defaults.
type GatewayProfile struct {
	// ContainerName is the injected gateway container name.
	ContainerName string
	// Port is the gateway container port.
	Port int32
	// Args, when non-nil, replaces the DocumentDB gateway arguments verbatim.
	Args []string
	// UsernameEnv and PasswordEnv are the env var names the credential
	// secret's username/password keys are exposed as.
	UsernameEnv string
	PasswordEnv string
}

// ExtensionSpec describes the product's PostgreSQL extension, mounted from the
// extension image through CNPG's ImageVolume extension support.
type ExtensionSpec struct {
	// Name is the CNPG extension entry name and the PostgreSQL extension name
	// used for CREATE/ALTER EXTENSION and version discovery. It must satisfy
	// CNPG's extension-name constraints (1-59 characters, lowercase letters,
	// digits, internal hyphens/underscores, and alphanumeric ends).
	Name string
	// DynamicLibraryPath, ExtensionControlPath, and LdLibraryPath are the
	// image-relative paths CNPG adds to the PostgreSQL search paths.
	DynamicLibraryPath   []string
	ExtensionControlPath []string
	LdLibraryPath        []string
}

// ExtensionVersionFormat selects the PostgreSQL extension version convention.
type ExtensionVersionFormat uint8

const (
	// ExtensionVersionDocumentDB uses Major.Minor-Patch in PostgreSQL and
	// Major.Minor.Patch in the resource spec/status. It is the default.
	ExtensionVersionDocumentDB ExtensionVersionFormat = iota
	// ExtensionVersionSemver uses dotted semantic versions in PostgreSQL and
	// the resource spec/status, without rewriting prerelease identifiers.
	ExtensionVersionSemver
)

// PostgresProfile captures the product-wide PostgreSQL contract.
type PostgresProfile struct {
	// GuardImageUpdates requires pre-sync compatibility checks for declarative
	// image and extension-layout changes. Legacy adapters retain their behavior.
	GuardImageUpdates bool `json:"-"`
	// PinnedCatalogVersion is an explicit non-upgrading catalog policy.
	// The definition loader restricts it to local-development definitions.
	PinnedCatalogVersion string `json:"-"`
	// Extension is the product extension mounted from the extension image.
	Extension ExtensionSpec
	// ExtensionVersionFormat controls extension comparison and spec/status
	// conversion. Its zero value preserves DocumentDB's version convention.
	ExtensionVersionFormat ExtensionVersionFormat
	// AdditionalLibraries are added to shared_preload_libraries.
	AdditionalLibraries []string
	// BootstrapSQL runs once at initdb, before any user PostInitSQL.
	BootstrapSQL []string
	// PgHBA is the host-based authentication configuration.
	PgHBA []string
	// MonitoringPasswordSecret optionally names an existing kubernetes.io/basic-auth
	// Secret in the cluster namespace with username "otel_monitor" and a
	// "password" key, as required by CNPG managed roles. Products using password
	// authentication must configure it explicitly; the core never adds trust
	// rules to PgHBA. Empty preserves the password-disabled default.
	MonitoringPasswordSecret string
	// MonitoringSchemas are the schemas on which the operator grants the
	// monitoring role USAGE once the primary is healthy, so the collector's SQL
	// metric queries can resolve product objects. The grants would block CNPG's
	// DROP ROLE, so the operator revokes them before the role is removed.
	// Empty skips both.
	MonitoringSchemas []string
	// DocumentDBMetrics adds the DocumentDB PostgreSQL instance
	// (documentdb.postgres.*) and catalog (documentdb.database.*) SQL metrics
	// to the monitoring sidecar. The catalog queries read
	// documentdb_api_catalog, so only products built on the DocumentDB
	// extension can enable them, with MonitoringSchemas granting the DocumentDB
	// schemas the queries need.
	DocumentDBMetrics bool
	// ProtectedParameters are product GUCs the operator always forces, on top
	// of the core protected set.
	ProtectedParameters map[string]string
	// ReplicationAdminRole, when set, is granted to CNPG's streaming_replica
	// user so physical replicas can read product-owned objects.
	ReplicationAdminRole string
}

// Adapter is the product-neutral contract shared by every product integration:
// it exposes the product's static Profile. Each concrete adapter (for example
// DocumentDBAdapter) also provides a typed ToClusterIntent for its own custom
// resource; that method is not on this interface because the custom-resource
// type is product-specific.
type Adapter interface {
	// Profile returns the static product profile.
	Profile() ProductProfile
}
