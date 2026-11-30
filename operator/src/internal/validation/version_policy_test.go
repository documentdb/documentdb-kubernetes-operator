// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package validation

import (
	"strings"
	"testing"

	"github.com/documentdb/documentdb-operator/internal/product"
)

func TestSemverPolicyDoesNotInventVersionsForOpaqueImages(t *testing.T) {
	policy := VersionPolicy{Format: product.ExtensionVersionSemver}
	for _, image := range []string{
		"registry.example.invalid/widget:latest",
		"registry.example.invalid/widget:1.3.0-rc.1@sha256:0123456789",
		"registry.example.invalid/widget",
	} {
		if version := policy.ImageVersion(image); version != "" {
			t.Fatalf("unverifiable image supplied an invented binary version: %s -> %s", image, version)
		}
	}
}

func TestSemverPolicyRejectsUnparseableKnownSchemaVersions(t *testing.T) {
	policy := VersionPolicy{Format: product.ExtensionVersionSemver}
	errors := policy.SchemaVersionNotExceedsBinary("not-semver", "1.3.0", Terms{})
	if len(errors) == 0 || !strings.Contains(errors.ToAggregate().Error(), "cannot validate schemaVersion") {
		t.Fatalf("invalid explicit schema version was accepted: %v", errors)
	}
	errors = policy.ImageRollback("not-semver", "1.3.0")
	if len(errors) == 0 || !strings.Contains(errors.ToAggregate().Error(), "cannot validate image rollback") {
		t.Fatalf("invalid installed schema silently bypassed rollback protection: %v", errors)
	}
}
