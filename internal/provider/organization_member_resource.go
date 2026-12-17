package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var (
	_ resource.Resource                = &OrganizationMemberResource{}
	_ resource.ResourceWithConfigure   = &OrganizationMemberResource{}
	_ resource.ResourceWithImportState = &OrganizationMemberResource{}
)

func NewOrganizationMemberResource() resource.Resource {
	return &OrganizationMemberResource{}
}

type OrganizationMemberResource struct {
	data *CoderdProviderData
}

type OrganizationMemberResourceModel struct {
	OrganizationID UUID      `tfsdk:"organization_id"`
	UserID         UUID      `tfsdk:"user_id"`
	Roles          types.Set `tfsdk:"roles"`
}

// Private state keys. A key is either absent or set to privateStateTrue.
const (
	// organizationMemberAdoptedKey marks a membership that existed before
	// Terraform managed it. Delete keeps such a membership. An imported
	// membership has no key, so Delete removes it.
	organizationMemberAdoptedKey = "adopted"
	// organizationMemberManagesRolesKey marks an adopted membership whose
	// roles the configuration has set. Delete removes those roles.
	organizationMemberManagesRolesKey = "manages_roles"
)

var privateStateTrue = []byte("true")

func (r *OrganizationMemberResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization_member"
}

func (r *OrganizationMemberResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The membership of a user in an organization, with the user's roles in that organization.\n\n" +
			"Coder adds each new user to the deployment's default organization (see `coderd_user`). " +
			"Use this resource to add the user to other organizations, or to manage the user's roles in any organization.\n\n" +
			"Destroying this resource removes the user from the organization and from every group in it. " +
			"If the user was already a member of the organization when Terraform created this resource, Terraform does not remove that membership: " +
			"destroying the resource keeps the user in the organization, and removes the user's roles if `roles` was set. " +
			"To let Terraform remove a membership that it did not add, import it.\n\n" +
			"Coder does not let a user leave an organization or change their own roles in it, so do not manage the membership of the user that owns the provider token.\n\n" +
			"When organization sync is configured, Coder does not let you add an OIDC user to an organization, and sets the user's organizations again at each login. " +
			"Do not manage the memberships of such users with this resource.",

		Attributes: map[string]schema.Attribute{
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "ID of the organization. Changing this forces a new resource.",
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
			"roles": schema.SetAttribute{
				MarkdownDescription: "Roles assigned to the user in the organization, by name: `organization-admin`, `organization-user-admin`, `organization-template-admin`, `organization-auditor`, or the name of another role of the organization, such as a custom role. " +
					"If `null`, roles will not be managed by Terraform. This attribute must be null if the user is an OIDC user and role sync is configured.",
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
			},
		},
	}
}

func (r *OrganizationMemberResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// member returns nil, nil when the user is not a member of the organization.
func (r *OrganizationMemberResource) member(ctx context.Context, orgID, userID uuid.UUID) (*codersdk.OrganizationMember, error) {
	member, err := r.data.Client.OrganizationMember(ctx, orgID.String(), userID.String())
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &member.OrganizationMember, nil
}

func organizationMemberRoles(member *codersdk.OrganizationMember) types.Set {
	roles := make([]attr.Value, 0, len(member.Roles))
	for _, role := range member.Roles {
		roles = append(roles, types.StringValue(role.Name))
	}
	return types.SetValueMust(types.StringType, roles)
}

func (r *OrganizationMemberResource) setRoles(ctx context.Context, orgID, userID uuid.UUID, roles types.Set, diags *diag.Diagnostics) {
	var names []string
	diags.Append(roles.ElementsAs(ctx, &names, false)...)
	if diags.HasError() {
		return
	}
	_, err := r.data.Client.UpdateOrganizationMemberRoles(ctx, orgID, userID.String(), codersdk.UpdateRoles{Roles: names})
	if err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to set the roles of user %s in organization %s, got error: %s", userID, orgID, err))
	}
}

func (r *OrganizationMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	client := r.data.Client
	orgID, userID := plan.OrganizationID.ValueUUID(), plan.UserID.ValueUUID()

	member, err := r.member(ctx, orgID, userID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get member %s of organization %s, got error: %s", userID, orgID, err))
		return
	}
	adopted := member != nil
	roles := plan.Roles
	managesRoles := !roles.IsUnknown()
	if !adopted {
		added, err := client.PostOrganizationMember(ctx, orgID, userID.String())
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to add user %s to organization %s, got error: %s", userID, orgID, err))
			return
		}
		member = &added
		// Save the membership before setting its roles. If that fails, Terraform
		// keeps the membership in state as tainted and replaces it on the next
		// apply. Without the state, the next apply would adopt the membership.
		plan.Roles = organizationMemberRoles(member)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	if !managesRoles {
		roles = organizationMemberRoles(member)
	} else if !roles.Equal(organizationMemberRoles(member)) {
		r.setRoles(ctx, orgID, userID, roles, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	if adopted {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, organizationMemberAdoptedKey, privateStateTrue)...)
		if managesRoles {
			resp.Diagnostics.Append(resp.Private.SetKey(ctx, organizationMemberManagesRolesKey, privateStateTrue)...)
		}
	}
	plan.Roles = roles
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OrganizationMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	orgID, userID := state.OrganizationID.ValueUUID(), state.UserID.ValueUUID()

	member, err := r.member(ctx, orgID, userID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get member %s of organization %s, got error: %s", userID, orgID, err))
		return
	}
	if member == nil {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("User %s is not a member of organization %s. Marking as deleted.", userID, orgID))
		resp.State.RemoveResource(ctx)
		return
	}

	state.Roles = organizationMemberRoles(member)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OrganizationMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	orgID, userID := plan.OrganizationID.ValueUUID(), plan.UserID.ValueUUID()

	// Only a change to the configured roles plans an update.
	r.setRoles(ctx, orgID, userID, plan.Roles, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	adopted, diags := req.Private.GetKey(ctx, organizationMemberAdoptedKey)
	resp.Diagnostics.Append(diags...)
	if adopted != nil {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, organizationMemberManagesRolesKey, privateStateTrue)...)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OrganizationMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	adopted, diags := req.Private.GetKey(ctx, organizationMemberAdoptedKey)
	resp.Diagnostics.Append(diags...)
	managesRoles, diags := req.Private.GetKey(ctx, organizationMemberManagesRolesKey)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	orgID, userID := state.OrganizationID.ValueUUID(), state.UserID.ValueUUID()

	if adopted == nil {
		err := r.data.Client.DeleteOrganizationMember(ctx, orgID, userID.String())
		if err != nil && !isNotFound(err) {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to remove user %s from organization %s, got error: %s", userID, orgID, err))
		}
		return
	}

	tflog.Info(ctx, "keeping an organization membership that Terraform did not add", map[string]any{
		"organization_id": orgID.String(),
		"user_id":         userID.String(),
	})
	if managesRoles != nil && len(state.Roles.Elements()) > 0 {
		_, err := r.data.Client.UpdateOrganizationMemberRoles(ctx, orgID, userID.String(), codersdk.UpdateRoles{Roles: []string{}})
		if err != nil && !isNotFound(err) {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to remove the roles of user %s in organization %s, got error: %s", userID, orgID, err))
		}
	}
}

func (r *OrganizationMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, user, ok := strings.Cut(req.ID, "/")
	if !ok || org == "" || user == "" {
		resp.Diagnostics.AddError("Client Error", "Invalid import ID format, expected `<organization>/<user>`, where the organization is an ID or a name and the user is an ID or a username")
		return
	}
	member, err := r.data.Client.OrganizationMember(ctx, org, user)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get member %q of organization %q, got error: %s", user, org, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), member.OrganizationID.String())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), member.UserID.String())...)
}
