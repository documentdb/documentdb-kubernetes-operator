// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package engine

import (
	"context"
	"fmt"
	"slices"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	"github.com/documentdb/documentdb-operator/internal/cnpg"
	"github.com/documentdb/documentdb-operator/internal/product"
)

func (r *ClusterReconciler[T]) validateImageUpdate(ctx context.Context, current, desired *cnpgv1.Cluster, obj T) error {
	pg := r.profile().Postgres
	if !pg.GuardImageUpdates {
		return nil
	}

	var installed, target *cnpgv1.ExtensionConfiguration
	for i := range current.Spec.PostgresConfiguration.Extensions {
		extension := &current.Spec.PostgresConfiguration.Extensions[i]
		if extension.Name == pg.Extension.Name {
			installed = extension
		}
	}
	for i := range desired.Spec.PostgresConfiguration.Extensions {
		extension := &desired.Spec.PostgresConfiguration.Extensions[i]
		if extension.Name == pg.Extension.Name {
			target = extension
		}
	}
	if installed == nil || target == nil {
		return fmt.Errorf("cannot change the configured extension identity of an existing cluster")
	}
	// SyncCnpgCluster does not reconcile these fields. Never install an image
	// that relies on a layout the existing cluster will not receive.
	if !slices.Equal(installed.DynamicLibraryPath, target.DynamicLibraryPath) ||
		!slices.Equal(installed.ExtensionControlPath, target.ExtensionControlPath) ||
		!slices.Equal(installed.LdLibraryPath, target.LdLibraryPath) ||
		!slices.Equal(current.Spec.PostgresConfiguration.AdditionalLibraries, desired.Spec.PostgresConfiguration.AdditionalLibraries) {
		return fmt.Errorf("changing extension library/control paths or preload libraries of an existing declarative cluster is unsupported")
	}
	if installed.ImageVolumeSource.Reference == target.ImageVolumeSource.Reference {
		return nil
	}
	if pg.PinnedCatalogVersion != "" {
		return fmt.Errorf("changing the extension image of an existing pinned-catalog cluster is unsupported")
	}

	policy := product.VersionPolicy{Format: pg.ExtensionVersionFormat}
	binaryVersion := policy.ImageVersion(target.ImageVolumeSource.Reference)
	if binaryVersion == "" {
		return fmt.Errorf("cannot verify extension image compatibility: the new image must have a versioned tag without a digest")
	}
	if err := validateImageSchemaCompatibility(policy, binaryVersion, r.Adapter.Status(obj).SchemaVersion); err != nil {
		return err
	}
	// Status may lag an ALTER EXTENSION that committed before its status update
	// failed. Only the live catalog can authorize changing the binary.
	if r.SQLExecutor == nil || current.Status.CurrentPrimary == "" ||
		!slices.Contains(current.Status.InstancesStatus[cnpgv1.PodHealthy], current.Status.CurrentPrimary) {
		return fmt.Errorf("cannot verify extension image compatibility until the installed schema version is known")
	}
	output, err := r.SQLExecutor(ctx, current, cnpg.ExtensionVersionSQL(pg.Extension.Name))
	if err != nil {
		return fmt.Errorf("read installed schema before changing extension image: %w", err)
	}
	_, installedVersion, ok := ParseExtensionVersions(output)
	if !ok || installedVersion == "" {
		return fmt.Errorf("cannot verify extension image compatibility: installed extension catalog is unknown")
	}
	schemaVersion := r.extensionVersionToSemver(installedVersion)
	return validateImageSchemaCompatibility(policy, binaryVersion, schemaVersion)
}

func validateImageSchemaCompatibility(policy product.VersionPolicy, binary, schema string) error {
	if schema == "" {
		return nil
	}
	comparison, err := policy.CompareSchemaVersions(binary, schema)
	if err != nil {
		return fmt.Errorf("cannot verify extension image compatibility: %w", err)
	}
	if comparison < 0 {
		return fmt.Errorf("extension image update blocked: binary version %s is older than installed schema version %s", binary, schema)
	}
	return nil
}
