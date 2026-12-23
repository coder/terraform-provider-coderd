package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &AgentsModelOverrideResource{}
var _ resource.ResourceWithImportState = &AgentsModelOverrideResource{}
var _ resource.ResourceWithModifyPlan = &AgentsModelOverrideResource{}

const (
	agentsModelOverrideMinVersion            = "2.37.0"
	agentsModelOverrideComputerUseMinVersion = "2.40.0"

	// Before this version, the advisor context needs an experiment that the SDK
	// no longer lists.
	agentsModelOverrideAdvisorVersion    = "2.40.0"
	agentsModelOverrideAdvisorExperiment = "chat-advisor"
)

type AgentsModelOverrideResource struct {
	*CoderdProviderData
}

type AgentsModelOverrideResourceModel struct {
	OrganizationID  UUID         `tfsdk:"organization_id"`
	Context         types.String `tfsdk:"context"`
	ModelID         UUID         `tfsdk:"model_id"`
	ReasoningEffort types.String `tfsdk:"reasoning_effort"`
}

func NewAgentsModelOverrideResource() resource.Resource {
	return &AgentsModelOverrideResource{}
}

func agentsModelOverrideContexts() []string {
	var contexts []string
	for _, overrideContext := range codersdk.AllChatModelOverrideContexts() {
		contexts = append(contexts, string(overrideContext))
	}
	return contexts
}

func (r *AgentsModelOverrideResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_model_override"
}

func (r *AgentsModelOverrideResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsModelOverrideMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsModelOverrideMinVersion + ") and later.\n\n" +
			"Pins a Coder Agents context, such as subagents or chat titles, to a model for one organization. See [model overrides](https://coder.com/docs/coder-agents/models#model-overrides).\n\n" +
			"Use one resource per organization and context. If Coder already has a different override for the context, the plan fails. Import that override to manage it with Terraform.\n\n" +
			"Destroying this resource clears the override. Renaming it without a `moved` block can do the same.",
		Attributes: map[string]schema.Attribute{
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "Organization ID that the override applies to.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"context": schema.StringAttribute{
				MarkdownDescription: "What the override applies to: `general` (write-capable subagents), `explore` (read-only subagents), `title_generation` (chat titles, status labels and summaries), `compaction`, `advisor` or `computer_use`. " +
					"`computer_use` requires a Coder deployment running v" + agentsModelOverrideComputerUseMinVersion + " or later with the `" + string(codersdk.ExperimentChatVirtualDesktop) + "` experiment. " +
					"Before v" + agentsModelOverrideAdvisorVersion + ", `advisor` requires the `" + agentsModelOverrideAdvisorExperiment + "` experiment. " +
					"To set the model for new chats, use `coderd_agents_default_model`.",
				Required: true,
				Validators: []validator.String{
					stringvalidator.OneOf(agentsModelOverrideContexts()...),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"model_id": schema.StringAttribute{
				MarkdownDescription: "ID of an enabled `coderd_agents_model` in the same organization.",
				CustomType:          UUIDType,
				Required:            true,
			},
			"reasoning_effort": schema.StringAttribute{
				MarkdownDescription: "Reasoning effort for this context. Valid values are `" + strings.Join(codersdk.ChatModelReasoningEffortValues(), "`, `") + "`, but the model must offer the level.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.OneOf(codersdk.ChatModelReasoningEffortValues()...),
				},
			},
		},
	}
}

func (r *AgentsModelOverrideResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AgentsModelOverrideResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data AgentsModelOverrideResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	live, err := r.live(ctx, data)
	if err != nil {
		resp.Diagnostics.Append(agentsModelOverrideDiag("read", data, err)...)
		return
	}
	if live == nil {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("The `%s` model override of organization %s not found. Marking as deleted.", data.Context.ValueString(), data.OrganizationID.ValueUUID()))
		resp.State.RemoveResource(ctx)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, live)...)
}

func (r *AgentsModelOverrideResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data AgentsModelOverrideResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Terraform runs ModifyPlan again during apply, with every value known, but
	// ModifyPlan skips the conflict check when the lookup fails.
	live, err := r.live(ctx, data)
	if err != nil {
		resp.Diagnostics.Append(agentsModelOverrideDiag("read", data, err)...)
		return
	}
	resp.Diagnostics.Append(agentsModelOverrideConflictDiag(data, live)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.put(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsModelOverrideResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data AgentsModelOverrideResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.put(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsModelOverrideResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data AgentsModelOverrideResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The API has no DELETE; an empty model ID clears the override.
	_, err := r.Client.UpdateOrganizationChatModelOverride(ctx, data.OrganizationID.ValueUUID(),
		codersdk.ChatModelOverrideContext(data.Context.ValueString()), codersdk.UpdateChatModelOverrideRequest{})
	if err != nil {
		resp.Diagnostics.Append(agentsModelOverrideDiag("clear", data, err)...)
	}
}

func (r *AgentsModelOverrideResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_model_override is experimental. Changes are expected, and it is not recommended for production use.",
	)

	if req.Plan.Raw.IsNull() || r.CoderdProviderData == nil {
		return
	}

	var plan AgentsModelOverrideResourceModel
	var managedOrgID UUID
	var managedContext types.String
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("organization_id"), &managedOrgID)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("context"), &managedContext)...)
	if resp.Diagnostics.HasError() || plan.OrganizationID.IsUnknown() || plan.Context.IsUnknown() ||
		plan.ModelID.IsUnknown() || plan.ReasoningEffort.IsUnknown() {
		return
	}
	if plan.OrganizationID.Equal(managedOrgID) && plan.Context.Equal(managedContext) {
		return
	}

	live, err := r.live(ctx, plan)
	if isHTTPNotFound(err) {
		resp.Diagnostics.Append(agentsModelOverrideDiag("read", plan, err)...)
		return
	}
	if err != nil {
		// Create repeats the check and reports the error.
		tflog.Debug(ctx, "skipping model override plan-time conflict check", map[string]any{
			"error": err.Error(),
		})
		return
	}
	resp.Diagnostics.Append(agentsModelOverrideConflictDiag(plan, live)...)
}

func (r *AgentsModelOverrideResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	organization, overrideContext, _ := strings.Cut(req.ID, "/")
	if !slices.Contains(agentsModelOverrideContexts(), overrideContext) {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf(
			"Expected `<organization>/<context>`, where the context is one of %s, got %q.",
			strings.Join(agentsModelOverrideContexts(), ", "), req.ID))
		return
	}
	org, err := r.Client.OrganizationByName(ctx, organization)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization %q, got error: %s", organization, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org.ID.String())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("context"), overrideContext)...)
}

// live returns the override that Coder has for the organization and context of
// data, or nil when it has none.
func (r *AgentsModelOverrideResource) live(ctx context.Context, data AgentsModelOverrideResourceModel) (*AgentsModelOverrideResourceModel, error) {
	resp, err := r.Client.OrganizationChatModelOverrides(ctx, data.OrganizationID.ValueUUID())
	if err != nil {
		return nil, err
	}
	for _, override := range resp.Overrides {
		if string(override.Context) == data.Context.ValueString() {
			err := data.setOverride(override)
			return &data, err
		}
	}
	return nil, nil
}

// put stores the override in data and updates data from the response.
func (r *AgentsModelOverrideResource) put(ctx context.Context, data *AgentsModelOverrideResourceModel) diag.Diagnostics {
	override, err := r.Client.UpdateOrganizationChatModelOverride(ctx, data.OrganizationID.ValueUUID(),
		codersdk.ChatModelOverrideContext(data.Context.ValueString()), codersdk.UpdateChatModelOverrideRequest{
			ModelConfigID:   data.ModelID.ValueString(),
			ReasoningEffort: data.ReasoningEffort.ValueStringPointer(),
		})
	if err == nil {
		err = data.setOverride(override)
	}
	if err != nil {
		return agentsModelOverrideDiag("set", *data, err)
	}
	return nil
}

func (m *AgentsModelOverrideResourceModel) setOverride(override codersdk.ChatModelOverrideResponse) error {
	modelID, err := uuid.Parse(override.ModelConfigID)
	if err != nil {
		return fmt.Errorf("parse model ID %q: %w", override.ModelConfigID, err)
	}
	m.ModelID = UUIDValue(modelID)
	m.ReasoningEffort = types.StringPointerValue(override.ReasoningEffort)
	return nil
}

// agentsModelOverrideConflictDiag returns an error when Coder already has an
// override with other values than the plan.
func agentsModelOverrideConflictDiag(plan AgentsModelOverrideResourceModel, live *AgentsModelOverrideResourceModel) diag.Diagnostics {
	var diags diag.Diagnostics
	if live == nil || (live.ModelID.Equal(plan.ModelID) && live.ReasoningEffort.Equal(plan.ReasoningEffort)) {
		return diags
	}

	orgID, overrideContext := plan.OrganizationID.ValueUUID(), plan.Context.ValueString()
	diags.AddError("Agents Model Override Already Exists", fmt.Sprintf(
		"Organization %s already has a `%s` model override with different values: model_id %s, reasoning_effort %s. "+
			"Terraform does not overwrite an override that it does not manage. "+
			"To manage the existing override, import it with the ID `%s/%s`, then set the values that you want.",
		orgID, overrideContext, live.ModelID, live.ReasoningEffort, orgID, overrideContext))
	return diags
}

func agentsModelOverrideDiag(action string, data AgentsModelOverrideResourceModel, err error) diag.Diagnostics {
	var diags diag.Diagnostics
	orgID, overrideContext := data.OrganizationID.ValueUUID(), data.Context.ValueString()

	if isHTTPNotFound(err) {
		var contextRequirement string
		switch codersdk.ChatModelOverrideContext(overrideContext) {
		case codersdk.ChatModelOverrideContextComputerUse:
			contextRequirement = fmt.Sprintf("The `%s` context requires Coder version %s or later and the `%s` experiment. ",
				overrideContext, agentsModelOverrideComputerUseMinVersion, codersdk.ExperimentChatVirtualDesktop)
		case codersdk.ChatModelOverrideContextAdvisor:
			contextRequirement = fmt.Sprintf("Before Coder version %s, the `%s` context requires the `%s` experiment. ",
				agentsModelOverrideAdvisorVersion, overrideContext, agentsModelOverrideAdvisorExperiment)
		}
		diags.AddError("Organization Not Found, Insufficient Permissions, or Unsupported Coder Version", fmt.Sprintf(
			"Unable to %s the `%s` model override of organization %s: the deployment returned 404 for /api/v2/organizations/%s/chats/model-overrides. "+
				"This resource requires an existing organization, Coder version %s or later, and a token that can manage the organization's model settings. "+
				"%sOriginal error: %s",
			action, overrideContext, orgID, orgID, agentsModelOverrideMinVersion, contextRequirement, err))
		return diags
	}

	diags.AddError("Client Error", fmt.Sprintf("Unable to %s the `%s` model override of organization %s, got error: %s", action, overrideContext, orgID, err))
	return diags
}
