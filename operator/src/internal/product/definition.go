// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"reflect"
	"strconv"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	dbv1 "github.com/documentdb/documentdb-operator/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Definition selects data and identity for the common API and adapter.
// A definition never supplies controller, admission or adapter callbacks.
type Definition struct {
	APIVersion string         `json:"apiVersion"`
	API        ResourceAPI    `json:"api"`
	Profile    ProductProfile `json:"profile"`
	Images     Images         `json:"images"`
	Postgres   Postgres       `json:"postgres"`
	Topology   Topology       `json:"topology"`
	Policy     Policy         `json:"policy"`
	Endpoint   EndpointFormat `json:"endpoint"`
}

type ResourceAPI struct {
	Group   string `json:"group"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
	Plural  string `json:"plural"`
}

type Policy struct {
	LocalDevelopment bool   `json:"localDevelopment"`
	MinimumInstances int    `json:"minimumInstances"`
	PinnedCatalog    string `json:"pinnedCatalog,omitempty"`
}

type EndpointFormat struct {
	Template   string `json:"template"`
	ServiceDNS bool   `json:"serviceDNS"`
}

func LoadDefinition(path string) (*Definition, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open product definition: %w", err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var definition Definition
	if err := decoder.Decode(&definition); err != nil {
		return nil, fmt.Errorf("decode product definition: %w", err)
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("product definition must contain exactly one JSON object")
	}
	if err := definition.Validate(); err != nil {
		return nil, err
	}
	return &definition, nil
}

func (d *Definition) Validate() error {
	if d.APIVersion != "operator.documentdb.io/product-definition/v1alpha1" {
		return fmt.Errorf("unsupported product-definition apiVersion %q", d.APIVersion)
	}
	if len(validation.IsDNS1123Subdomain(d.API.Group)) != 0 ||
		len(validation.IsDNS1035Label(d.API.Version)) != 0 ||
		len(validation.IsDNS1035Label(d.API.Plural)) != 0 || d.API.Kind == "" ||
		len(validation.IsCIdentifier(d.API.Kind)) != 0 {
		return fmt.Errorf("product definition requires valid group/version/kind/plural")
	}
	if d.Profile.Naming.Domain != d.API.Group || d.Profile.Naming.Kind != d.API.Kind {
		return fmt.Errorf("profile naming must match the shared API identity")
	}
	if d.API.Kind == "Backup" || d.API.Kind == "ScheduledBackup" ||
		strings.HasSuffix(d.API.Kind, "List") || d.API.Plural == "backups" || d.API.Plural == "scheduledbackups" {
		return fmt.Errorf("cluster identity conflicts with shared backup/list API types")
	}
	for _, entry := range []struct{ name, value string }{
		{"profile.Name", d.Profile.Name},
		{"profile.Postgres.Extension.Name", d.Profile.Postgres.Extension.Name},
		{"profile.Naming.ServicePrefix", d.Profile.Naming.ServicePrefix},
		{"profile.Naming.OperatorName", d.Profile.Naming.OperatorName},
		{"profile.Naming.MetricClusterAttribute", d.Profile.Naming.MetricClusterAttribute},
		{"profile.Naming.HealthMetricName", d.Profile.Naming.HealthMetricName},
		{"profile.DefaultCredentialSecret", d.Profile.DefaultCredentialSecret},
		{"profile.SidecarInjectorPlugin", d.Profile.SidecarInjectorPlugin},
		{"images.Postgres", d.Images.Postgres},
		{"images.PostgresExtension", d.Images.PostgresExtension},
		{"images.Gateway", d.Images.Gateway},
		{"endpoint.template", d.Endpoint.Template},
		{"profile.Gateway.UsernameEnv", d.Profile.Gateway.UsernameEnv},
		{"profile.Gateway.PasswordEnv", d.Profile.Gateway.PasswordEnv},
	} {
		if strings.TrimSpace(entry.value) == "" {
			return fmt.Errorf("product definition requires %s", entry.name)
		}
	}
	if len(d.Profile.Naming.ServicePrefix) >= 55 ||
		len(validation.IsDNS1123Label(d.Profile.Naming.ServicePrefix+"a")) != 0 {
		return fmt.Errorf("service prefix must be DNS-safe and shorter than 55 characters")
	}
	if d.Profile.Gateway.Port < 1 || d.Profile.Gateway.Port > 65535 ||
		len(validation.IsDNS1123Label(d.Profile.Gateway.ContainerName)) != 0 ||
		d.Profile.Gateway.Args == nil {
		return fmt.Errorf("gateway requires an explicit valid container name, port and argument array")
	}
	if len(d.Profile.Postgres.PgHBA) == 0 || len(d.Profile.Postgres.BootstrapSQL) == 0 ||
		len(d.Profile.Postgres.Extension.DynamicLibraryPath) == 0 ||
		len(d.Profile.Postgres.Extension.ExtensionControlPath) == 0 {
		return fmt.Errorf("PostgreSQL HBA, bootstrap and extension paths must be explicit")
	}
	if d.Policy.MinimumInstances < 1 || d.Policy.MinimumInstances > dbv1.MaxInstancesPerNode {
		return fmt.Errorf("minimumInstances must be between 1 and %d, matching the shared API", dbv1.MaxInstancesPerNode)
	}
	if d.Images.Combined != "" || d.Topology.Instances != 0 {
		return fmt.Errorf("definitions require split images; instance counts belong in the shared cluster resource")
	}
	if d.Policy.PinnedCatalog != "" && !d.Policy.LocalDevelopment {
		return fmt.Errorf("non-upgrading pinned catalog policy requires explicit localDevelopment")
	}
	if (d.Postgres.UID == nil) != (d.Postgres.GID == nil) ||
		(d.Postgres.UID != nil && (*d.Postgres.UID <= 0 || *d.Postgres.GID <= 0)) {
		return fmt.Errorf("PostgreSQL UID/GID must be supplied together and be non-root")
	}
	if err := d.ValidateAffinity(d.Topology.Affinity); err != nil {
		return err
	}
	if !strings.Contains(d.Endpoint.Template, "{address}") {
		return fmt.Errorf("endpoint template must contain {address}")
	}
	return nil
}

// ValidateAffinity checks the effective scheduling contract, not just its type.
func (d *Definition) ValidateAffinity(affinity cnpgv1.AffinityConfiguration) error {
	if !d.Policy.LocalDevelopment &&
		(affinity.EnablePodAntiAffinity == nil || !*affinity.EnablePodAntiAffinity || affinity.PodAntiAffinityType != "required") {
		return fmt.Errorf("non-local definitions require explicitly enabled, required pod anti-affinity")
	}
	return nil
}

func (d *Definition) GroupVersion() schema.GroupVersion {
	return schema.GroupVersion{Group: d.API.Group, Version: d.API.Version}
}

// AddToScheme binds the same shared Go API/schema to the selected product identity.
func (d *Definition) AddToScheme(scheme *runtime.Scheme) error {
	gv := d.GroupVersion()
	for kind, object := range map[string]runtime.Object{
		d.API.Kind: &dbv1.DocumentDB{}, d.API.Kind + "List": &dbv1.DocumentDBList{},
		"Backup": &dbv1.Backup{}, "BackupList": &dbv1.BackupList{},
		"ScheduledBackup": &dbv1.ScheduledBackup{}, "ScheduledBackupList": &dbv1.ScheduledBackupList{},
	} {
		scheme.AddKnownTypeWithName(gv.WithKind(kind), object)
	}
	metav1.AddToGroupVersion(scheme, gv)
	return nil
}

func (a DocumentDBAdapter) applyDefinition(intent ClusterIntent, db *dbv1.DocumentDB) ClusterIntent {
	if a.Definition == nil {
		return intent
	}
	d := a.Definition
	pg := d.Postgres
	if intent.Postgres.UID != nil {
		pg.UID = intent.Postgres.UID
	}
	if intent.Postgres.GID != nil {
		pg.GID = intent.Postgres.GID
	}
	pg.Parameters = maps.Clone(d.Postgres.Parameters)
	for key, value := range intent.Postgres.Parameters {
		if pg.Parameters == nil {
			pg.Parameters = make(map[string]string)
		}
		pg.Parameters[key] = value
	}
	pg.PostInitSQL = append(append([]string(nil), d.Postgres.PostInitSQL...), intent.Postgres.PostInitSQL...)
	if intent.Postgres.LogLevel != "" {
		pg.LogLevel = intent.Postgres.LogLevel
	}
	if intent.Postgres.StopDelay != 0 {
		pg.StopDelay = intent.Postgres.StopDelay
	}
	intent.Postgres = pg
	if reflect.DeepEqual(db.Spec.Affinity, Topology{}.Affinity) {
		intent.Topology.Affinity = d.Topology.Affinity
	}
	intent.Images = d.Images
	if db.Spec.Image != nil {
		if db.Spec.Image.Postgres != "" {
			intent.Images.Postgres = db.Spec.Image.Postgres
		}
		if db.Spec.Image.DocumentDB != "" {
			intent.Images.PostgresExtension = db.Spec.Image.DocumentDB
		}
		if db.Spec.Image.Gateway != "" {
			intent.Images.Gateway = db.Spec.Image.Gateway
		}
	}
	if db.Spec.ImagePullSecrets != nil {
		intent.Images.PullSecrets = db.Spec.ImagePullSecrets
	}
	intent.Images.Combined = ""
	return intent
}

func (d *Definition) endpoint(db *dbv1.DocumentDB, host string, port int32) string {
	if d.Endpoint.ServiceDNS && db.Spec.ExposeViaService.ServiceType == "ClusterIP" {
		service := db.Annotations[d.Profile.Naming.ServiceNameAnnotation()]
		if service == "" {
			service = d.Profile.Naming.ServiceName(db.Name)
		}
		host = service + "." + db.Namespace + ".svc"
	}
	return strings.ReplaceAll(d.Endpoint.Template, "{address}", net.JoinHostPort(host, strconv.Itoa(int(port))))
}
