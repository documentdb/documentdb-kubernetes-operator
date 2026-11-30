// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package webhook

import (
	"context"
	"encoding/json"
	"testing"

	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	"github.com/documentdb/documentdb-operator/internal/product"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func semverValidator(t *testing.T, binary string) *DocumentDBValidator {
	t.Helper()
	definition, err := product.LoadDefinition("../product/testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	definition.Policy.PinnedCatalog = ""
	definition.Profile.Postgres.ExtensionVersionFormat = product.ExtensionVersionSemver
	definition.Images.PostgresExtension = "registry.example.invalid/widget:" + binary
	return &DocumentDBValidator{Adapter: product.DocumentDBAdapter{Definition: definition}}
}

func validDefinitionCluster(t *testing.T, validator *DocumentDBValidator) *dbv1.DocumentDB {
	t.Helper()
	db := validator.Adapter.New()
	if err := json.Unmarshal([]byte(`{
		"metadata":{"name":"database","namespace":"widgets"},
		"spec":{"nodeCount":1,"instancesPerNode":1,"resource":{"memory":"2Gi","storage":{"pvcSize":"2Gi"}}}
	}`), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSemverDefinitionValidateUpdatePreservesPrereleaseOrdering(t *testing.T) {
	for _, input := range []struct {
		installed, binary, schema string
		reject                    bool
	}{
		{installed: "1.3.0", binary: "1.3.0-rc.1", reject: true},
		{installed: "1.3.0-rc.1", binary: "1.3.0"},
		{installed: "1.3.0-rc.2", binary: "1.3.0-rc.1", reject: true},
		{installed: "1.3.0-rc.2", binary: "1.3.0-rc.10"},
		{installed: "1.3.0+build.2", binary: "1.3.0"},
		{installed: "1.2.0", binary: "1.3.0-rc.1", schema: "1.3.0", reject: true},
		{installed: "1.2.0", binary: "1.3.0", schema: "1.3.0"},
	} {
		t.Run(input.installed+"-to-"+input.binary+"-schema-"+input.schema, func(t *testing.T) {
			validator := semverValidator(t, input.binary)
			old := validDefinitionCluster(t, validator)
			old.Status.SchemaVersion = input.installed
			old.Spec.Image = &dbv1.ImageSpec{DocumentDB: "registry.example.invalid/widget:previous"}
			updated := old.DeepCopy()
			updated.Spec.Image.DocumentDB = "registry.example.invalid/widget:" + input.binary
			updated.Spec.SchemaVersion = input.schema
			warnings, err := validator.ValidateUpdate(context.Background(), old, updated)
			if (err != nil) != input.reject || len(warnings) != 0 {
				t.Fatalf("semantic ordering not honored: err=%v warnings=%v", err, warnings)
			}
			if version := validator.binaryVersion(updated); version != input.binary {
				t.Fatalf("image prerelease was normalized away: got %q want %q", version, input.binary)
			}
		})
	}
}

func TestSemverDefinitionRestorePreservesPrereleaseOrdering(t *testing.T) {
	for _, input := range []struct {
		catalog, binary string
		reject          bool
	}{
		{"1.3.0-rc.2", "1.3.0-rc.1", true},
		{"1.3.0", "1.3.0-rc.1", true},
		{"1.3.0-rc.1", "1.3.0", false},
		{"1.3.0-rc.2", "1.3.0-rc.10", false},
		{"1.3.0-rc.1", "1.3.0-rc.1", false},
	} {
		t.Run(input.catalog+"-onto-"+input.binary, func(t *testing.T) {
			validator := semverValidator(t, input.binary)
			scheme := runtime.NewScheme()
			if err := validator.Adapter.Definition.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			backup := (product.DocumentDBBackupAdapter{Definition: validator.Adapter.Definition}).New()
			backup.Name, backup.Namespace = "source", "widgets"
			backup.Status.SchemaVersion = input.catalog
			validator.Client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(backup).Build()
			db := validDefinitionCluster(t, validator)
			if err := json.Unmarshal([]byte(`{"spec":{"bootstrap":{"recovery":{"backup":{"name":"source"}}}}}`), db); err != nil {
				t.Fatal(err)
			}
			warnings, errors := validator.validateRestoreSchemaCompatibility(context.Background(), db)
			if (len(errors) != 0) != input.reject || len(warnings) != 0 {
				t.Fatalf("restore semantic ordering was not enforced: errors=%v warnings=%v", errors, warnings)
			}
		})
	}
}
