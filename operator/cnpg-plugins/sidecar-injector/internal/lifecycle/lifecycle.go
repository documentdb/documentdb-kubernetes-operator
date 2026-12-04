// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package lifecycle implements the lifecycle hooks
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"

	"github.com/cloudnative-pg/cnpg-i-machinery/pkg/pluginhelper/common"
	"github.com/cloudnative-pg/cnpg-i-machinery/pkg/pluginhelper/decoder"
	"github.com/cloudnative-pg/cnpg-i-machinery/pkg/pluginhelper/object"
	"github.com/cloudnative-pg/cnpg-i/pkg/lifecycle"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/pointer"

	"github.com/documentdb/cnpg-i-sidecar-injector/internal/config"
	"github.com/documentdb/cnpg-i-sidecar-injector/internal/utils"
	"github.com/documentdb/cnpg-i-sidecar-injector/pkg/metadata"
)

// Implementation is the implementation of the lifecycle handler
type Implementation struct {
	lifecycle.UnimplementedOperatorLifecycleServer
}

// GetCapabilities exposes the lifecycle capabilities
func (impl Implementation) GetCapabilities(
	_ context.Context,
	_ *lifecycle.OperatorLifecycleCapabilitiesRequest,
) (*lifecycle.OperatorLifecycleCapabilitiesResponse, error) {
	return &lifecycle.OperatorLifecycleCapabilitiesResponse{
		LifecycleCapabilities: []*lifecycle.OperatorLifecycleCapabilities{
			{
				Group: "",
				Kind:  "Pod",
				OperationTypes: []*lifecycle.OperatorOperationType{
					{
						Type: lifecycle.OperatorOperationType_TYPE_CREATE,
					},
				},
			},
		},
	}, nil
}

// LifecycleHook is called by CNPG for Pod CREATE operations.
func (impl Implementation) LifecycleHook(
	ctx context.Context,
	request *lifecycle.OperatorLifecycleRequest,
) (*lifecycle.OperatorLifecycleResponse, error) {
	kind, err := utils.GetKind(request.GetObjectDefinition())
	if err != nil {
		return nil, err
	}
	operation := request.GetOperationType().GetType().Enum()
	if operation == nil {
		return nil, errors.New("no operation set")
	}

	//nolint: gocritic
	switch kind {
	case "Pod":
		switch *operation {
		case lifecycle.OperatorOperationType_TYPE_CREATE:
			return impl.reconcileMetadata(ctx, request)
		}
		// add any other custom logic to execute based on the operation
	}

	return &lifecycle.OperatorLifecycleResponse{}, nil
}

// reconcileMetadata mutates Pod metadata, injects sidecars, and applies labels/annotations.
func (impl Implementation) reconcileMetadata(
	ctx context.Context,
	request *lifecycle.OperatorLifecycleRequest,
) (*lifecycle.OperatorLifecycleResponse, error) {
	cluster, err := decoder.DecodeClusterLenient(request.GetClusterDefinition())
	if err != nil {
		return nil, err
	}

	// Initialize standard logger for debugging
	log.SetPrefix("[DocumentDB Sidecar Injector] ")

	// Debug: Log the full cluster definition to see what plugins are configured
	log.Printf("Cluster plugins configuration: %+v", cluster.Spec.Plugins)

	helper := common.NewPlugin(
		*cluster,
		metadata.PluginName,
	)

	// Debug logging for plugin parameters and metadata
	log.Printf("Plugin name being used: %s", metadata.PluginName)
	log.Printf("Plugin parameters received: %v, cluster: %s/%s",
		helper.Parameters, cluster.Namespace, cluster.Name)

	// Debug: Check if our plugin is found in the cluster's plugin list
	for i, plugin := range cluster.Spec.Plugins {
		log.Printf("Plugin[%d]: Name=%s, Enabled=%t, Parameters=%v",
			i, plugin.Name, *plugin.Enabled, plugin.Parameters)
	}

	configuration, valErrs := config.FromParameters(helper)
	if len(valErrs) > 0 {
		return nil, valErrs[0]
	}

	// Log the gateway image being used
	gatewayImageParam := helper.Parameters["gatewayImage"]
	if gatewayImageParam == "" {
		log.Printf("Using default gateway image: %s (no gatewayImage parameter provided)", configuration.GatewayImage)
	} else {
		log.Printf("Using configured gateway image: %s (parameter value: %s)", configuration.GatewayImage, gatewayImageParam)
	}

	pod, err := decoder.DecodePodJSON(request.GetObjectDefinition())
	if err != nil {
		return nil, err
	}

	mutatedPod := pod.DeepCopy()

	// Initialize environment variables for the gateway container
	envVars := []corev1.EnvVar{}

	// Add USERNAME and PASSWORD environment variables from secret defined in configuration
	credentialSecretName := configuration.DocumentDbCredentialSecret
	log.Printf("Adding %s and %s environment variables from secret '%s'", configuration.GatewayUsernameEnv, configuration.GatewayPasswordEnv, credentialSecretName)
	envVars = append(envVars,
		corev1.EnvVar{
			Name: configuration.GatewayUsernameEnv,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: credentialSecretName,
					},
					Key: "username",
				},
			},
		},
		corev1.EnvVar{
			Name: configuration.GatewayPasswordEnv,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: credentialSecretName,
					},
					Key: "password",
				},
			},
		},
	)

	// Initialize the sidecar container with configurable gateway image
	sidecar := &corev1.Container{
		Name:            configuration.GatewayContainerName,
		Image:           configuration.GatewayImage,
		ImagePullPolicy: configuration.GatewayImagePullPolicy,
		Ports: []corev1.ContainerPort{
			{
				ContainerPort: configuration.GatewayPort,
			},
		},
		Env:             envVars,
		SecurityContext: gatewaySecurityContext(pod),
		LivenessProbe:   gatewayLivenessProbe(configuration.GatewayPort),
	}
	if resources := buildResources(
		configuration.GatewayCPURequest,
		configuration.GatewayCPULimit,
		configuration.GatewayMemoryRequest,
		configuration.GatewayMemoryLimit,
	); hasResourceRequirements(resources) {
		sidecar.Resources = resources
	}

	// If TLS secret parameter provided, mount it at /tls
	// Track whether TLS secret is configured to augment container args later
	hasTLSSecret := false
	if tlsSecret, ok := helper.Parameters["gatewayTLSSecret"]; ok && tlsSecret != "" {
		// Append volume only if not already present
		found := false
		for _, v := range mutatedPod.Spec.Volumes {
			if v.Name == "gateway-tls" {
				found = true
				break
			}
		}
		if !found {
			mutatedPod.Spec.Volumes = append(mutatedPod.Spec.Volumes, corev1.Volume{
				Name: "gateway-tls",
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{SecretName: tlsSecret},
				},
			})
		}
		// Add mount to sidecar container
		sidecar.VolumeMounts = append(sidecar.VolumeMounts, corev1.VolumeMount{Name: "gateway-tls", MountPath: "/tls", ReadOnly: true})
		// Provide env vars for gateway to load the mounted certificate and key
		// Most gateway images respect CERT_PATH and KEY_FILE; keep TLS_CERT_DIR for backward-compat
		sidecar.Env = append(sidecar.Env,
			corev1.EnvVar{Name: "TLS_CERT_DIR", Value: "/tls"},
			corev1.EnvVar{Name: "CERT_PATH", Value: "/tls/tls.crt"},
			corev1.EnvVar{Name: "KEY_FILE", Value: "/tls/tls.key"},
		)
		// Mark that TLS secret is present so we can also pass explicit CLI args
		hasTLSSecret = true
		log.Printf("Injected TLS secret volume for gateway: %s", tlsSecret)
	}

	// Build base args and append TLS file args if a TLS secret is configured
	args := []string{"--start-pg", "false", "--pg-port", "5432"}
	// Check if the pod has the label replication_cluster_type=replica

	// Check if the pod has the label replication_cluster_type=replica or is not a local primary
	if mutatedPod.Labels["replication_cluster_type"] == "replica" || cluster.Status.TargetPrimary != mutatedPod.Name {
		args = append([]string{"--create-user", "false"}, args...)
	} else {
		args = append([]string{"--create-user", "true"}, args...)
	}
	if hasTLSSecret {
		// Pass cert and key via CLI args to align with emulator_entrypoint.sh interface
		args = append(args, "--cert-path", "/tls/tls.crt", "--key-file", "/tls/tls.key")
	}
	if configuration.GatewayArgs != nil {
		// A product-specific gateway supplies its own arguments; TLS material is
		// still mounted and advertised through the env vars above.
		args = configuration.GatewayArgs
	}
	sidecar.Args = args

	// Inject the sidecar container
	err = object.InjectPluginSidecar(mutatedPod, sidecar, false)
	if err != nil {
		return nil, err
	}

	// Inject OTel Collector sidecar when monitoring is enabled.
	// The sidecar is only injected when the operator passes otelCollectorImage
	// and otelConfigMapName parameters (i.e., monitoring.enabled is true).
	if configuration.OtelCollectorImage != "" && configuration.OtelConfigMapName != "" {
		log.Printf("Injecting OTel Collector sidecar with image: %s", configuration.OtelCollectorImage)

		// Add ConfigMap volume for operator-generated config files (static.yaml + dynamic.yaml)
		// Check for an existing volume so pod construction remains idempotent.
		otelVolFound := false
		for _, v := range mutatedPod.Spec.Volumes {
			if v.Name == "otel-config" {
				otelVolFound = true
				break
			}
		}
		if !otelVolFound {
			mutatedPod.Spec.Volumes = append(mutatedPod.Spec.Volumes, corev1.Volume{
				Name: "otel-config",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: configuration.OtelConfigMapName,
						},
					},
				},
			})
		}

		otelSidecar := newOtelCollectorSidecar(
			configuration.OtelCollectorImage,
			configuration.OtelPasswordSecret,
			podHasVolume(mutatedPod, dataVolumeName),
		)
		if resources := buildResources(
			configuration.OTelCPURequest,
			configuration.OTelCPULimit,
			configuration.OTelMemoryRequest,
			configuration.OTelMemoryLimit,
		); hasResourceRequirements(resources) {
			otelSidecar.Resources = resources
		}
		if goMemLimitEnv, ok := buildGoMemLimitEnv(configuration.OTelMemoryLimit); ok {
			otelSidecar.Env = append(otelSidecar.Env, goMemLimitEnv)
		}
		// Route the collector's OTLP exporter egress through the configured
		// outbound proxy. The collector's Go runtime reads these natively.
		otelSidecar.Env = append(otelSidecar.Env, proxyEnvVars(configuration)...)

		// Expose Prometheus metrics port when configured
		if configuration.PrometheusPort > 0 {
			otelSidecar.Ports = append(otelSidecar.Ports, corev1.ContainerPort{
				Name:          "prom-metrics",
				ContainerPort: configuration.PrometheusPort,
				Protocol:      corev1.ProtocolTCP,
			})
			// Add Prometheus scrape annotations for auto-discovery
			if mutatedPod.Annotations == nil {
				mutatedPod.Annotations = map[string]string{}
			}
			mutatedPod.Annotations["prometheus.io/scrape"] = "true"
			mutatedPod.Annotations["prometheus.io/port"] = fmt.Sprintf("%d", configuration.PrometheusPort)
			mutatedPod.Annotations["prometheus.io/path"] = "/metrics"

			// Add readiness probe for Prometheus endpoint
			otelSidecar.ReadinessProbe = &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/metrics",
						Port: intstr.FromInt32(configuration.PrometheusPort),
					},
				},
				InitialDelaySeconds: 5,
				PeriodSeconds:       10,
			}
		}

		err = object.InjectPluginSidecar(mutatedPod, otelSidecar, false)
		if err != nil {
			return nil, err
		}

		// Set OTel-related env vars on the gateway container so it can push its
		// own metrics (traces pipeline TBD) to the co-located OTel Collector
		// sidecar and so that every signal carries a per-pod service.instance.id
		// resource attribute. Only set when the sidecar is present to avoid
		// connection errors and resource-attribute drift.
		injectGatewayOTelEnv(mutatedPod, configuration.GatewayContainerName)

		log.Printf("OTel Collector sidecar injected successfully")
	}

	for key, value := range configuration.Labels {
		mutatedPod.Labels[key] = value
	}
	for key, value := range configuration.Annotations {
		mutatedPod.Annotations[key] = value
	}

	patch, err := object.CreatePatch(mutatedPod, pod)
	if err != nil {
		return nil, err
	}

	log.Printf("Generated patch: %s", string(patch))

	return &lifecycle.OperatorLifecycleResponse{
		JsonPatch: patch,
	}, nil
}

// gatewayContainerName is the default name of the gateway container that
// pushes OTLP metrics and traces to the co-located OTel Collector sidecar.
// Kept as a package-level constant so tests can reference it.
const gatewayContainerName = config.DefaultGatewayContainerName

func buildResources(cpuReq, cpuLim, memReq, memLim string) corev1.ResourceRequirements {
	var requests corev1.ResourceList
	var limits corev1.ResourceList

	addQuantity := func(list corev1.ResourceList, name corev1.ResourceName, value string) corev1.ResourceList {
		if value == "" {
			return list
		}
		quantity, err := resource.ParseQuantity(value)
		if err != nil {
			return list
		}
		if list == nil {
			list = corev1.ResourceList{}
		}
		list[name] = quantity
		return list
	}

	requests = addQuantity(requests, corev1.ResourceCPU, cpuReq)
	requests = addQuantity(requests, corev1.ResourceMemory, memReq)
	limits = addQuantity(limits, corev1.ResourceCPU, cpuLim)
	limits = addQuantity(limits, corev1.ResourceMemory, memLim)

	return corev1.ResourceRequirements{
		Requests: requests,
		Limits:   limits,
	}
}

func hasResourceRequirements(resources corev1.ResourceRequirements) bool {
	return len(resources.Requests) > 0 || len(resources.Limits) > 0
}

// proxyEnvVars returns the outbound proxy environment variables for the OTel
// Collector sidecar. Both the UPPERCASE and lowercase spellings are emitted:
// Go's http.ProxyFromEnvironment reads both and some libraries only check the
// lowercase form. Only non-empty values are included, so a pod gets no proxy
// env when the operator is not proxy-configured.
//
// The collector's OTLP exporter uses gRPC, which looks up the proxy with an
// https-scheme request and therefore reads only HTTPS_PROXY, even for plaintext
// connections. When only an HTTP proxy is configured, it is also used as the
// HTTPS proxy so the exporter does not silently bypass it.
func proxyEnvVars(cfg *config.Configuration) []corev1.EnvVar {
	httpsProxy := cfg.HTTPSProxy
	if httpsProxy == "" {
		httpsProxy = cfg.HTTPProxy
	}
	env := []corev1.EnvVar{}
	add := func(upper, lower, value string) {
		if value == "" {
			return
		}
		env = append(env,
			corev1.EnvVar{Name: upper, Value: value},
			corev1.EnvVar{Name: lower, Value: value},
		)
	}
	add("HTTP_PROXY", "http_proxy", cfg.HTTPProxy)
	add("HTTPS_PROXY", "https_proxy", httpsProxy)
	add("NO_PROXY", "no_proxy", cfg.NoProxy)
	return env
}

func buildGoMemLimitEnv(memoryLimit string) (corev1.EnvVar, bool) {
	if memoryLimit == "" {
		return corev1.EnvVar{}, false
	}

	quantity, err := resource.ParseQuantity(memoryLimit)
	if err != nil {
		return corev1.EnvVar{}, false
	}

	return corev1.EnvVar{
		Name:  "GOMEMLIMIT",
		Value: strconv.FormatInt(quantity.Value()*80/100, 10),
	}, true
}

// hardenedSecurityContext returns a container SecurityContext that satisfies
// the Kubernetes Pod Security Admission (PSA) "restricted" profile. It is
// applied to every sidecar this plugin injects (documentdb-gateway and
// otel-collector) so that DocumentDB cluster pods are admitted on clusters
// that enforce `pod-security.kubernetes.io/enforce=restricted` (e.g. GKE
// Autopilot, OpenShift, AKS with the Azure Policy security baseline).
//
// PSA requires these fields to be set per-container; pod-level inheritance
// does not satisfy the checks. This mirrors how CloudNativePG hardens its own
// built-in containers (see pkg/specs GetSecurityContext) and how the CNPG
// barman-cloud plugin hardens its injected sidecar.
//
// It deliberately does NOT pin RunAsUser/RunAsGroup: PSA "restricted" only
// requires RunAsNonRoot=true, not a specific UID. Each caller adds an explicit
// UID only where the image needs one (the gateway runs as 1000); third-party
// images such as otel-collector keep their own baked-in non-root user.
//
// readOnlyRootFilesystem is intentionally NOT set: it is not required by the
// PSA "restricted" profile, and the upstream gateway / OTel collector images
// have not been verified to run on a read-only root filesystem. It can be
// added later (with an emptyDir scratch mount) once validated, without
// affecting admission compliance.
func hardenedSecurityContext() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		RunAsNonRoot:             pointer.Bool(true),
		Privileged:               pointer.Bool(false),
		AllowPrivilegeEscalation: pointer.Bool(false),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}

// gatewayOTelEnvVars returns the OTel-related env vars that the sidecar
// injector adds to the gateway container so it can push metrics to the
// co-located OTel Collector sidecar.
//
// Per-pod attribution (k8s.pod.name) is added by the collector's resource
// processor on every exported metric, so we don't need to set
// OTEL_RESOURCE_ATTRIBUTES / service.instance.id here.
func gatewayOTelEnvVars() []corev1.EnvVar {
	return []corev1.EnvVar{
		{
			Name:  "OTEL_EXPORTER_OTLP_ENDPOINT",
			Value: "http://127.0.0.1:4317",
		},
		{
			// Required to enable the gateway's OTLP metrics exporter; the
			// pgmongo gateway gates OTel init off by default and checks this
			// env var (or a JSON TelemetryOptions block) at startup.
			Name:  "OTEL_METRICS_ENABLED",
			Value: "true",
		},
	}
}

// injectGatewayOTelEnv mutates `pod` to append OTel env vars to the gateway
// container, idempotently. Existing env vars with the same name are preserved
// (we don't overwrite) and missing ones are appended in declaration order.
//
// Idempotency keeps pod construction stable if a caller passes an already
// mutated pod. Container injection itself runs only for CREATE because
// Kubernetes forbids adding or removing containers from an existing pod.
func injectGatewayOTelEnv(pod *corev1.Pod, containerName string) {
	envs := gatewayOTelEnvVars()
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name != containerName {
			continue
		}
		existing := make(map[string]bool, len(pod.Spec.Containers[i].Env))
		for _, e := range pod.Spec.Containers[i].Env {
			existing[e.Name] = true
		}
		for _, e := range envs {
			if !existing[e.Name] {
				pod.Spec.Containers[i].Env = append(pod.Spec.Containers[i].Env, e)
			}
		}
		return
	}
}

// otelCollectorContainerName is the name of the injected OpenTelemetry
// Collector sidecar.
const otelCollectorContainerName = "otel-collector"

const otelMonitorRoleName = "otel_monitor"

// dataVolumeName is the CloudNativePG volume that holds PGDATA. CNPG mounts
// it at /var/lib/postgresql/data and keeps PGDATA in its pgdata subdirectory.
const dataVolumeName = "pgdata"

// otelDataVolumeMountPath is where the collector mounts the data volume. The
// hostmetrics filesystem scraper in the operator's collector config
// (operator/src/internal/otel/base_config.yaml) reports this mount point; keep
// the two paths equal.
const otelDataVolumeMountPath = "/var/lib/otel/pgdata"

// otelDataVolumeSubPath is the directory the collector mounts from the data
// volume. Kubelet creates it empty next to PGDATA, so statfs reports the
// volume's capacity and usage while no data files are visible.
const otelDataVolumeSubPath = "otel-statfs"

// podHasVolume reports whether the pod declares a volume with the given name.
func podHasVolume(pod *corev1.Pod, name string) bool {
	for _, v := range pod.Spec.Volumes {
		if v.Name == name {
			return true
		}
	}
	return false
}

// gatewayLivenessProbe restarts only the gateway container after it stops
// accepting TCP connections on port for about a minute; PostgreSQL keeps
// running. The first check waits 600 s because the gateway entrypoint waits up
// to that long for PostgreSQL before it opens its port.
//
// The gateway deliberately has no readiness or startup probe. Pod readiness
// covers every container, and a container with a startup probe is not ready
// until that probe succeeds, so either probe would remove PostgreSQL from the
// CNPG Services while the gateway is not listening and break replication.
func gatewayLivenessProbe(port int32) *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(port)},
		},
		InitialDelaySeconds: 600,
		PeriodSeconds:       10,
		TimeoutSeconds:      5,
		FailureThreshold:    6,
	}
}

// gatewaySecurityContext returns the SecurityContext for the documentdb-gateway
// sidecar: the shared PSA-restricted hardening, plus an explicit UID/GID of
// 1000 (the non-root user the gateway image is built to run as) when the pod
// pins its own user.
//
// CloudNativePG leaves the pod's securityContext unset where the cluster has
// SecurityContextConstraints (OpenShift; see GetPodSecurityContext in
// pkg/specs/pods.go), so that the platform assigns the UID from the
// namespace's range. A fixed UID on this sidecar makes the restricted-v2 SCC
// reject the whole pod there ("runAsUser: Invalid value: 1000: must be in the
// ranges: [...]"), so the gateway follows CloudNativePG's choice and runs as
// the assigned UID, like the postgres container beside it.
func gatewaySecurityContext(pod *corev1.Pod) *corev1.SecurityContext {
	sc := hardenedSecurityContext()
	if pod == nil || pod.Spec.SecurityContext == nil || pod.Spec.SecurityContext.RunAsUser == nil {
		return sc
	}
	sc.RunAsUser = pointer.Int64(1000)
	sc.RunAsGroup = pointer.Int64(1000)
	return sc
}

// newOtelCollectorSidecar builds the base OpenTelemetry Collector sidecar
// container (ports, scrape annotations and readiness probe are layered on by
// the caller). It carries the shared PSA-restricted SecurityContext without an
// explicit UID so the upstream collector image keeps its own baked-in non-root
// user (UID 10001); PSA "restricted" only requires runAsNonRoot, not a fixed
// UID.
//
// When mountDataVolume is true, the container also mounts the data volume
// read-only on an empty subPath so the hostmetrics filesystem scraper can
// report the volume's usage.
func newOtelCollectorSidecar(image, passwordSecret string, mountDataVolume bool) *corev1.Container {
	container := &corev1.Container{
		Name:  otelCollectorContainerName,
		Image: image,
		Args: []string{
			"--config=file:/config/static.yaml",
			"--config=file:/config/dynamic.yaml",
		},
		Env: []corev1.EnvVar{
			{
				Name: "POD_NAME",
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: "metadata.name",
					},
				},
			},
			{
				Name:  "PGUSER",
				Value: otelMonitorRoleName,
			},
		},
		VolumeMounts: []corev1.VolumeMount{
			{
				Name:      "otel-config",
				MountPath: "/config",
				ReadOnly:  true,
			},
		},
		SecurityContext: hardenedSecurityContext(),
	}
	if passwordSecret != "" {
		container.Env = append(container.Env, corev1.EnvVar{
			Name: "PGPASSWORD",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: passwordSecret},
					Key:                  "password",
				},
			},
		})
	}
	if mountDataVolume {
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
			Name:      dataVolumeName,
			MountPath: otelDataVolumeMountPath,
			SubPath:   otelDataVolumeSubPath,
			ReadOnly:  true,
		})
	}
	return container
}
