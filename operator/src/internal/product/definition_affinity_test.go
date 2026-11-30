// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"testing"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"k8s.io/utils/ptr"
)

func TestNonlocalDefinitionRequiresEnabledRequiredAffinity(t *testing.T) {
	for name, affinity := range map[string]cnpgv1.AffinityConfiguration{
		"disabled required": {EnablePodAntiAffinity: ptr.To(false), PodAntiAffinityType: "required"},
		"implicit enabled":  {PodAntiAffinityType: "required"},
		"implicit type":     {EnablePodAntiAffinity: ptr.To(true)},
		"preferred":         {EnablePodAntiAffinity: ptr.To(true), PodAntiAffinityType: "preferred"},
		"omitted":           {},
	} {
		t.Run(name, func(t *testing.T) {
			definition, err := LoadDefinition("testdata/widget.json")
			if err != nil {
				t.Fatal(err)
			}
			definition.Policy.PinnedCatalog = ""
			definition.Policy.LocalDevelopment = false
			definition.Topology.Affinity = affinity
			if err := definition.Validate(); err == nil {
				t.Fatal("non-local definition allowed co-located scheduling")
			}
			definition.Policy.LocalDevelopment = true
			if err := definition.Validate(); err != nil {
				t.Fatalf("local development scheduling was rejected: %v", err)
			}
			definition.Policy.LocalDevelopment = false
			definition.Topology.Affinity = cnpgv1.AffinityConfiguration{
				EnablePodAntiAffinity: ptr.To(true), PodAntiAffinityType: "required",
			}
			if err := definition.Validate(); err != nil {
				t.Fatalf("explicit non-local scheduling was rejected: %v", err)
			}
		})
	}
}
