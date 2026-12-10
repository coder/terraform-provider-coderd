package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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
	"gopkg.in/yaml.v3"
)

const agentsSkillMinVersion = "2.39.0"

// The server enforces the same limits and name pattern
// (skills.ParsePersonalSkillMarkdown). They are repeated here so that a
// violation fails at plan time.
const (
	agentsSkillMaxContentBytes     = 64 * 1024
	agentsSkillMaxNameBytes        = 256
	agentsSkillMaxDescriptionBytes = 4096
)

var (
	agentsSkillNamePattern    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	agentsSkillCommentPattern = regexp.MustCompile(`<!--[\s\S]*?-->`)
)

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
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsSkillMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsSkillMinVersion + ") and later.\n\n" +
			"Manages an [organization skill](https://coder.com/docs/coder-agents/extending-agents#organization-skills) for Coder Agents.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Skill ID.",
				CustomType:          UUIDType,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "Organization ID that owns the skill. Defaults to the provider default organization ID.",
				CustomType:          UUIDType,
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplaceIfConfigured(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Skill name, as lowercase alphanumeric words separated by hyphens. It must match the `name` in the frontmatter of `content`.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(agentsSkillNamePattern, "must be lowercase alphanumeric words separated by hyphens"),
					stringvalidator.LengthAtMost(agentsSkillMaxNameBytes),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"content": schema.StringAttribute{
				MarkdownDescription: "Raw `SKILL.md` content of at most 64 KiB: YAML frontmatter with a `name` and a `description` of at most 4 KiB, followed by the instructions in Markdown. Set `disable-model-invocation: true` in the frontmatter to stop agents from loading the skill on their own.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtMost(agentsSkillMaxContentBytes),
				},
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
			"acl": agentsACLAttribute("skill", "Users and groups that can use this skill. Owners, organization admins and auditors can use every skill. "+
				"Coder gives the organization's `Everyone` group access to new skills."),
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
	var config AgentsSkillResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.Content.IsNull() || config.Content.IsUnknown() {
		return
	}
	name, _, err := parseAgentsSkillFrontmatter(config.Content.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("content"), "Invalid Skill Content", fmt.Sprintf("`content` is not a valid `SKILL.md`: %s.", err))
		return
	}
	if !config.Name.IsNull() && !config.Name.IsUnknown() && config.Name.ValueString() != name {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Skill Name Mismatch", fmt.Sprintf("`name` is %q, but the frontmatter of `content` sets `name` to %q. Coder names a skill from its frontmatter, so the two must match.", config.Name.ValueString(), name))
	}
}

func (r *AgentsSkillResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_skill is experimental. Changes are expected, and it is not recommended for production use.",
	)
	if req.Plan.Raw.IsNull() {
		return
	}
	var content types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("content"), &content)...)
	if resp.Diagnostics.HasError() || content.IsUnknown() {
		return
	}
	// ValidateConfig reports content that does not parse.
	_, modelInvocable, err := parseAgentsSkillFrontmatter(content.ValueString())
	if err != nil {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("model_invocable"), modelInvocable)...)
}

func (r *AgentsSkillResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan AgentsSkillResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.OrganizationID.IsNull() || plan.OrganizationID.IsUnknown() {
		plan.OrganizationID = UUIDValue(r.data.DefaultOrganizationID)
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
			Enabled: plan.Enabled.ValueBoolPointer(),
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
	acl := r.acl(organizationID, skill.Name).read(ctx, &resp.Diagnostics)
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
	acl := state.ACL
	if !plan.ACL.Equal(state.ACL) {
		acl = r.acl(organizationID, state.Name.ValueString()).sync(ctx, plan.ACL, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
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

// Coder returns 404 when the organization does not exist, when the token
// cannot read it, and when the deployment has no organization skill API.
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

// parseAgentsSkillFrontmatter reads a SKILL.md file the way the server does
// (skills.ParsePersonalSkillMarkdown). The server's packages are not imported
// because they link the workspace networking stack into the provider, so
// TestAccAgentsSkillResourceContentRules holds this copy to a real server.
func parseAgentsSkillFrontmatter(content string) (name string, modelInvocable bool, err error) {
	lines := strings.Split(strings.TrimPrefix(content, "\xef\xbb\xbf"), "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return "", false, errors.New("missing opening frontmatter delimiter")
	}
	closing := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			closing = i
			break
		}
	}
	if closing < 0 {
		return "", false, errors.New("missing closing frontmatter delimiter")
	}
	// A typed struct would coerce values that the server rejects or ignores,
	// such as `name: 123` or `disable-model-invocation: "true"`.
	var frontmatter map[string]any
	if err := yaml.Unmarshal([]byte(strings.Join(lines[1:closing], "\n")), &frontmatter); err != nil {
		return "", false, fmt.Errorf("parse frontmatter YAML: %w", err)
	}
	name, err = agentsSkillFrontmatterString(frontmatter, "name")
	if err != nil {
		return "", false, err
	}
	if name == "" {
		return "", false, errors.New("frontmatter is missing the required \"name\" field")
	}
	description, err := agentsSkillFrontmatterString(frontmatter, "description")
	if err != nil {
		return "", false, err
	}
	if len(description) > agentsSkillMaxDescriptionBytes {
		return "", false, fmt.Errorf("frontmatter field \"description\" is %d bytes; the maximum Coder accepts is %d bytes", len(description), agentsSkillMaxDescriptionBytes)
	}
	body := agentsSkillCommentPattern.ReplaceAllString(strings.Join(lines[closing+1:], "\n"), "")
	if strings.TrimSpace(body) == "" {
		return "", false, errors.New("no instructions after the frontmatter; HTML comments do not count")
	}
	disabled, _ := frontmatter["disable-model-invocation"].(bool)
	return name, !disabled, nil
}

func agentsSkillFrontmatterString(frontmatter map[string]any, key string) (string, error) {
	value, ok := frontmatter[key]
	if !ok {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("frontmatter field %q must be a string", key)
	}
	return strings.TrimRight(text, "\r\n"), nil
}
