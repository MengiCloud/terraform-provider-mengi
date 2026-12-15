package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/float64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/float64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// What the waits after a create, an update and a delete are after. A
// deployment scaled to zero replicas is running too: the API reports it so.
var (
	deploymentRunning = target{
		name: "running",
		statuses: map[string]phase{
			string(client.DeploymentStatusRunning): phaseDone,
			string(client.DeploymentStatusError):   phaseFailed,
			string(client.DeploymentStatusFailed):  phaseFailed,
			// Stopped by the platform over an unpaid balance, whatever its
			// replicas: it does not run again.
			string(client.DeploymentStatusStopped): phaseFailed,
		},
		gone: phaseFailed,
	}
	deploymentDeleted = target{
		name: "deleted",
		statuses: map[string]phase{
			string(client.DeploymentStatusError):  phaseFailed,
			string(client.DeploymentStatusFailed): phaseFailed,
		},
		gone: phaseDone,
	}
)

func newDeploymentResource() resource.Resource { return &deploymentResource{} }

type deploymentResource struct{ api *client.ClientWithResponses }

var (
	_ resource.ResourceWithConfigure      = &deploymentResource{}
	_ resource.ResourceWithImportState    = &deploymentResource{}
	_ resource.ResourceWithValidateConfig = &deploymentResource{}
)

func (r *deploymentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_deployment"
}

func (r *deploymentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

func (r *deploymentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = deploymentResourceSchema()
}

var (
	noSpaces       = regexp.MustCompile(`^\S+$`)
	notBlank       = regexp.MustCompile(`\S`)
	absolutePath   = regexp.MustCompile(`^/[^\x00-\x1f\x7f]*$`)
	envVarName     = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)
	portName       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,13}[a-z0-9])?$`)
	containsLetter = regexp.MustCompile(`[a-z]`)
)

const (
	maxPort         = 65535
	maxCommandItems = 128
	maxCommandItem  = 8192
	maxProbeSeconds = 3600
	maxProbeFailure = 1000
	maxUID          = 2147483647
	maxEnvVarName   = 253
	cpuDecimals     = 4
)

func deploymentResourceSchema() schema.Schema {
	// No nulls: the request would send one as "".
	commandItems := []validator.List{
		listvalidator.SizeBetween(1, maxCommandItems),
		listvalidator.NoNullValues(),
		listvalidator.ValueStringsAre(
			stringvalidator.LengthAtMost(maxCommandItem),
			stringvalidator.RegexMatches(notBlank, "must not be blank")),
	}
	return schema.Schema{
		Description: "An application deployed to a Mengi Cloud cluster, from a container image or a Helm chart. " +
			"Create and update wait until the deployment runs. A create that fails deletes what it created and " +
			"reports the reason. Changing `cluster_id`, `deployment_type`, `helm_repo_url` or `helm_chart_name` " +
			"replaces the deployment.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "ID of the deployment, which is also the import ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Name of the deployment.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"cluster_id": schema.StringAttribute{
				Required:      true,
				Description:   "ID of the cluster the deployment runs on.",
				Validators:    []validator.String{isUUID()},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"organization_id": schema.StringAttribute{
				Computed:      true,
				Description:   "ID of the organization that owns the deployment: the one that owns its cluster.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"deployment_type": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultDeploymentType),
				Description: "`docker` runs the container image `docker_image`; `helm` installs the Helm chart " +
					"`helm_chart_name` from `helm_repo_url`. Defaults to `docker`.",
				Validators:    []validator.String{stringvalidator.OneOf("docker", "helm")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"docker_image": schema.StringAttribute{
				Optional: true,
				Description: "Container image to run, such as `nginx:1.27` or `ghcr.io/org/app@sha256:...`. " +
					"Required when `deployment_type` is `docker`.",
				Validators: []validator.String{stringvalidator.RegexMatches(noSpaces, "must not be empty or contain spaces")},
			},
			"container_port": schema.Int64Attribute{
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(defaultContainerPort),
				Description: fmt.Sprintf("Port the container listens on. Defaults to %d.", defaultContainerPort),
				Validators:  []validator.Int64{int64validator.Between(1, maxPort)},
			},
			"replicas": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(defaultReplicas),
				Description: fmt.Sprintf("Number of instances to run. 0 suspends the deployment: it keeps its settings "+
					"and runs no instance, and its status stays `running`. Defaults to %d.", defaultReplicas),
				Validators: []validator.Int64{int64validator.AtLeast(0)},
			},
			"cpu_request": schema.Float64Attribute{
				Optional: true,
				Computed: true,
				Default:  float64default.StaticFloat64(defaultCPURequest),
				Description: fmt.Sprintf("CPU reserved for each instance, in vCPUs, with at most %d decimals. Defaults to %v.",
					cpuDecimals, defaultCPURequest),
				Validators: []validator.Float64{
					float64validator.AtLeast(0),
					floatCheck{
						description: fmt.Sprintf("must have at most %d decimals, which is what the API keeps", cpuDecimals),
						ok:          func(v float64) bool { return hasAtMostDecimals(v, cpuDecimals) },
					},
				},
			},
			"memory_request_mb": schema.Int64Attribute{
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(defaultMemoryRequestMB),
				Description: fmt.Sprintf("Memory reserved for each instance, in MB. Defaults to %d.", defaultMemoryRequestMB),
				Validators:  []validator.Int64{int64validator.AtLeast(1)},
			},
			"storage_size_gb": schema.Int64Attribute{
				Optional: true,
				Description: "Size of the deployment's persistent storage, in GB. Clusters on Hetzner and GCP " +
					"provision at least 10 GB, and the API refuses a smaller size on them when it is applied.",
				Validators: []validator.Int64{int64validator.AtLeast(1)},
			},
			"command": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Replaces the image's ENTRYPOINT. It runs without a shell: for one, use " +
					"`[\"sh\", \"-c\"]` and put the script in `args`. Docker deployments only.",
				Validators: commandItems,
			},
			"args": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Replaces the image's CMD. Docker deployments only.",
				Validators:  commandItems,
			},
			"environment_variables": schema.ListNestedAttribute{
				Optional:    true,
				Description: "Environment variables of the container.",
				Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"name": schema.StringAttribute{
						Required:    true,
						Description: "Environment variable name: letters, digits, `_`, `-` and `.` only.",
						Validators: []validator.String{
							stringvalidator.RegexMatches(envVarName, "must contain only letters, digits, '_', '-' and '.'"),
							stringvalidator.LengthAtMost(maxEnvVarName),
						},
					},
					"value": schema.StringAttribute{
						Optional:    true,
						Description: "Plain value. Exactly one of `value` and `secret_ref` must be set.",
						Validators: []validator.String{
							stringvalidator.ExactlyOneOf(path.MatchRelative().AtParent().AtName("secret_ref")),
						},
					},
					"secret_ref": schema.StringAttribute{
						Optional: true,
						Description: "Key of a stored secret to read the value from, such as " +
							"`mengi_secret.example.key`.",
						Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
					},
				}},
			},
			"volumes": schema.ListNestedAttribute{
				Optional:    true,
				Description: "Persistent volumes mounted into the container.",
				Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"path": schema.StringAttribute{
						Required:    true,
						Description: "Absolute path the volume is mounted at in the container.",
						Validators: []validator.String{
							stringvalidator.RegexMatches(absolutePath, "must start with / and contain no control characters"),
						},
					},
					"size_gb": schema.Int64Attribute{
						Optional: true,
						Computed: true,
						Default:  int64default.StaticInt64(defaultVolumeSizeGB),
						Description: fmt.Sprintf("Size in GB. Defaults to %d. Clusters on Hetzner and GCP need at "+
							"least 10, which the API checks when it is applied.", defaultVolumeSizeGB),
						Validators: []validator.Int64{int64validator.AtLeast(1)},
					},
					"purpose": schema.StringAttribute{
						Optional:    true,
						Description: "What the volume is for, as a note.",
					},
				}},
			},
			"health_checks": schema.SingleNestedAttribute{
				Optional: true,
				Description: "Container health checks. A check left out keeps automatic detection and the " +
					"platform's default timings. Set at least one check.",
				Validators: []validator.Object{notEmptyObject{}},
				Attributes: map[string]schema.Attribute{
					"liveness":  probeSchema("Restarts the container while it fails."),
					"readiness": probeSchema("Takes the container out of service while it fails."),
					"startup": probeSchema("Holds off the other checks until it succeeds once, for apps that " +
						"start slowly: `failure_threshold` times `period_seconds` is the longest start-up time."),
				},
			},
			"additional_ports": schema.ListNestedAttribute{
				Optional: true,
				Description: "Extra container ports, reachable inside the cluster through the deployment's " +
					"service. The ingress keeps routing to `container_port`.",
				Validators: []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"port": schema.Int64Attribute{
						Required:    true,
						Description: "Container port.",
						Validators:  []validator.Int64{int64validator.Between(1, maxPort)},
					},
					"name": schema.StringAttribute{
						Optional: true,
						Description: "Port name: 1 to 15 lower-case letters, digits or `-`, with at least one " +
							"letter, not starting or ending with `-`, and not `http`. Unset means `port-<port>`.",
						Validators: []validator.String{
							stringvalidator.RegexMatches(portName, "must be 1 to 15 lower-case letters, digits or '-', not starting or ending with '-'"),
							stringvalidator.RegexMatches(containsLetter, "must contain a letter"),
							stringvalidator.NoneOf("http"),
						},
					},
					"protocol": schema.StringAttribute{
						Optional:    true,
						Description: "`TCP` or `UDP`. Unset means TCP.",
						Validators:  []validator.String{stringvalidator.OneOf(string(client.TCP), string(client.UDP))},
					},
				}},
			},
			"backups": schema.SingleNestedAttribute{
				Optional: true,
				Description: "Scheduled backups of the deployment: its workload configuration, secrets and volume " +
					"data. Turning them on needs a dedicated cluster.",
				Attributes: map[string]schema.Attribute{
					"enabled": schema.BoolAttribute{
						Optional:    true,
						Computed:    true,
						Default:     booldefault.StaticBool(defaultBackupsEnabled),
						Description: "Whether backups run. Defaults to false.",
					},
					"schedule": schema.StringAttribute{
						Optional:    true,
						Computed:    true,
						Default:     stringdefault.StaticString(defaultBackupSchedule),
						Description: "`hourly`, `daily` or `weekly`. Defaults to `daily`.",
						Validators: []validator.String{stringvalidator.OneOf(
							string(client.Hourly), string(client.Daily), string(client.Weekly))},
					},
					"retention_days": schema.Int64Attribute{
						Optional:    true,
						Computed:    true,
						Default:     int64default.StaticInt64(defaultBackupRetentionDays),
						Description: fmt.Sprintf("Days a backup is kept, 1 to 90. Defaults to %d.", defaultBackupRetentionDays),
						Validators:  []validator.Int64{int64validator.Between(1, 90)},
					},
				},
			},
			"custom_domain": schema.StringAttribute{
				Optional:    true,
				Description: "Host name in your own domain to serve the deployment at, such as `app.example.com`.",
				Validators: []validator.String{stringCheck{
					description: "must be a fully qualified host name such as app.example.com",
					ok:          isFQDN,
				}},
			},
			"custom_domain_target": schema.StringAttribute{
				Optional: true,
				Description: "IP address the custom domain's DNS record points at, when that is not the " +
					"cluster's ingress address: a public address a firewall forwards to a cluster on a " +
					"private network, for example. Only a public address gets DNS failover and its " +
					"health check. Needs `custom_domain`.",
				Validators: []validator.String{
					stringCheck{description: "must be an IP address such as 203.0.113.7", ok: isIPAddress},
					stringvalidator.AlsoRequires(path.MatchRoot("custom_domain")),
				},
			},
			"https_redirect": schema.BoolAttribute{
				Optional: true,
				Description: "Whether plain HTTP requests are redirected to HTTPS, with HSTS on the HTTPS " +
					"responses. Unset means on. Browsers remember HSTS for a year, so turning it off after " +
					"going live only partly takes effect.",
			},
			"failover_health_route": schema.BoolAttribute{
				Optional: true,
				Description: "Whether this deployment answers the DNS failover health probe, so that DNS failover " +
					"follows its health. Turn it on for one deployment per cluster.",
			},
			"helm_ingress_values": schema.BoolAttribute{
				Optional: true,
				Description: "Helm deployments: whether the chart gets Mengi's ingress values (host, class name, " +
					"TLS) under `custom_values_yaml`. Unset means off: the chart gets exactly `custom_values_yaml`.",
			},
			"helm_repo_url": schema.StringAttribute{
				Optional:      true,
				Description:   "URL of the Helm chart repository. Required when `deployment_type` is `helm`.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"helm_chart_name": schema.StringAttribute{
				Optional:      true,
				Description:   "Name of the Helm chart. Required when `deployment_type` is `helm`.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"helm_chart_version": schema.StringAttribute{
				Optional:    true,
				Description: "Version of the Helm chart.",
			},
			"custom_values_yaml": schema.StringAttribute{
				Optional:    true,
				Description: "Values for the Helm chart, as a YAML mapping.",
			},
			"image_update_strategy": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultImageUpdateStrategy),
				Description: "How the image is updated when the registry has a newer one: `disabled`, `semver`, " +
					"`newest-build`, `digest` or `alphabetical`. Defaults to `disabled`.",
				Validators: []validator.String{stringvalidator.OneOf(
					"disabled", "semver", "newest-build", "digest", "alphabetical")},
			},
			"image_update_constraint": schema.StringAttribute{
				Optional:    true,
				Description: "Version constraint for the `semver` strategy, such as `~1.0` or `^2.0`.",
			},
			"image_allow_tags": schema.StringAttribute{
				Optional:    true,
				Description: "Regular expression a tag must match to be updated to.",
			},
			"image_ignore_tags": schema.StringAttribute{
				Optional:    true,
				Description: "Regular expression of tags never to update to.",
			},
			"run_as_uid": schema.Int64Attribute{
				Optional:    true,
				Description: "User ID the container runs as. Unset keeps the image's own user.",
				Validators:  []validator.Int64{int64validator.Between(0, maxUID)},
			},
			"status": schema.StringAttribute{
				Computed:    true,
				Description: "Status of the deployment, such as `running`, `provisioning` or `error`.",
			},
			"endpoint_url": schema.StringAttribute{
				Computed:    true,
				Description: "URL the deployment is reachable at.",
			},
		},
	}
}

func probeSchema(what string) schema.SingleNestedAttribute {
	seconds := func(min int64, what string) schema.Int64Attribute {
		return schema.Int64Attribute{
			Optional:    true,
			Description: fmt.Sprintf("%s, %d to %d. Unset keeps the platform default.", what, min, maxProbeSeconds),
			Validators:  []validator.Int64{int64validator.Between(min, maxProbeSeconds)},
		}
	}
	return schema.SingleNestedAttribute{
		Optional:    true,
		Description: what,
		Attributes: map[string]schema.Attribute{
			"enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(defaultProbeEnabled),
				Description: "Whether the check runs. Defaults to true.",
			},
			"type": schema.StringAttribute{
				Optional:    true,
				Description: "`http` or `tcp`. Unset keeps the detected type.",
				Validators:  []validator.String{stringvalidator.OneOf(string(client.Http), string(client.Tcp))},
			},
			"path": schema.StringAttribute{
				Optional:    true,
				Description: "Path an `http` check requests. Unset keeps the detected endpoint.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(absolutePath, "must start with / and contain no control characters"),
				},
			},
			"initial_delay_seconds": seconds(0, "Seconds before the first check"),
			"period_seconds":        seconds(1, "Seconds between checks"),
			"timeout_seconds":       seconds(1, "Seconds a check may take"),
			"failure_threshold": schema.Int64Attribute{
				Optional:    true,
				Description: fmt.Sprintf("Failures in a row that count as failing, 1 to %d. Unset keeps the platform default.", maxProbeFailure),
				Validators:  []validator.Int64{int64validator.Between(1, maxProbeFailure)},
			},
		},
	}
}

func (r *deploymentResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var source deploymentSource
	for name, target := range map[string]any{
		"deployment_type": &source.deploymentType,
		"docker_image":    &source.dockerImage,
		"helm_repo_url":   &source.helmRepoURL,
		"helm_chart_name": &source.helmChartName,
		"command":         &source.command,
		"args":            &source.args,
	} {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), target)...)
	}
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(source.validate()...)
	}
}

// deploymentSource is what a deployment runs: an image or a chart.
type deploymentSource struct {
	deploymentType, dockerImage, helmRepoURL, helmChartName types.String
	command, args                                           types.List
}

// validate refuses what the API would refuse, or would quietly turn into
// another type: a docker deployment without an image but with a chart
// becomes a helm one.
func (s deploymentSource) validate() diag.Diagnostics {
	var diags diag.Diagnostics
	if s.deploymentType.IsUnknown() {
		return diags
	}
	if s.deploymentType.ValueString() != "helm" {
		if s.dockerImage.IsNull() {
			diags.AddAttributeError(path.Root("docker_image"), "Missing docker_image",
				"A docker deployment runs the image docker_image. Set it, or set deployment_type = \"helm\" "+
					"with helm_repo_url and helm_chart_name.")
		}
		return diags
	}
	for _, a := range []struct {
		name  string
		value types.String
	}{{"helm_repo_url", s.helmRepoURL}, {"helm_chart_name", s.helmChartName}} {
		if a.value.IsNull() {
			diags.AddAttributeError(path.Root(a.name), "Missing "+a.name,
				"A helm deployment installs the chart helm_chart_name from helm_repo_url: set both.")
		}
	}
	for _, a := range []struct {
		name  string
		value types.List
	}{{"command", s.command}, {"args", s.args}} {
		if !a.value.IsNull() {
			diags.AddAttributeError(path.Root(a.name), "Not for helm deployments",
				a.name+" applies to docker deployments only: a Helm chart defines its own containers.")
		}
	}
	return diags
}

func (r *deploymentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan deploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := plan.createRequest()
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("cluster_id"), "Invalid cluster_id", err.Error())
		return
	}
	rsp, err := r.api.CreateDeploymentApiV1DeploymentsPost(ctx, body)
	created, err := readCreated("create deployment", rsp, err,
		func(d *client.DeploymentResponse) bool { return d.Id != uuid.Nil })
	var unconfirmed *unconfirmedCreate
	switch {
	case errors.As(err, &unconfirmed):
		// Without its ID the provider can neither wait for it nor delete it.
		resp.Diagnostics.AddError("Deployment may exist without being in the state",
			fmt.Sprintf("Creating the deployment %q on cluster %s: %s.\n\nLook for it in Mengi Cloud, then import "+
				"it or delete it before applying again: applying again as it is creates another one.",
				plan.Name.ValueString(), plan.ClusterID.ValueString(), err))
		return
	case err != nil:
		resp.Diagnostics.AddError("Cannot create the deployment", err.Error())
		return
	}
	what := fmt.Sprintf("deployment %q (%s)", created.Name, created.Id)
	d, err := waitForDeployment(ctx, r.api, created.Id, what, deploymentRunning, createTimeout)
	if err == nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, deploymentFromAPI(d))...)
		return
	}
	// Delete what failed, even while Terraform is being interrupted, so that
	// a failed apply leaves nothing behind to be billed or to collide with
	// the next attempt.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteTimeout)
	defer cancel()
	if cleanupErr := deleteDeployment(cleanupCtx, r.api, created.Id, what); cleanupErr != nil {
		if d == nil {
			d = created
		}
		// Saved with the error, Terraform marks it tainted and the next
		// apply replaces it. Pulumi keeps nothing of a failed create, so the
		// error says what to do under either.
		resp.Diagnostics.Append(resp.State.Set(ctx, deploymentFromAPI(d))...)
		resp.Diagnostics.AddError("Deployment failed and could not be deleted",
			fmt.Sprintf("%s.\n\nDeleting it failed too: %s.\n\nThe deployment is still in Mengi Cloud. Delete it "+
				"there before applying again.", err, cleanupErr))
		return
	}
	resp.Diagnostics.AddError("Deployment failed and was deleted",
		fmt.Sprintf("%s.\n\nThe deployment was deleted, so nothing is left behind. Fix the cause and apply again.", err))
}

func (r *deploymentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, gone, err := getDeployment(ctx, r.api, uuid.MustParse(id.ValueString()))
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the deployment", err.Error())
		return
	}
	// A deployment being deleted is on its way out: the next plan creates it
	// again rather than updating it, which the API would refuse.
	if gone || d.Status == client.DeploymentStatusDeleting {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, deploymentFromAPI(d))...)
}

func (r *deploymentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan deploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := uuid.MustParse(plan.ID.ValueString())
	out, err := r.api.UpdateDeploymentApiV1DeploymentsDeploymentIdPatchWithResponse(ctx, id, plan.updateRequest())
	if err == nil && out.JSON200 == nil {
		err = apiError("update deployment", out.StatusCode(), out.Body)
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot update the deployment", err.Error())
		return
	}
	what := fmt.Sprintf("deployment %q (%s)", out.JSON200.Name, id)
	d, err := waitForDeployment(ctx, r.api, id, what, deploymentRunning, createTimeout)
	if d == nil {
		d = out.JSON200
	}
	// The API holds the new settings either way; the state says so, with
	// the status the deployment reached.
	resp.Diagnostics.Append(resp.State.Set(ctx, deploymentFromAPI(d))...)
	if err != nil {
		resp.Diagnostics.AddError("Deployment failed after the update",
			fmt.Sprintf("%s.\n\nThe new settings are saved. Fix the cause and apply again.", err))
	}
}

func (r *deploymentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state deploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	what := fmt.Sprintf("deployment %q (%s)", state.Name.ValueString(), state.ID.ValueString())
	if err := deleteDeployment(ctx, r.api, uuid.MustParse(state.ID.ValueString()), what); err != nil {
		resp.Diagnostics.AddError("Cannot delete the deployment", err.Error())
	}
}

func (r *deploymentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !uuidPattern.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import ID",
			fmt.Sprintf("Import a deployment by its ID, a UUID in lower case; got %q.", req.ID))
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// getDeployment reads a deployment; gone means the API answered 404.
func getDeployment(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID) (d *client.DeploymentResponse, gone bool, err error) {
	out, err := api.GetDeploymentApiV1DeploymentsDeploymentIdGetWithResponse(ctx, id)
	switch {
	case err != nil:
		return nil, false, err
	case out.StatusCode() == http.StatusNotFound:
		return nil, true, nil
	case out.JSON200 == nil:
		return nil, false, apiError("read deployment", out.StatusCode(), out.Body)
	}
	return out.JSON200, false, nil
}

// waitForDeployment polls the deployment until t is reached or cannot be,
// and returns the last response read (nil once it is gone).
func waitForDeployment(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, what string,
	t target, timeout time.Duration) (*client.DeploymentResponse, error) {
	var last *client.DeploymentResponse
	_, err := waitFor(ctx, what, t, timeout, pollInterval, func(ctx context.Context) (observation, error) {
		d, gone, err := getDeployment(ctx, api, id)
		if err != nil || gone {
			return observation{gone: gone}, err
		}
		last = d
		return observation{status: string(d.Status), detail: d.ErrorMessage.GetOrEmpty()}, nil
	})
	return last, err
}

// deleteDeployment deletes the deployment and waits until the API has
// removed it. Deleting one that is already gone succeeds.
func deleteDeployment(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, what string) error {
	out, err := api.DeleteDeploymentApiV1DeploymentsDeploymentIdDeleteWithResponse(ctx, id)
	if err != nil {
		return err
	}
	if out.StatusCode() != http.StatusNoContent && out.StatusCode() != http.StatusNotFound {
		return apiError("delete deployment", out.StatusCode(), out.Body)
	}
	_, err = waitForDeployment(ctx, api, id, what, deploymentDeleted, deleteTimeout)
	return err
}
