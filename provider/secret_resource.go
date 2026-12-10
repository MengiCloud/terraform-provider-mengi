package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// secretName is a secret name as the API stores it. The API also accepts
// lower case but upper-cases it, which would leave the configuration and
// the state forever different.
var secretName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

const secretNameRule = "must be upper case: letters, digits and underscores, not starting with a digit"

func newSecretResource() resource.Resource { return &secretResource{} }

type secretResource struct{ api *client.ClientWithResponses }

type secretModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	OrganizationID types.String `tfsdk:"organization_id"`
	Value          types.String `tfsdk:"value"`
	ValueWO        types.String `tfsdk:"value_wo"`
	ValueWOVersion types.Int64  `tfsdk:"value_wo_version"`
	Key            types.String `tfsdk:"key"`
}

// tracksValue reports whether the state holds the secret's value, which Read
// then compares with the API's so that a change made outside Terraform
// shows. A secret set through value_wo has none, and neither has one just
// imported: the import cannot tell whether the configuration sets value or
// value_wo, which must never reach the state.
func (m secretModel) tracksValue() bool { return !m.Value.IsNull() }

// secretID is the resource and import ID: <organization_id>/<NAME>.
func secretID(organizationID, name string) string { return organizationID + "/" + name }

func parseSecretID(id string) (organizationID uuid.UUID, name string, err error) {
	org, name, ok := strings.Cut(id, "/")
	if !ok {
		return uuid.UUID{}, "", fmt.Errorf("%q is not <organization_id>/<NAME>", id)
	}
	if !uuidPattern.MatchString(org) {
		return uuid.UUID{}, "", fmt.Errorf("%q: the organization ID must be a UUID in lower case", id)
	}
	if !secretName.MatchString(name) {
		return uuid.UUID{}, "", fmt.Errorf("%q: the name %s", id, secretNameRule)
	}
	return uuid.MustParse(org), name, nil
}

func (r *secretResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

func (r *secretResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

func (r *secretResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A secret of an organization, such as a password or a token. A deployment reads it into an " +
			"environment variable through `environment_variables.secret_ref`. Set its value with either `value`, " +
			"which Terraform keeps in the state so that a change made outside Terraform shows in the next plan, or " +
			"`value_wo`, which Terraform never stores (Terraform 1.11 or later, OpenTofu 1.11 or later).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "`<organization_id>/<name>`, which is also the import ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required: true,
				Description: "Name of the secret: upper-case letters, digits and underscores, not starting with a " +
					"digit. Changing it replaces the secret.",
				Validators:    []validator.String{stringvalidator.RegexMatches(secretName, secretNameRule)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"organization_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "ID of the organization that owns the secret. Defaults to the personal organization of " +
					"the API key's user. Changing it replaces the secret.",
				Validators: []validator.String{isUUID()},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"value": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				Description: "The secret value. Terraform stores it in the state, and a change made outside " +
					"Terraform shows in the next plan. An import does not read it, so the first apply after an " +
					"import sends it again. Exactly one of `value` and `value_wo` must be set.",
				Validators: []validator.String{stringvalidator.ExactlyOneOf(path.MatchRoot("value_wo"))},
			},
			"value_wo": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
				Description: "The secret value, write-only: Terraform sends it to the API but never stores it in the " +
					"plan or the state. Needs Terraform 1.11 or later, or OpenTofu 1.11 or later. Terraform cannot " +
					"see a change to it, so change `value_wo_version` to send a new value.",
				Validators: []validator.String{stringvalidator.AlsoRequires(path.MatchRoot("value_wo_version"))},
			},
			"value_wo_version": schema.Int64Attribute{
				Optional: true,
				Description: "Version of `value_wo`. Changing it, for example incrementing it, sends the current " +
					"`value_wo` to the API. Required with `value_wo`.",
				Validators: []validator.Int64{int64validator.AlsoRequires(path.MatchRoot("value_wo"))},
			},
			"key": schema.StringAttribute{
				Computed:      true,
				Description:   "The key a deployment's `environment_variables.secret_ref` reads the secret by.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// valueToSend is the value the API gets: value_wo from the configuration
// (write-only values are never in the plan), or else value.
func valueToSend(plan, config secretModel) nullable.Nullable[string] {
	if !config.ValueWO.IsNull() {
		return nullableString(config.ValueWO)
	}
	return nullableString(plan.Value)
}

func (r *secretResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := client.SecretCreate{Name: plan.Name.ValueString(), Value: valueToSend(plan, config)}
	var owner *uuid.UUID // nil: the API's default, the personal organization
	if !plan.OrganizationID.IsUnknown() {
		id := uuid.MustParse(plan.OrganizationID.ValueString())
		owner = &id
		body.OrganizationId = nullable.NewNullableWithValue(id)
	}
	rsp, err := r.api.CreateSecretApiV1SecretsPost(ctx, body)
	created, err := readCreated("create secret", rsp, err,
		func(s *client.SecretResponse) bool { return s.Name != "" && s.Key != "" })
	var unconfirmed *unconfirmedCreate
	switch {
	case errors.As(err, &unconfirmed):
		resp.Diagnostics.AddError("Cannot create the secret", untrackedSecret(ctx, r.api, body.Name, owner,
			fmt.Sprintf("Creating the secret %s: %s.", body.Name, err)))
		return
	case err != nil:
		resp.Diagnostics.AddError("Cannot create the secret", err.Error())
		return
	}
	if org, err := created.OrganizationId.Get(); err == nil {
		plan.OrganizationID = types.StringValue(org)
	}
	if plan.OrganizationID.IsUnknown() {
		// The API put it in the personal organization, its default for a
		// secret created without one, without saying so.
		org, err := personalOrganizationID(ctx, r.api)
		if err != nil {
			resp.Diagnostics.AddError("Cannot create the secret", untrackedSecret(ctx, r.api, created.Name, nil,
				fmt.Sprintf("The API created the secret %s without saying which organization owns it, and finding "+
					"the personal organization failed: %s. Setting organization_id avoids this.", created.Name, err)))
			return
		}
		plan.OrganizationID = types.StringValue(org)
	}
	plan.ID = types.StringValue(secretID(plan.OrganizationID.ValueString(), created.Name))
	plan.Key = types.StringValue(created.Key)
	plan.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *secretResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := uuid.MustParse(state.OrganizationID.ValueString())
	name := state.Name.ValueString()
	var status int
	var body []byte
	var found bool
	if !state.tracksValue() {
		out, err := r.api.GetSecretApiV1SecretsSecretNameGetWithResponse(ctx, name,
			&client.GetSecretApiV1SecretsSecretNameGetParams{OrganizationId: &org})
		if err != nil {
			resp.Diagnostics.AddError("Cannot read the secret", err.Error())
			return
		}
		status, body, found = out.StatusCode(), out.Body, out.JSON200 != nil
		if found {
			state.Key = types.StringValue(out.JSON200.Key)
		}
	} else {
		// Read the value back so that a change made outside Terraform shows
		// as drift.
		out, err := r.api.GetSecretValueApiV1SecretsSecretNameValueGetWithResponse(ctx, name,
			&client.GetSecretValueApiV1SecretsSecretNameValueGetParams{OrganizationId: &org})
		if err != nil {
			resp.Diagnostics.AddError("Cannot read the secret", err.Error())
			return
		}
		status, body, found = out.StatusCode(), out.Body, out.JSON200 != nil
		if found {
			state.Key = types.StringValue(out.JSON200.Key)
			state.Value = types.StringValue(out.JSON200.Value)
		}
	}
	switch {
	case status == http.StatusNotFound:
		resp.State.RemoveResource(ctx)
		return
	case !found && status >= 200 && status < 300:
		// Not the API's answer as the client reads it, but it may hold the
		// value all the same: leave it out.
		resp.Diagnostics.AddError("Cannot read the secret",
			fmt.Sprintf("read secret %s: HTTP %d, but the answer is not the API's JSON", name, status))
		return
	case !found:
		resp.Diagnostics.AddError("Cannot read the secret", apiError("read secret "+name, status, body).Error())
		return
	}
	state.ID = types.StringValue(secretID(state.OrganizationID.ValueString(), name))
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *secretResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, config secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := uuid.MustParse(plan.OrganizationID.ValueString())
	out, err := r.api.UpdateSecretApiV1SecretsSecretNamePutWithResponse(ctx, plan.Name.ValueString(),
		&client.UpdateSecretApiV1SecretsSecretNamePutParams{OrganizationId: &org},
		client.SecretUpdate{Value: valueToSend(plan, config)})
	if err == nil && out.JSON200 == nil {
		err = apiError("update secret", out.StatusCode(), out.Body)
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot update the secret", err.Error())
		return
	}
	plan.Key = types.StringValue(out.JSON200.Key)
	plan.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *secretResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := uuid.MustParse(state.OrganizationID.ValueString())
	if err := deleteSecret(ctx, r.api, state.Name.ValueString(),
		&client.DeleteSecretApiV1SecretsSecretNameDeleteParams{OrganizationId: &org}); err != nil {
		resp.Diagnostics.AddError("Cannot delete the secret", err.Error())
	}
}

// deleteSecret deletes the secret name; deleting one that is already gone
// succeeds. Only the API's own answer confirms a delete.
func deleteSecret(ctx context.Context, api *client.ClientWithResponses, name string,
	params *client.DeleteSecretApiV1SecretsSecretNameDeleteParams) error {
	out, err := api.DeleteSecretApiV1SecretsSecretNameDeleteWithResponse(ctx, name, params)
	if err == nil && out.JSON200 == nil && out.StatusCode() != http.StatusNotFound {
		err = apiError("delete secret", out.StatusCode(), out.Body)
	}
	return err
}

// untrackedSecret deletes a secret just created that the state cannot hold,
// and says what happened, what, and whether the delete worked. It names the
// organization the create named, org, or none when that named none: the API
// resolves both to the same one.
func untrackedSecret(ctx context.Context, api *client.ClientWithResponses, name string, org *uuid.UUID,
	what string) string {
	if err := deleteSecret(context.WithoutCancel(ctx), api, name,
		&client.DeleteSecretApiV1SecretsSecretNameDeleteParams{OrganizationId: org}); err != nil {
		return fmt.Sprintf("%s\n\nDeleting the secret again failed too: %s. Delete it, or import it, before "+
			"applying again.", what, err)
	}
	return what + "\n\nThe secret was deleted again, so nothing is left behind. Apply again."
}

func (r *secretResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, name, err := parseSecretID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error()+". Import a secret by <organization_id>/<NAME>.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org.String())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}
