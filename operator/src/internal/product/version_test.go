// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import "testing"

func TestVersionPolicySeparatesCatalogAndPublicRepresentations(t *testing.T) {
	for _, input := range []struct {
		format          ExtensionVersionFormat
		catalog, schema string
		next            string
	}{
		{ExtensionVersionDocumentDB, "0.112-0", "0.112.0", "0.113-0"},
		{ExtensionVersionSemver, "1.3.0-rc.2", "1.3.0-rc.2", "1.3.0-rc.10"},
	} {
		policy := VersionPolicy{Format: input.format}
		if policy.SchemaVersion(input.catalog) != input.schema || policy.CatalogVersion(input.schema) != input.catalog {
			t.Fatalf("format %d lost catalog/schema representation: %q %q", input.format, input.catalog, input.schema)
		}
		catalogOrder, err := policy.CompareCatalogVersions(input.catalog, input.next)
		if err != nil {
			t.Fatal(err)
		}
		publicOrder, err := policy.CompareSchemaVersions(input.schema, policy.SchemaVersion(input.next))
		if err != nil || catalogOrder != -1 || publicOrder != catalogOrder {
			t.Fatalf("catalog and public guards disagree for format %d: %d %d %v", input.format, catalogOrder, publicOrder, err)
		}
	}
}
