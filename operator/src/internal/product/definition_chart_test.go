// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

func TestDefinitionChartUsesCanonicalSchemaAndAdmissionIdentity(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for the shared product chart contract test")
	}
	definition, err := LoadDefinition("testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	image := map[string]string{
		"repository": "registry.example.invalid/operator",
		"digest":     "sha256:" + strings.Repeat("a", 64),
	}
	values, err := json.Marshal(map[string]any{
		"productDefinition": definition, "image": image,
		"sidecarInjector": map[string]any{"enabled": true, "image": image},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "values.json")
	if err := os.WriteFile(path, values, 0600); err != nil {
		t.Fatal(err)
	}
	chart := "../../../product-helm-chart"
	command := exec.Command("helm", "template", "widget", chart, "-n", "widget-system", "-f", path)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("shared chart failed: %v\n%s", err, output)
	}
	var canonical apiextv1.CustomResourceDefinition
	data, err := os.ReadFile("../../config/crd/bases/documentdb.io_dbs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &canonical); err != nil {
		t.Fatal(err)
	}
	var schema *apiextv1.CustomResourceValidation
	for _, version := range canonical.Spec.Versions {
		if version.Storage {
			schema = version.Schema
		}
	}
	var clusters, backups, webhooks int
	for _, document := range strings.Split(string(output), "\n---\n") {
		var identity struct{ Kind string }
		if err := yaml.Unmarshal([]byte(document), &identity); err != nil {
			t.Fatal(err)
		}
		switch identity.Kind {
		case "CustomResourceDefinition":
			var crd apiextv1.CustomResourceDefinition
			if err := yaml.Unmarshal([]byte(document), &crd); err != nil {
				t.Fatal(err)
			}
			if crd.Spec.Group != definition.API.Group || len(crd.Spec.Versions) != 1 ||
				crd.Spec.Versions[0].Name != definition.API.Version || crd.Annotations["helm.sh/resource-policy"] != "keep" {
				t.Fatalf("incorrect API identity or unsafe CRD lifecycle: %+v", crd.Spec.Names)
			}
			if crd.Spec.Names.Kind == definition.API.Kind {
				clusters++
				if crd.Spec.Names.Plural != definition.API.Plural || !reflect.DeepEqual(crd.Spec.Versions[0].Schema, schema) {
					t.Fatal("product forked the shared cluster schema")
				}
			} else {
				backups++
			}
		case "ValidatingWebhookConfiguration":
			var configuration admissionv1.ValidatingWebhookConfiguration
			if err := yaml.Unmarshal([]byte(document), &configuration); err != nil {
				t.Fatal(err)
			}
			webhooks++
			hook := configuration.Webhooks[0]
			want := "/validate-widget-example-io-v1alpha1-database"
			if *hook.ClientConfig.Service.Path != want || hook.Rules[0].APIGroups[0] != definition.API.Group ||
				hook.Rules[0].Resources[0] != definition.API.Plural {
				t.Fatalf("admission does not match the common runtime registration: %+v", hook)
			}
		}
	}
	if clusters != 1 || backups != 2 || webhooks != 1 {
		t.Fatalf("missing shared resources: clusters=%d backups=%d webhooks=%d", clusters, backups, webhooks)
	}
}

func TestDefinitionChartSchemaCopiesMatchCanonicalSources(t *testing.T) {
	chart := "../../../product-helm-chart"
	for _, entry := range []struct{ generated, source string }{
		{"cluster", "dbs"}, {"backup", "backups"}, {"scheduled-backup", "scheduledbackups"},
	} {
		generated, err := os.ReadFile(filepath.Join(chart, "schemas", entry.generated+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		source, err := os.ReadFile("../../config/crd/bases/documentdb.io_" + entry.source + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		if string(generated) != string(source) {
			t.Fatalf("shared schema copy drifted; run make -C operator/product-helm-chart schemas: %s", entry.generated)
		}
	}
}
