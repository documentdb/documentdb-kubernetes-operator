// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestDefaultStartupKeepsExistingAPIAndScheme(t *testing.T) {
	original := scheme
	adapter, configured, election, err := configureProduct("", false)
	if err != nil || configured != original || adapter.Definition != nil || election != "187ffea8.microsoft.com" {
		t.Fatalf("default startup changed: scheme=%p, definition=%v, election=%q, err=%v",
			configured, adapter.Definition, election, err)
	}
	kinds, _, err := configured.ObjectKinds(adapter.New())
	if err != nil || len(kinds) != 1 || kinds[0] != dbv1.GroupVersion.WithKind("DocumentDB") {
		t.Fatalf("existing API registration changed: %v, %v", kinds, err)
	}
}

func TestDefinitionStartupReusesTypesWithoutPollutingDefaultScheme(t *testing.T) {
	original := scheme
	adapter, configured, election, err := configureProduct("../internal/product/testdata/widget.json", true)
	if err != nil {
		t.Fatal(err)
	}
	object := adapter.New()
	kinds, _, err := configured.ObjectKinds(object)
	if err != nil || len(kinds) != 1 || kinds[0] != object.GroupVersionKind() || kinds[0].Group != "widget.example.io" {
		t.Fatalf("ambiguous product API binding: %v, %v", kinds, err)
	}
	if configured == original || election != "operator.widget.example.io" || scheme != original {
		t.Fatal("configured startup mutated the default scheme or election identity")
	}
	for _, builtIn := range []runtime.Object{&corev1.Pod{}, &cnpgv1.Cluster{}, &cmapi.Certificate{}} {
		if _, _, err := configured.ObjectKinds(builtIn); err != nil {
			t.Fatalf("product lost built-in registration %T: %v", builtIn, err)
		}
	}
	defaultKinds, _, err := original.ObjectKinds(&dbv1.DocumentDB{})
	if err != nil || len(defaultKinds) != 1 || defaultKinds[0].Group != "documentdb.io" {
		t.Fatal("loading another product changed default API discovery")
	}
}

func TestInvalidDefinitionStartupCannotFallBackToDefault(t *testing.T) {
	for _, input := range []struct {
		path  string
		check bool
	}{
		{"", true},
		{filepath.Join(t.TempDir(), "missing.json"), false},
	} {
		adapter, configured, election, err := configureProduct(input.path, input.check)
		if err == nil || configured != nil || election != "" || adapter.Definition != nil {
			t.Fatalf("invalid startup selected a usable default runtime: %v", err)
		}
	}

}

func TestDefinitionCheckCommandRunsWithoutKubernetes(t *testing.T) {
	originalFlags, originalArgs, originalScheme := flag.CommandLine, os.Args, scheme
	t.Cleanup(func() {
		flag.CommandLine, os.Args, scheme = originalFlags, originalArgs, originalScheme
	})
	flag.CommandLine = flag.NewFlagSet("operator", flag.ContinueOnError)
	os.Args = []string{"operator", "--product-definition=../internal/product/testdata/widget.json", "--check-product-definition"}
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "no-kubernetes-config"))
	main()
	kinds, _, err := scheme.ObjectKinds(&dbv1.DocumentDB{})
	if err != nil || len(kinds) != 1 || kinds[0].Group != "widget.example.io" {
		t.Fatalf("definition-check command did not configure the selected shared API: %v, %v", kinds, err)
	}
}
