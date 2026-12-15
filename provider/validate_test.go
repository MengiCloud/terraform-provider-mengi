package provider

import (
	"maps"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

const testClusterID = "6f1c0a3e-0d7e-4c55-9d43-4b1e2f8f9a10"

type validationCase struct {
	name    string
	config  map[string]any
	wantErr string // attribute the error is on: "" for no error, "*" for anywhere
}

func runValidationCases(t *testing.T, validate func(map[string]any) []*tfprotov6.Diagnostic, cases []validationCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			diags := validate(c.config)
			all := errorsAt(diags, "")
			switch c.wantErr {
			case "":
				if len(all) > 0 {
					t.Errorf("want no error, got %q", all)
				}
			case "*":
				if len(all) == 0 {
					t.Error("want an error, got none")
				}
			default:
				if len(errorsAt(diags, c.wantErr)) == 0 {
					t.Errorf("want an error on %s, got %q", c.wantErr, all)
				}
			}
		})
	}
}

func TestDeploymentConfigValidation(t *testing.T) {
	docker := func(set map[string]any) map[string]any {
		config := map[string]any{"name": "web", "cluster_id": testClusterID, "docker_image": "nginx:1.27"}
		maps.Copy(config, set)
		return config
	}
	helm := func(set map[string]any) map[string]any {
		return docker(map[string]any{"deployment_type": "helm", "docker_image": nil,
			"helm_repo_url": "https://charts.example.com", "helm_chart_name": "app"})
	}
	full := docker(map[string]any{
		"command": []any{"sh", "-c"},
		"args":    []any{"exec server"},
		"environment_variables": []any{
			map[string]any{"name": "LOG_LEVEL", "value": "info"},
			map[string]any{"name": "DB_PASSWORD", "secret_ref": unknown{}},
		},
		"volumes":              []any{map[string]any{"path": "/data", "size_gb": 10}},
		"health_checks":        map[string]any{"liveness": map[string]any{"type": "http", "path": "/healthz"}},
		"additional_ports":     []any{map[string]any{"port": 9090, "name": "metrics", "protocol": "TCP"}},
		"backups":              map[string]any{"enabled": false},
		"custom_domain":        "app.example.com",
		"custom_domain_target": "203.0.113.7",
		"cpu_request":          0.25,
	})
	envVar := func(e map[string]any) map[string]any {
		return docker(map[string]any{"environment_variables": []any{e}})
	}
	runValidationCases(t, func(config map[string]any) []*tfprotov6.Diagnostic {
		return validateResource(t, "mengi_deployment", config)
	}, []validationCase{
		{"every setting", full, ""},
		{"helm chart", helm(nil), ""},
		{"docker without an image", docker(map[string]any{"docker_image": nil}), "docker_image"},
		{"type not known yet", docker(map[string]any{"deployment_type": unknown{}, "docker_image": nil}), ""},
		{"empty image", docker(map[string]any{"docker_image": ""}), "docker_image"},
		{"helm without a chart", docker(map[string]any{"deployment_type": "helm", "docker_image": nil}), "helm_chart_name"},
		{"helm with a command", func() map[string]any {
			c := helm(nil)
			c["command"] = []any{"sh"}
			return c
		}(), "command"},
		{"upper-case cluster ID", docker(map[string]any{"cluster_id": "6F1C0A3E-0D7E-4C55-9D43-4B1E2F8F9A10"}), "cluster_id"},
		{"empty command", docker(map[string]any{"command": []any{}}), "command"},
		{"blank command item", docker(map[string]any{"command": []any{"  "}}), "command"},
		// Sent as "", not as the null configured.
		{"null command item", docker(map[string]any{"command": []any{"sh", nil}}), "command"},
		{"null args item", docker(map[string]any{"args": []any{nil}}), "args"},
		{"empty environment", docker(map[string]any{"environment_variables": []any{}}), "environment_variables"},
		{"value and secret_ref", envVar(map[string]any{"name": "A", "value": "x", "secret_ref": "A"}), "environment_variables"},
		{"neither value nor secret_ref", envVar(map[string]any{"name": "A"}), "environment_variables"},
		{"empty plain value", envVar(map[string]any{"name": "A", "value": ""}), ""},
		{"variable name with a space", envVar(map[string]any{"name": "MY VAR", "value": "x"}), "environment_variables"},
		{"relative volume path", docker(map[string]any{"volumes": []any{map[string]any{"path": "data"}}}), "volumes"},
		{"empty health checks", docker(map[string]any{"health_checks": map[string]any{}}), "health_checks"},
		{"probe path not absolute", docker(map[string]any{"health_checks": map[string]any{
			"readiness": map[string]any{"path": "healthz"}}}), "health_checks"},
		{"port named http", docker(map[string]any{"additional_ports": []any{map[string]any{"port": 81, "name": "http"}}}), "additional_ports"},
		{"port name upper case", docker(map[string]any{"additional_ports": []any{map[string]any{"port": 81, "name": "Web"}}}), "additional_ports"},
		{"empty custom domain", docker(map[string]any{"custom_domain": ""}), "custom_domain"},
		{"custom domain with a space", docker(map[string]any{"custom_domain": " app.example.com"}), "custom_domain"},
		{"custom domain of one label", docker(map[string]any{"custom_domain": "localhost"}), "custom_domain"},
		{"target that is a host name", docker(map[string]any{"custom_domain": "app.example.com",
			"custom_domain_target": "lb.example.com"}), "custom_domain_target"},
		{"target with a zone", docker(map[string]any{"custom_domain": "app.example.com",
			"custom_domain_target": "fe80::1%eth0"}), "custom_domain_target"},
		{"target with a space", docker(map[string]any{"custom_domain": "app.example.com",
			"custom_domain_target": " 203.0.113.7"}), "custom_domain_target"},
		{"target without a custom domain", docker(map[string]any{"custom_domain_target": "203.0.113.7"}), "custom_domain_target"},
		{"IPv6 target", docker(map[string]any{"custom_domain": "app.example.com",
			"custom_domain_target": "2001:db8::7"}), ""},
		{"five CPU decimals", docker(map[string]any{"cpu_request": 0.12345}), "cpu_request"},
		{"four CPU decimals", docker(map[string]any{"cpu_request": 0.1234}), ""},
	})
}

func TestSecretConfigValidation(t *testing.T) {
	runValidationCases(t, func(config map[string]any) []*tfprotov6.Diagnostic {
		return validateResource(t, "mengi_secret", config)
	}, []validationCase{
		{"value", map[string]any{"name": "DB_PASSWORD", "value": "s3cret"}, ""},
		{"write-only value", map[string]any{"name": "DB_PASSWORD", "value_wo": "s3cret", "value_wo_version": 1}, ""},
		{"lower-case name", map[string]any{"name": "db_password", "value": "s3cret"}, "name"},
		{"name starting with a digit", map[string]any{"name": "1PASSWORD", "value": "s3cret"}, "name"},
		{"both values", map[string]any{"name": "A", "value": "x", "value_wo": "y", "value_wo_version": 1}, "*"},
		{"no value", map[string]any{"name": "A"}, "*"},
		{"write-only value without a version", map[string]any{"name": "A", "value_wo": "y"}, "value_wo"},
		{"version without a write-only value", map[string]any{"name": "A", "value": "x", "value_wo_version": 1}, "value_wo_version"},
		{"organization not a UUID", map[string]any{"name": "A", "value": "x", "organization_id": "acme"}, "organization_id"},
	})
}

func TestDataSourceConfigValidation(t *testing.T) {
	for _, c := range []struct {
		dataSource string
		validationCase
	}{
		{"mengi_cluster", validationCase{"by id", map[string]any{"id": testClusterID}, ""}},
		{"mengi_cluster", validationCase{"by name", map[string]any{"name": "prod-eu"}, ""}},
		{"mengi_cluster", validationCase{"by id and name", map[string]any{"id": testClusterID, "name": "prod-eu"}, "*"}},
		{"mengi_cluster", validationCase{"by nothing", map[string]any{}, "*"}},
		{"mengi_cluster", validationCase{"upper-case name", map[string]any{"name": "Prod-EU"}, "name"}},
		{"mengi_organization", validationCase{"by slug", map[string]any{"slug": "acme"}, ""}},
		{"mengi_organization", validationCase{"by nothing", map[string]any{}, "*"}},
		{"mengi_database", validationCase{"by id", map[string]any{"id": testClusterID}, ""}},
		{"mengi_deployment", validationCase{"id not a UUID", map[string]any{"id": "web"}, "id"}},
	} {
		t.Run(c.dataSource, func(t *testing.T) {
			runValidationCases(t, func(config map[string]any) []*tfprotov6.Diagnostic {
				return validateDataSource(t, c.dataSource, config)
			}, []validationCase{c.validationCase})
		})
	}
}
