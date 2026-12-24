package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const agentsSkillMinVersion = "2.39.0"

var (
	_ resource.Resource                   = &AgentsSkillResource{}
	_ resource.ResourceWithConfigure      = &AgentsSkillResource{}
	_ resource.ResourceWithImportState    = &AgentsSkillResource{}
	_ resource.ResourceWithModifyPlan     = &AgentsSkillResource{}
	_ resource.ResourceWithValidateConfig = &AgentsSkillResource{}
)

func NewAgentsSkillResource() resource.Resource {
	return &AgentsSkillResource{}
}

type AgentsSkillResource struct {
	data *CoderdProviderData
}

type AgentsSkillResourceModel struct {
	ID             UUID         `tfsdk:"id"`
	OrganizationID UUID         `tfsdk:"organization_id"`
	Name           types.String `tfsdk:"name"`
	Content        types.String `tfsdk:"content"`
	Enabled        types.Bool   `tfsdk:"enabled"`
	ModelInvocable types.Bool   `tfsdk:"model_invocable"`
	ACL            types.Object `tfsdk:"acl"`
}

func (r *AgentsSkillResource) experimentalClient() *codersdk.ExperimentalClient {
	return codersdk.NewExperimentalClient(r.data.Client)
}

func (r *AgentsSkillResource) acl(organizationID uuid.UUID, name string) agentsACL[codersdk.OrganizationSkillRole] {
	client := r.experimentalClient()
	return agentsACL[codersdk.OrganizationSkillRole]{
		noun:        "skill",
		roleRead:    codersdk.OrganizationSkillRoleRead,
		roleDeleted: codersdk.OrganizationSkillRoleDeleted,
		get: func(ctx context.Context) (users, groups []uuid.UUID, err error) {
			acl, err := client.OrganizationSkillACL(ctx, organizationID, name)
			users = agentsACLIDs(acl.Users, func(user codersdk.OrganizationSkillUser) uuid.UUID { return user.ID })
			groups = agentsACLIDs(acl.Groups, func(group codersdk.OrganizationSkillGroup) uuid.UUID { return group.ID })
			return users, groups, err
		},
		patch: func(ctx context.Context, userRoles, groupRoles map[string]codersdk.OrganizationSkillRole) error {
			return client.UpdateOrganizationSkillACL(ctx, organizationID, name, codersdk.UpdateOrganizationSkillACLRequest{
				UserRoles:  userRoles,
				GroupRoles: groupRoles,
			})
		},
	}
}

func (r *AgentsSkillResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_skill"
}

func (r *AgentsSkillResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	attributes := agentsSkillAttributes()
	attributes["organization_id"] = schema.StringAttribute{
		MarkdownDescription: "Organization ID that owns the skill.",
		CustomType:          UUIDType,
		Required:            true,
		PlanModifiers: []planmodifier.String{
			stringplanmodifier.RequiresReplace(),
		},
	}
	attributes["acl"] = agentsACLAttribute("skill", "Owners, organization admins and auditors")
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsSkillMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsSkillMinVersion + ") and later.\n\n" +
			"Manages an [organization skill](https://coder.com/docs/coder-agents/extending-agents#organization-skills) for Coder Agents.",
		Attributes: attributes,
	}
}

// agentsSkillAttributes returns the attributes that every skill has, whoever
// owns it.
func agentsSkillAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": schema.StringAttribute{
			MarkdownDescription: "Skill ID.",
			CustomType:          UUIDType,
			Computed:            true,
			PlanModifiers: []planmodifier.String{
				stringplanmodifier.UseStateForUnknown(),
			},
		},
		"name": schema.StringAttribute{
			MarkdownDescription: "Skill name, as lowercase alphanumeric words separated by hyphens. It must match the `name` in the frontmatter of `content`.",
			Required:            true,
			Validators: []validator.String{
				stringvalidator.RegexMatches(codersdk.SkillNamePattern, "must be lowercase alphanumeric words separated by hyphens"),
				stringvalidator.LengthAtMost(codersdk.MaxSkillNameBytes),
			},
			PlanModifiers: []planmodifier.String{
				stringplanmodifier.RequiresReplace(),
			},
		},
		"content": schema.StringAttribute{
			MarkdownDescription: "Raw `SKILL.md` content of at most 64 KiB: YAML frontmatter with a `name` and an optional `description` of at most 4 KiB, followed by the instructions in Markdown. Set `disable-model-invocation: true` in the frontmatter to stop agents from loading the skill on their own.",
			Required:            true,
		},
		"enabled": schema.BoolAttribute{
			MarkdownDescription: "Whether the skill is turned on. Defaults to true.",
			Optional:            true,
			Computed:            true,
			Default:             booldefault.StaticBool(true),
		},
		"model_invocable": schema.BoolAttribute{
			MarkdownDescription: "Whether agents can load the skill on their own. Set by `disable-model-invocation` in the frontmatter of `content`.",
			Computed:            true,
		},
	}
}

func (r *AgentsSkillResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	data, ok := req.ProviderData.(*CoderdProviderData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *CoderdProviderData, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}
	r.data = data
}

func (r *AgentsSkillResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	validateAgentsSkill(ctx, req, resp)
}

// validateAgentsSkill checks content, and that it has the configured name.
func validateAgentsSkill(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config struct{ Name, Content types.String }
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("name"), &config.Name)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("content"), &config.Content)...)
	if resp.Diagnostics.HasError() || config.Content.IsNull() || config.Content.IsUnknown() {
		return
	}
	parsed, err := codersdk.ParseSkillContent(config.Content.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("content"), "Invalid Skill Content", fmt.Sprintf("`content` is not a valid `SKILL.md`: %s.", err))
		return
	}
	if !config.Name.IsNull() && !config.Name.IsUnknown() && config.Name.ValueString() != parsed.Name {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Skill Name Mismatch", fmt.Sprintf("`name` is %q, but the frontmatter of `content` sets `name` to %q. Coder names a skill from its frontmatter, so the two must match.", config.Name.ValueString(), parsed.Name))
	}
}

func (r *AgentsSkillResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_skill is experimental. Changes are expected, and it is not recommended for production use.",
	)
	planAgentsSkillModelInvocable(ctx, req, resp)
}

// planAgentsSkillModelInvocable derives model_invocable from content.
func planAgentsSkillModelInvocable(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var content types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("content"), &content)...)
	if resp.Diagnostics.HasError() || content.IsUnknown() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("model_invocable"), !codersdk.SkillDisablesModelInvocation(content.ValueString()))...)
}

func (r *AgentsSkillResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan AgentsSkillResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	organizationID := plan.OrganizationID.ValueUUID()

	tflog.Info(ctx, "creating organization skill", map[string]any{"organization_id": plan.OrganizationID.ValueString(), "name": plan.Name.ValueString()})
	skill, err := r.experimentalClient().CreateOrganizationSkill(ctx, organizationID, codersdk.CreateSkillRequest{
		Content:        plan.Content.ValueString(),
		ModelInvocable: boolPtrOrNil(plan.ModelInvocable),
	})
	if err != nil {
		resp.Diagnostics.Append(agentsSkillCreateDiag(organizationID, err)...)
		return
	}
	// The create request cannot turn a skill off or set its access list. If
	// a follow-up request fails, the state below still records the skill, so
	// Terraform taints it instead of losing track of it.
	if !plan.Enabled.ValueBool() {
		disabled, err := r.experimentalClient().UpdateOrganizationSkill(ctx, organizationID, skill.Name, codersdk.UpdateSkillRequest{
			Enabled: boolPtrOrNil(plan.Enabled),
		})
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Created skill %q, but unable to turn it off, got error: %s", skill.Name, err))
		} else {
			skill = disabled
		}
	}
	acl := r.acl(organizationID, skill.Name).sync(ctx, plan.ACL, &resp.Diagnostics)
	state := agentsSkillState(plan.OrganizationID, skill, acl)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsSkillResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state AgentsSkillResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	organizationID := state.OrganizationID.ValueUUID()
	skill, err := r.experimentalClient().OrganizationSkillByName(ctx, organizationID, state.Name.ValueString())
	if err != nil {
		if isNotFound(err) {
			resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Skill %q not found. Marking as deleted.", state.Name.ValueString()))
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read skill, got error: %s", err))
		return
	}
	acl := r.acl(organizationID, skill.Name).read(ctx, state.ACL, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	refreshed := agentsSkillState(state.OrganizationID, skill, acl)
	resp.Diagnostics.Append(resp.State.Set(ctx, &refreshed)...)
}

func (r *AgentsSkillResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state AgentsSkillResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	organizationID := state.OrganizationID.ValueUUID()
	acl := r.acl(organizationID, state.Name.ValueString()).update(ctx, plan.ACL, state.ACL, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.Content.Equal(state.Content) && plan.Enabled.Equal(state.Enabled) && plan.ModelInvocable.Equal(state.ModelInvocable) {
		state.ACL = acl
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		return
	}
	tflog.Info(ctx, "updating organization skill", map[string]any{"id": state.ID.ValueString()})
	// Coder 2.40 and later keep the stored model_invocable when a PATCH
	// omits it, even if the new content says otherwise, so every PATCH
	// sends all three fields.
	skill, err := r.experimentalClient().UpdateOrganizationSkill(ctx, organizationID, state.Name.ValueString(), codersdk.UpdateSkillRequest{
		Content:        stringPtrOrNil(plan.Content),
		Enabled:        boolPtrOrNil(plan.Enabled),
		ModelInvocable: boolPtrOrNil(plan.ModelInvocable),
	})
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update skill, got error: %s", err))
		return
	}
	updated := agentsSkillState(state.OrganizationID, skill, acl)
	resp.Diagnostics.Append(resp.State.Set(ctx, &updated)...)
}

func (r *AgentsSkillResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state AgentsSkillResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	tflog.Info(ctx, "deleting organization skill", map[string]any{"id": state.ID.ValueString()})
	if err := r.experimentalClient().DeleteOrganizationSkill(ctx, state.OrganizationID.ValueUUID(), state.Name.ValueString()); err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to delete skill, got error: %s", err))
	}
}

func (r *AgentsSkillResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) != 2 {
		resp.Diagnostics.AddError("Invalid Import ID", "Expected `<organization-name>/<skill-name>`.")
		return
	}
	org, err := r.data.Client.OrganizationByName(ctx, parts[0])
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Failed to get organization %q: %s", parts[0], err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org.ID.String())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), parts[1])...)
}

func agentsSkillState(organizationID UUID, skill codersdk.Skill, acl types.Object) AgentsSkillResourceModel {
	return AgentsSkillResourceModel{
		ID:             UUIDValue(skill.ID),
		OrganizationID: organizationID,
		Name:           types.StringValue(skill.Name),
		Content:        types.StringValue(skill.Content),
		Enabled:        types.BoolValue(skill.Enabled),
		ModelInvocable: types.BoolValue(skill.ModelInvocable),
		ACL:            acl,
	}
}

func agentsSkillCreateDiag(organizationID uuid.UUID, err error) diag.Diagnostics {
	var diags diag.Diagnostics
	if isHTTPNotFound(err) {
		diags.AddError("Organization Not Found or Unsupported Coder Version", fmt.Sprintf(
			"Unable to create skill: the deployment returned 404 for /api/experimental/organizations/%s/skills. "+
				"This resource requires Coder version %s or later and an organization that the token can read. "+
				"Original error: %s",
			organizationID, agentsSkillMinVersion, err))
		return diags
	}
	diags.AddError("Client Error", fmt.Sprintf("Unable to create skill, got error: %s", err))
	return diags
}
