// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestChartValuesAreStrictYAML(t *testing.T) {
	for _, chart := range []string{"documentdb-helm-chart", "product-helm-chart"} {
		t.Run(chart, func(t *testing.T) {
			path := filepath.Join("../../../", chart, "values.yaml")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var values map[string]any
			if err := yaml.UnmarshalStrict(data, &values); err != nil {
				t.Fatalf("%s must not contain duplicate YAML keys: %v", path, err)
			}
		})
	}
}
