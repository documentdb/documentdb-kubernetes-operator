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

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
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
		"invalid API name":          func(d *Definition) { d.API.Plural = "not valid" },
		"invalid service prefix":    func(d *Definition) { d.Profile.Naming.ServicePrefix = "INVALID_" },
		"invalid gateway port":      func(d *Definition) { d.Profile.Gateway.Port = 65536 },
		"missing PostgreSQL paths":  func(d *Definition) { d.Profile.Postgres.Extension.DynamicLibraryPath = nil },
		"combined image":            func(d *Definition) { d.Images.Combined = "registry.example.invalid/combined:18" },
		"root process identity":     func(d *Definition) { d.Postgres.UID = ptr.To(int64(0)) },
		"missing endpoint variable": func(d *Definition) { d.Endpoint.Template = "https://fixed.example.invalid" },
		"nonlocal co-location": func(d *Definition) {
			d.Policy.PinnedCatalog = ""
			d.Policy.LocalDevelopment = false
		},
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
		"malformed JSON":           []byte("{"),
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

func TestDefinitionOverridesAreAppliedWithoutSharingMutableState(t *testing.T) {
	definition, err := LoadDefinition("testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	definition.Postgres.Parameters = nil
	definition.Postgres.PostInitSQL = []string{"SELECT 1"}
	adapter := DocumentDBAdapter{Definition: definition}
	db := adapter.New()
	db.Name, db.Namespace = "sample", "widgets"
	db.Spec.LogLevel = "debug"
	db.Spec.Timeouts.StopDelay = 42
	db.Spec.Postgres = &dbv1.PostgresSpec{
		UID: ptr.To(int64(1200)), GID: ptr.To(int64(1300)),
		Parameters: map[string]string{"work_mem": "16MB"}, PostInitSQL: []string{"SELECT 2"},
	}
	db.Spec.Image = &dbv1.ImageSpec{
		Postgres:   "registry.example.invalid/postgres:18.1",
		DocumentDB: "registry.example.invalid/extension:changed",
		Gateway:    "registry.example.invalid/gateway:changed",
	}
	db.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "pull-credentials"}}
	db.Spec.Affinity = cnpgv1.AffinityConfiguration{PodAntiAffinityType: "required"}
	intent := adapter.ToClusterIntent(db)
	if *intent.Postgres.UID != 1200 || *intent.Postgres.GID != 1300 ||
		intent.Postgres.LogLevel != "debug" || intent.Postgres.StopDelay != 42 ||
		!reflect.DeepEqual(intent.Postgres.PostInitSQL, []string{"SELECT 1", "SELECT 2"}) ||
		intent.Postgres.Parameters["work_mem"] != "16MB" {
		t.Fatalf("PostgreSQL overrides/defaults were lost: %+v", intent.Postgres)
	}
	if intent.Images.Postgres != db.Spec.Image.Postgres || intent.Images.PostgresExtension != db.Spec.Image.DocumentDB ||
		intent.Images.Gateway != db.Spec.Image.Gateway ||
		!reflect.DeepEqual(intent.Images.PullSecrets, db.Spec.ImagePullSecrets) || intent.Images.Combined != "" ||
		intent.Topology.Affinity.PodAntiAffinityType != "required" {
		t.Fatalf("image/scheduling overrides were lost: %+v", intent)
	}
	if adapter.ExtensionImage(db) != db.Spec.Image.DocumentDB || adapter.GatewayImage(db) != db.Spec.Image.Gateway ||
		adapter.CombinedImage(db) != "" {
		t.Fatal("effective image helpers disagree with reconciliation")
	}
	intent.Postgres.PostInitSQL[0] = "SELECT 3"
	intent.Postgres.Parameters["work_mem"] = "32MB"
	if definition.Postgres.PostInitSQL[0] != "SELECT 1" || definition.Postgres.Parameters != nil ||
		db.Spec.Postgres.Parameters["work_mem"] != "16MB" {
		t.Fatal("mapping leaked mutable state back into definition or CR")
	}
	db.Annotations = map[string]string{definition.Profile.Naming.ServiceNameAnnotation(): "retained-service"}
	db.Spec.ExposeViaService.ServiceType = "ClusterIP"
	if endpoint := adapter.ConnectionString(db, "10.0.0.1", 8443, true); endpoint != "https://retained-service.widgets.svc:8443/" {
		t.Fatalf("existing gateway service identity was ignored: %s", endpoint)
	}
	db.Spec.ExposeViaService.ServiceType = "LoadBalancer"
	if endpoint := adapter.ConnectionString(db, "2001:db8::1", 8443, true); endpoint != "https://[2001:db8::1]:8443/" {
		t.Fatalf("external IPv6 endpoint was not bracketed: %s", endpoint)
	}
	backups := DocumentDBBackupAdapter{Definition: definition}
	scheduled := DocumentDBScheduledBackupAdapter{Definition: definition}
	scheme := runtime.NewScheme()
	if err := definition.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	for _, object := range []runtime.Object{backups.New(), backups.NewList(), scheduled.New()} {
		kinds, _, err := scheme.ObjectKinds(object)
		if err != nil || len(kinds) != 1 || kinds[0] != object.GetObjectKind().GroupVersionKind() {
			t.Fatalf("shared backup object has an incorrect API identity: %T %v %v", object, kinds, err)
		}
	}
}
