package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
)

var (
	_ resource.Resource                = &GroupMemberResource{}
	_ resource.ResourceWithConfigure   = &GroupMemberResource{}
	_ resource.ResourceWithImportState = &GroupMemberResource{}
)

func NewGroupMemberResource() resource.Resource {
	return &GroupMemberResource{}
}

type GroupMemberResource struct {
	data *CoderdProviderData
}

type GroupMemberResourceModel struct {
	GroupID UUID `tfsdk:"group_id"`
	UserID  UUID `tfsdk:"user_id"`
}

func (r *GroupMemberResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_group_member"
}

func (r *GroupMemberResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The membership of a user in a group. " +
			"Use this resource to manage single members of a group whose other members Terraform does not manage.\n\n" +
			"The user must be a member of the group's organization (see `coderd_organization_member`). " +
			"If the user is already a member of the group, Terraform manages that membership from then on.\n\n" +
			"~> Do not use this resource with a `coderd_group` that sets `members`. That set removes every member that it does not list.\n\n" +
			"Managing group members requires an Enterprise license.",

		Attributes: map[string]schema.Attribute{
			"group_id": schema.StringAttribute{
				MarkdownDescription: "ID of the group. Changing this forces a new resource.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"user_id": schema.StringAttribute{
				MarkdownDescription: "ID of the user. Changing this forces a new resource.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
		},
	}
}

func (r *GroupMemberResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// isMember returns false, nil for a group that does not exist.
func (r *GroupMemberResource) isMember(ctx context.Context, groupID, userID uuid.UUID) (bool, error) {
	groups, err := r.data.Client.Groups(ctx, codersdk.GroupArguments{
		HasMember: userID.String(),
		GroupIDs:  []uuid.UUID{groupID},
	})
	if err != nil {
		return false, err
	}
	return len(groups) > 0, nil
}

func (r *GroupMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan GroupMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(CheckGroupEntitlements(ctx, r.data.Features())...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, userID := plan.GroupID.ValueUUID(), plan.UserID.ValueUUID()

	_, err := r.data.Client.PatchGroup(ctx, groupID, codersdk.PatchGroupRequest{
		AddUsers: []string{userID.String()},
	})
	if err != nil {
		// Coder refuses to add a user who is already in the group. That
		// membership is managed, not refused.
		member, lookupErr := r.isMember(ctx, groupID, userID)
		if lookupErr != nil || !member {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to add user %s to group %s, got error: %s", userID, groupID, err))
			return
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *GroupMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state GroupMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, userID := state.GroupID.ValueUUID(), state.UserID.ValueUUID()

	member, err := r.isMember(ctx, groupID, userID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get member %s of group %s, got error: %s", userID, groupID, err))
		return
	}
	if !member {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("User %s is not a member of group %s. Marking as deleted.", userID, groupID))
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *GroupMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// Both attributes force a new resource, updating is always invalid.
	resp.Diagnostics.AddError("Invalid Update", "Terraform is attempting to update a resource which must be replaced")
}

func (r *GroupMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state GroupMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, userID := state.GroupID.ValueUUID(), state.UserID.ValueUUID()

	_, err := r.data.Client.PatchGroup(ctx, groupID, codersdk.PatchGroupRequest{
		RemoveUsers: []string{userID.String()},
	})
	if err != nil {
		// Coder refuses to remove a user who left the group's organization,
		// although leaving it already removed the user from the group.
		member, lookupErr := r.isMember(ctx, groupID, userID)
		if lookupErr != nil || member {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to remove user %s from group %s, got error: %s", userID, groupID, err))
		}
	}
}

func (r *GroupMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	group, user, _ := strings.Cut(req.ID, "/")
	groupID, groupErr := uuid.Parse(group)
	userID, userErr := uuid.Parse(user)
	if groupErr != nil || userErr != nil {
		resp.Diagnostics.AddError("Client Error", "Invalid import ID format, expected `<group-id>/<user-id>`")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("group_id"), groupID.String())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), userID.String())...)
}
