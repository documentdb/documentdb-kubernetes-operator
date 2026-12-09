// Package assertions returns checker closures for use with Gomega's
// Eventually / Consistently. Each helper yields a `func() error` so it
// can be awaited with `Eventually(fn, timeout, poll).Should(Succeed())`
// without this package pulling in ginkgo. It imports gomega only for
// gomega.StopTrying, which AssertSidecarsInjected uses to fail fast.
package assertions

import (
	"context"
	"fmt"
	"regexp"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	cnpgclusterutils "github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shareddb "github.com/documentdb/documentdb-operator/test/shared/documentdb"
)

// runningStatus aliases the canonical ReadyStatus constant exported by
// test/shared/documentdb so e2e and long-haul share a single source of
// truth for the "DocumentDB is healthy" sentinel.
const runningStatus = shareddb.ReadyStatus

// clusterNameFor returns the CNPG Cluster name that backs the given
// DocumentDB. For single-cluster (non-replicated) deployments this
// matches the DocumentDB name; replicated clusters use
// `<documentdb>-<member>` but are out of scope here (see AssertPrimary*
// variants that accept an explicit cluster name).
func clusterNameFor(dd *dbv1.DocumentDB) string {
	return dd.Name
}

// getDocumentDB is a small helper shared by assertions that need to
// read a DocumentDB by key.
func getDocumentDB(ctx context.Context, c client.Client, key client.ObjectKey) (*dbv1.DocumentDB, error) {
	dd := &dbv1.DocumentDB{}
	if err := c.Get(ctx, key, dd); err != nil {
		return nil, fmt.Errorf("get DocumentDB %s: %w", key, err)
	}
	return dd, nil
}

// AssertDocumentDBReady returns a checker that succeeds when the
// DocumentDB identified by key reports Status.Status == runningStatus.
// Any other value (including "" for a freshly-created object) yields
// a non-nil error so Eventually will keep polling.
func AssertDocumentDBReady(ctx context.Context, c client.Client, key client.ObjectKey) func() error {
	return func() error {
		dd, err := getDocumentDB(ctx, c, key)
		if err != nil {
			return err
		}
		if dd.Status.Status != runningStatus {
			return fmt.Errorf("DocumentDB %s status=%q, want %q",
				key, dd.Status.Status, runningStatus)
		}
		return nil
	}
}

// AssertInstanceCount returns a checker that succeeds when the CNPG
// Cluster backing the DocumentDB reports Status.ReadyInstances == want.
// This is the canonical signal for "scale operation completed": the
// DocumentDB spec alone does not expose a live instance count.
func AssertInstanceCount(ctx context.Context, c client.Client, key client.ObjectKey, want int) func() error {
	return func() error {
		dd, err := getDocumentDB(ctx, c, key)
		if err != nil {
			return err
		}
		cluster := &cnpgv1.Cluster{}
		ck := client.ObjectKey{Namespace: key.Namespace, Name: clusterNameFor(dd)}
		if err := c.Get(ctx, ck, cluster); err != nil {
			return fmt.Errorf("get CNPG Cluster %s: %w", ck, err)
		}
		if cluster.Status.ReadyInstances != want {
			return fmt.Errorf("CNPG Cluster %s readyInstances=%d, want %d",
				ck, cluster.Status.ReadyInstances, want)
		}
		return nil
	}
}

// AssertPrimaryUnchanged returns a checker that succeeds when the
// CNPG primary pod name still matches initialPrimary. It is intended
// for Consistently() checks during operations that must not trigger a
// failover (e.g. PVC resize).
func AssertPrimaryUnchanged(ctx context.Context, c client.Client, key client.ObjectKey, initialPrimary string) func() error {
	return func() error {
		dd, err := getDocumentDB(ctx, c, key)
		if err != nil {
			return err
		}
		pod, err := cnpgclusterutils.GetPrimary(ctx, c, key.Namespace, clusterNameFor(dd))
		if err != nil {
			return fmt.Errorf("get primary for %s: %w", key, err)
		}
		if pod == nil || pod.Name == "" {
			return fmt.Errorf("no primary pod found for %s", key)
		}
		if pod.Name != initialPrimary {
			return fmt.Errorf("primary changed: want %s, got %s", initialPrimary, pod.Name)
		}
		return nil
	}
}

// AssertPVCCount returns a checker that succeeds when the count of
// PersistentVolumeClaims in ns matching labelSelector equals want.
// labelSelector follows the standard Kubernetes selector syntax and
// must parse cleanly or the checker returns an error on every call.
func AssertPVCCount(ctx context.Context, c client.Client, ns, labelSelector string, want int) func() error {
	sel, selErr := labels.Parse(labelSelector)
	return func() error {
		if selErr != nil {
			return fmt.Errorf("parse selector %q: %w", labelSelector, selErr)
		}
		pvcs := &corev1.PersistentVolumeClaimList{}
		if err := c.List(ctx, pvcs, client.InNamespace(ns), client.MatchingLabelsSelector{Selector: sel}); err != nil {
			return fmt.Errorf("list PVCs in %s: %w", ns, err)
		}
		if got := len(pvcs.Items); got != want {
			return fmt.Errorf("PVC count in %s (%s): got %d, want %d",
				ns, labelSelector, got, want)
		}
		return nil
	}
}

// AssertTLSSecretReady returns a checker that succeeds when the named
// secret exists in ns and contains non-empty tls.crt and tls.key
// entries (the canonical keys for a kubernetes.io/tls Secret).
func AssertTLSSecretReady(ctx context.Context, c client.Client, ns, secretName string) func() error {
	return func() error {
		s := &corev1.Secret{}
		key := client.ObjectKey{Namespace: ns, Name: secretName}
		if err := c.Get(ctx, key, s); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("TLS secret %s not found", key)
			}
			return fmt.Errorf("get TLS secret %s: %w", key, err)
		}
		if len(s.Data[corev1.TLSCertKey]) == 0 {
			return fmt.Errorf("TLS secret %s missing %s", key, corev1.TLSCertKey)
		}
		if len(s.Data[corev1.TLSPrivateKeyKey]) == 0 {
			return fmt.Errorf("TLS secret %s missing %s", key, corev1.TLSPrivateKeyKey)
		}
		return nil
	}
}

// AssertServiceType returns a checker that succeeds when the named
// Service exists in ns and its spec.type equals want.
func AssertServiceType(ctx context.Context, c client.Client, ns, svcName string, want corev1.ServiceType) func() error {
	return func() error {
		svc := &corev1.Service{}
		key := client.ObjectKey{Namespace: ns, Name: svcName}
		if err := c.Get(ctx, key, svc); err != nil {
			return fmt.Errorf("get Service %s: %w", key, err)
		}
		if svc.Spec.Type != want {
			return fmt.Errorf("Service %s type=%s, want %s", key, svc.Spec.Type, want)
		}
		return nil
	}
}

// AssertConnectionStringMatches returns a checker that succeeds when
// the DocumentDB's Status.ConnectionString is non-empty and matches
// the supplied regular expression. Regex compilation errors surface on
// every invocation so bad test input fails fast in Eventually.
func AssertConnectionStringMatches(ctx context.Context, c client.Client, key client.ObjectKey, regex string) func() error {
	re, reErr := regexp.Compile(regex)
	return func() error {
		if reErr != nil {
			return fmt.Errorf("compile regex %q: %w", regex, reErr)
		}
		dd, err := getDocumentDB(ctx, c, key)
		if err != nil {
			return err
		}
		cs := dd.Status.ConnectionString
		if cs == "" {
			return fmt.Errorf("DocumentDB %s has empty connectionString", key)
		}
		if !re.MatchString(cs) {
			return fmt.Errorf("DocumentDB %s connectionString %q does not match %q",
				key, cs, regex)
		}
		return nil
	}
}

// injectedSidecarNames are the containers the CNPG-I sidecar-injector adds to
// every DocumentDB cluster pod. otel-collector is only present when monitoring
// is enabled; documentdb-gateway is always present.
var injectedSidecarNames = map[string]bool{
	"documentdb-gateway": true,
	"otel-collector":     true,
}

// CNPG stamps cnpg.io/cluster on its bootstrap and join Job pods as well as on
// instance pods, but only instance pods carry injected sidecars. Presence is
// therefore scoped by cnpg.io/podRole=instance so a lingering bootstrap Job pod
// is not mistaken for an instance that lost a sidecar.
const (
	cnpgPodRoleLabel    = "cnpg.io/podRole"
	cnpgPodRoleInstance = "instance"
)

// checkPSARestricted returns an error if ctr lacks any SecurityContext field
// required by the Kubernetes Pod Security Admission "restricted" profile.
func checkPSARestricted(podName string, ctr corev1.Container) error {
	sc := ctr.SecurityContext
	if sc == nil {
		return fmt.Errorf("pod %s container %q has no securityContext", podName, ctr.Name)
	}
	if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		return fmt.Errorf("pod %s container %q: runAsNonRoot must be true", podName, ctr.Name)
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		return fmt.Errorf("pod %s container %q: allowPrivilegeEscalation must be false", podName, ctr.Name)
	}
	if sc.Capabilities == nil || !containsCapability(sc.Capabilities.Drop, "ALL") {
		return fmt.Errorf("pod %s container %q: capabilities.drop must contain ALL", podName, ctr.Name)
	}
	if sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		return fmt.Errorf("pod %s container %q: seccompProfile.type must be RuntimeDefault", podName, ctr.Name)
	}
	return nil
}

func containsCapability(caps []corev1.Capability, want corev1.Capability) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

// AssertInjectedSidecarsPSARestricted returns a checker that succeeds when
// every CNPG-I-injected sidecar (documentdb-gateway, and otel-collector when
// present) on the pods backing clusterName in ns carries a Pod Security
// Admission "restricted" compliant SecurityContext. Reaching this state in a
// restricted-labeled namespace already implies the pods passed admission; the
// explicit field checks turn an otherwise opaque CNPG pod-creation failure into
// a precise message. Regression guard for #387 — works for both freshly
// deployed and restored (recovery) clusters. It errors if no injected sidecar
// is found so it cannot pass vacuously.
func AssertInjectedSidecarsPSARestricted(ctx context.Context, c client.Client, ns, clusterName string) func() error {
	return func() error {
		var pods corev1.PodList
		if err := c.List(ctx, &pods,
			client.InNamespace(ns),
			client.MatchingLabels{"cnpg.io/cluster": clusterName}); err != nil {
			return fmt.Errorf("list pods for cluster %s/%s: %w", ns, clusterName, err)
		}
		if len(pods.Items) == 0 {
			return fmt.Errorf("no pods found for cluster %s/%s", ns, clusterName)
		}
		matched := 0
		for i := range pods.Items {
			for j := range pods.Items[i].Spec.Containers {
				ctr := pods.Items[i].Spec.Containers[j]
				if !injectedSidecarNames[ctr.Name] {
					continue
				}
				matched++
				if err := checkPSARestricted(pods.Items[i].Name, ctr); err != nil {
					return err
				}
			}
		}
		if matched == 0 {
			return fmt.Errorf("no injected sidecar containers found on pods for cluster %s/%s", ns, clusterName)
		}
		return nil
	}
}

// AssertSidecarsInjected returns a checker that succeeds when every sidecar in
// names is present on every instance pod backing clusterName in ns.
//
// This is deliberately separate from AssertInjectedSidecarsPSARestricted. The
// two fail for different reasons: a missing collector is a plumbing problem,
// a bad SecurityContext is the #387 problem, and a caller that sees one error
// should not have to work out which it got. It also gives the monitoring-on
// path a check that cannot pass vacuously: documentdb-gateway is injected
// unconditionally, so a PSA check alone still succeeds on a cluster whose
// otel-collector never got injected at all.
//
// names must not be empty, and every name must be a CNPG-I-injected sidecar;
// either is a bug in the calling spec. The checker returns gomega.StopTrying
// for those, so Eventually and Consistently fail immediately rather than
// spinning until their timeout. Use it directly as the polled function.
func AssertSidecarsInjected(ctx context.Context, c client.Client, ns, clusterName string, names ...string) func() error {
	var argErr error
	switch {
	case len(names) == 0:
		argErr = fmt.Errorf("AssertSidecarsInjected requires at least one sidecar name")
	default:
		for _, name := range names {
			if !injectedSidecarNames[name] {
				argErr = fmt.Errorf("sidecar %q is not a CNPG-I-injected sidecar", name)
				break
			}
		}
	}
	return func() error {
		if argErr != nil {
			return gomega.StopTrying("invalid AssertSidecarsInjected arguments").Wrap(argErr)
		}
		var pods corev1.PodList
		if err := c.List(ctx, &pods,
			client.InNamespace(ns),
			client.MatchingLabels{"cnpg.io/cluster": clusterName}); err != nil {
			return fmt.Errorf("list pods for cluster %s/%s: %w", ns, clusterName, err)
		}
		instancePods := 0
		for i := range pods.Items {
			pod := &pods.Items[i]
			if pod.Labels[cnpgPodRoleLabel] != cnpgPodRoleInstance {
				continue
			}
			instancePods++
			present := make(map[string]bool, len(pod.Spec.Containers))
			for j := range pod.Spec.Containers {
				present[pod.Spec.Containers[j].Name] = true
			}
			for _, name := range names {
				if !present[name] {
					return fmt.Errorf("instance pod %s is missing injected sidecar %q",
						pod.Name, name)
				}
			}
		}
		if instancePods == 0 {
			return fmt.Errorf("no instance pods (%s=%s) found for cluster %s/%s",
				cnpgPodRoleLabel, cnpgPodRoleInstance, ns, clusterName)
		}
		return nil
	}
}
