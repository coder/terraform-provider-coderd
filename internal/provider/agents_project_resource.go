package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/internal/codersdkvalidator"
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

const agentsProjectMinVersion = "2.39.0"

var (
	_ resource.Resource                = &AgentsProjectResource{}
	_ resource.ResourceWithConfigure   = &AgentsProjectResource{}
	_ resource.ResourceWithImportState = &AgentsProjectResource{}
	_ resource.ResourceWithModifyPlan  = &AgentsProjectResource{}
)

func NewAgentsProjectResource() resource.Resource {
	return &AgentsProjectResource{}
}

type AgentsProjectResource struct {
	data *CoderdProviderData
}

type AgentsProjectResourceModel struct {
	ID             UUID                        `tfsdk:"id"`
	OrganizationID UUID                        `tfsdk:"organization_id"`
	OwnerID        UUID                        `tfsdk:"owner_id"`
	Name           types.String                `tfsdk:"name"`
	Description    types.String                `tfsdk:"description"`
	Icon           types.String                `tfsdk:"icon"`
	Instructions   agentsSystemPromptTextValue `tfsdk:"instructions"`
}

func (r *AgentsProjectResource) experimentalClient() *codersdk.ExperimentalClient {
	return codersdk.NewExperimentalClient(r.data.Client)
}

func (r *AgentsProjectResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_project"
}

func (r *AgentsProjectResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsProjectMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsProjectMinVersion + ") and later.\n\n" +
			"Manages a [project](https://coder.com/docs/coder-agents/projects) for Coder Agents.\n\n" +
			"The user of the token that creates the project owns it. A project is private to its owner, and a user can own at most 100 projects.\n\n" +
			"~> **Warning**\nDestroying a project deletes its instructions, skills and memories. Its chats are kept.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Project ID.",
				CustomType:          UUIDType,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "ID of the organization that the project belongs to.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"owner_id": schema.StringAttribute{
				MarkdownDescription: "ID of the user who owns the project.",
				CustomType:          UUIDType,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Project name, at most 64 characters. Several projects can have the same name.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.UTF8LengthBetween(1, 64),
					codersdkvalidator.Trimmed(),
				},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "Project description, at most 1024 characters.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.UTF8LengthBetween(1, 1024),
				},
			},
			"icon": schema.StringAttribute{
				MarkdownDescription: "URL or path of the icon, for example `/emojis/1f680.png`.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.UTF8LengthBetween(1, 256),
					codersdkvalidator.Trimmed(),
				},
			},
			"instructions": schema.StringAttribute{
				MarkdownDescription: "Text that Coder adds to the system prompt of every chat in the project, at most 128 KiB unless the deployment changes `CODER_CHAT_MAX_PROMPT_BYTES`.",
				CustomType:          agentsSystemPromptTextType{},
				Optional:            true,
				Validators: []validator.String{
					codersdkvalidator.PromptText(),
				},
			},
		},
	}
}

func (r *AgentsProjectResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AgentsProjectResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_project is experimental. Changes are expected, and it is not recommended for production use.",
	)
}

func (r *AgentsProjectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan AgentsProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "creating Agents project", map[string]any{"organization_id": plan.OrganizationID.ValueString(), "name": plan.Name.ValueString()})
	project, err := r.experimentalClient().CreateChatProject(ctx, plan.OrganizationID.ValueUUID(), codersdk.CreateChatProjectRequest{
		Name:        plan.Name.ValueString(),
		Description: plan.Description.ValueString(),
		Icon:        plan.Icon.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.Append(agentsProjectDiag(fmt.Sprintf("create project %q", plan.Name.ValueString()), err)...)
		return
	}

	state := AgentsProjectResourceModel{OrganizationID: plan.OrganizationID}
	state.setProject(project)
	resp.Diagnostics.Append(r.updateInstructions(ctx, &state, plan.Instructions)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsProjectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state AgentsProjectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	project, err := r.findProject(ctx, state)
	if err != nil {
		resp.Diagnostics.Append(agentsProjectDiag("read project "+state.ID.ValueString(), err)...)
		return
	}
	if project == nil {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Project %s not found. Marking as deleted.", state.ID.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	}
	instructions, err := r.experimentalClient().ChatProjectInstructions(ctx, state.OrganizationID.ValueUUID(), project.ID)
	if err != nil {
		resp.Diagnostics.Append(agentsProjectDiag("read the instructions of project "+state.ID.ValueString(), err)...)
		return
	}

	state.setProject(*project)
	state.setInstructions(instructions)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsProjectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state AgentsProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "updating Agents project", map[string]any{"id": state.ID.ValueString()})
	if patch := plan.updateRequest(state); patch != (codersdk.UpdateChatProjectRequest{}) {
		project, err := r.experimentalClient().UpdateChatProject(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID(), patch)
		if err != nil {
			resp.Diagnostics.Append(agentsProjectDiag("update project "+state.ID.ValueString(), err)...)
			return
		}
		state.setProject(project)
	}
	resp.Diagnostics.Append(r.updateInstructions(ctx, &state, plan.Instructions)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsProjectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state AgentsProjectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "deleting Agents project", map[string]any{"id": state.ID.ValueString()})
	err := r.experimentalClient().DeleteChatProject(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID())
	if isHTTPNotFound(err) {
		if project, findErr := r.findProject(ctx, state); project == nil && findErr == nil {
			return
		}
	}
	if err != nil {
		resp.Diagnostics.Append(agentsProjectDiag("delete project "+state.ID.ValueString(), err)...)
	}
}

func (r *AgentsProjectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	organizationName, id, _ := strings.Cut(req.ID, "/")
	projectID, err := uuid.Parse(id)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected `<organization-name>/<project-id>`, but %q is not a project ID: %s.", id, err))
		return
	}
	organization, err := r.data.Client.OrganizationByName(ctx, organizationName)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Failed to get organization %q: %s", organizationName, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), UUIDValue(organization.ID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), UUIDValue(projectID))...)
}

// findProject returns nil only if Coder no longer has the project. Coder also
// answers 404 for a project that the token cannot read, so a 404 is proof only
// if the token can read the projects of that owner.
func (r *AgentsProjectResource) findProject(ctx context.Context, state AgentsProjectResourceModel) (*codersdk.ChatProject, error) {
	project, err := r.experimentalClient().GetChatProject(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID())
	if err == nil {
		return &project, nil
	}
	// The owner is unknown during an import.
	if isHTTPNotFound(err) && !state.OwnerID.IsNull() {
		can, checkErr := r.data.Client.AuthCheck(ctx, codersdk.AuthorizationRequest{Checks: map[string]codersdk.AuthorizationCheck{
			"read": {
				Object: codersdk.AuthorizationObject{
					ResourceType:   codersdk.ResourceChatProject,
					OwnerID:        state.OwnerID.ValueUUID().String(),
					OrganizationID: state.OrganizationID.ValueUUID().String(),
				},
				Action: codersdk.ActionRead,
			},
		}})
		if checkErr == nil && can["read"] {
			return nil, nil
		}
	}
	return nil, err
}

// updateInstructions stores the planned instructions in Coder if state has
// other ones. If that fails, state keeps the ones it has.
func (r *AgentsProjectResource) updateInstructions(ctx context.Context, state *AgentsProjectResourceModel, planned agentsSystemPromptTextValue) diag.Diagnostics {
	if planned.Equal(state.Instructions) {
		return nil
	}
	var stored codersdk.ChatProjectInstructions
	var err error
	if planned.IsNull() {
		err = r.experimentalClient().DeleteChatProjectInstructions(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID())
	} else {
		stored, err = r.experimentalClient().UpdateChatProjectInstructions(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID(), codersdk.UpdateChatProjectInstructionsRequest{
			Instructions: planned.ValueString(),
		})
	}
	if err != nil {
		return agentsProjectDiag("update the instructions of project "+state.ID.ValueString(), err)
	}
	state.setInstructions(stored)
	return nil
}

func (m AgentsProjectResourceModel) updateRequest(state AgentsProjectResourceModel) codersdk.UpdateChatProjectRequest {
	var req codersdk.UpdateChatProjectRequest
	if !m.Name.Equal(state.Name) {
		req.Name = new(m.Name.ValueString())
	}
	if !m.Description.Equal(state.Description) {
		req.Description = new(m.Description.ValueString())
	}
	if !m.Icon.Equal(state.Icon) {
		req.Icon = new(m.Icon.ValueString())
	}
	return req
}

func (m *AgentsProjectResourceModel) setProject(project codersdk.ChatProject) {
	m.ID = UUIDValue(project.ID)
	m.OwnerID = UUIDValue(project.OwnerID)
	m.Name = types.StringValue(project.Name)
	m.Description = stringValueOrNull(project.Description)
	m.Icon = stringValueOrNull(project.Icon)
}

func (m *AgentsProjectResourceModel) setInstructions(instructions codersdk.ChatProjectInstructions) {
	m.Instructions = agentsSystemPromptTextValue{StringValue: stringValueOrNull(instructions.Instructions)}
}

func agentsProjectDiag(action string, err error) (diags diag.Diagnostics) {
	summary := "Client Error"
	detail := fmt.Sprintf("Unable to %s, got error: %s", action, err)
	if isHTTPNotFound(err) {
		summary = "Agents Project Not Found, Insufficient Permissions, or Unsupported Coder Version"
		detail += "\n\nThe token must belong to the owner of the project, an organization admin or a deployment owner. " +
			"The Coder server must be version " + agentsProjectMinVersion + " or later."
	}
	diags.AddError(summary, detail)
	return diags
}
