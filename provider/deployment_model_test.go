package provider

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// minimalDeployment is the plan for a configuration that sets only name,
// cluster_id and docker_image: the schema fills in the defaults.
func minimalDeployment() deploymentModel {
	return deploymentModel{
		ID:                  types.StringUnknown(),
		Name:                types.StringValue("web"),
		ClusterID:           types.StringValue(testClusterID),
		OrganizationID:      types.StringUnknown(),
		DeploymentType:      types.StringValue("docker"),
		DockerImage:         types.StringValue("nginx:1.27"),
		ContainerPort:       types.Int64Value(8080),
		Replicas:            types.Int64Value(1),
		CPURequest:          types.Float64Value(0.5),
		MemoryRequestMB:     types.Int64Value(512),
		ImageUpdateStrategy: types.StringValue("disabled"),
		Status:              types.StringUnknown(),
		EndpointURL:         types.StringUnknown(),
	}
}

// fullDeployment sets every setting there is.
func fullDeployment() deploymentModel {
	m := minimalDeployment()
	m.StorageSizeGB = types.Int64Value(20)
	m.Command = []types.String{types.StringValue("sh"), types.StringValue("-c")}
	m.Args = []types.String{types.StringValue("exec server")}
	m.EnvironmentVariables = []envVarModel{
		{Name: types.StringValue("LOG_LEVEL"), Value: types.StringValue("info"), SecretRef: types.StringNull()},
		{Name: types.StringValue("DB_PASSWORD"), Value: types.StringNull(), SecretRef: types.StringValue("DB_PASSWORD")},
	}
	m.Volumes = []volumeModel{{Path: types.StringValue("/data"), SizeGB: types.Int64Value(10), Purpose: types.StringValue("uploads")}}
	m.HealthChecks = &healthChecksModel{Liveness: &probeModel{
		Enabled:             types.BoolValue(true),
		Type:                types.StringValue("http"),
		Path:                types.StringValue("/healthz"),
		InitialDelaySeconds: types.Int64Value(5),
		PeriodSeconds:       types.Int64Null(),
		TimeoutSeconds:      types.Int64Null(),
		FailureThreshold:    types.Int64Value(3),
	}}
	m.AdditionalPorts = []additionalPortModel{{Port: types.Int64Value(9090), Name: types.StringValue("metrics"), Protocol: types.StringNull()}}
	m.Backups = &backupsModel{Enabled: types.BoolValue(false), Schedule: types.StringValue("daily"), RetentionDays: types.Int64Value(7)}
	m.CustomDomain = types.StringValue("app.example.com")
	m.CustomDomainTarget = types.StringValue("203.0.113.7")
	m.HTTPSRedirect = types.BoolValue(false)
	m.FailoverHealthRoute = types.BoolValue(true)
	m.ImageUpdateStrategy = types.StringValue("semver")
	m.ImageUpdateConstraint = types.StringValue("~1.27")
	m.ImageAllowTags = types.StringValue(`^1\.`)
	m.ImageIgnoreTags = types.StringValue("-rc")
	m.RunAsUID = types.Int64Value(1000)
	return m
}

func jsonOf(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func parseJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDeploymentCreateRequest(t *testing.T) {
	body, err := fullDeployment().createRequest()
	if err != nil {
		t.Fatal(err)
	}
	want := parseJSON(t, `{
		"cluster_id": "`+testClusterID+`", "name": "web", "deployment_type": "docker",
		"helm_repo_url": null, "helm_chart_name": null, "helm_chart_version": null, "custom_values_yaml": null,
		"helm_ingress_values": null,
		"docker_image": "nginx:1.27", "container_port": 8080, "replicas": 1, "cpu_request": 0.5,
		"memory_request_mb": 512, "storage_size_gb": 20,
		"command": ["sh", "-c"], "args": ["exec server"],
		"environment_variables": [
			{"name": "LOG_LEVEL", "value": "info", "secret_ref": null},
			{"name": "DB_PASSWORD", "value": null, "secret_ref": "DB_PASSWORD"}],
		"volumes": [{"path": "/data", "sizeGb": 10, "purpose": "uploads"}],
		"health_checks": {"liveness": {"enabled": true, "type": "http", "path": "/healthz",
			"initial_delay_seconds": 5, "period_seconds": null, "timeout_seconds": null, "failure_threshold": 3},
			"readiness": null, "startup": null},
		"additional_ports": [{"port": 9090, "name": "metrics", "protocol": null}],
		"backups": {"enabled": false, "schedule": "daily", "retention_days": 7},
		"custom_domain": "app.example.com", "custom_domain_target": "203.0.113.7",
		"https_redirect": false, "failover_health_route": true,
		"image_update_strategy": "semver", "image_update_constraint": "~1.27",
		"image_allow_tags": "^1\\.", "image_ignore_tags": "-rc", "run_as_uid": 1000}`)
	if got := jsonOf(t, body); !reflect.DeepEqual(got, want) {
		t.Errorf("create request\n got %v\nwant %v", got, want)
	}
}

// A setting removed from the configuration is sent as null, which the API
// reads as "clear it"; left out, the API would keep it.
func TestDeploymentUpdateRequestClearsRemovedSettings(t *testing.T) {
	m := minimalDeployment()
	m.ID = types.StringValue("0b5f6a39-5d0e-4b8e-8a43-7c1d2e3f4a5b")
	want := parseJSON(t, `{
		"name": "web", "docker_image": "nginx:1.27", "container_port": 8080, "replicas": 1,
		"cpu_request": 0.5, "memory_request_mb": 512, "image_update_strategy": "disabled",
		"storage_size_gb": null, "command": null, "args": null, "environment_variables": null, "volumes": null,
		"health_checks": null, "additional_ports": null, "backups": null, "custom_domain": null, "custom_domain_target": null,
		"https_redirect": null, "failover_health_route": null, "helm_ingress_values": null,
		"helm_chart_version": null, "custom_values_yaml": null, "image_update_constraint": null,
		"image_allow_tags": null, "image_ignore_tags": null, "run_as_uid": null}`)
	if got := jsonOf(t, m.updateRequest()); !reflect.DeepEqual(got, want) {
		t.Errorf("update request\n got %v\nwant %v", got, want)
	}
}

// apiStores answers a create the way the API does: each setting read back
// as it was sent, without the nulls (an absent setting reads as null).
func apiStores(t *testing.T, request any, status string) *client.DeploymentResponse {
	t.Helper()
	stored := dropNulls(jsonOf(t, request)).(map[string]any)
	stored["id"] = "0b5f6a39-5d0e-4b8e-8a43-7c1d2e3f4a5b"
	stored["user_id"] = "1c2d3e4f-5a6b-4c7d-8e9f-0a1b2c3d4e5f"
	stored["organization_id"] = "2d3e4f5a-6b7c-4d8e-9f0a-1b2c3d4e5f6a"
	stored["app_type"] = "container"
	stored["status"] = status
	stored["endpoint_url"] = "https://web.apps.example.com"
	stored["created_at"] = "2026-12-10T09:00:00Z"
	stored["updated_at"] = "2026-12-10T09:00:00Z"
	b, _ := json.Marshal(stored)
	var d client.DeploymentResponse
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return &d
}

func dropNulls(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			if item == nil {
				delete(v, k)
			} else {
				v[k] = dropNulls(item)
			}
		}
	case []any:
		for i, item := range v {
			v[i] = dropNulls(item)
		}
	}
	return v
}

// The state a response gives must equal the plan the request came from, or
// Terraform reports an inconsistent result after apply.
func TestDeploymentStateEqualsThePlan(t *testing.T) {
	for name, plan := range map[string]deploymentModel{"minimal": minimalDeployment(), "full": fullDeployment()} {
		t.Run(name, func(t *testing.T) {
			body, err := plan.createRequest()
			if err != nil {
				t.Fatal(err)
			}
			got := deploymentFromAPI(apiStores(t, body, "running"))
			want := plan
			want.ID = types.StringValue("0b5f6a39-5d0e-4b8e-8a43-7c1d2e3f4a5b")
			want.OrganizationID = types.StringValue("2d3e4f5a-6b7c-4d8e-9f0a-1b2c3d4e5f6a")
			want.Status = types.StringValue("running")
			want.EndpointURL = types.StringValue("https://web.apps.example.com")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("state after create\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

// A deployment made outside Terraform may leave out what the API defaults;
// read, it shows the defaults the schema plans, so importing it plans no
// change for them.
func TestDeploymentFromAPIFillsInTheAPIsDefaults(t *testing.T) {
	var d client.DeploymentResponse
	if err := json.Unmarshal([]byte(`{
		"id": "0b5f6a39-5d0e-4b8e-8a43-7c1d2e3f4a5b", "user_id": "1c2d3e4f-5a6b-4c7d-8e9f-0a1b2c3d4e5f",
		"cluster_id": "`+testClusterID+`", "name": "legacy", "app_type": "container", "status": "running",
		"created_at": "2026-12-10T09:00:00Z", "updated_at": "2026-12-10T09:00:00Z",
		"deployment_type": null,
		"volumes": [{"path": "/data"}],
		"health_checks": {"readiness": {"path": "/ready"}},
		"backups": {"enabled": true},
		"environment_variables": [], "additional_ports": [], "command": []}`), &d); err != nil {
		t.Fatal(err)
	}
	got := deploymentFromAPI(&d)
	if got.DeploymentType != types.StringValue("docker") {
		t.Errorf("deployment_type = %v; want docker", got.DeploymentType)
	}
	if want := []volumeModel{{Path: types.StringValue("/data"), SizeGB: types.Int64Value(10), Purpose: types.StringNull()}}; !reflect.DeepEqual(got.Volumes, want) {
		t.Errorf("volumes = %+v; want %+v", got.Volumes, want)
	}
	if got.HealthChecks == nil || got.HealthChecks.Readiness == nil || got.HealthChecks.Readiness.Enabled != types.BoolValue(true) {
		t.Errorf("health_checks = %+v; want readiness enabled", got.HealthChecks)
	}
	if want := (&backupsModel{Enabled: types.BoolValue(true), Schedule: types.StringValue("daily"), RetentionDays: types.Int64Value(7)}); !reflect.DeepEqual(got.Backups, want) {
		t.Errorf("backups = %+v; want %+v", got.Backups, want)
	}
	if got.EnvironmentVariables != nil || got.AdditionalPorts != nil || got.Command != nil ||
		got.CustomDomain != types.StringNull() || got.CustomDomainTarget != types.StringNull() ||
		got.OrganizationID != types.StringNull() {
		t.Errorf("absent or empty settings read as %v, %v, %v, %v, %v, %v; want null", got.EnvironmentVariables,
			got.AdditionalPorts, got.Command, got.CustomDomain, got.CustomDomainTarget, got.OrganizationID)
	}
	d.HealthChecks = nullable.NewNullableWithValue(client.HealthChecksConfig{})
	if got := deploymentFromAPI(&d); got.HealthChecks != nil {
		t.Errorf("health_checks without a check read as %+v; want null", got.HealthChecks)
	}
}
