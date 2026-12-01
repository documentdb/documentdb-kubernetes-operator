// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package lifecycle

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	apiv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"github.com/cloudnative-pg/cnpg-i-machinery/pkg/pluginhelper/common"
	cnpglifecycle "github.com/cloudnative-pg/cnpg-i/pkg/lifecycle"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	pluginconfig "github.com/documentdb/cnpg-i-sidecar-injector/internal/config"
	pluginmetadata "github.com/documentdb/cnpg-i-sidecar-injector/pkg/metadata"
)

func gatewayContainer(env ...corev1.EnvVar) *corev1.Pod {
	return &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "postgres"},
				{Name: gatewayContainerName, Env: env},
				{Name: "otel-collector"},
			},
		},
	}
}

func envNames(env []corev1.EnvVar) []string {
	out := make([]string, len(env))
	for i, e := range env {
		out[i] = e.Name
	}
	return out
}

func TestGetCapabilitiesOnlyHandlesPodCreate(t *testing.T) {
	response, err := Implementation{}.GetCapabilities(
		context.Background(),
		&cnpglifecycle.OperatorLifecycleCapabilitiesRequest{},
	)
	if err != nil {
		t.Fatalf("GetCapabilities() error: %v", err)
	}
	if len(response.LifecycleCapabilities) != 1 {
		t.Fatalf("capabilities count = %d, want 1", len(response.LifecycleCapabilities))
	}

	capability := response.LifecycleCapabilities[0]
	if capability.Group != "" || capability.Kind != "Pod" {
		t.Fatalf("capability = group %q kind %q, want core Pod", capability.Group, capability.Kind)
	}
	if len(capability.OperationTypes) != 1 {
		t.Fatalf("operation count = %d, want 1", len(capability.OperationTypes))
	}
	if capability.OperationTypes[0].Type != cnpglifecycle.OperatorOperationType_TYPE_CREATE {
		t.Fatalf("operation = %s, want TYPE_CREATE", capability.OperationTypes[0].Type)
	}
}

func TestLifecycleHookPatchDoesNotMutatePod(t *testing.T) {
	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Pod",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cluster-1",
			Namespace: "default",
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "postgres"}},
		},
	}

	response, err := Implementation{}.LifecycleHook(context.Background(), &cnpglifecycle.OperatorLifecycleRequest{
		OperationType: &cnpglifecycle.OperatorOperationType{
			Type: cnpglifecycle.OperatorOperationType_TYPE_PATCH,
		},
		ObjectDefinition: mustMarshal(t, pod),
	})
	if err != nil {
		t.Fatalf("LifecycleHook() error: %v", err)
	}
	if len(response.JsonPatch) != 0 {
		t.Fatalf("PATCH operation returned pod mutations: %s", string(response.JsonPatch))
	}
}

// TestInjectGatewayOTelEnv_AllAppended covers the CREATE case: empty gateway
// env, both OTel env vars appended in declaration order. Per-pod attribution
// (k8s.pod.name) is added by the collector's resource processor downstream,
// so we don't need POD_NAME / OTEL_RESOURCE_ATTRIBUTES on the gateway.
func TestInjectGatewayOTelEnv_AllAppended(t *testing.T) {
	pod := gatewayContainer()
	injectGatewayOTelEnv(pod, gatewayContainerName)

	got := envNames(pod.Spec.Containers[1].Env)
	want := []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_METRICS_ENABLED"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("envs got %v, want %v", got, want)
	}
}

// TestInjectGatewayOTelEnv_MetricsEnabledPresent guards against future
// removal of OTEL_METRICS_ENABLED — without this env, the pgmongo gateway
// silently disables OTLP metrics export.
func TestInjectGatewayOTelEnv_MetricsEnabledPresent(t *testing.T) {
	pod := gatewayContainer()
	injectGatewayOTelEnv(pod, gatewayContainerName)
	for _, e := range pod.Spec.Containers[1].Env {
		if e.Name == "OTEL_METRICS_ENABLED" {
			if e.Value != "true" {
				t.Errorf("OTEL_METRICS_ENABLED = %q, want %q", e.Value, "true")
			}
			return
		}
	}
	t.Fatal("OTEL_METRICS_ENABLED env var missing — pgmongo gateway will not initialize OTel")
}

// TestInjectGatewayOTelEnv_PreservesExisting verifies the dedup logic: a
// pre-existing env var with the same name as one of the OTel envs is left
// untouched (we don't overwrite), and the others are still appended.
func TestInjectGatewayOTelEnv_PreservesExisting(t *testing.T) {
	pod := gatewayContainer(corev1.EnvVar{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "http://custom:4317"})
	injectGatewayOTelEnv(pod, gatewayContainerName)

	env := pod.Spec.Containers[1].Env
	if len(env) != 2 {
		t.Errorf("expected 2 env vars, got %d (%v)", len(env), envNames(env))
	}
	// Pre-existing endpoint must be unchanged.
	for _, e := range env {
		if e.Name == "OTEL_EXPORTER_OTLP_ENDPOINT" && e.Value != "http://custom:4317" {
			t.Errorf("OTEL_EXPORTER_OTLP_ENDPOINT was overwritten: got %q, want %q", e.Value, "http://custom:4317")
		}
	}
}

// TestInjectGatewayOTelEnv_Idempotent verifies that repeated construction does
// not duplicate environment variables on an already-mutated pod.
func TestInjectGatewayOTelEnv_Idempotent(t *testing.T) {
	pod := gatewayContainer()
	injectGatewayOTelEnv(pod, gatewayContainerName)
	first := append([]corev1.EnvVar(nil), pod.Spec.Containers[1].Env...)

	injectGatewayOTelEnv(pod, gatewayContainerName)
	second := pod.Spec.Containers[1].Env

	if !reflect.DeepEqual(first, second) {
		t.Errorf("second invocation changed Env slice:\nfirst:  %v\nsecond: %v", envNames(first), envNames(second))
	}
}

// TestInjectGatewayOTelEnv_NoGatewayContainer is a no-op safety check.
func TestInjectGatewayOTelEnv_NoGatewayContainer(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "postgres"}},
		},
	}
	injectGatewayOTelEnv(pod, gatewayContainerName)
	if len(pod.Spec.Containers[0].Env) != 0 {
		t.Errorf("expected no envs on non-gateway container, got %v", envNames(pod.Spec.Containers[0].Env))
	}
}

func TestLifecycleHookInjectsContainerResourcesAndGoMemLimit(t *testing.T) {
	enabled := true
	cluster := &apiv1.Cluster{
		TypeMeta: metav1.TypeMeta{
			APIVersion: apiv1.SchemeGroupVersion.String(),
			Kind:       apiv1.ClusterKind,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cluster",
			Namespace: "default",
		},
		Spec: apiv1.ClusterSpec{
			Plugins: []apiv1.PluginConfiguration{
				{
					Name:    pluginmetadata.PluginName,
					Enabled: &enabled,
					Parameters: map[string]string{
						"gatewayImage":               "gateway:latest",
						"gatewayMemoryRequest":       "768Mi",
						"gatewayMemoryLimit":         "3Gi",
						"gatewayCpuRequest":          "500m",
						"gatewayCpuLimit":            "2",
						"otelCollectorImage":         "otel:latest",
						"otelConfigMapName":          "otel-config",
						"otelMemoryRequest":          "64Mi",
						"otelMemoryLimit":            "128Mi",
						"otelCpuRequest":             "100m",
						"otelCpuLimit":               "300m",
						"documentDbCredentialSecret": "documentdb-credentials",
					},
				},
			},
		},
		Status: apiv1.ClusterStatus{
			TargetPrimary: "cluster-1",
		},
	}
	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Pod",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        "cluster-1",
			Namespace:   "default",
			Labels:      map[string]string{"cnpg.io/cluster": "cluster"},
			Annotations: map[string]string{"cnpg.io/operatorVersion": "test"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "postgres"},
			},
		},
	}

	response, err := Implementation{}.LifecycleHook(context.Background(), &cnpglifecycle.OperatorLifecycleRequest{
		OperationType: &cnpglifecycle.OperatorOperationType{
			Type: cnpglifecycle.OperatorOperationType_TYPE_CREATE,
		},
		ClusterDefinition: mustMarshal(t, cluster),
		ObjectDefinition:  mustMarshal(t, pod),
	})
	if err != nil {
		t.Fatalf("LifecycleHook() error: %v", err)
	}

	containers := addedContainersFromPatch(t, response.JsonPatch)
	gateway, ok := containers[gatewayContainerName]
	if !ok {
		t.Fatalf("gateway container missing from patch; patch=%s", string(response.JsonPatch))
	}
	assertResourceQuantity(t, gateway.Resources.Requests, corev1.ResourceCPU, "500m")
	assertResourceQuantity(t, gateway.Resources.Requests, corev1.ResourceMemory, "768Mi")
	assertResourceQuantity(t, gateway.Resources.Limits, corev1.ResourceCPU, "2")
	assertResourceQuantity(t, gateway.Resources.Limits, corev1.ResourceMemory, "3Gi")

	otel, ok := containers["otel-collector"]
	if !ok {
		t.Fatalf("otel container missing from patch; patch=%s", string(response.JsonPatch))
	}
	assertResourceQuantity(t, otel.Resources.Requests, corev1.ResourceCPU, "100m")
	assertResourceQuantity(t, otel.Resources.Requests, corev1.ResourceMemory, "64Mi")
	assertResourceQuantity(t, otel.Resources.Limits, corev1.ResourceMemory, "128Mi")
	assertResourceQuantity(t, otel.Resources.Limits, corev1.ResourceCPU, "300m")
	assertEnvValue(t, otel.Env, "GOMEMLIMIT", "107374182")
}

// TestLifecycleHookMountsDataVolumeOnCollector checks that the collector
// mounts the data volume read-only on an empty subPath, and only when the pod
// has the CNPG pgdata volume. The mount path must stay equal to the hostmetrics
// filesystem mount point in operator/src/internal/otel/base_config.yaml.
func TestLifecycleHookMountsDataVolumeOnCollector(t *testing.T) {
	wantMount := corev1.VolumeMount{
		Name:      "pgdata",
		MountPath: "/var/lib/otel/pgdata",
		SubPath:   "otel-statfs",
		ReadOnly:  true,
	}
	tests := []struct {
		name      string
		volumes   []corev1.Volume
		wantMount bool
	}{
		{
			name:      "pod with pgdata volume",
			volumes:   []corev1.Volume{{Name: "pgdata"}, {Name: "scratch-data"}},
			wantMount: true,
		},
		{
			name:      "pod without pgdata volume",
			volumes:   []corev1.Volume{{Name: "scratch-data"}},
			wantMount: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			containers := runCreateHookForPod(t, map[string]string{
				"otelCollectorImage": "otel:latest",
				"otelConfigMapName":  "otel-config",
			}, primaryPod(tt.volumes...))

			otel, ok := containers[otelCollectorContainerName]
			if !ok {
				t.Fatalf("otel container missing from patch")
			}
			var dataMounts []corev1.VolumeMount
			for _, mount := range otel.VolumeMounts {
				if mount.Name == "pgdata" {
					dataMounts = append(dataMounts, mount)
				}
			}
			switch {
			case !tt.wantMount && len(dataMounts) != 0:
				t.Fatalf("collector mounts pgdata without a pgdata volume: %+v", dataMounts)
			case tt.wantMount && (len(dataMounts) != 1 || dataMounts[0] != wantMount):
				t.Fatalf("collector pgdata mounts = %+v, want [%+v]", dataMounts, wantMount)
			}
		})
	}
}

// primaryPod returns the CNPG pod for the cluster's target primary with the
// given volumes.
func primaryPod(volumes ...corev1.Volume) *corev1.Pod {
	return &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Pod",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        "cluster-1",
			Namespace:   "default",
			Labels:      map[string]string{"cnpg.io/cluster": "cluster"},
			Annotations: map[string]string{"cnpg.io/operatorVersion": "test"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "postgres"}},
			Volumes:    volumes,
		},
	}
}

// runCreateHookForPod runs the CREATE lifecycle hook for pod on a cluster whose
// plugin has the given parameters and returns the containers the patch adds.
func runCreateHookForPod(t *testing.T, parameters map[string]string, pod *corev1.Pod) map[string]corev1.Container {
	t.Helper()
	enabled := true
	cluster := &apiv1.Cluster{
		TypeMeta: metav1.TypeMeta{
			APIVersion: apiv1.SchemeGroupVersion.String(),
			Kind:       apiv1.ClusterKind,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cluster",
			Namespace: "default",
		},
		Spec: apiv1.ClusterSpec{
			Plugins: []apiv1.PluginConfiguration{
				{
					Name:       pluginmetadata.PluginName,
					Enabled:    &enabled,
					Parameters: parameters,
				},
			},
		},
		Status: apiv1.ClusterStatus{
			TargetPrimary: pod.Name,
		},
	}

	response, err := Implementation{}.LifecycleHook(context.Background(), &cnpglifecycle.OperatorLifecycleRequest{
		OperationType: &cnpglifecycle.OperatorOperationType{
			Type: cnpglifecycle.OperatorOperationType_TYPE_CREATE,
		},
		ClusterDefinition: mustMarshal(t, cluster),
		ObjectDefinition:  mustMarshal(t, pod),
	})
	if err != nil {
		t.Fatalf("LifecycleHook() error: %v", err)
	}
	return addedContainersFromPatch(t, response.JsonPatch)
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}
	return data
}

func addedContainersFromPatch(t *testing.T, patch []byte) map[string]corev1.Container {
	t.Helper()
	var operations []struct {
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(patch, &operations); err != nil {
		t.Fatalf("json.Unmarshal(patch) error: %v", err)
	}

	containers := map[string]corev1.Container{}
	for _, operation := range operations {
		if operation.Path == "/spec/containers" {
			var added []corev1.Container
			if err := json.Unmarshal(operation.Value, &added); err != nil {
				continue
			}
			for _, container := range added {
				containers[container.Name] = container
			}
			continue
		}
		if !strings.HasPrefix(operation.Path, "/spec/containers/") {
			continue
		}
		var container corev1.Container
		if err := json.Unmarshal(operation.Value, &container); err != nil {
			continue
		}
		if container.Name != "" {
			containers[container.Name] = container
		}
	}
	return containers
}

func assertResourceQuantity(t *testing.T, resources corev1.ResourceList, name corev1.ResourceName, want string) {
	t.Helper()
	got, ok := resources[name]
	if !ok {
		t.Fatalf("resource %s missing, want %s", name, want)
	}
	wantQuantity := resource.MustParse(want)
	if got.Cmp(wantQuantity) != 0 {
		t.Errorf("resource %s = %s, want %s", name, got.String(), want)
	}
}

func assertEnvValue(t *testing.T, env []corev1.EnvVar, name, want string) {
	t.Helper()
	for _, envVar := range env {
		if envVar.Name == name {
			if envVar.Value != want {
				t.Errorf("%s = %q, want %q", name, envVar.Value, want)
			}
			return
		}
	}
	t.Fatalf("%s env var missing", name)
}

// assertPSARestricted verifies a container SecurityContext sets every field
// required by the Kubernetes Pod Security Admission "restricted" profile.
// Pod-level inheritance does not satisfy PSA, so the injected sidecars must
// carry these per-container.
func assertPSARestricted(t *testing.T, name string, sc *corev1.SecurityContext) {
	t.Helper()
	if sc == nil {
		t.Fatalf("%s: SecurityContext is nil", name)
	}
	if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		t.Errorf("%s: RunAsNonRoot must be true", name)
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Errorf("%s: AllowPrivilegeEscalation must be false", name)
	}
	if sc.Privileged != nil && *sc.Privileged {
		t.Errorf("%s: Privileged must not be true", name)
	}
	if sc.Capabilities == nil {
		t.Errorf("%s: Capabilities must drop ALL", name)
	} else {
		dropsAll := false
		for _, c := range sc.Capabilities.Drop {
			if c == "ALL" {
				dropsAll = true
				break
			}
		}
		if !dropsAll {
			t.Errorf("%s: Capabilities.Drop must contain ALL, got %v", name, sc.Capabilities.Drop)
		}
	}
	if sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("%s: SeccompProfile.Type must be RuntimeDefault", name)
	}
}

// TestHardenedSecurityContext_PSARestricted guards the helper applied to both
// injected sidecars so PSA "restricted" compliance cannot regress silently.
func TestHardenedSecurityContext_PSARestricted(t *testing.T) {
	assertPSARestricted(t, "hardenedSecurityContext", hardenedSecurityContext())
}

// TestHardenedSecurityContext_NoForcedUID asserts the shared helper does not
// pin a UID/GID, so third-party images (e.g. otel-collector) keep their own
// baked-in non-root user.
func TestHardenedSecurityContext_NoForcedUID(t *testing.T) {
	sc := hardenedSecurityContext()
	if sc.RunAsUser != nil {
		t.Errorf("shared hardened context must not pin RunAsUser, got %d", *sc.RunAsUser)
	}
	if sc.RunAsGroup != nil {
		t.Errorf("shared hardened context must not pin RunAsGroup, got %d", *sc.RunAsGroup)
	}
}

// TestGatewaySecurityContext_PSARestrictedAsUID1000 asserts the gateway sidecar
// is PSA restricted and pinned to the non-root UID/GID 1000 its image expects
// when CloudNativePG pins the pod's user, as it does wherever the cluster has
// no SecurityContextConstraints.
func TestGatewaySecurityContext_PSARestrictedAsUID1000(t *testing.T) {
	postgresUID := int64(26)
	pod := &corev1.Pod{Spec: corev1.PodSpec{SecurityContext: &corev1.PodSecurityContext{RunAsUser: &postgresUID}}}
	sc := gatewaySecurityContext(pod)
	assertPSARestricted(t, "gatewaySecurityContext", sc)
	if sc.RunAsUser == nil || *sc.RunAsUser != 1000 {
		t.Errorf("gateway must run as UID 1000, got %v", sc.RunAsUser)
	}
	if sc.RunAsGroup == nil || *sc.RunAsGroup != 1000 {
		t.Errorf("gateway must run as GID 1000, got %v", sc.RunAsGroup)
	}
}

// TestGatewaySecurityContext_PlatformAssignedUID asserts the gateway sidecar
// pins no UID/GID when CloudNativePG leaves the pod's user to the platform
// (OpenShift's SecurityContextConstraints), so the restricted-v2 SCC can assign
// one from the namespace's range instead of rejecting the pod, and that it
// stays PSA restricted.
func TestGatewaySecurityContext_PlatformAssignedUID(t *testing.T) {
	for name, pod := range map[string]*corev1.Pod{
		"no pod securityContext":                {},
		"pod securityContext without runAsUser": {Spec: corev1.PodSpec{SecurityContext: &corev1.PodSecurityContext{}}},
	} {
		sc := gatewaySecurityContext(pod)
		assertPSARestricted(t, name, sc)
		if sc.RunAsUser != nil || sc.RunAsGroup != nil {
			t.Errorf("%s: gateway must leave the UID/GID to the platform, got %v/%v", name, sc.RunAsUser, sc.RunAsGroup)
		}
	}
}

// TestNewOtelCollectorSidecar_Hardened is the injection-layer guard for the
// otel-collector sidecar (which the e2e suite does not exercise unless
// monitoring is enabled). It asserts the constructed container is PSA
// restricted and, unlike the gateway, does not force a UID so the collector
// image keeps its own non-root user (UID 10001).
func TestNewOtelCollectorSidecar_Hardened(t *testing.T) {
	c := newOtelCollectorSidecar("otel/opentelemetry-collector-contrib:test", "", false)

	if c.Name != otelCollectorContainerName {
		t.Fatalf("container name = %q, want %q", c.Name, otelCollectorContainerName)
	}
	assertPSARestricted(t, "otel-collector", c.SecurityContext)
	if c.SecurityContext.RunAsUser != nil {
		t.Errorf("otel-collector must not force a UID (keeps image's 10001), got %d", *c.SecurityContext.RunAsUser)
	}
	if c.SecurityContext.RunAsGroup != nil {
		t.Errorf("otel-collector must not force a GID, got %d", *c.SecurityContext.RunAsGroup)
	}
}

// TestNewOtelCollectorSidecar_MonitorUser asserts the sidecar connects using
// the dedicated monitoring identity without injecting an unused password.
func TestNewOtelCollectorSidecar_MonitorUser(t *testing.T) {
	c := newOtelCollectorSidecar("otel/opentelemetry-collector-contrib:test", "", false)

	for _, env := range c.Env {
		if env.Name == "PGPASSWORD" {
			t.Fatal("PGPASSWORD must not be injected while PostgreSQL uses trust authentication")
		}
		if env.Name == "PGUSER" {
			if env.Value != otelMonitorRoleName {
				t.Fatalf("PGUSER = %q, want %q", env.Value, otelMonitorRoleName)
			}
			return
		}
	}
	t.Fatal("missing PGUSER env var")
}

// TestProxyEnvVars asserts the OTel collector receives the outbound proxy
// routing env vars (both UPPER and lowercase spellings) only when the operator
// forwards them, and nothing when the operator is not proxy-configured.
func TestProxyEnvVars(t *testing.T) {
	empty := proxyEnvVars(&pluginconfig.Configuration{})
	if len(empty) != 0 {
		t.Fatalf("expected no proxy env when unconfigured, got %v", empty)
	}

	cfg := &pluginconfig.Configuration{
		HTTPProxy:  "http://proxy.example.com:3128",
		HTTPSProxy: "http://proxy.example.com:3128",
		NoProxy:    "localhost,.svc.cluster.local",
	}
	got := map[string]string{}
	for _, e := range proxyEnvVars(cfg) {
		got[e.Name] = e.Value
	}
	want := map[string]string{
		"HTTP_PROXY":  cfg.HTTPProxy,
		"http_proxy":  cfg.HTTPProxy,
		"HTTPS_PROXY": cfg.HTTPSProxy,
		"https_proxy": cfg.HTTPSProxy,
		"NO_PROXY":    cfg.NoProxy,
		"no_proxy":    cfg.NoProxy,
	}
	if len(got) != len(want) {
		t.Fatalf("proxy env count = %d, want %d (%v)", len(got), len(want), got)
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("proxy env %q = %q, want %q", name, got[name], value)
		}
	}

	// Only HTTPS set → only the HTTPS pair is emitted.
	partial := proxyEnvVars(&pluginconfig.Configuration{HTTPSProxy: "http://p:3128"})
	if len(partial) != 2 {
		t.Fatalf("expected 2 env vars for HTTPS-only, got %d (%v)", len(partial), partial)
	}

	// HTTP only → HTTPS_PROXY falls back to it, because the gRPC exporter
	// consults only HTTPS_PROXY.
	httpOnly := map[string]string{}
	for _, e := range proxyEnvVars(&pluginconfig.Configuration{HTTPProxy: "http://p:3128"}) {
		httpOnly[e.Name] = e.Value
	}
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		if httpOnly[name] != "http://p:3128" {
			t.Errorf("HTTP-only: %s = %q, want the HTTP proxy", name, httpOnly[name])
		}
	}

	// An explicit HTTPS proxy is never overridden by the HTTP fallback.
	both := map[string]string{}
	for _, e := range proxyEnvVars(&pluginconfig.Configuration{HTTPProxy: "http://h:1", HTTPSProxy: "http://s:2"}) {
		both[e.Name] = e.Value
	}
	if both["HTTPS_PROXY"] != "http://s:2" || both["HTTP_PROXY"] != "http://h:1" {
		t.Errorf("explicit values changed: %v", both)
	}
}

func TestLifecycleHookMonitoringPasswordSecret(t *testing.T) {
	for _, secret := range []string{"", "monitor-password"} {
		t.Run("secret="+secret, func(t *testing.T) {
			configuration, errs := pluginconfig.FromParameters(&common.Plugin{Parameters: map[string]string{
				"otelCollectorImage": "otel/opentelemetry-collector-contrib:test",
				"otelConfigMapName":  "demo-otel-config",
				"otelPasswordSecret": secret,
			}})
			if len(errs) != 0 {
				t.Fatalf("FromParameters() validation errors: %v", errs)
			}
			params, err := configuration.ToParameters()
			if err != nil {
				t.Fatalf("ToParameters() error: %v", err)
			}
			containers := runCreateHook(t, params)
			collector, ok := containers[otelCollectorContainerName]
			if !ok {
				t.Fatal("collector was not injected")
			}
			var password *corev1.EnvVar
			for i := range collector.Env {
				env := &collector.Env[i]
				if env.Name == "PGPASSWORD" {
					password = env
				}
			}
			if secret == "" {
				if password != nil {
					t.Fatal("default collector must not receive PGPASSWORD")
				}
				return
			}
			if password == nil || password.Value != "" || password.ValueFrom == nil || password.ValueFrom.SecretKeyRef == nil {
				t.Fatalf("PGPASSWORD must use a SecretKeyRef, got %+v", password)
			}
			ref := password.ValueFrom.SecretKeyRef
			if ref.Name != secret || ref.Key != "password" || (ref.Optional != nil && *ref.Optional) {
				t.Fatalf("PGPASSWORD secret selector = %+v", ref)
			}
		})
	}
}

// runCreateHook runs the CREATE lifecycle hook for the target primary pod
// without volumes.
func runCreateHook(t *testing.T, params map[string]string) map[string]corev1.Container {
	t.Helper()
	return runCreateHookForPod(t, params, primaryPod())
}

func TestLifecycleHookDefaultGatewayContract(t *testing.T) {
	gateway, ok := runCreateHook(t, map[string]string{"gatewayImage": "gw:1"})[gatewayContainerName]
	if !ok {
		t.Fatal("documentdb-gateway container missing")
	}
	if len(gateway.Ports) != 1 || gateway.Ports[0].ContainerPort != 10260 {
		t.Errorf("ports = %+v, want 10260", gateway.Ports)
	}
	if got := envNames(gateway.Env); len(got) < 2 || got[0] != "USERNAME" || got[1] != "PASSWORD" {
		t.Errorf("env = %v, want USERNAME/PASSWORD first", got)
	}
	want := []string{"--create-user", "true", "--start-pg", "false", "--pg-port", "5432"}
	if !reflect.DeepEqual(gateway.Args, want) {
		t.Errorf("args = %v, want %v", gateway.Args, want)
	}
}

func TestLifecycleHookCustomGatewayContract(t *testing.T) {
	containers := runCreateHook(t, map[string]string{
		"gatewayImage":               "cosmos-gw:1",
		"gatewayContainerName":       "pgcosmos-gateway",
		"gatewayPort":                "8081",
		"gatewayArgs":                `["--port","8081"]`,
		"gatewayUsernameEnv":         "COSMOS_USER",
		"gatewayPasswordEnv":         "COSMOS_KEY",
		"documentDbCredentialSecret": "cosmos-credentials",
		"gatewayTLSSecret":           "cosmos-gateway-tls",
		"otelCollectorImage":         "otel:1",
		"otelConfigMapName":          "otel-config",
	})
	if _, ok := containers[gatewayContainerName]; ok {
		t.Fatal("default gateway container name leaked")
	}
	gateway, ok := containers["pgcosmos-gateway"]
	if !ok {
		t.Fatalf("pgcosmos-gateway missing; got %v", containers)
	}
	if gateway.Ports[0].ContainerPort != 8081 {
		t.Errorf("port = %d, want 8081", gateway.Ports[0].ContainerPort)
	}
	assertTCPProbe(t, "liveness", gateway.LivenessProbe, 8081)
	if !reflect.DeepEqual(gateway.Args, []string{"--port", "8081"}) {
		t.Errorf("args = %v", gateway.Args)
	}
	names := envNames(gateway.Env)
	if names[0] != "COSMOS_USER" || names[1] != "COSMOS_KEY" {
		t.Errorf("env = %v", names)
	}
	for i, key := range []string{"username", "password"} {
		source := gateway.Env[i].ValueFrom
		if source == nil || source.SecretKeyRef == nil || source.SecretKeyRef.Name != "cosmos-credentials" ||
			source.SecretKeyRef.Key != key {
			t.Errorf("%s does not reference the product credential Secret key %s", gateway.Env[i].Name, key)
		}
	}
	if len(gateway.VolumeMounts) != 1 || gateway.VolumeMounts[0].Name != "gateway-tls" ||
		gateway.VolumeMounts[0].MountPath != "/tls" || !gateway.VolumeMounts[0].ReadOnly {
		t.Errorf("gateway TLS mount = %+v", gateway.VolumeMounts)
	}
	assertEnvValue(t, gateway.Env, "CERT_PATH", "/tls/tls.crt")
	assertEnvValue(t, gateway.Env, "KEY_FILE", "/tls/tls.key")
	assertEnvValue(t, gateway.Env, "OTEL_METRICS_ENABLED", "true")
}

// TestLifecycleHookAddsGatewayLivenessProbe checks the gateway liveness probe,
// and that the gateway has no readiness or startup probe: either would keep the
// pod unready, and so take PostgreSQL out of the CNPG Services, while the
// gateway is not listening.
func TestLifecycleHookAddsGatewayLivenessProbe(t *testing.T) {
	containers := runCreateHook(t, map[string]string{})

	gateway, ok := containers[gatewayContainerName]
	if !ok {
		t.Fatalf("gateway container missing from patch")
	}
	if gateway.ReadinessProbe != nil {
		t.Errorf("gateway ReadinessProbe = %+v, want nil", gateway.ReadinessProbe)
	}
	if gateway.StartupProbe != nil {
		t.Errorf("gateway StartupProbe = %+v, want nil", gateway.StartupProbe)
	}

	liveness := gateway.LivenessProbe
	assertTCPProbe(t, "liveness", liveness, 10260)
	if liveness != nil {
		if liveness.PeriodSeconds != 10 || liveness.TimeoutSeconds != 5 || liveness.FailureThreshold != 6 {
			t.Errorf("liveness period/timeout/failureThreshold = %d/%d/%d, want 10/5/6",
				liveness.PeriodSeconds, liveness.TimeoutSeconds, liveness.FailureThreshold)
		}
		// The gateway entrypoint waits up to 600 s for PostgreSQL before it listens.
		if liveness.InitialDelaySeconds < 600 {
			t.Errorf("liveness initialDelaySeconds = %d, want at least 600", liveness.InitialDelaySeconds)
		}
	}
}

func assertTCPProbe(t *testing.T, name string, probe *corev1.Probe, port int32) {
	t.Helper()
	if probe == nil {
		t.Errorf("gateway %s probe is nil", name)
		return
	}
	if probe.TCPSocket == nil || probe.TCPSocket.Port != intstr.FromInt32(port) {
		t.Errorf("gateway %s probe handler = %+v, want tcpSocket on %d", name, probe.ProbeHandler, port)
	}
}
