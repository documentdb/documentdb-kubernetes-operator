// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"strings"
	"testing"

	apiext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiservervalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/yaml"
)

func TestRenderedSchemaHonorsSelectedCatalogVersionFormat(t *testing.T) {
	for _, format := range []ExtensionVersionFormat{ExtensionVersionDocumentDB, ExtensionVersionSemver} {
		t.Run(map[ExtensionVersionFormat]string{
			ExtensionVersionDocumentDB: "legacy",
			ExtensionVersionSemver:     "semantic",
		}[format], func(t *testing.T) {
			definition, err := LoadDefinition("testdata/widget.json")
			if err != nil {
				t.Fatal(err)
			}
			definition.Policy.PinnedCatalog = ""
			definition.Profile.Postgres.ExtensionVersionFormat = format
			output, err := renderDefinitionChart(t, definition)
			if err != nil {
				t.Fatalf("render definition: %v\n%s", err, output)
			}
			var rendered *apiextv1.JSONSchemaProps
			for _, document := range strings.Split(string(output), "\n---\n") {
				var crd apiextv1.CustomResourceDefinition
				if err := yaml.Unmarshal([]byte(document), &crd); err != nil {
					t.Fatal(err)
				}
				if crd.Kind == "CustomResourceDefinition" && crd.Spec.Names.Kind == definition.API.Kind {
					property := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["schemaVersion"]
					rendered = &property
				}
			}
			if rendered == nil {
				t.Fatal("cluster schema missing")
			}
			var internal apiext.JSONSchemaProps
			if err := apiextv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(rendered, &internal, nil); err != nil {
				t.Fatal(err)
			}
			validator, _, err := apiservervalidation.NewSchemaValidator(&internal)
			if err != nil {
				t.Fatal(err)
			}
			for _, version := range []string{"", "auto", "1.3.0", "1.3.0-rc.1", "1.3.0-rc.10", "1.3.0+build.2", "1.3.0-rc.1+build.2"} {
				errors := apiservervalidation.ValidateCustomResource(field.NewPath("spec", "schemaVersion"), version, validator)
				allow := !strings.ContainsAny(version, "-+") || format == ExtensionVersionSemver
				if (len(errors) == 0) != allow {
					t.Fatalf("format %d schema rejected a supported target or changed legacy semantics: %q, %v", format, version, errors)
				}
			}
			invalidTargets := []string{"latest", "1.3", "1.3.0-", "1.3.0-rc..1", "1.3.0+", " 1.3.0", "1.3.0 "}
			if format == ExtensionVersionSemver {
				invalidTargets = append(invalidTargets, "01.3.0", "1.3.0-01")
			}
			for _, invalid := range invalidTargets {
				if errors := apiservervalidation.ValidateCustomResource(field.NewPath("spec", "schemaVersion"), invalid, validator); len(errors) == 0 {
					t.Fatalf("schema accepted malformed target %q", invalid)
				}
			}
		})
	}
}
