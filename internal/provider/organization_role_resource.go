package provider

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/coder/coder/v2/coderd/util/slice"
	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/internal/codersdkvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &OrganizationRoleResource{}
var _ resource.ResourceWithImportState = &OrganizationRoleResource{}
var _ resource.ResourceWithModifyPlan = &OrganizationRoleResource{}

type OrganizationRoleResource struct {
	*CoderdProviderData
}

type OrganizationRoleResourceModel struct {
	OrganizationID          UUID         `tfsdk:"organization_id"`
	Name                    types.String `tfsdk:"name"`
	DisplayName             types.String `tfsdk:"display_name"`
	OrganizationPermissions types.Map    `tfsdk:"organization_permissions"`
}

func NewOrganizationRoleResource() resource.Resource {
	return &OrganizationRoleResource{}
}

func CheckOrganizationRoleEntitlements(ctx context.Context, features map[codersdk.FeatureName]codersdk.Feature) (diags diag.Diagnostics) {
	if !features[codersdk.FeatureCustomRoles].Enabled {
		diags.AddError("Feature not enabled", "Your license is not entitled to use custom roles.")
	}
	return diags
}

func (r *OrganizationRoleResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization_role"
}

func (r *OrganizationRoleResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a [custom role](https://coder.com/docs/admin/users/groups-roles#custom-roles) of an organization. This is a Premium feature.\n\n" +
			"The token must have every permission that the role grants, and permission to manage custom roles, such as an `Owner` token.\n\n" +
			"~> **Warning**\nDestroying this resource takes the role away from every member that has it. Changing `name` or `organization_id` replaces the role, so it does that too.",
		Attributes: map[string]schema.Attribute{
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "ID of the organization that the role belongs to.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the role: lowercase letters, numbers and hyphens, at most 32 characters. To change what the dashboard shows, use `display_name`.",
				Required:            true,
				Validators: []validator.String{
					codersdkvalidator.Name(),
					// Coder stores the name in lowercase.
					stringvalidator.RegexMatches(regexp.MustCompile(`^[^A-Z]*$`), "must be lowercase"),
					// Coder uses these names itself, but does not list them
					// among the roles of an organization.
					stringvalidator.NoneOf(
						codersdk.RoleOwner, codersdk.RoleMember, codersdk.RoleAuditor, codersdk.RoleTemplateAdmin, codersdk.RoleUserAdmin,
						codersdk.RoleOrganizationMember, "organization-service-account",
					),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"display_name": schema.StringAttribute{
				MarkdownDescription: "Name shown in the dashboard. If omitted, the dashboard shows `name`.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"organization_permissions": schema.MapAttribute{
				MarkdownDescription: "Permissions in the organization, as a map from resource type to actions, for example `{ template = [\"read\"] }`. " +
					"The [API reference](https://coder.com/docs/reference/api/members/insert-a-custom-organization-role) lists the resource types and actions under `codersdk.Permission`.",
				ElementType: types.SetType{ElemType: types.StringType},
				Required:    true,
				Validators: []validator.Map{
					mapvalidator.NoNullValues(),
					mapvalidator.ValueSetsAre(setvalidator.SizeAtLeast(1)),
					organizationPermissionsValidator{},
				},
			},
		},
	}
}

func (r *OrganizationRoleResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *OrganizationRoleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}

	var plan OrganizationRoleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !req.State.Raw.IsNull() {
		var state OrganizationRoleResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() || (plan.OrganizationID.Equal(state.OrganizationID) && plan.Name.Equal(state.Name)) {
			return
		}
		resp.Diagnostics.AddWarning("Members lose the role", fmt.Sprintf(
			"Replacing role %q deletes it, and Coder takes it away from every member that has it. Assign the new role to these members after the apply.",
			state.Name.ValueString()))
	}

	if r.CoderdProviderData == nil || plan.OrganizationID.IsUnknown() || plan.Name.IsUnknown() {
		return
	}
	orgID, name := plan.OrganizationID.ValueString(), plan.Name.ValueString()
	roles, err := r.Client.ListOrganizationRoles(ctx, plan.OrganizationID.ValueUUID())
	if err != nil {
		tflog.Debug(ctx, "skipping organization role plan-time conflict check", map[string]any{
			"organization_id": orgID,
			"error":           err.Error(),
		})
		return
	}
	i := slices.IndexFunc(roles, func(role codersdk.AssignableRoles) bool { return role.Name == name })
	if i < 0 {
		return
	}
	if roles[i].BuiltIn {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Built-in Role", fmt.Sprintf(
			"%q is the name of a built-in role. Choose another name.", name))
		return
	}
	resp.Diagnostics.AddAttributeError(path.Root("name"), "Organization Role Already Exists", fmt.Sprintf(
		"Organization %s already has a role %q. To manage it with Terraform, import it with the ID `%s/%s`.\n\n"+
			"If this resource already manages the role, Terraform cannot replace it under the same name. "+
			"Remove `-replace` or `replace_triggered_by`, or run `terraform untaint`.",
		orgID, name, orgID, name))
}

func (r *OrganizationRoleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data OrganizationRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	roles, err := r.Client.ListOrganizationRoles(ctx, data.OrganizationID.ValueUUID())
	if err != nil {
		// A 404 is about the organization or the token, not about the role.
		resp.Diagnostics.Append(organizationRoleDiag("read", data, err)...)
		return
	}
	i := slices.IndexFunc(roles, func(role codersdk.AssignableRoles) bool {
		return role.Name == data.Name.ValueString() && !role.BuiltIn
	})
	if i < 0 {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Organization role %q not found. Marking as deleted.", data.Name.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	}

	resp.Diagnostics.Append(data.setRole(ctx, roles[i].Role)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OrganizationRoleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	resp.Diagnostics.Append(r.write(ctx, "create", r.Client.CreateOrganizationRole, req.Plan, &resp.State)...)
}

func (r *OrganizationRoleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.Append(r.write(ctx, "update", r.Client.UpdateOrganizationRole, req.Plan, &resp.State)...)
}

// write sends the planned role and sets the state from the response.
func (r *OrganizationRoleResource) write(ctx context.Context, action string, send func(context.Context, codersdk.Role) (codersdk.Role, error), plan tfsdk.Plan, state *tfsdk.State) diag.Diagnostics {
	var data OrganizationRoleResourceModel
	diags := plan.Get(ctx, &data)
	if diags.HasError() {
		return diags
	}
	diags.Append(CheckOrganizationRoleEntitlements(ctx, r.Features())...)
	var planned map[string][]codersdk.RBACAction
	diags.Append(data.OrganizationPermissions.ElementsAs(ctx, &planned, false)...)
	if diags.HasError() {
		return diags
	}

	permissions := make(map[codersdk.RBACResource][]codersdk.RBACAction, len(planned))
	for resourceType, actions := range planned {
		permissions[codersdk.RBACResource(resourceType)] = actions
	}
	role := codersdk.Role{
		Name:                    data.Name.ValueString(),
		OrganizationID:          data.OrganizationID.ValueString(),
		DisplayName:             data.DisplayName.ValueString(),
		OrganizationPermissions: codersdk.CreatePermissions(permissions),
	}
	tflog.Info(ctx, action+" organization role", map[string]any{"organization_id": role.OrganizationID, "name": role.Name})
	stored, err := send(ctx, role)
	if err != nil {
		diags.Append(organizationRoleDiag(action, data, err)...)
		return diags
	}

	diags.Append(data.setRole(ctx, stored)...)
	diags.Append(state.Set(ctx, &data)...)

	// An update answers 200 even if Coder drops permissions that it does not know.
	var dropped []string
	for _, permission := range role.OrganizationPermissions {
		if !slices.Contains(stored.OrganizationPermissions, permission) {
			dropped = append(dropped, fmt.Sprintf("`%s: %s`", permission.ResourceType, permission.Action))
		}
	}
	if len(dropped) > 0 {
		slices.Sort(dropped)
		diags.AddAttributeError(path.Root("organization_permissions"), "Permissions Not Supported by This Coder Version", fmt.Sprintf(
			"Coder saved role %q without these permissions: %s. This Coder version does not support them. Remove them from `organization_permissions`, or upgrade Coder.",
			role.Name, strings.Join(dropped, ", ")))
	}
	return diags
}

func (r *OrganizationRoleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data OrganizationRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.Client.DeleteOrganizationRole(ctx, data.OrganizationID.ValueUUID(), data.Name.ValueString())
	if err != nil && !isHTTPNotFound(err) {
		resp.Diagnostics.Append(organizationRoleDiag("delete", data, err)...)
	}
}

func (r *OrganizationRoleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	organization, name, _ := strings.Cut(req.ID, "/")
	if organization == "" || name == "" || strings.Contains(name, "/") {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected `<organization>/<role-name>`, got %q.", req.ID))
		return
	}
	org, err := r.Client.OrganizationByName(ctx, organization)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization %q, got error: %s", organization, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org.ID.String())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}

// setRole sets everything except the organization from a role that Coder returned.
func (m *OrganizationRoleResourceModel) setRole(ctx context.Context, role codersdk.Role) (diags diag.Diagnostics) {
	permissions := make(map[codersdk.RBACResource][]codersdk.RBACAction)
	for _, permission := range role.OrganizationPermissions {
		// Coder keeps duplicates, and the framework refuses them in a set.
		if !slices.Contains(permissions[permission.ResourceType], permission.Action) {
			permissions[permission.ResourceType] = append(permissions[permission.ResourceType], permission.Action)
		}
	}

	m.Name = types.StringValue(role.Name)
	m.DisplayName = stringValueOrNull(role.DisplayName)
	m.OrganizationPermissions, diags = types.MapValueFrom(ctx, m.OrganizationPermissions.ElementType(ctx), permissions)
	return diags
}

func organizationRoleDiag(action string, data OrganizationRoleResourceModel, err error) (diags diag.Diagnostics) {
	summary := "Client Error"
	detail := fmt.Sprintf("Unable to %s role %q of organization %s, got error: %s", action, data.Name.ValueString(), data.OrganizationID.ValueString(), err)
	if isHTTPNotFound(err) {
		summary = "Organization Not Found or Insufficient Permissions"
		if action == "update" {
			summary = "Organization or Role Not Found, or Insufficient Permissions"
		}
		detail += "\n\nThe token needs access to the organization. To create or update a role, it also needs permission to manage custom roles, such as an `Owner` token."
	}
	diags.AddError(summary, detail)
	return diags
}

// organizationPermissionsValidator refuses the resource types and actions
// that codersdk does not know.
type organizationPermissionsValidator struct{}

func (organizationPermissionsValidator) Description(context.Context) string {
	return "must map resource types to actions that they support"
}

func (v organizationPermissionsValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (organizationPermissionsValidator) ValidateMap(ctx context.Context, req validator.MapRequest, resp *validator.MapResponse) {
	const newer = "If your Coder version has it, a newer version of this provider may know it."

	for resourceType, actions := range req.ConfigValue.Elements() {
		elementPath := req.Path.AtMapKey(resourceType)
		validActions, ok := codersdk.RBACResourceActions[codersdk.RBACResource(resourceType)]
		if !ok || resourceType == string(codersdk.ResourceWildcard) {
			validTypes := slice.ToStrings(slices.Sorted(maps.Keys(codersdk.RBACResourceActions)))
			validTypes = slices.DeleteFunc(validTypes, func(t string) bool { return t == string(codersdk.ResourceWildcard) })
			resp.Diagnostics.AddAttributeError(elementPath, "Unknown Resource Type", fmt.Sprintf(
				"%q is not a valid resource type. Valid resource types: %s.\n\n%s", resourceType, strings.Join(validTypes, ", "), newer))
			continue
		}

		set, _ := actions.(types.Set)
		for _, element := range set.Elements() {
			action, _ := element.(types.String)
			if !action.IsUnknown() && !slices.Contains(validActions, codersdk.RBACAction(action.ValueString())) {
				resp.Diagnostics.AddAttributeError(elementPath, "Unknown Action", fmt.Sprintf(
					"%q is not a valid action for resource type %q. Valid actions: %s.\n\n%s", action.ValueString(), resourceType, strings.Join(slice.ToStrings(validActions), ", "), newer))
			}
		}
	}
}
