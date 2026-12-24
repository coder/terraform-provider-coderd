package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/internal/codersdkvalidator"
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

const (
	agentsProjectSkillMinVersion            = "2.39.0"
	agentsProjectSkillDisplayNameMinVersion = "2.40.0"

	// agentsProjectSkillOwnerKey is the private state key of the project
	// owner's ID, which findProject needs. No answer about a skill has it.
	agentsProjectSkillOwnerKey = "project_owner_id"
)

// An older Coder drops display_name from a request without an error.
var agentsProjectSkillDisplayNameUnsupported = diag.NewAttributeErrorDiagnostic(
	path.Root("display_name"),
	"Skill display name not supported by this Coder deployment",
	"The Coder server did not store `display_name`. This attribute requires Coder v"+agentsProjectSkillDisplayNameMinVersion+" or later. Upgrade Coder, or remove `display_name`.",
)

var (
	_ resource.Resource                   = &AgentsProjectSkillResource{}
	_ resource.ResourceWithConfigure      = &AgentsProjectSkillResource{}
	_ resource.ResourceWithImportState    = &AgentsProjectSkillResource{}
	_ resource.ResourceWithModifyPlan     = &AgentsProjectSkillResource{}
	_ resource.ResourceWithValidateConfig = &AgentsProjectSkillResource{}
)

func NewAgentsProjectSkillResource() resource.Resource {
	return &AgentsProjectSkillResource{}
}

type AgentsProjectSkillResource struct {
	data *CoderdProviderData
}

type AgentsProjectSkillResourceModel struct {
	ID             UUID         `tfsdk:"id"`
	OrganizationID UUID         `tfsdk:"organization_id"`
	ProjectID      UUID         `tfsdk:"project_id"`
	Name           types.String `tfsdk:"name"`
	Content        types.String `tfsdk:"content"`
	Enabled        types.Bool   `tfsdk:"enabled"`
	ModelInvocable types.Bool   `tfsdk:"model_invocable"`
	Action         types.Bool   `tfsdk:"action"`
	DisplayName    types.String `tfsdk:"display_name"`
}

func (r *AgentsProjectSkillResource) experimentalClient() *codersdk.ExperimentalClient {
	return codersdk.NewExperimentalClient(r.data.Client)
}

func (r *AgentsProjectSkillResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_project_skill"
}

func (r *AgentsProjectSkillResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	attributes := agentsSkillAttributes()
	attributes["organization_id"] = schema.StringAttribute{
		MarkdownDescription: "ID of the organization that the project belongs to.",
		CustomType:          UUIDType,
		Required:            true,
		PlanModifiers: []planmodifier.String{
			stringplanmodifier.RequiresReplace(),
		},
	}
	attributes["project_id"] = schema.StringAttribute{
		MarkdownDescription: "ID of the project that the skill belongs to.",
		CustomType:          UUIDType,
		Required:            true,
		PlanModifiers: []planmodifier.String{
			stringplanmodifier.RequiresReplace(),
		},
	}
	attributes["action"] = schema.BoolAttribute{
		MarkdownDescription: "Whether Coder shows a button for the skill above the message box, on the project page and in the project's chats. Defaults to false.",
		Optional:            true,
		Computed:            true,
		Default:             booldefault.StaticBool(false),
	}
	attributes["display_name"] = schema.StringAttribute{
		MarkdownDescription: fmt.Sprintf("Label of the `action` button, on one line and at most %d characters. If omitted, the button shows `name`. Requires a Coder deployment running v%s or later.", codersdk.MaxSkillDisplayNameLength, agentsProjectSkillDisplayNameMinVersion),
		Optional:            true,
		Validators: []validator.String{
			stringvalidator.UTF8LengthBetween(1, codersdk.MaxSkillDisplayNameLength),
			codersdkvalidator.Trimmed(),
			stringvalidator.RegexMatches(regexp.MustCompile(`^[^\p{Cc}\p{Zl}\p{Zp}]*$`), "must be on one line, without control characters"),
		},
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsProjectSkillMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsProjectSkillMinVersion + ") and later.\n\n" +
			"Manages a [project skill](https://coder.com/docs/coder-agents/extending-agents#project-skills) for Coder Agents. " +
			"Only chats in the project can use it. A project can have at most 100 skills.",
		Attributes: attributes,
	}
}

func (r *AgentsProjectSkillResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AgentsProjectSkillResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	validateAgentsSkill(ctx, req, resp)
}

func (r *AgentsProjectSkillResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_project_skill is experimental. Changes are expected, and it is not recommended for production use.",
	)
	planAgentsSkillModelInvocable(ctx, req, resp)
}

func (r *AgentsProjectSkillResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan AgentsProjectSkillResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	organizationID, projectID := plan.OrganizationID.ValueUUID(), plan.ProjectID.ValueUUID()

	tflog.Info(ctx, "creating project skill", map[string]any{"project_id": plan.ProjectID.ValueString(), "name": plan.Name.ValueString()})
	// The project comes first: if this request fails, Coder has no new skill.
	project, err := r.experimentalClient().GetChatProject(ctx, organizationID, projectID)
	if err != nil {
		resp.Diagnostics.Append(plan.diag("create", err)...)
		return
	}
	skill, err := r.experimentalClient().CreateChatProjectSkill(ctx, organizationID, projectID, codersdk.CreateSkillRequest{
		Content:        plan.Content.ValueString(),
		Action:         boolPtrOrNil(plan.Action),
		DisplayName:    stringPtrOrNil(plan.DisplayName),
		ModelInvocable: boolPtrOrNil(plan.ModelInvocable),
	})
	if err != nil {
		resp.Diagnostics.Append(plan.diag("create", err)...)
		return
	}
	// The create request cannot turn a skill off. If this request fails,
	// the state below still records the skill, so Terraform taints it instead
	// of losing track of it.
	if !plan.Enabled.ValueBool() {
		disabled, err := r.experimentalClient().UpdateChatProjectSkill(ctx, organizationID, projectID, skill.Name, codersdk.UpdateSkillRequest{
			Enabled: boolPtrOrNil(plan.Enabled),
		})
		if err != nil {
			resp.Diagnostics.Append(plan.diag("turn off", err)...)
		} else {
			skill = disabled
		}
	}
	state := plan
	state.setSkill(skill)
	if !plan.DisplayName.IsNull() && state.DisplayName.IsNull() {
		resp.Diagnostics.Append(agentsProjectSkillDisplayNameUnsupported)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	resp.Diagnostics.Append(setAgentsProjectSkillOwner(ctx, resp.Private, project.OwnerID)...)
}

func (r *AgentsProjectSkillResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state AgentsProjectSkillResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	ownerID, diags := agentsProjectSkillOwner(ctx, req.Private)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// An import does not know the owner.
	if ownerID == uuid.Nil {
		project, err := r.experimentalClient().GetChatProject(ctx, state.OrganizationID.ValueUUID(), state.ProjectID.ValueUUID())
		if err != nil {
			resp.Diagnostics.Append(state.diag("read", err)...)
			return
		}
		ownerID = project.OwnerID
		resp.Diagnostics.Append(setAgentsProjectSkillOwner(ctx, resp.Private, ownerID)...)
	}

	skill, err := r.findSkill(ctx, state, ownerID)
	if err != nil {
		resp.Diagnostics.Append(state.diag("read", err)...)
		return
	}
	if skill == nil {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Skill %q of project %s not found. Marking as deleted.", state.Name.ValueString(), state.ProjectID.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	}
	state.setSkill(*skill)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsProjectSkillResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state AgentsProjectSkillResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "updating project skill", map[string]any{"id": state.ID.ValueString()})
	if patch := plan.updateRequest(state); patch != (codersdk.UpdateSkillRequest{}) {
		skill, err := r.experimentalClient().UpdateChatProjectSkill(ctx, state.OrganizationID.ValueUUID(), state.ProjectID.ValueUUID(), state.Name.ValueString(), patch)
		if err != nil {
			resp.Diagnostics.Append(state.diag("update", err)...)
			return
		}
		state.setSkill(skill)
	}
	if !plan.DisplayName.IsNull() && state.DisplayName.IsNull() {
		resp.Diagnostics.Append(agentsProjectSkillDisplayNameUnsupported)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsProjectSkillResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state AgentsProjectSkillResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	ownerID, diags := agentsProjectSkillOwner(ctx, req.Private)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "deleting project skill", map[string]any{"id": state.ID.ValueString()})
	err := r.experimentalClient().DeleteChatProjectSkill(ctx, state.OrganizationID.ValueUUID(), state.ProjectID.ValueUUID(), state.Name.ValueString())
	if isHTTPNotFound(err) {
		// The token of a user who can only use the project gets a 404 here
		// although it can read the skill.
		if skill, findErr := r.findSkill(ctx, state, ownerID); skill == nil && findErr == nil {
			return
		}
	}
	if err != nil {
		resp.Diagnostics.Append(state.diag("delete", err)...)
	}
}

func (r *AgentsProjectSkillResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) != 3 {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected `<organization-name>/<project-id>/<skill-name>`, got %q.", req.ID))
		return
	}
	projectID, err := uuid.Parse(parts[1])
	if err != nil {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected `<organization-name>/<project-id>/<skill-name>`, but %q is not a project ID: %s.", parts[1], err))
		return
	}
	organization, err := r.data.Client.OrganizationByName(ctx, parts[0])
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Failed to get organization %q: %s", parts[0], err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), UUIDValue(organization.ID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), UUIDValue(projectID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), parts[2])...)
}

// findSkill returns nil only if Coder no longer has the skill. Coder also
// answers 404 if the token cannot read the project, so a 404 is proof only if
// findProject can tell whether the project is there.
func (r *AgentsProjectSkillResource) findSkill(ctx context.Context, state AgentsProjectSkillResourceModel, ownerID uuid.UUID) (*codersdk.Skill, error) {
	organizationID, projectID := state.OrganizationID.ValueUUID(), state.ProjectID.ValueUUID()
	skill, err := r.experimentalClient().ChatProjectSkill(ctx, organizationID, projectID, state.Name.ValueString())
	if err == nil {
		return &skill, nil
	}
	if isHTTPNotFound(err) {
		if _, findErr := findProject(ctx, r.data.Client, organizationID, projectID, ownerID); findErr == nil {
			return nil, nil
		}
	}
	return nil, err
}

// agentsProjectSkillOwner returns uuid.Nil if the private state has no owner.
func agentsProjectSkillOwner(ctx context.Context, private privateState) (uuid.UUID, diag.Diagnostics) {
	var ownerID uuid.UUID
	value, diags := private.GetKey(ctx, agentsProjectSkillOwnerKey)
	if value != nil {
		if err := json.Unmarshal(value, &ownerID); err != nil {
			diags.AddError("Client Error", fmt.Sprintf("Failed to unmarshal the project owner in the private state: %s", err))
		}
	}
	return ownerID, diags
}

func setAgentsProjectSkillOwner(ctx context.Context, private privateState, ownerID uuid.UUID) diag.Diagnostics {
	return private.SetKey(ctx, agentsProjectSkillOwnerKey, []byte(strconv.Quote(ownerID.String())))
}

func (m AgentsProjectSkillResourceModel) updateRequest(state AgentsProjectSkillResourceModel) codersdk.UpdateSkillRequest {
	var req codersdk.UpdateSkillRequest
	// These three go together, see AgentsSkillResource.Update.
	if !m.Content.Equal(state.Content) || !m.Enabled.Equal(state.Enabled) || !m.ModelInvocable.Equal(state.ModelInvocable) {
		req.Content = stringPtrOrNil(m.Content)
		req.Enabled = boolPtrOrNil(m.Enabled)
		req.ModelInvocable = boolPtrOrNil(m.ModelInvocable)
	}
	if !m.Action.Equal(state.Action) {
		req.Action = boolPtrOrNil(m.Action)
	}
	if !m.DisplayName.Equal(state.DisplayName) {
		req.DisplayName = new(m.DisplayName.ValueString())
	}
	return req
}

func (m *AgentsProjectSkillResourceModel) setSkill(skill codersdk.Skill) {
	m.ID = UUIDValue(skill.ID)
	m.Name = types.StringValue(skill.Name)
	m.Content = types.StringValue(skill.Content)
	m.Enabled = types.BoolValue(skill.Enabled)
	m.ModelInvocable = types.BoolValue(skill.ModelInvocable)
	m.Action = types.BoolValue(skill.Action)
	m.DisplayName = stringValueOrNull(skill.DisplayName)
}

func (m AgentsProjectSkillResourceModel) diag(action string, err error) (diags diag.Diagnostics) {
	// To an older Coder, a request with only display_name is empty.
	var apiErr *codersdk.Error
	if errors.As(err, &apiErr) && apiErr.StatusCode() == http.StatusBadRequest && apiErr.Message == "No skill fields to update." {
		return diag.Diagnostics{agentsProjectSkillDisplayNameUnsupported}
	}
	summary := "Client Error"
	detail := fmt.Sprintf("Unable to %s skill %q of project %s, got error: %s", action, m.Name.ValueString(), m.ProjectID.ValueString(), err)
	if isHTTPNotFound(err) {
		summary = "Agents Project or Skill Not Found, Insufficient Permissions, or Unsupported Coder Version"
		detail += "\n\nThe project must exist, and the token must belong to a user who can change it, " +
			"such as its owner, an organization admin or a deployment owner. " +
			"The Coder server must be version " + agentsProjectSkillMinVersion + " or later."
	}
	diags.AddError(summary, detail)
	return diags
}
