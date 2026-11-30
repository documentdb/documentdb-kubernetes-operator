# Declarative product distribution

This opt-in chart runs the existing manager with `--product-definition`.
The same API types, adapter mapping, controllers, admission, certificates,
backups and persistent-volume handling serve every definition. The original
DocumentDB chart and no-definition manager startup remain unchanged.

The definition is data: API identity, product profile, explicit split images,
PostgreSQL defaults, topology policy and endpoint format. It cannot provide Go
callbacks. `operator/src/internal/product/testdata/widget.json` is a synthetic
example. Supply it as the `productDefinition` values object and pin manager
and optional injector images with `image.repository` and `image.digest`.
Install cert-manager and CloudNative-PG first; the injector namespace must
already exist. The bundled injector retains its actual existing RPC identity.
If another Service in that namespace advertises the same identity, reuse it
with `sidecarInjector.enabled=false`; the chart refuses duplicate registrations.
An upgrade can retain the current release's own Service. This cluster lookup
requires server-side rendering and cannot detect collisions in offline templates
or serialize simultaneous installations.
`imagePullSecrets` applies to both manager and injector pods; referenced Secrets
must exist in both namespaces. Manager replicas use leader election.

CRDs are rendered from exact copies of the canonical shared API schemas.
Rendering changes API identity and removes the legacy PostgreSQL image default,
so partial image objects cannot override the definition's PostgreSQL image.
Semantic-version definitions also receive a `schemaVersion` pattern accepting
prerelease/build identifiers; the original DocumentDB pattern is unchanged.
All other schema properties remain shared; there is no product-specific schema
or generated Go API. `make manifests` in `operator/src` automatically
synchronizes these copies after regenerating canonical CRDs; `make schemas`
here refreshes only the copies. Source-equality checks run without Helm, while
the Helm contract test also checks the narrowly scoped default overlay and
API-server defaulting behavior. CRDs are retained on uninstall.

For compatibility, the shared Go API and some JSON fields still carry their
original DocumentDB names. A definition changes API identity, not serialization
or schema semantics. Explicit unsupported cross-region/legacy version settings
are rejected, not silently ignored. Local fixed-catalog definitions disable
upgrades and verify the exact available and installed catalog versions without
inventing a semantic version. Co-location requires `localDevelopment`; non-local
definitions and effective cluster overrides require explicitly enabled, required
pod anti-affinity.

For an existing declarative cluster, extension-image changes are checked against
the live installed catalog before CNPG is patched; status alone cannot approve
an update. Changes wait for a healthy primary and reject older or unversioned/
digest-only target images. Extension identity, library/control paths and preload
libraries cannot change in place. Local pinned-catalog images cannot be replaced.
These guards do not change the legacy no-definition DocumentDB path.

Validate a definition without Kubernetes:

```sh
go run ./cmd --product-definition=internal/product/testdata/widget.json --check-product-definition
```

Run this command from `operator/src`. Fixed-catalog/local-development mode is
not production upgrade, authentication, backup or node-failure HA qualification.
