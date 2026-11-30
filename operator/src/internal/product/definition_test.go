// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestDefinitionUsesOneSharedAPIAndAdapter(t *testing.T) {
	definition, err := LoadDefinition("testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := definition.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	adapter := DocumentDBAdapter{Definition: definition}
	db := adapter.New()
	db.Name, db.Namespace = "sample", "widgets"
	db.Spec.InstancesPerNode = 3
	db.Spec.ExposeViaService.ServiceType = "ClusterIP"
	db.Spec.Postgres = &dbv1.PostgresSpec{Parameters: map[string]string{"work_mem": "16MB"}}
	gvks, _, err := scheme.ObjectKinds(db)
	if err != nil || len(gvks) != 1 || gvks[0] != db.GroupVersionKind() {
		t.Fatalf("shared type has ambiguous or incorrect identity: %v, %v", gvks, err)
	}
	object, err := scheme.New(gvks[0])
	if _, ok := object.(*dbv1.DocumentDB); err != nil || !ok {
		t.Fatalf("product must use the existing shared Go API: %T, %v", object, err)
	}
	intent := adapter.ToClusterIntent(db)
	if !reflect.DeepEqual(intent.Images, definition.Images) ||
		intent.Topology.Instances != 3 || intent.Topology.Affinity.PodAntiAffinityType != "preferred" ||
		intent.Postgres.UID == nil || *intent.Postgres.UID != 1000 ||
		intent.Postgres.Parameters["work_mem"] != "16MB" || intent.Postgres.Parameters["maintenance_work_mem"] != "8MB" {
		t.Fatalf("definition defaults / CR overrides were lost: %+v", intent)
	}
	if definition.Postgres.Parameters["work_mem"] != "4MB" {
		t.Fatal("mapping mutated the shared definition")
	}
	if got := adapter.ConnectionString(db, "10.0.0.1", 8443, true); got != "https://widget-sample.widgets.svc:8443/" {
		t.Fatalf("endpoint does not use certificate-covered service DNS: %s", got)
	}
	if !reflect.DeepEqual((DocumentDBAdapter{}).Profile(), DocumentDBProfile()) {
		t.Fatal("zero-value adapter changed the existing product")
	}
}

func TestDefinitionFailsClosed(t *testing.T) {
	data, err := os.ReadFile("testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Definition){
		"unknown format":            func(d *Definition) { d.APIVersion = "unknown" },
		"identity mismatch":         func(d *Definition) { d.API.Group = "different.example.io" },
		"missing runtime image":     func(d *Definition) { d.Images.Gateway = "" },
		"missing gateway arguments": func(d *Definition) { d.Profile.Gateway.Args = nil },
		"unsafe scheduling policy":  func(d *Definition) { d.Policy.LocalDevelopment = false },
		"missing instance policy":   func(d *Definition) { d.Policy.MinimumInstances = 0 },
		"reserved kind": func(d *Definition) {
			d.API.Kind, d.Profile.Naming.Kind = "Backup", "Backup"
		},
		"unpaired process identity": func(d *Definition) { d.Postgres.GID = nil },
	} {
		t.Run(name, func(t *testing.T) {
			var definition Definition
			if err := json.Unmarshal(data, &definition); err != nil {
				t.Fatal(err)
			}
			mutate(&definition)
			if err := definition.Validate(); err == nil {
				t.Fatal("invalid definition accepted")
			}
		})
	}
	for name, invalid := range map[string][]byte{
		"unknown field":            bytes.Replace(data, []byte(`"images"`), []byte(`"typo":true,"images"`), 1),
		"trailing object":          append(append([]byte(nil), data...), []byte("\n{}")...),
		"null":                     []byte("null"),
		"bypassing catalog policy": bytes.Replace(data, []byte(`"Postgres": {`), []byte(`"Postgres":{"PinnedCatalogVersion":"9.9",`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "definition.json")
			if err := os.WriteFile(path, invalid, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadDefinition(path); err == nil {
				t.Fatal("invalid serialized definition accepted")
			}
		})
	}
}
