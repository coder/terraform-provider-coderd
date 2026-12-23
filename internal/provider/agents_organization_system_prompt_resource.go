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
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &AgentsOrganizationSystemPromptResource{}
var _ resource.ResourceWithImportState = &AgentsOrganizationSystemPromptResource{}
var _ resource.ResourceWithModifyPlan = &AgentsOrganizationSystemPromptResource{}

const agentsOrganizationSystemPromptMinVersion = "2.39.0"

type AgentsOrganizationSystemPromptResource struct {
	*CoderdProviderData
}

type AgentsOrganizationSystemPromptResourceModel struct {
	OrganizationID UUID                        `tfsdk:"organization_id"`
	SystemPrompt   agentsSystemPromptTextValue `tfsdk:"system_prompt"`
}

func NewAgentsOrganizationSystemPromptResource() resource.Resource {
	return &AgentsOrganizationSystemPromptResource{}
}

func (r *AgentsOrganizationSystemPromptResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_organization_system_prompt"
}

func (r *AgentsOrganizationSystemPromptResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsOrganizationSystemPromptMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsOrganizationSystemPromptMinVersion + ") and later.\n\n" +
			"Manages the [organization instructions](https://coder.com/docs/coder-agents/platform-controls/organizations#organization-instructions-add-to-the-system-prompt) for Coder Agents. Coder adds them after the deployment system prompt (`coderd_agents_system_prompt`) in new chats.\n\n" +
			"Use one resource per organization. If the organization already has instructions, import them before the first apply, or Terraform overwrites them.\n\n" +
			"Destroying this resource clears the instructions. If the organization is deleted outside Terraform, the plan does not show it. Remove this resource from your configuration in that case.",
		Attributes: map[string]schema.Attribute{
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "Organization ID that owns the instructions.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"system_prompt": schema.StringAttribute{
				MarkdownDescription: "Organization instructions, at most 128 KiB unless the deployment changes `CODER_CHAT_MAX_PROMPT_BYTES`.",
				CustomType:          agentsSystemPromptTextType{},
				Required:            true,
			},
		},
	}
}

func (r *AgentsOrganizationSystemPromptResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AgentsOrganizationSystemPromptResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data AgentsOrganizationSystemPromptResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	orgID := data.OrganizationID.ValueUUID()
	prompt, err := r.Client.OrganizationChatSystemPrompt(ctx, orgID)
	if err != nil {
		// Coder answers 200 on this route even for a deleted organization, so
		// a 404 must not drop the resource from state.
		resp.Diagnostics.Append(agentsOrganizationSystemPromptDiag("read", orgID, err)...)
		return
	}

	data.SystemPrompt = newAgentsSystemPromptTextValue(prompt.SystemPrompt)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsOrganizationSystemPromptResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data AgentsOrganizationSystemPromptResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Trace(ctx, "creating organization chat system prompt", map[string]any{
		"organization_id": data.OrganizationID.ValueString(),
	})

	resp.Diagnostics.Append(r.put(ctx, "create", data.OrganizationID.ValueUUID(), data.SystemPrompt.ValueString())...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsOrganizationSystemPromptResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data AgentsOrganizationSystemPromptResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Trace(ctx, "updating organization chat system prompt", map[string]any{
		"organization_id": data.OrganizationID.ValueString(),
	})

	resp.Diagnostics.Append(r.put(ctx, "update", data.OrganizationID.ValueUUID(), data.SystemPrompt.ValueString())...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsOrganizationSystemPromptResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data AgentsOrganizationSystemPromptResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Trace(ctx, "clearing organization chat system prompt", map[string]any{
		"organization_id": data.OrganizationID.ValueString(),
	})

	// The API has no DELETE; an empty prompt clears the setting.
	resp.Diagnostics.Append(r.put(ctx, "clear", data.OrganizationID.ValueUUID(), "")...)
}

func (r *AgentsOrganizationSystemPromptResource) put(ctx context.Context, action string, orgID uuid.UUID, prompt string) diag.Diagnostics {
	err := r.Client.UpdateOrganizationChatSystemPrompt(ctx, orgID, codersdk.UpdateOrganizationChatSystemPromptRequest{
		SystemPrompt: prompt,
	})
	if err != nil {
		return agentsOrganizationSystemPromptDiag(action, orgID, err)
	}
	return nil
}

func (r *AgentsOrganizationSystemPromptResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_organization_system_prompt is experimental. Changes are expected, and it is not recommended for production use.",
	)

	if req.Plan.Raw.IsNull() || r.CoderdProviderData == nil {
		return
	}

	var plan AgentsOrganizationSystemPromptResourceModel
	var managedOrgID UUID
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("organization_id"), &managedOrgID)...)
	if resp.Diagnostics.HasError() || plan.OrganizationID.IsUnknown() || plan.SystemPrompt.IsUnknown() {
		return
	}
	if plan.OrganizationID.Equal(managedOrgID) {
		return
	}

	orgID := plan.OrganizationID.ValueUUID()
	live, err := r.Client.OrganizationChatSystemPrompt(ctx, orgID)
	if err != nil {
		tflog.Debug(ctx, "skipping organization chat system prompt plan-time check", map[string]any{
			"organization_id": orgID.String(),
			"error":           err.Error(),
		})
		return
	}

	if live.SystemPrompt != "" &&
		codersdk.SanitizePromptText(live.SystemPrompt) != codersdk.SanitizePromptText(plan.SystemPrompt.ValueString()) {
		resp.Diagnostics.AddAttributeWarning(
			pathSystemPrompt,
			"Overwriting an out-of-band value",
			fmt.Sprintf("Organization %s already has instructions, and applying will overwrite them. "+
				"The plan does not show this change because the instructions are not in the Terraform state.\n\n"+
				"To keep them, first run `terraform import coderd_agents_organization_system_prompt.<name> %s`.", orgID, orgID),
		)
	}
}

func (r *AgentsOrganizationSystemPromptResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, err := r.Client.OrganizationByName(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization %q, got error: %s", req.ID, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org.ID.String())...)
}

func agentsOrganizationSystemPromptDiag(action string, orgID uuid.UUID, err error) diag.Diagnostics {
	var diags diag.Diagnostics

	if isHTTPNotFound(err) {
		diags.AddError("Organization Not Found, Insufficient Permissions, or Unsupported Coder Version", fmt.Sprintf(
			"Unable to %s the instructions of organization %s: the deployment returned 404 for /api/v2/organizations/%s/chats/config/system-prompt. "+
				"This resource requires an existing organization, Coder version %s or later, and a token with access to the organization's Coder Agents settings. "+
				"Original error: %s",
			action, orgID, orgID, agentsOrganizationSystemPromptMinVersion, err))
		return diags
	}

	diags.AddError("Client Error", fmt.Sprintf("Unable to %s the instructions of organization %s, got error: %s", action, orgID, err))
	return diags
}
