// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

func TestDefinitionMinimumInstancesMustFitSharedSchema(t *testing.T) {
	data, err := os.ReadFile("../../config/crd/bases/documentdb.io_dbs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	for _, version := range crd.Spec.Versions {
		bound := version.Schema.OpenAPIV3Schema.Properties["spec"].Properties["instancesPerNode"].Maximum
		if bound == nil || *bound != float64(dbv1.MaxInstancesPerNode) {
			t.Fatalf("shared Go bound drifted from %s schema: %v", version.Name, bound)
		}
	}
	for _, minimum := range []int{0, 1, 2, dbv1.MaxInstancesPerNode, dbv1.MaxInstancesPerNode + 1} {
		t.Run(strconv.Itoa(minimum), func(t *testing.T) {
			definition, err := LoadDefinition("testdata/widget.json")
			if err != nil {
				t.Fatal(err)
			}
			definition.Policy.MinimumInstances = minimum
			data, err := json.Marshal(definition)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "definition.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			_, err = LoadDefinition(path)
			reject := minimum < 1 || minimum > dbv1.MaxInstancesPerNode
			if (err != nil) != reject {
				t.Fatalf("unusable minimumInstances accepted or legal bound rejected: minimum=%d err=%v", minimum, err)
			}
		})
	}
}
