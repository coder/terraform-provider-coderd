package provider

import (
	"context"
	"fmt"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &AgentsSkillSettingsResource{}
var _ resource.ResourceWithImportState = &AgentsSkillSettingsResource{}
var _ resource.ResourceWithModifyPlan = &AgentsSkillSettingsResource{}

const agentsSkillSettingsMinVersion = "2.40.0"

type AgentsSkillSettingsResource struct {
	*CoderdProviderData
}

type AgentsSkillSettingsResourceModel struct {
	OrganizationID          UUID       `tfsdk:"organization_id"`
	MembersCanDisableSkills types.Bool `tfsdk:"members_can_disable_skills"`
}

func NewAgentsSkillSettingsResource() resource.Resource {
	return &AgentsSkillSettingsResource{}
}

func (r *AgentsSkillSettingsResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_skill_settings"
}

func (r *AgentsSkillSettingsResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsSkillSettingsMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsSkillSettingsMinVersion + ") and later.\n\n" +
			"Manages whether members of an organization can [turn off organization skills](https://coder.com/docs/coder-agents/platform-controls/organizations#let-members-turn-off-organization-skills) for their own chats. `coderd_agents_skill` manages the skills.\n\n" +
			"Use one resource per organization.\n\n" +
			"Destroying this resource sets `members_can_disable_skills` to `false`, the default. If the organization is deleted outside Terraform, the plan does not show it. Remove this resource from your configuration in that case.",
		Attributes: map[string]schema.Attribute{
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "Organization ID that the setting applies to.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"members_can_disable_skills": schema.BoolAttribute{
				MarkdownDescription: "Whether members can turn off organization skills for their own chats.",
				Required:            true,
			},
		},
	}
}

func (r *AgentsSkillSettingsResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	data, ok := req.ProviderData.(*CoderdProviderData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unable to configure provider data",
			fmt.Sprintf("Expected *CoderdProviderData, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}

	r.CoderdProviderData = data
}

func (r *AgentsSkillSettingsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data AgentsSkillSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	orgID := data.OrganizationID.ValueUUID()
	settings, err := codersdk.NewExperimentalClient(r.Client).OrganizationSkillSettings(ctx, orgID)
	if err != nil {
		// Coder answers 200 on this route even for a deleted organization, so
		// a 404 must not drop the resource from state.
		resp.Diagnostics.Append(agentsSkillSettingsDiag("read", orgID, err)...)
		return
	}

	data.MembersCanDisableSkills = types.BoolValue(settings.MembersCanDisableSkills)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsSkillSettingsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data AgentsSkillSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.put(ctx, "create", &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsSkillSettingsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data AgentsSkillSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.put(ctx, "update", &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsSkillSettingsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data AgentsSkillSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The API has no DELETE; false is the default.
	data.MembersCanDisableSkills = types.BoolValue(false)
	resp.Diagnostics.Append(r.put(ctx, "reset", &data)...)
}

// put stores the settings in data and updates data from the response.
func (r *AgentsSkillSettingsResource) put(ctx context.Context, action string, data *AgentsSkillSettingsResourceModel) diag.Diagnostics {
	orgID := data.OrganizationID.ValueUUID()
	tflog.Trace(ctx, action+" organization skill settings", map[string]any{
		"organization_id": orgID.String(),
	})

	settings, err := codersdk.NewExperimentalClient(r.Client).UpdateOrganizationSkillSettings(ctx, orgID, codersdk.UpdateOrganizationSkillSettingsRequest{
		MembersCanDisableSkills: data.MembersCanDisableSkills.ValueBool(),
	})
	if err != nil {
		return agentsSkillSettingsDiag(action, orgID, err)
	}

	data.MembersCanDisableSkills = types.BoolValue(settings.MembersCanDisableSkills)
	return nil
}

func (r *AgentsSkillSettingsResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_skill_settings is experimental. Changes are expected, and it is not recommended for production use.",
	)

	if req.Plan.Raw.IsNull() || r.CoderdProviderData == nil {
		return
	}

	var plan AgentsSkillSettingsResourceModel
	var managedOrgID UUID
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("organization_id"), &managedOrgID)...)
	if resp.Diagnostics.HasError() || plan.OrganizationID.IsUnknown() || plan.MembersCanDisableSkills.IsUnknown() {
		return
	}
	// A live false is the default, so only a planned false can replace a value
	// that someone chose.
	if plan.OrganizationID.Equal(managedOrgID) || plan.MembersCanDisableSkills.ValueBool() {
		return
	}

	orgID := plan.OrganizationID.ValueUUID()
	live, err := codersdk.NewExperimentalClient(r.Client).OrganizationSkillSettings(ctx, orgID)
	if err != nil {
		tflog.Debug(ctx, "skipping organization skill settings plan-time check", map[string]any{
			"organization_id": orgID.String(),
			"error":           err.Error(),
		})
		return
	}

	if live.MembersCanDisableSkills {
		resp.Diagnostics.AddAttributeWarning(
			path.Root("members_can_disable_skills"),
			"Overwriting an out-of-band value",
			fmt.Sprintf("Members of organization %s can turn off its skills now, and applying will stop that. "+
				"The plan does not show this change because the setting is not in the Terraform state.\n\n"+
				"To see the change in the plan, first run `terraform import coderd_agents_skill_settings.<name> %s`.", orgID, orgID),
		)
	}
}

func (r *AgentsSkillSettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, err := r.Client.OrganizationByName(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization %q, got error: %s", req.ID, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org.ID.String())...)
}

func agentsSkillSettingsDiag(action string, orgID uuid.UUID, err error) diag.Diagnostics {
	var diags diag.Diagnostics

	if isHTTPNotFound(err) {
		diags.AddError("Organization Not Found, Insufficient Permissions, or Unsupported Coder Version", fmt.Sprintf(
			"Unable to %s the skill settings of organization %s: the deployment returned 404 for /api/experimental/organizations/%s/skill-settings. "+
				"This resource requires an existing organization, Coder version %s or later, and a token with access to the organization. "+
				"Original error: %s",
			action, orgID, orgID, agentsSkillSettingsMinVersion, err))
		return diags
	}

	diags.AddError("Client Error", fmt.Sprintf("Unable to %s the skill settings of organization %s, got error: %s", action, orgID, err))
	return diags
}
