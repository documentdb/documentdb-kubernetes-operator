// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"strings"
	"testing"
)

func TestChartImageValidationIsSharedAcrossComponents(t *testing.T) {
	definition, err := LoadDefinition("testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, component := range []string{"image", "sidecarInjector.image"} {
		for _, field := range []string{"repository", "digest"} {
			t.Run(component+"."+field+" missing", func(t *testing.T) {
				output, err := renderDefinitionChart(t, definition, "--set", component+"."+field+"=")
				if err == nil || !strings.Contains(string(output), component+"."+field+" is required") {
					t.Fatalf("component did not use shared immutable image validation: err=%v output=%s", err, output)
				}
			})
		}
		t.Run(component+" malformed digest", func(t *testing.T) {
			output, err := renderDefinitionChart(t, definition, "--set", component+".digest=not-a-digest")
			if err == nil || !strings.Contains(string(output), component+".digest must be a sha256 digest") {
				t.Fatalf("component accepted an invalid digest or lost its diagnostic prefix: err=%v output=%s", err, output)
			}
		})
	}
}
