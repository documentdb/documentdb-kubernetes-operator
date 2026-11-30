// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package engine

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	cnpg "github.com/documentdb/documentdb-operator/internal/cnpg"
	"github.com/documentdb/documentdb-operator/internal/product"
)

func TestDefinitionImageUpdatesAreCheckedBeforeCNPGMutation(t *testing.T) {
	for _, tc := range []struct {
		name, current, target, schema, catalog string
		pinned, unhealthy, unknownCatalog      bool
		queryError                             bool
		documentDBFormat                       bool
		layout                                 string
		blocked                                bool
	}{
		{name: "unchanged CR definition rollback", current: "1.3.0", target: "1.2.0", schema: "1.3.0", blocked: true},
		{name: "prerelease rollback", current: "1.3.0", target: "1.3.0-rc.1", schema: "1.3.0", blocked: true},
		{name: "forward image", current: "1.3.0", target: "1.4.0", schema: "1.3.0"},
		{name: "forward prerelease", current: "1.3.0-rc.2", target: "1.3.0-rc.10", schema: "1.3.0-rc.2"},
		{name: "missing status uses installed catalog", current: "1.3.0", target: "1.2.0", catalog: "1.3.0", blocked: true},
		{name: "forward with missing status", current: "1.3.0", target: "1.4.0", catalog: "1.3.0"},
		{name: "stale status cannot authorize catalog rollback", current: "1.4.0", target: "1.2.0", schema: "1.2.0", catalog: "1.3.0", blocked: true},
		{name: "forward image checks catalog despite stale status", current: "1.3.0", target: "1.4.0", schema: "1.2.0", catalog: "1.3.0"},
		{name: "nonempty status cannot replace unavailable primary", current: "1.3.0", target: "1.4.0", schema: "1.3.0", unhealthy: true, blocked: true},
		{name: "nonempty status cannot replace unknown catalog", current: "1.3.0", target: "1.4.0", schema: "1.3.0", unknownCatalog: true, blocked: true},
		{name: "nonempty status cannot replace failed catalog query", current: "1.3.0", target: "1.4.0", schema: "1.3.0", queryError: true, blocked: true},
		{name: "DocumentDB catalog rollback", current: "0.112.0", target: "0.111.0", catalog: "0.112-0", documentDBFormat: true, blocked: true},
		{name: "DocumentDB catalog forward image", current: "0.112.0", target: "0.113.0", catalog: "0.112-0", documentDBFormat: true},
		{name: "unparseable installed schema", current: "1.3.0", target: "1.4.0", schema: "unknown", blocked: true},
		{name: "missing status and unhealthy primary", current: "1.3.0", target: "1.4.0", unhealthy: true, blocked: true},
		{name: "missing catalog", current: "1.3.0", target: "1.4.0", unknownCatalog: true, blocked: true},
		{name: "opaque target", current: "1.3.0", target: "proof-next", schema: "1.3.0", blocked: true},
		{name: "digest target", current: "1.3.0", target: "@sha256:" + strings.Repeat("a", 64), schema: "1.3.0", blocked: true},
		{name: "tagged digest target", current: "1.3.0", target: "1.4.0@sha256:" + strings.Repeat("a", 64), schema: "1.3.0", blocked: true},
		{name: "unchanged local pinned image", current: "proof", target: "proof", schema: "7.4", pinned: true},
		{name: "unchanged local pinned image without healthy primary", current: "proof", target: "proof", schema: "7.4", pinned: true, unhealthy: true},
		{name: "changed local pinned image", current: "proof", target: "proof-next", schema: "7.4", pinned: true, blocked: true},
		{name: "dynamic library layout and image", current: "1.3.0", target: "1.4.0", schema: "1.3.0", layout: "dynamic", blocked: true},
		{name: "control layout and image", current: "1.3.0", target: "1.4.0", schema: "1.3.0", layout: "control", blocked: true},
		{name: "loader layout and image", current: "1.3.0", target: "1.4.0", schema: "1.3.0", layout: "loader", blocked: true},
		{name: "preload libraries and image", current: "1.3.0", target: "1.4.0", schema: "1.3.0", layout: "preload", blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definition, err := product.LoadDefinition("../product/testdata/widget.json")
			if err != nil {
				t.Fatal(err)
			}
			definition.Policy.PinnedCatalog = ""
			definition.Profile.Postgres.ExtensionVersionFormat = product.ExtensionVersionSemver
			if tc.documentDBFormat {
				definition.Profile.Postgres.ExtensionVersionFormat = product.ExtensionVersionDocumentDB
			}
			if tc.pinned {
				definition.Policy.PinnedCatalog = "7.4"
			}
			image := func(tag string) string {
				if strings.HasPrefix(tag, "@") {
					return "registry.example.invalid/widget" + tag
				}
				return "registry.example.invalid/widget:" + tag
			}
			definition.Images.PostgresExtension = image(tc.current)
			adapter := product.DocumentDBAdapter{Definition: definition}
			db := reconcilableCluster()
			db.SetGroupVersionKind(definition.GroupVersion().WithKind(definition.API.Kind))
			db.Finalizers = []string{adapter.Profile().Naming.Finalizer()}
			db.Status.SchemaVersion = tc.schema
			originalSpec := db.Spec.DeepCopy()
			current := cnpg.GetCnpgClusterSpecFromIntent(clusterKey, adapter.Intent(db), db.Name, "", true, logr.Discard())
			current.Status = cnpgv1.ClusterStatus{
				CurrentPrimary:  "db-1",
				InstancesStatus: map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"db-1"}},
			}
			if tc.unhealthy {
				current.Status.InstancesStatus = nil
			}
			originalCNPGSpec := current.Spec.DeepCopy()
			definition.Images.PostgresExtension = image(tc.target)
			switch tc.layout {
			case "dynamic":
				definition.Profile.Postgres.Extension.DynamicLibraryPath = []string{"lib/v2"}
			case "control":
				definition.Profile.Postgres.Extension.ExtensionControlPath = []string{"share/v2/extension"}
			case "loader":
				definition.Profile.Postgres.Extension.LdLibraryPath = []string{"lib/v2"}
			case "preload":
				definition.Profile.Postgres.AdditionalLibraries = []string{"widget_v2"}
			}
			scheme := runtime.NewScheme()
			for _, add := range []func(*runtime.Scheme) error{
				clientgoscheme.AddToScheme, cnpgv1.AddToScheme, cmapi.AddToScheme, definition.AddToScheme,
			} {
				if err := add(scheme); err != nil {
					t.Fatal(err)
				}
			}
			var patches, queries int
			c := newFakeClient(t, scheme, &interceptor.Funcs{
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if _, ok := obj.(*cnpgv1.Cluster); ok {
						patches++
						if queries == 0 {
							t.Fatal("extension image was patched before checking the authoritative catalog")
						}
					}
					return c.Patch(ctx, obj, patch, opts...)
				},
			}, db, current)
			r, recorder := newClusterReconciler(c, scheme, &sqlRecorder{})
			r.Adapter = adapter
			r.SQLExecutor = func(_ context.Context, _ *cnpgv1.Cluster, statement string) (string, error) {
				if !strings.Contains(statement, "pg_available_extensions") {
					t.Fatalf("unexpected SQL mutation: %s", statement)
				}
				queries++
				if tc.queryError {
					return "", errInjected
				}
				if tc.unknownCatalog {
					return "no installed extension", nil
				}
				catalog := tc.catalog
				if catalog == "" {
					catalog = tc.schema
				}
				return fmt.Sprintf("default_version | installed_version\n---+---\n%s | %s\n(1 row)", catalog, catalog), nil
			}
			result, err := r.Reconcile(context.Background(), clusterKey)
			if err != nil {
				t.Fatal(err)
			}
			actual := &cnpgv1.Cluster{}
			if err := c.Get(context.Background(), clusterKey.NamespacedName, actual); err != nil {
				t.Fatal(err)
			}
			events := drainEvents(recorder)
			if tc.blocked {
				if patches != 0 || !reflect.DeepEqual(&actual.Spec, originalCNPGSpec) ||
					result.RequeueAfter != RequeueAfterShort || !hasEvent(events, "ImageUpdateBlocked") {
					t.Fatalf("unsafe update was not blocked before mutation: patches=%d result=%v events=%v", patches, result, events)
				}
			} else {
				wantPatches := 1
				if tc.current == tc.target {
					wantPatches = 0
				}
				if patches != wantPatches || actual.Spec.PostgresConfiguration.Extensions[0].ImageVolumeSource.Reference != image(tc.target) ||
					hasEvent(events, "ImageUpdateBlocked") {
					t.Fatalf("compatible update did not succeed: patches=%d events=%v", patches, events)
				}
			}
			if tc.catalog != "" && queries == 0 {
				t.Fatal("image update did not consult the installed catalog")
			}
			if err := c.Get(context.Background(), clusterKey.NamespacedName, db); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(&db.Spec, originalSpec) {
				t.Fatal("definition-update test changed the cluster CR spec")
			}
		})
	}
}

func TestLegacyImageUpdatesKeepExistingBehavior(t *testing.T) {
	scheme := newTestScheme(t)
	db := reconcilableCluster()
	db.Status.SchemaVersion = "1.3.0"
	adapter := product.DocumentDBAdapter{}
	current := cnpg.GetCnpgClusterSpecFromIntent(clusterKey, adapter.Intent(db), db.Name, "", true, logr.Discard())
	current.Spec.PostgresConfiguration.Extensions[0].ImageVolumeSource.Reference = "registry.example.invalid/documentdb:1.3.0"
	c := newFakeClient(t, scheme, nil, db, current)
	r, recorder := newClusterReconciler(c, scheme, &sqlRecorder{})
	if _, err := r.Reconcile(context.Background(), clusterKey); err != nil {
		t.Fatal(err)
	}
	actual := &cnpgv1.Cluster{}
	if err := c.Get(context.Background(), clusterKey.NamespacedName, actual); err != nil {
		t.Fatal(err)
	}
	expected := adapter.ExtensionImage(db)
	if actual.Spec.PostgresConfiguration.Extensions[0].ImageVolumeSource.Reference != expected ||
		hasEvent(drainEvents(recorder), "ImageUpdateBlocked") {
		t.Fatal("no-definition image reconciliation changed")
	}
}
