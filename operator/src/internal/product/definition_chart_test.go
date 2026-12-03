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

	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"sigs.k8s.io/yaml"
)

func renderDefinitionChart(t *testing.T, definition *Definition, extraArgs ...string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for the shared product chart contract test")
	}
	image := map[string]string{
		"repository": "registry.example.invalid/operator",
		"digest":     "sha256:" + strings.Repeat("a", 64),
	}
	values, err := json.Marshal(map[string]any{
		"productDefinition": definition, "image": image,
		"sidecarInjector":  map[string]any{"enabled": true, "image": image},
		"replicaCount":     2,
		"imagePullSecrets": []corev1.LocalObjectReference{{Name: "registry-login"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "values.json")
	if err := os.WriteFile(path, values, 0600); err != nil {
		t.Fatal(err)
	}
	chart := "../../../product-helm-chart"
	args := append([]string{"template", "widget", chart, "-n", "widget-system", "-f", path}, extraArgs...)
	return exec.Command("helm", args...).CombinedOutput()
}

func TestDefinitionChartUsesCanonicalSchemaAndAdmissionIdentity(t *testing.T) {
	definition, err := LoadDefinition("testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	output, err := renderDefinitionChart(t, definition)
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
			schema = version.Schema.DeepCopy()
		}
	}
	spec := schema.OpenAPIV3Schema.Properties["spec"]
	imageSchema := spec.Properties["image"]
	postgres := imageSchema.Properties["postgres"]
	postgres.Default = nil
	imageSchema.Properties["postgres"] = postgres
	var clusters, backups, webhooks, managers, injectors int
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
				assertDefinitionImageDefaulting(t, crd.Spec.Versions[0].Schema.OpenAPIV3Schema, definition)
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
		case "Deployment":
			var deployment appsv1.Deployment
			if err := yaml.Unmarshal([]byte(document), &deployment); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(deployment.Spec.Template.Spec.ImagePullSecrets,
				[]corev1.LocalObjectReference{{Name: "registry-login"}}) {
				t.Fatalf("private image credentials missing from %s/%s", deployment.Namespace, deployment.Name)
			}
			if strings.HasSuffix(deployment.Name, "-injector") {
				injectors++
			} else {
				managers++
				args := deployment.Spec.Template.Spec.Containers[0].Args
				if *deployment.Spec.Replicas != 2 || !strings.Contains(strings.Join(args, " "), "--leader-elect") {
					t.Fatal("multiple manager replicas can run without leader election")
				}
			}
		}
	}
	if clusters != 1 || backups != 2 || webhooks != 1 || managers != 1 || injectors != 1 {
		t.Fatalf("missing shared resources: clusters=%d backups=%d webhooks=%d managers=%d injectors=%d",
			clusters, backups, webhooks, managers, injectors)
	}
}

func assertDefinitionImageDefaulting(t *testing.T, schema *apiextv1.JSONSchemaProps, definition *Definition) {
	t.Helper()
	var internal apiext.JSONSchemaProps
	if err := apiextv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(schema, &internal, nil); err != nil {
		t.Fatal(err)
	}
	structural, err := structuralschema.NewStructural(&internal)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []struct {
		name, image, postgres string
	}{
		{"gateway only", `{"gateway":"registry.example.invalid/gateway:updated"}`, definition.Images.Postgres},
		{"empty image object", `{}`, definition.Images.Postgres},
		{"explicit PostgreSQL override", `{"gateway":"registry.example.invalid/gateway:updated","postgres":"registry.example.invalid/postgres:custom"}`, "registry.example.invalid/postgres:custom"},
	} {
		t.Run(input.name, func(t *testing.T) {
			var object map[string]any
			if err := json.Unmarshal([]byte(`{"spec":{"image":`+input.image+`}}`), &object); err != nil {
				t.Fatal(err)
			}
			structuraldefaulting.Default(object, structural)
			data, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			var db dbv1.DocumentDB
			if err := json.Unmarshal(data, &db); err != nil {
				t.Fatal(err)
			}
			actual := (DocumentDBAdapter{Definition: definition}).ToClusterIntent(&db).Images
			if actual.Postgres != input.postgres {
				t.Fatalf("API-server defaulting switched PostgreSQL: got %q, want %q", actual.Postgres, input.postgres)
			}
			if db.Spec.Image.Gateway != "" && actual.Gateway != db.Spec.Image.Gateway {
				t.Fatal("gateway override was lost")
			}
		})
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
