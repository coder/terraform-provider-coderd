package provider

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/internal/codersdkvalidator"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const (
	agentsProjectMinVersion          = "2.39.0"
	agentsProjectTemplatesMinVersion = "2.40.0"
)

var (
	_ resource.Resource                   = &AgentsProjectResource{}
	_ resource.ResourceWithConfigure      = &AgentsProjectResource{}
	_ resource.ResourceWithImportState    = &AgentsProjectResource{}
	_ resource.ResourceWithModifyPlan     = &AgentsProjectResource{}
	_ resource.ResourceWithValidateConfig = &AgentsProjectResource{}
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
	// If null, Terraform sends no request about the access list.
	ACL             types.Object `tfsdk:"acl"`
	LimitTemplates  types.Bool   `tfsdk:"limit_templates"`
	TemplateIDs     types.Set    `tfsdk:"template_ids"`
	DefaultTemplate types.Object `tfsdk:"default_template"`
}

type agentsProjectACL struct {
	Users  []agentsProjectACLEntry `tfsdk:"users"`
	Groups []agentsProjectACLEntry `tfsdk:"groups"`
}

type agentsProjectACLEntry struct {
	ID   UUID         `tfsdk:"id"`
	Role types.String `tfsdk:"role"`
}

var agentsProjectACLEntriesType = types.SetType{ElemType: types.ObjectType{AttrTypes: map[string]attr.Type{
	"id":   UUIDType,
	"role": types.StringType,
}}}

var agentsProjectACLAttrTypes = map[string]attr.Type{
	"users":  agentsProjectACLEntriesType,
	"groups": agentsProjectACLEntriesType,
}

type agentsProjectDefaultTemplate struct {
	TemplateID UUID              `tfsdk:"template_id"`
	PresetID   UUID              `tfsdk:"preset_id"`
	Parameters map[string]string `tfsdk:"parameters"`
}

var agentsProjectDefaultTemplateAttrTypes = map[string]attr.Type{
	"template_id": UUIDType,
	"preset_id":   UUIDType,
	"parameters":  types.MapType{ElemType: types.StringType},
}

func (r *AgentsProjectResource) experimentalClient() *codersdk.ExperimentalClient {
	return codersdk.NewExperimentalClient(r.data.Client)
}

func (r *AgentsProjectResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_project"
}

func (r *AgentsProjectResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	const needsTemplates = " Requires a Coder deployment running v" + agentsProjectTemplatesMinVersion + " or later."
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsProjectMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsProjectMinVersion + ") and later.\n\n" +
			"Manages a [project](https://coder.com/docs/coder-agents/projects) for Coder Agents.\n\n" +
			"The user of the token that creates the project owns it. A project is private to its owner until you share it with `acl`, and a user can own at most 100 projects.\n\n" +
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
			"acl": schema.SingleNestedAttribute{
				MarkdownDescription: "Users and groups that the project is shared with. The owner always has access. " +
					"If null, ACL policies will not be added, removed, or read by Terraform, so a project stays shared when you remove `acl`. " +
					"To stop sharing, set `users` and `groups` to `[]`. " +
					"A token cannot change the role of its own user. " +
					"Requires the `chat-project-sharing` experiment on the Coder server.",
				Optional: true,
				Attributes: map[string]schema.Attribute{
					"users":  agentsProjectACLEntriesAttribute(""),
					"groups": agentsProjectACLEntriesAttribute("To share with the whole organization, use the organization ID, which is the ID of the `Everyone` group."),
				},
			},
			"limit_templates": schema.BoolAttribute{
				MarkdownDescription: "Whether chats in the project can use only the templates in `template_ids`. If that is empty, they can use none. Defaults to false." + needsTemplates,
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"template_ids": schema.SetAttribute{
				MarkdownDescription: "IDs of the templates that are attached to the project. Each template must belong to the project's organization, allow agents and not be deprecated. If omitted, the project has no templates, and Terraform detaches those attached in the dashboard." + needsTemplates,
				ElementType:         UUIDType,
				Optional:            true,
				Computed:            true,
				Default:             setdefault.StaticValue(agentsACLIDSet(nil)),
				Validators: []validator.Set{
					setvalidator.NoNullValues(),
				},
			},
			"default_template": schema.SingleNestedAttribute{
				MarkdownDescription: "Template that chats in the project use by default. It must be one of `template_ids`." + needsTemplates,
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"template_id": schema.StringAttribute{
						CustomType: UUIDType,
						Required:   true,
					},
					"preset_id": schema.StringAttribute{
						MarkdownDescription: "ID of a preset of the template's active version. Conflicts with `parameters`.",
						CustomType:          UUIDType,
						Optional:            true,
						Validators: []validator.String{
							stringvalidator.ConflictsWith(path.MatchRelative().AtParent().AtName("parameters")),
						},
					},
					"parameters": schema.MapAttribute{
						MarkdownDescription: "Parameter values, by parameter name. A chat can choose other values.",
						ElementType:         types.StringType,
						Optional:            true,
						Validators: []validator.Map{
							mapvalidator.SizeAtLeast(1),
							mapvalidator.NoNullValues(),
						},
					},
				},
			},
		},
	}
}

func agentsProjectACLEntriesAttribute(description string) schema.SetNestedAttribute {
	return schema.SetNestedAttribute{
		MarkdownDescription: description,
		Required:            true,
		Validators:          []validator.Set{agentsProjectOneRoleValidator{}},
		NestedObject: schema.NestedAttributeObject{
			Attributes: map[string]schema.Attribute{
				"id": schema.StringAttribute{
					CustomType: UUIDType,
					Required:   true,
				},
				"role": schema.StringAttribute{
					MarkdownDescription: "`use` can start chats in the project. `admin` can also change the project, its instructions and its access list.",
					Required:            true,
					Validators: []validator.String{
						stringvalidator.OneOf(string(codersdk.ChatProjectRoleUse), string(codersdk.ChatProjectRoleAdmin)),
					},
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

func (r *AgentsProjectResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	templateIDPath := path.Root("default_template").AtName("template_id")
	var config AgentsProjectResourceModel
	var templateID UUID
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("template_ids"), &config.TemplateIDs)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, templateIDPath, &templateID)...)
	if resp.Diagnostics.HasError() || templateID.IsNull() || templateID.IsUnknown() || config.TemplateIDs.IsUnknown() {
		return
	}
	// The value of an unknown ID is uuid.Nil.
	if ids := config.templateIDs(); !slices.Contains(ids, templateID.ValueUUID()) && !slices.Contains(ids, uuid.Nil) {
		resp.Diagnostics.AddAttributeError(templateIDPath, "Default Template Is Not Attached", fmt.Sprintf("Add the template %s to `template_ids`.", templateID.ValueString()))
	}
}

func (r *AgentsProjectResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_project is experimental. Changes are expected, and it is not recommended for production use.",
	)
	if req.Plan.Raw.IsNull() {
		return
	}

	var plan, state AgentsProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() || plan.ACL.IsUnknown() || plan.ACL.Equal(state.ACL) {
		return
	}
	if plan.ACL.IsNull() {
		// The plan shows every entry as removed, but nobody loses access.
		if acl := decodeAgentsProjectACL(ctx, state.ACL, &resp.Diagnostics); len(acl.Users)+len(acl.Groups) > 0 && plan.OrganizationID.Equal(state.OrganizationID) {
			resp.Diagnostics.AddAttributeWarning(
				path.Root("acl"),
				"Project Stays Shared",
				"Without `acl`, Terraform does not change who can use the project, so the users and groups in the list keep their access. "+
					"To stop sharing the project, set `users` and `groups` to `[]`.",
			)
		}
		return
	}

	if r.sharingIsOff(ctx) {
		resp.Diagnostics.AddAttributeError(
			path.Root("acl"),
			"Project Sharing Is Off",
			"The Coder server must run with `CODER_EXPERIMENTS=chat-project-sharing` to share a project. "+
				"If it already has other experiments, add this one to the list.",
		)
	}

	ownerID := state.OwnerID.ValueUUID()
	// True for a create, and for a replacement, which gets a new owner.
	if !plan.OrganizationID.Equal(state.OrganizationID) {
		me, err := r.data.Client.User(ctx, codersdk.Me)
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get current user, got error: %s", err))
			return
		}
		ownerID = me.ID
	}
	acl := decodeAgentsProjectACL(ctx, plan.ACL, &resp.Diagnostics)
	if slices.ContainsFunc(acl.Users, func(user agentsProjectACLEntry) bool { return user.ID.ValueUUID() == ownerID }) {
		resp.Diagnostics.AddAttributeError(
			path.Root("acl").AtName("users"),
			"Project Owner in Access List",
			fmt.Sprintf("The owner of a project always has access. Remove the owner, user %s, from the list.", ownerID),
		)
	}
}

// sharingIsOff reports whether Coder has an experiment for project sharing
// that is not on. A version without the experiment can share projects.
func (r *AgentsProjectResource) sharingIsOff(ctx context.Context) bool {
	available, err := r.data.Client.SafeExperiments(ctx)
	var enabled codersdk.Experiments
	if err == nil {
		enabled, err = r.data.Client.Experiments(ctx)
	}
	if err != nil {
		tflog.Debug(ctx, "skipping the check of the project sharing experiment", map[string]any{"error": err.Error()})
		return false
	}
	return slices.Contains(available.Safe, codersdk.ExperimentChatProjectSharing) && !enabled.Enabled(codersdk.ExperimentChatProjectSharing)
}

func (r *AgentsProjectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan AgentsProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "creating Agents project", map[string]any{"organization_id": plan.OrganizationID.ValueString(), "name": plan.Name.ValueString()})
	project, err := r.experimentalClient().CreateChatProject(ctx, plan.OrganizationID.ValueUUID(), codersdk.CreateChatProjectRequest{
		Name:            plan.Name.ValueString(),
		Description:     plan.Description.ValueString(),
		Icon:            plan.Icon.ValueString(),
		LimitTemplates:  plan.LimitTemplates.ValueBool(),
		TemplateIDs:     plan.templateIDs(),
		DefaultTemplate: plan.defaultTemplate(ctx, &resp.Diagnostics),
	})
	if err != nil {
		resp.Diagnostics.Append(agentsProjectDiag(fmt.Sprintf("create project %q", plan.Name.ValueString()), err)...)
		return
	}

	state := AgentsProjectResourceModel{OrganizationID: plan.OrganizationID, ACL: types.ObjectNull(agentsProjectACLAttrTypes)}
	state.setProject(ctx, project, plan, &resp.Diagnostics)
	resp.Diagnostics.Append(checkTemplatesStored(plan, state)...)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(r.updateInstructions(ctx, &state, plan.Instructions)...)
	}
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(r.updateACL(ctx, &state, plan.ACL)...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsProjectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state AgentsProjectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	project, err := findProject(ctx, r.data.Client, state.OrganizationID.ValueUUID(), state.ID.ValueUUID(), state.OwnerID.ValueUUID())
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

	if !state.ACL.IsNull() {
		stored, err := r.experimentalClient().ChatProjectACL(ctx, state.OrganizationID.ValueUUID(), project.ID)
		var apiErr *codersdk.Error
		if errors.As(err, &apiErr) && apiErr.StatusCode() == http.StatusForbidden {
			// An error would also block the plan that removes acl.
			resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Terraform keeps the access list of project %s in state as it is, because Coder refused to return the list: %s", state.ID.ValueString(), err))
		} else if err != nil {
			resp.Diagnostics.Append(agentsProjectDiag("read the access list of project "+state.ID.ValueString(), err)...)
			return
		} else if acl := newAgentsProjectACL(stored); acl.changesTo(decodeAgentsProjectACL(ctx, state.ACL, &resp.Diagnostics)) != nil {
			var diags diag.Diagnostics
			state.ACL, diags = types.ObjectValueFrom(ctx, agentsProjectACLAttrTypes, acl)
			resp.Diagnostics.Append(diags...)
		}
	}

	if project.HiddenTemplateCount > 0 {
		resp.Diagnostics.AddWarning("Hidden Templates", fmt.Sprintf("Project %s has %d attached templates that the token cannot see. Terraform does not manage them.", state.ID.ValueString(), project.HiddenTemplateCount))
	}
	state.setProject(ctx, *project, state, &resp.Diagnostics)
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
	// First, so that nobody who loses access sees the new instructions.
	resp.Diagnostics.Append(r.updateACL(ctx, &state, plan.ACL)...)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(r.updateProject(ctx, &state, plan)...)
	}
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(r.updateInstructions(ctx, &state, plan.Instructions)...)
	}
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
		if project, findErr := findProject(ctx, r.data.Client, state.OrganizationID.ValueUUID(), state.ID.ValueUUID(), state.OwnerID.ValueUUID()); project == nil && findErr == nil {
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
// if the token can read the projects of that owner. Without an owner, as during
// an import, a 404 is always an error.
func findProject(ctx context.Context, client *codersdk.Client, organizationID, projectID, ownerID uuid.UUID) (*codersdk.ChatProject, error) {
	project, err := codersdk.NewExperimentalClient(client).GetChatProject(ctx, organizationID, projectID)
	if err == nil {
		return &project, nil
	}
	if isHTTPNotFound(err) && ownerID != uuid.Nil {
		can, checkErr := client.AuthCheck(ctx, codersdk.AuthorizationRequest{Checks: map[string]codersdk.AuthorizationCheck{
			"read": {
				Object: codersdk.AuthorizationObject{
					ResourceType:   codersdk.ResourceChatProject,
					OwnerID:        ownerID.String(),
					OrganizationID: organizationID.String(),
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

// updateProject makes everything but the access list and the instructions
// equal to the plan. If a request fails, state gets what Coder has then.
func (r *AgentsProjectResource) updateProject(ctx context.Context, state *AgentsProjectResourceModel, plan AgentsProjectResourceModel) diag.Diagnostics {
	templateIDs := state.TemplateIDs
	diags := r.sendProject(ctx, state, plan)
	if diags.HasError() || !plan.TemplateIDs.Equal(templateIDs) {
		project, err := r.experimentalClient().GetChatProject(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID())
		if err == nil {
			state.setProject(ctx, project, plan, &diags)
		} else if !diags.HasError() {
			diags.Append(agentsProjectDiag("read project "+state.ID.ValueString(), err)...)
		}
	}
	if !diags.HasError() {
		diags.Append(checkTemplatesStored(plan, *state)...)
	}
	return diags
}

// sendProject stops at the first request that fails. The default template must
// be attached at all times, so the PATCH that changes it is in the middle.
func (r *AgentsProjectResource) sendProject(ctx context.Context, state *AgentsProjectResourceModel, plan AgentsProjectResourceModel) (diags diag.Diagnostics) {
	organizationID, projectID := state.OrganizationID.ValueUUID(), state.ID.ValueUUID()
	attached, planned := state.templateIDs(), plan.templateIDs()
	patch := plan.updateRequest(ctx, *state, &diags)
	for _, id := range planned {
		if slices.Contains(attached, id) {
			continue
		}
		if err := r.experimentalClient().AttachChatProjectTemplate(ctx, organizationID, projectID, id); err != nil {
			return agentsProjectDiag(fmt.Sprintf("attach template %s to project %s", id, projectID), err)
		}
	}
	if patch != (codersdk.UpdateChatProjectRequest{}) {
		project, err := r.experimentalClient().UpdateChatProject(ctx, organizationID, projectID, patch)
		if err != nil {
			return agentsProjectDiag("update project "+projectID.String(), err)
		}
		state.setProject(ctx, project, plan, &diags)
	}
	for _, id := range attached {
		if slices.Contains(planned, id) {
			continue
		}
		// A 404 means that the template is not attached any more.
		if err := r.experimentalClient().DetachChatProjectTemplate(ctx, organizationID, projectID, id); err != nil && !isHTTPNotFound(err) {
			return agentsProjectDiag(fmt.Sprintf("detach template %s from project %s", id, projectID), err)
		}
	}
	return diags
}

// checkTemplatesStored reports an error if state, which has the answer of
// Coder, differs from the plan.
func checkTemplatesStored(plan, state AgentsProjectResourceModel) (diags diag.Diagnostics) {
	if !plan.LimitTemplates.Equal(state.LimitTemplates) || !plan.TemplateIDs.Equal(state.TemplateIDs) || !plan.DefaultTemplate.Equal(state.DefaultTemplate) {
		diags.AddError(
			"Project Templates Not Stored",
			"The Coder server accepted the request but did not store `limit_templates`, `template_ids` and `default_template` as planned. "+
				"They need Coder v"+agentsProjectTemplatesMinVersion+" or later. A later version leaves out a template that agents can no longer use.",
		)
	}
	return diags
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

// updateACL makes the access list in Coder equal to the planned one, unless
// that is null. If a request fails, state keeps the list it has.
func (r *AgentsProjectResource) updateACL(ctx context.Context, state *AgentsProjectResourceModel, planned types.Object) (diags diag.Diagnostics) {
	if !planned.IsNull() && !planned.Equal(state.ACL) {
		want := decodeAgentsProjectACL(ctx, planned, &diags)
		if diags.HasError() {
			return diags
		}
		stored, err := r.experimentalClient().ChatProjectACL(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID())
		if err == nil {
			if changes := newAgentsProjectACL(stored).changesTo(want); changes != nil {
				err = r.experimentalClient().UpdateChatProjectACL(ctx, state.OrganizationID.ValueUUID(), state.ID.ValueUUID(), *changes)
			}
		}
		if err != nil {
			return agentsProjectDiag("update the access list of project "+state.ID.ValueString(), err)
		}
	}
	state.ACL = planned
	return diags
}

// decodeAgentsProjectACL leaves lists, entries and values that are not known
// yet empty.
func decodeAgentsProjectACL(ctx context.Context, value types.Object, diags *diag.Diagnostics) (acl agentsProjectACL) {
	diags.Append(value.As(ctx, &acl, basetypes.ObjectAsOptions{UnhandledUnknownAsEmpty: true})...)
	return acl
}

func newAgentsProjectACL(stored codersdk.ChatProjectACL) agentsProjectACL {
	acl := agentsProjectACL{Users: []agentsProjectACLEntry{}, Groups: []agentsProjectACLEntry{}}
	for _, user := range stored.Users {
		acl.Users = append(acl.Users, agentsProjectACLEntry{ID: UUIDValue(user.ID), Role: types.StringValue(string(user.Role))})
	}
	for _, group := range stored.Groups {
		acl.Groups = append(acl.Groups, agentsProjectACLEntry{ID: UUIDValue(group.ID), Role: types.StringValue(string(group.Role))})
	}
	return acl
}

// changesTo returns the request that turns the list a into want, or nil if
// they are equal.
func (a agentsProjectACL) changesTo(want agentsProjectACL) *codersdk.UpdateChatProjectACL {
	users, groups := agentsProjectRoleChanges(a.Users, want.Users), agentsProjectRoleChanges(a.Groups, want.Groups)
	if len(users) == 0 && len(groups) == 0 {
		return nil
	}
	return &codersdk.UpdateChatProjectACL{UserRoles: users, GroupRoles: groups}
}

func agentsProjectRoleChanges(stored, want []agentsProjectACLEntry) map[string]codersdk.ChatProjectRole {
	changes := make(map[string]codersdk.ChatProjectRole)
	for _, entry := range want {
		changes[entry.ID.ValueUUID().String()] = codersdk.ChatProjectRole(entry.Role.ValueString())
	}
	for _, entry := range stored {
		id := entry.ID.ValueUUID().String()
		if role, ok := changes[id]; !ok {
			changes[id] = codersdk.ChatProjectRoleDeleted
		} else if string(role) == entry.Role.ValueString() {
			delete(changes, id)
		}
	}
	return changes
}

// agentsProjectOneRoleValidator refuses a list that has an ID twice with
// different roles.
type agentsProjectOneRoleValidator struct{}

func (agentsProjectOneRoleValidator) Description(context.Context) string {
	return "each ID must have one role"
}

func (v agentsProjectOneRoleValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (agentsProjectOneRoleValidator) ValidateSet(ctx context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	var entries []agentsProjectACLEntry
	resp.Diagnostics.Append(req.ConfigValue.ElementsAs(ctx, &entries, true)...)
	roles := make(map[uuid.UUID]types.String)
	for _, entry := range entries {
		id := entry.ID.ValueUUID()
		if id == uuid.Nil || entry.Role.IsUnknown() {
			continue
		}
		if role, ok := roles[id]; ok && !role.Equal(entry.Role) {
			resp.Diagnostics.AddAttributeError(req.Path, "Conflicting Roles", fmt.Sprintf("The list has %s with the roles %s and %s. An ID can have only one role.", id, role, entry.Role))
		}
		roles[id] = entry.Role
	}
}

func (m AgentsProjectResourceModel) templateIDs() (ids []uuid.UUID) {
	for _, element := range m.TemplateIDs.Elements() {
		if id, ok := element.(UUID); ok {
			ids = append(ids, id.ValueUUID())
		}
	}
	return ids
}

func (m AgentsProjectResourceModel) defaultTemplate(ctx context.Context, diags *diag.Diagnostics) *codersdk.ChatProjectDefaultTemplate {
	var template *agentsProjectDefaultTemplate
	diags.Append(m.DefaultTemplate.As(ctx, &template, basetypes.ObjectAsOptions{})...)
	if template == nil {
		return nil
	}
	result := &codersdk.ChatProjectDefaultTemplate{TemplateID: template.TemplateID.ValueUUID(), Parameters: template.Parameters}
	if !template.PresetID.IsNull() {
		result.PresetID = new(template.PresetID.ValueUUID())
	}
	return result
}

func (m AgentsProjectResourceModel) updateRequest(ctx context.Context, state AgentsProjectResourceModel, diags *diag.Diagnostics) codersdk.UpdateChatProjectRequest {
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
	if !m.LimitTemplates.Equal(state.LimitTemplates) {
		req.LimitTemplates = new(m.LimitTemplates.ValueBool())
	}
	if !m.DefaultTemplate.Equal(state.DefaultTemplate) {
		// A zero template ID clears the default template.
		req.DefaultTemplate = cmp.Or(m.defaultTemplate(ctx, diags), &codersdk.ChatProjectDefaultTemplate{})
	}
	return req
}

// setProject keeps the template IDs as they are in written if they are the
// same ones, because Coder returns every ID in lower case.
func (m *AgentsProjectResourceModel) setProject(ctx context.Context, project codersdk.ChatProject, written AgentsProjectResourceModel, diags *diag.Diagnostics) {
	m.ID = UUIDValue(project.ID)
	m.OwnerID = UUIDValue(project.OwnerID)
	m.Name = types.StringValue(project.Name)
	m.Description = stringValueOrNull(project.Description)
	m.Icon = stringValueOrNull(project.Icon)
	m.LimitTemplates = types.BoolValue(project.LimitTemplates)

	var ids []uuid.UUID
	for _, template := range project.Templates {
		ids = append(ids, template.ID)
	}
	m.TemplateIDs = agentsACLIDSet(ids)
	if len(ids) > 0 && m.TemplateIDs.Equal(agentsACLIDSet(written.templateIDs())) {
		m.TemplateIDs = written.TemplateIDs
	}

	stored := project.DefaultTemplate
	if reflect.DeepEqual(stored, written.defaultTemplate(ctx, diags)) {
		m.DefaultTemplate = written.DefaultTemplate
		return
	}
	var template *agentsProjectDefaultTemplate
	if stored != nil {
		template = &agentsProjectDefaultTemplate{TemplateID: UUIDValue(stored.TemplateID), Parameters: stored.Parameters}
		if stored.PresetID != nil {
			template.PresetID = UUIDValue(*stored.PresetID)
		}
	}
	var valueDiags diag.Diagnostics
	m.DefaultTemplate, valueDiags = types.ObjectValueFrom(ctx, agentsProjectDefaultTemplateAttrTypes, template)
	diags.Append(valueDiags...)
}

func (m *AgentsProjectResourceModel) setInstructions(instructions codersdk.ChatProjectInstructions) {
	m.Instructions = agentsSystemPromptTextValue{StringValue: stringValueOrNull(instructions.Instructions)}
}

func agentsProjectDiag(action string, err error) (diags diag.Diagnostics) {
	summary := "Client Error"
	detail := fmt.Sprintf("Unable to %s, got error: %s", action, err)
	if isHTTPNotFound(err) {
		summary = "Agents Project Not Found, Insufficient Permissions, or Unsupported Coder Version"
		detail += "\n\nThe token must belong to the owner of the project, a user with the `admin` role on the project, an organization admin or a deployment owner. " +
			"The Coder server must be version " + agentsProjectMinVersion + " or later, and " + agentsProjectTemplatesMinVersion + " or later to attach templates."
	}
	diags.AddError(summary, detail)
	return diags
}
