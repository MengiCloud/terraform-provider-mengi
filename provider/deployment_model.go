package provider

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// deploymentModel is a deployment as the mengi_deployment resource and data
// source show it. The API reads every setting back as it was sent, so the
// state a response gives equals the plan the request came from.
type deploymentModel struct {
	ID                    types.String          `tfsdk:"id"`
	Name                  types.String          `tfsdk:"name"`
	ClusterID             types.String          `tfsdk:"cluster_id"`
	OrganizationID        types.String          `tfsdk:"organization_id"`
	DeploymentType        types.String          `tfsdk:"deployment_type"`
	DockerImage           types.String          `tfsdk:"docker_image"`
	ContainerPort         types.Int64           `tfsdk:"container_port"`
	Replicas              types.Int64           `tfsdk:"replicas"`
	CPURequest            types.Float64         `tfsdk:"cpu_request"`
	MemoryRequestMB       types.Int64           `tfsdk:"memory_request_mb"`
	StorageSizeGB         types.Int64           `tfsdk:"storage_size_gb"`
	Command               []types.String        `tfsdk:"command"`
	Args                  []types.String        `tfsdk:"args"`
	EnvironmentVariables  []envVarModel         `tfsdk:"environment_variables"`
	Volumes               []volumeModel         `tfsdk:"volumes"`
	HealthChecks          *healthChecksModel    `tfsdk:"health_checks"`
	AdditionalPorts       []additionalPortModel `tfsdk:"additional_ports"`
	Backups               *backupsModel         `tfsdk:"backups"`
	CustomDomain          types.String          `tfsdk:"custom_domain"`
	CustomDomainTarget    types.String          `tfsdk:"custom_domain_target"`
	HTTPSRedirect         types.Bool            `tfsdk:"https_redirect"`
	FailoverHealthRoute   types.Bool            `tfsdk:"failover_health_route"`
	HelmIngressValues     types.Bool            `tfsdk:"helm_ingress_values"`
	HelmRepoURL           types.String          `tfsdk:"helm_repo_url"`
	HelmChartName         types.String          `tfsdk:"helm_chart_name"`
	HelmChartVersion      types.String          `tfsdk:"helm_chart_version"`
	CustomValuesYAML      types.String          `tfsdk:"custom_values_yaml"`
	ImageUpdateStrategy   types.String          `tfsdk:"image_update_strategy"`
	ImageUpdateConstraint types.String          `tfsdk:"image_update_constraint"`
	ImageAllowTags        types.String          `tfsdk:"image_allow_tags"`
	ImageIgnoreTags       types.String          `tfsdk:"image_ignore_tags"`
	RunAsUID              types.Int64           `tfsdk:"run_as_uid"`
	Status                types.String          `tfsdk:"status"`
	EndpointURL           types.String          `tfsdk:"endpoint_url"`
}

type envVarModel struct {
	Name      types.String `tfsdk:"name"`
	Value     types.String `tfsdk:"value"`
	SecretRef types.String `tfsdk:"secret_ref"`
}

type volumeModel struct {
	Path    types.String `tfsdk:"path"`
	SizeGB  types.Int64  `tfsdk:"size_gb"`
	Purpose types.String `tfsdk:"purpose"`
}

type healthChecksModel struct {
	Liveness  *probeModel `tfsdk:"liveness"`
	Readiness *probeModel `tfsdk:"readiness"`
	Startup   *probeModel `tfsdk:"startup"`
}

type probeModel struct {
	Enabled             types.Bool   `tfsdk:"enabled"`
	Type                types.String `tfsdk:"type"`
	Path                types.String `tfsdk:"path"`
	InitialDelaySeconds types.Int64  `tfsdk:"initial_delay_seconds"`
	PeriodSeconds       types.Int64  `tfsdk:"period_seconds"`
	TimeoutSeconds      types.Int64  `tfsdk:"timeout_seconds"`
	FailureThreshold    types.Int64  `tfsdk:"failure_threshold"`
}

type additionalPortModel struct {
	Port     types.Int64  `tfsdk:"port"`
	Name     types.String `tfsdk:"name"`
	Protocol types.String `tfsdk:"protocol"`
}

type backupsModel struct {
	Enabled       types.Bool   `tfsdk:"enabled"`
	Schedule      types.String `tfsdk:"schedule"`
	RetentionDays types.Int64  `tfsdk:"retention_days"`
}

// The API's defaults. The schema sends them, so a setting reads back as it
// was planned; a response that leaves a nested one out means the same.
const (
	defaultDeploymentType      = "docker"
	defaultContainerPort       = 8080
	defaultReplicas            = 1
	defaultCPURequest          = 0.5
	defaultMemoryRequestMB     = 512
	defaultImageUpdateStrategy = "disabled"
	defaultVolumeSizeGB        = 10
	defaultProbeEnabled        = true
	defaultBackupsEnabled      = false
	defaultBackupSchedule      = "daily"
	defaultBackupRetentionDays = 7
)

// updateRequest is the whole desired state: a setting the configuration
// leaves out is sent as null, which the API reads as "clear it".
func (m deploymentModel) updateRequest() client.DeploymentUpdate {
	return client.DeploymentUpdate{
		Name:                  nullableString(m.Name),
		DockerImage:           nullableString(m.DockerImage),
		ContainerPort:         nullableInt(m.ContainerPort),
		Replicas:              nullableInt(m.Replicas),
		CpuRequest:            nullableFloat(m.CPURequest),
		MemoryRequestMb:       nullableInt(m.MemoryRequestMB),
		StorageSizeGb:         nullableInt(m.StorageSizeGB),
		Command:               listRequest(m.Command, types.String.ValueString),
		Args:                  listRequest(m.Args, types.String.ValueString),
		EnvironmentVariables:  listRequest(m.EnvironmentVariables, envVarModel.request),
		Volumes:               listRequest(m.Volumes, volumeModel.request),
		HealthChecks:          objectRequest(m.HealthChecks, healthChecksModel.request),
		AdditionalPorts:       listRequest(m.AdditionalPorts, additionalPortModel.request),
		Backups:               objectRequest(m.Backups, backupsModel.request),
		CustomDomain:          nullableString(m.CustomDomain),
		CustomDomainTarget:    nullableString(m.CustomDomainTarget),
		HttpsRedirect:         nullableBool(m.HTTPSRedirect),
		FailoverHealthRoute:   nullableBool(m.FailoverHealthRoute),
		HelmIngressValues:     nullableBool(m.HelmIngressValues),
		HelmChartVersion:      nullableString(m.HelmChartVersion),
		CustomValuesYaml:      nullableString(m.CustomValuesYAML),
		ImageUpdateStrategy:   nullableString(m.ImageUpdateStrategy),
		ImageUpdateConstraint: nullableString(m.ImageUpdateConstraint),
		ImageAllowTags:        nullableString(m.ImageAllowTags),
		ImageIgnoreTags:       nullableString(m.ImageIgnoreTags),
		RunAsUid:              nullableInt(m.RunAsUID),
	}
}

// createRequest is updateRequest plus what only a create sets: the cluster,
// the type and the chart, which a change of replaces the deployment.
func (m deploymentModel) createRequest() (client.DeploymentCreate, error) {
	clusterID, err := uuid.Parse(m.ClusterID.ValueString())
	if err != nil {
		return client.DeploymentCreate{}, fmt.Errorf("cluster_id %q is not a UUID", m.ClusterID.ValueString())
	}
	deploymentType := m.DeploymentType.ValueString()
	u := m.updateRequest()
	return client.DeploymentCreate{
		ClusterId:             clusterID,
		Name:                  m.Name.ValueString(),
		DeploymentType:        &deploymentType,
		HelmRepoUrl:           nullableString(m.HelmRepoURL),
		HelmChartName:         nullableString(m.HelmChartName),
		DockerImage:           u.DockerImage,
		ContainerPort:         u.ContainerPort,
		Replicas:              u.Replicas,
		CpuRequest:            u.CpuRequest,
		MemoryRequestMb:       u.MemoryRequestMb,
		StorageSizeGb:         u.StorageSizeGb,
		Command:               u.Command,
		Args:                  u.Args,
		EnvironmentVariables:  u.EnvironmentVariables,
		Volumes:               u.Volumes,
		HealthChecks:          u.HealthChecks,
		AdditionalPorts:       u.AdditionalPorts,
		Backups:               u.Backups,
		CustomDomain:          u.CustomDomain,
		CustomDomainTarget:    u.CustomDomainTarget,
		HttpsRedirect:         u.HttpsRedirect,
		FailoverHealthRoute:   u.FailoverHealthRoute,
		HelmIngressValues:     u.HelmIngressValues,
		HelmChartVersion:      u.HelmChartVersion,
		CustomValuesYaml:      u.CustomValuesYaml,
		ImageUpdateStrategy:   u.ImageUpdateStrategy,
		ImageUpdateConstraint: u.ImageUpdateConstraint,
		ImageAllowTags:        u.ImageAllowTags,
		ImageIgnoreTags:       u.ImageIgnoreTags,
		RunAsUid:              u.RunAsUid,
	}, nil
}

// deploymentFromAPI is the deployment a response describes.
func deploymentFromAPI(d *client.DeploymentResponse) deploymentModel {
	deploymentType := stringValue(d.DeploymentType)
	if deploymentType.IsNull() {
		// Deployments from before the type existed run images.
		deploymentType = types.StringValue(defaultDeploymentType)
	}
	return deploymentModel{
		ID:                    types.StringValue(d.Id.String()),
		Name:                  types.StringValue(d.Name),
		ClusterID:             types.StringValue(d.ClusterId.String()),
		OrganizationID:        uuidString(d.OrganizationId),
		DeploymentType:        deploymentType,
		DockerImage:           stringValue(d.DockerImage),
		ContainerPort:         intValue(d.ContainerPort),
		Replicas:              intValue(d.Replicas),
		CPURequest:            floatValue(d.CpuRequest),
		MemoryRequestMB:       intValue(d.MemoryRequestMb),
		StorageSizeGB:         intValue(d.StorageSizeGb),
		Command:               listValue(d.Command, types.StringValue),
		Args:                  listValue(d.Args, types.StringValue),
		EnvironmentVariables:  listValue(d.EnvironmentVariables, envVarFromAPI),
		Volumes:               listValue(d.Volumes, volumeFromAPI),
		HealthChecks:          healthChecksValue(d.HealthChecks),
		AdditionalPorts:       listValue(d.AdditionalPorts, additionalPortFromAPI),
		Backups:               objectValue(d.Backups, backupsFromAPI),
		CustomDomain:          stringValue(d.CustomDomain),
		CustomDomainTarget:    stringValue(d.CustomDomainTarget),
		HTTPSRedirect:         boolValue(d.HttpsRedirect),
		FailoverHealthRoute:   boolValue(d.FailoverHealthRoute),
		HelmIngressValues:     boolValue(d.HelmIngressValues),
		HelmRepoURL:           stringValue(d.HelmRepoUrl),
		HelmChartName:         stringValue(d.HelmChartName),
		HelmChartVersion:      stringValue(d.HelmChartVersion),
		CustomValuesYAML:      stringValue(d.CustomValuesYaml),
		ImageUpdateStrategy:   stringValue(d.ImageUpdateStrategy),
		ImageUpdateConstraint: stringValue(d.ImageUpdateConstraint),
		ImageAllowTags:        stringValue(d.ImageAllowTags),
		ImageIgnoreTags:       stringValue(d.ImageIgnoreTags),
		RunAsUID:              intValue(d.RunAsUid),
		Status:                types.StringValue(string(d.Status)),
		EndpointURL:           stringValue(d.EndpointUrl),
	}
}

func (e envVarModel) request() client.EnvironmentVariable {
	return client.EnvironmentVariable{
		Name:      e.Name.ValueString(),
		Value:     nullableString(e.Value),
		SecretRef: nullableString(e.SecretRef),
	}
}

func envVarFromAPI(e client.EnvironmentVariable) envVarModel {
	return envVarModel{
		Name:      types.StringValue(e.Name),
		Value:     stringValue(e.Value),
		SecretRef: stringValue(e.SecretRef),
	}
}

func (v volumeModel) request() client.VolumeConfig {
	size := int(v.SizeGB.ValueInt64())
	return client.VolumeConfig{Path: v.Path.ValueString(), SizeGb: &size, Purpose: nullableString(v.Purpose)}
}

func volumeFromAPI(v client.VolumeConfig) volumeModel {
	size := defaultVolumeSizeGB
	if v.SizeGb != nil {
		size = *v.SizeGb
	}
	return volumeModel{
		Path:    types.StringValue(v.Path),
		SizeGB:  types.Int64Value(int64(size)),
		Purpose: stringValue(v.Purpose),
	}
}

func (h healthChecksModel) request() client.HealthChecksConfig {
	return client.HealthChecksConfig{
		Liveness:  objectRequest(h.Liveness, probeModel.request),
		Readiness: objectRequest(h.Readiness, probeModel.request),
		Startup:   objectRequest(h.Startup, probeModel.request),
	}
}

// healthChecksValue reads health checks without any check as null, as the
// schema refuses an empty object.
func healthChecksValue(n nullable.Nullable[client.HealthChecksConfig]) *healthChecksModel {
	h := objectValue(n, healthChecksFromAPI)
	if h == nil || (h.Liveness == nil && h.Readiness == nil && h.Startup == nil) {
		return nil
	}
	return h
}

func healthChecksFromAPI(h client.HealthChecksConfig) healthChecksModel {
	return healthChecksModel{
		Liveness:  objectValue(h.Liveness, probeFromAPI),
		Readiness: objectValue(h.Readiness, probeFromAPI),
		Startup:   objectValue(h.Startup, probeFromAPI),
	}
}

func (p probeModel) request() client.HealthCheckProbe {
	enabled := p.Enabled.ValueBool()
	return client.HealthCheckProbe{
		Enabled:             &enabled,
		Type:                nullableEnum[client.HealthCheckProbeType](p.Type),
		Path:                nullableString(p.Path),
		InitialDelaySeconds: nullableInt(p.InitialDelaySeconds),
		PeriodSeconds:       nullableInt(p.PeriodSeconds),
		TimeoutSeconds:      nullableInt(p.TimeoutSeconds),
		FailureThreshold:    nullableInt(p.FailureThreshold),
	}
}

func probeFromAPI(p client.HealthCheckProbe) probeModel {
	enabled := defaultProbeEnabled
	if p.Enabled != nil {
		enabled = *p.Enabled
	}
	return probeModel{
		Enabled:             types.BoolValue(enabled),
		Type:                enumValue(p.Type),
		Path:                stringValue(p.Path),
		InitialDelaySeconds: intValue(p.InitialDelaySeconds),
		PeriodSeconds:       intValue(p.PeriodSeconds),
		TimeoutSeconds:      intValue(p.TimeoutSeconds),
		FailureThreshold:    intValue(p.FailureThreshold),
	}
}

func (a additionalPortModel) request() client.AdditionalPort {
	return client.AdditionalPort{
		Port:     int(a.Port.ValueInt64()),
		Name:     nullableString(a.Name),
		Protocol: nullableEnum[client.AdditionalPortProtocol](a.Protocol),
	}
}

func additionalPortFromAPI(a client.AdditionalPort) additionalPortModel {
	return additionalPortModel{
		Port:     types.Int64Value(int64(a.Port)),
		Name:     stringValue(a.Name),
		Protocol: enumValue(a.Protocol),
	}
}

func (b backupsModel) request() client.BackupsConfig {
	enabled := b.Enabled.ValueBool()
	schedule := client.BackupsConfigSchedule(b.Schedule.ValueString())
	retention := int(b.RetentionDays.ValueInt64())
	return client.BackupsConfig{Enabled: &enabled, Schedule: &schedule, RetentionDays: &retention}
}

func backupsFromAPI(b client.BackupsConfig) backupsModel {
	enabled, schedule, retention := defaultBackupsEnabled, defaultBackupSchedule, defaultBackupRetentionDays
	if b.Enabled != nil {
		enabled = *b.Enabled
	}
	if b.Schedule != nil {
		schedule = string(*b.Schedule)
	}
	if b.RetentionDays != nil {
		retention = *b.RetentionDays
	}
	return backupsModel{
		Enabled:       types.BoolValue(enabled),
		Schedule:      types.StringValue(schedule),
		RetentionDays: types.Int64Value(int64(retention)),
	}
}

// Nested values: a nil slice or pointer is an attribute the configuration
// leaves out, sent as null and read back from an absent setting. An empty
// list reads as null too: the schema refuses an empty one, so a deployment
// whose API record has one still imports without a diff.

func listRequest[M, T any](items []M, convert func(M) T) nullable.Nullable[[]T] {
	if items == nil {
		return nullable.NewNullNullable[[]T]()
	}
	out := make([]T, len(items))
	for i, item := range items {
		out[i] = convert(item)
	}
	return nullable.NewNullableWithValue(out)
}

func listValue[T, M any](n nullable.Nullable[[]T], convert func(T) M) []M {
	items, err := n.Get()
	if err != nil || len(items) == 0 {
		return nil
	}
	out := make([]M, len(items))
	for i, item := range items {
		out[i] = convert(item)
	}
	return out
}

func objectRequest[M, T any](item *M, convert func(M) T) nullable.Nullable[T] {
	if item == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(convert(*item))
}

func objectValue[T, M any](n nullable.Nullable[T], convert func(T) M) *M {
	item, err := n.Get()
	if err != nil {
		return nil
	}
	out := convert(item)
	return &out
}
