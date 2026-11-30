// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package webhook

import (
	"context"
	"encoding/json"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	"github.com/documentdb/documentdb-operator/internal/product"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSharedAdmissionDefinitionPolicy(t *testing.T) {
	definition, err := product.LoadDefinition("../product/testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}

	validator := &DocumentDBValidator{Adapter: product.DocumentDBAdapter{Definition: definition}}
	for name, tc := range map[string]struct {
		mutate    func(*dbv1.DocumentDB)
		wantError bool
	}{
		"single local primary":  {mutate: func(db *dbv1.DocumentDB) { db.Spec.InstancesPerNode = 1 }},
		"three local instances": {mutate: func(db *dbv1.DocumentDB) { db.Spec.InstancesPerNode = 3 }},
		"zero instances":        {mutate: func(db *dbv1.DocumentDB) { db.Spec.InstancesPerNode = 0 }, wantError: true},
		"unimplemented multi-region": {mutate: func(db *dbv1.DocumentDB) {
			db.Spec.ClusterReplication = &dbv1.ClusterReplication{}
		}, wantError: true},
		"ignored legacy version": {mutate: func(db *dbv1.DocumentDB) {
			db.Spec.DocumentDBVersion = "1.2.3"
		}, wantError: true},
		"catalog upgrade": {mutate: func(db *dbv1.DocumentDB) {
			db.Spec.SchemaVersion = "auto"
		}, wantError: true},
		"different fixed extension image": {mutate: func(db *dbv1.DocumentDB) {
			db.Spec.Image = &dbv1.ImageSpec{DocumentDB: "registry.example.invalid/extension:changed"}
		}, wantError: true},
	} {
		t.Run(name, func(t *testing.T) {
			db := validator.Adapter.New()
			db.Spec.InstancesPerNode = 1
			tc.mutate(db)
			errors := append(validator.validateDefinitionPolicy(db), validator.validateSchemaVersionNotExceedsBinary(db)...)
			if (len(errors) != 0) != tc.wantError {
				t.Fatalf("unexpected common admission result: %v", errors)
			}
		})
	}
	if validator.groupKind().Group != definition.API.Group || validator.groupResource().Resource != definition.API.Plural {
		t.Fatal("admission errors use the wrong API identity")
	}
}

func TestDefinitionImageParticipatesInCommonVersionGuards(t *testing.T) {
	definition, err := product.LoadDefinition("../product/testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	definition.Policy.PinnedCatalog = ""
	definition.Profile.Postgres.ExtensionVersionFormat = product.ExtensionVersionSemver
	definition.Images.PostgresExtension = "registry.example.invalid/widget:1.2.3"
	validator := &DocumentDBValidator{Adapter: product.DocumentDBAdapter{Definition: definition}}
	db := validator.Adapter.New()
	db.Spec.SchemaVersion = "1.2.3"
	if errors := validator.validateSchemaVersionNotExceedsBinary(db); len(errors) != 0 {
		t.Fatalf("definition-pinned binary was ignored: %v", errors)
	}
	db.Spec.SchemaVersion = "1.3.0"
	if errors := validator.validateSchemaVersionNotExceedsBinary(db); len(errors) == 0 {
		t.Fatal("schema newer than the definition's binary was accepted")
	}
	old := validator.Adapter.New()
	old.Status.SchemaVersion = "2.0.0"
	old.Spec.Image = &dbv1.ImageSpec{DocumentDB: "registry.example.invalid/widget:2.0.0"}
	reverted := old.DeepCopy()
	reverted.Spec.Image = nil
	if errors := validator.validateImageRollback(reverted, old); len(errors) == 0 {
		t.Fatal("removing an override allowed a downgrade to the older definition image")
	}
}

func TestNonlocalDefinitionCannotBeRelaxedByClusterScheduling(t *testing.T) {
	definition, err := product.LoadDefinition("../product/testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	definition.Policy.PinnedCatalog = ""
	definition.Policy.LocalDevelopment = false
	definition.Topology.Affinity.PodAntiAffinityType = "required"
	if err := definition.Validate(); err != nil {
		t.Fatal(err)
	}
	validator := &DocumentDBValidator{Adapter: product.DocumentDBAdapter{Definition: definition}}
	for name, input := range map[string]struct {
		affinity cnpgv1.AffinityConfiguration
		reject   bool
	}{
		"inherit definition":  {},
		"explicit required":   {affinity: definition.Topology.Affinity},
		"disabled required":   {affinity: cnpgv1.AffinityConfiguration{EnablePodAntiAffinity: ptr.To(false), PodAntiAffinityType: "required"}, reject: true},
		"missing enable flag": {affinity: cnpgv1.AffinityConfiguration{PodAntiAffinityType: "required"}, reject: true},
		"missing type":        {affinity: cnpgv1.AffinityConfiguration{EnablePodAntiAffinity: ptr.To(true)}, reject: true},
		"preferred":           {affinity: cnpgv1.AffinityConfiguration{EnablePodAntiAffinity: ptr.To(true), PodAntiAffinityType: "preferred"}, reject: true},
	} {
		t.Run(name, func(t *testing.T) {
			db := validator.Adapter.New()
			db.Spec.InstancesPerNode = 3
			db.Spec.Affinity = input.affinity
			errors := validator.validateDefinitionPolicy(db)
			if (len(errors) != 0) != input.reject {
				t.Fatalf("effective scheduling policy was not enforced: %v", errors)
			}
		})
	}
}

func TestDefinitionRestoreUsesItsSharedBackupAPIAndConfiguredBinary(t *testing.T) {
	definition, err := product.LoadDefinition("../product/testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	definition.Policy.PinnedCatalog = ""
	definition.Images.PostgresExtension = "registry.example.invalid/widget:1.2.3"
	scheme := runtime.NewScheme()
	if err := definition.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	backup := (product.DocumentDBBackupAdapter{Definition: definition}).New()
	backup.Name, backup.Namespace = "source", "widgets"
	backup.Status.SchemaVersion = "2.0.0"
	validator := &DocumentDBValidator{
		Adapter: product.DocumentDBAdapter{Definition: definition},
		Client:  fake.NewClientBuilder().WithScheme(scheme).WithObjects(backup).Build(),
	}
	db := validator.Adapter.New()
	if err := json.Unmarshal([]byte(`{"metadata":{"namespace":"widgets"},"spec":{"bootstrap":{"recovery":{"backup":{"name":"source"}}}}}`), db); err != nil {
		t.Fatal(err)
	}
	warnings, errors := validator.validateRestoreSchemaCompatibility(context.Background(), db)
	if len(warnings) != 0 || len(errors) == 0 {
		t.Fatalf("restore ignored the product's backup API or effective binary: warnings=%v errors=%v", warnings, errors)
	}
}
