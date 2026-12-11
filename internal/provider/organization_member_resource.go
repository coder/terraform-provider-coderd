package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                = &OrganizationMemberResource{}
	_ resource.ResourceWithImportState = &OrganizationMemberResource{}
)

func NewOrganizationMemberResource() resource.Resource {
	return &OrganizationMemberResource{}
}

// OrganizationMemberResource manages one user's membership in one organization.
type OrganizationMemberResource struct {
	*CoderdProviderData
}

// OrganizationMemberResourceModel describes the resource data model.
type OrganizationMemberResourceModel struct {
	ID             types.String `tfsdk:"id"`
	OrganizationID UUID         `tfsdk:"organization_id"`
	UserID         UUID         `tfsdk:"user_id"`
}

func (r *OrganizationMemberResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization_member"
}

func (r *OrganizationMemberResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A user's membership in a Coder organization. " +
			"Each resource manages one user in one organization, so members added outside Terraform are left alone. " +
			"Destroying the resource removes the user from the organization.",

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The ID of the membership, in the format `<organization_id>/<user_id>`.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"organization_id": schema.StringAttribute{
				CustomType:          UUIDType,
				MarkdownDescription: "The ID of the organization.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"user_id": schema.StringAttribute{
				CustomType:          UUIDType,
				MarkdownDescription: "The ID of the user.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
		},
	}
}

func (r *OrganizationMemberResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	// Prevent panic if the provider has not been configured.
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

	r.CoderdProviderData = data
}

func organizationMemberID(orgID, userID uuid.UUID) string {
	return orgID.String() + "/" + userID.String()
}

func (r *OrganizationMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	orgID := data.OrganizationID.ValueUUID()
	userID := data.UserID.ValueUUID()
	_, err := r.Client.PostOrganizationMember(ctx, orgID, userID.String())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to add user %s to organization %s, got error: %s", userID, orgID, err))
		return
	}

	data.ID = types.StringValue(organizationMemberID(orgID, userID))
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OrganizationMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	orgID := data.OrganizationID.ValueUUID()
	userID := data.UserID.ValueUUID()
	_, err := r.Client.OrganizationMember(ctx, orgID.String(), userID.String())
	if err != nil {
		if isNotFound(err) {
			resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("User %s is no longer a member of organization %s, removing from state", userID, orgID))
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization member, got error: %s", err))
		return
	}

	data.ID = types.StringValue(organizationMemberID(orgID, userID))
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OrganizationMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// Every attribute forces replacement, so there is nothing to update.
	resp.Diagnostics.AddError("Invalid Update", "Terraform is attempting to update a resource which must be replaced")
}

func (r *OrganizationMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	orgID := data.OrganizationID.ValueUUID()
	userID := data.UserID.ValueUUID()
	err := r.Client.DeleteOrganizationMember(ctx, orgID, userID.String())
	if err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to remove user %s from organization %s, got error: %s", userID, orgID, err))
	}
}

// ImportState accepts `<organization_id>/<user_id>`.
func (r *OrganizationMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	orgPart, userPart, ok := strings.Cut(req.ID, "/")
	orgID, orgErr := uuid.Parse(orgPart)
	userID, userErr := uuid.Parse(userPart)
	if !ok || orgErr != nil || userErr != nil {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected `<organization_id>/<user_id>` with two UUIDs, got %q", req.ID))
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), organizationMemberID(orgID, userID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), UUIDValue(orgID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), UUIDValue(userID))...)
}
