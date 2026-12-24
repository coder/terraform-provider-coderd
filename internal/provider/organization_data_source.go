package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ datasource.DataSource = &OrganizationDataSource{}
var _ datasource.DataSourceWithConfigValidators = &OrganizationDataSource{}

func NewOrganizationDataSource() datasource.DataSource {
	return &OrganizationDataSource{}
}

// OrganizationDataSource defines the data source implementation.
type OrganizationDataSource struct {
	data *CoderdProviderData
}

// OrganizationDataSourceModel describes the data source data model.
type OrganizationDataSourceModel struct {
	// Exactly one of ID, IsDefault, or Name must be set.
	ID        UUID         `tfsdk:"id"`
	IsDefault types.Bool   `tfsdk:"is_default"`
	Name      types.String `tfsdk:"name"`

	DisplayName      types.String `tfsdk:"display_name"`
	Description      types.String `tfsdk:"description"`
	Icon             types.String `tfsdk:"icon"`
	CreatedAt        types.Int64  `tfsdk:"created_at"`
	UpdatedAt        types.Int64  `tfsdk:"updated_at"`
	WorkspaceSharing types.String `tfsdk:"workspace_sharing"`
	// TODO: This could reasonably store some User object - though we may need to make additional queries depending on what fields we
	// want, or to have one consistent user type for all data sources.
	Members types.Set `tfsdk:"members"`

	DefaultOrgMemberRoles types.Set `tfsdk:"default_org_member_roles"`

	OrgSyncIdpGroups types.Set    `tfsdk:"org_sync_idp_groups"`
	GroupSync        types.Object `tfsdk:"group_sync"`
	RoleSync         types.Object `tfsdk:"role_sync"`
}

func (d *OrganizationDataSource) Metadata(ctx context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization"
}

func (d *OrganizationDataSource) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `An existing organization on the Coder deployment.

~> **Warning**
This data source is only compatible with Coder version [2.13.0](https://github.com/coder/coder/releases/tag/v2.13.0) and later.
`,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The ID of the organization to retrieve. This field will be populated if the organization is found by name, or if the default organization is requested.",
				CustomType:          UUIDType,
				Optional:            true,
				Computed:            true,
			},
			"is_default": schema.BoolAttribute{
				MarkdownDescription: "Whether the organization is the default organization of the deployment. This field will be populated if the organization is found by ID or name.",
				Optional:            true,
				Computed:            true,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The name of the organization to retrieve. This field will be populated if the organization is found by ID, or if the default organization is requested.",
				Optional:            true,
				Computed:            true,
			},
			"display_name": schema.StringAttribute{
				MarkdownDescription: "Display name of the organization.",
				Computed:            true,
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "Description of the organization.",
				Computed:            true,
			},
			"icon": schema.StringAttribute{
				MarkdownDescription: "URL of the organization's icon.",
				Computed:            true,
			},
			"created_at": schema.Int64Attribute{
				MarkdownDescription: "Unix timestamp when the organization was created.",
				Computed:            true,
			},
			"updated_at": schema.Int64Attribute{
				MarkdownDescription: "Unix timestamp when the organization was last updated.",
				Computed:            true,
			},
			"workspace_sharing": schema.StringAttribute{
				MarkdownDescription: workspaceSharingDescription,
				Computed:            true,
			},

			"members": schema.SetAttribute{
				MarkdownDescription: "Members of the organization, by ID",
				Computed:            true,
				ElementType:         UUIDType,
			},

			"default_org_member_roles": schema.SetAttribute{
				MarkdownDescription: "Built-in organization role names that are unioned into every member's effective roles. " +
					"Changes propagate to members on their next request. Requires a Coder deployment running v2.37.0 or later.",
				Computed:    true,
				ElementType: types.StringType,
			},

			"org_sync_idp_groups": schema.SetAttribute{
				MarkdownDescription: "Claims from the IdP provider that will give users access to this organization. " +
					"Null unless the token belongs to an Owner or a User Admin.",
				Computed:    true,
				ElementType: types.StringType,
			},
			"group_sync": schema.SingleNestedAttribute{
				MarkdownDescription: "Group sync settings to sync groups from an IdP. " +
					"Null unless the token belongs to an Owner, User Admin, Organization Admin or Organization User Admin.",
				Computed: true,
				Attributes: map[string]schema.Attribute{
					"field": schema.StringAttribute{
						MarkdownDescription: "The claim field that specifies what groups a user should be in.",
						Computed:            true,
					},
					"regex_filter": schema.StringAttribute{
						MarkdownDescription: "A regular expression that filters the groups returned by the OIDC provider. Any group not matched is ignored.",
						Computed:            true,
					},
					"auto_create_missing": schema.BoolAttribute{
						MarkdownDescription: "Whether groups will be created if they are missing.",
						Computed:            true,
					},
					"mapping": schema.MapAttribute{
						MarkdownDescription: "A map from OIDC group name to Coder group ID. Does not include a mapping that the Coder server gets from `CODER_OIDC_GROUP_MAPPING`.",
						Computed:            true,
						ElementType:         types.ListType{ElemType: UUIDType},
					},
				},
			},
			"role_sync": schema.SingleNestedAttribute{
				MarkdownDescription: "Role sync settings to sync organization roles from an IdP. " +
					"Null for the same tokens as `group_sync`.",
				Computed: true,
				Attributes: map[string]schema.Attribute{
					"field": schema.StringAttribute{
						MarkdownDescription: "The claim field that specifies what organization roles a user should be given.",
						Computed:            true,
					},
					"mapping": schema.MapAttribute{
						MarkdownDescription: "A map from OIDC group name to Coder organization role.",
						Computed:            true,
						ElementType:         types.ListType{ElemType: types.StringType},
					},
				},
			},
		},
	}
}

func (d *OrganizationDataSource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	data, ok := req.ProviderData.(*CoderdProviderData)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *CoderdProviderData, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)

		return
	}

	d.data = data
}

func (d *OrganizationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data OrganizationDataSourceModel

	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	client := d.data.Client

	var (
		org codersdk.Organization
		err error
	)
	if !data.ID.IsNull() { // By ID
		orgID := data.ID.ValueUUID()
		org, err = client.Organization(ctx, orgID)
		if err != nil {
			if isNotFound(err) {
				resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Organization with ID %s not found. Marking as deleted.", data.ID.ValueString()))
				resp.State.RemoveResource(ctx)
				return
			}
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization by ID, got error: %s", err))
			return
		}
		if org.ID != data.ID.ValueUUID() {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Organization ID %s does not match requested ID %s", org.ID, data.ID))
			return
		}
	} else if data.IsDefault.ValueBool() { // Get Default
		org, err = client.OrganizationByName(ctx, "default")
		if err != nil {
			if isNotFound(err) {
				resp.Diagnostics.AddWarning("Client Warning", "Default organization not found. Marking as deleted.")
				resp.State.RemoveResource(ctx)
				return
			}
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get default organization, got error: %s", err))
			return
		}
		if !org.IsDefault {
			resp.Diagnostics.AddError("Client Error", "Found organization was not the default organization")
			return
		}
	} else { // By Name
		org, err = client.OrganizationByName(ctx, data.Name.ValueString())
		if err != nil {
			if isNotFound(err) {
				resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Organization with name %s not found. Marking as deleted.", data.Name))
				resp.State.RemoveResource(ctx)
				return
			}
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization by name, got error: %s", err))
			return
		}
		if org.Name != data.Name.ValueString() {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Organization name %s does not match requested name %s", org.Name, data.Name))
			return
		}
	}
	data.ID = UUIDValue(org.ID)
	data.Name = types.StringValue(org.Name)
	data.IsDefault = types.BoolValue(org.IsDefault)
	data.DisplayName = types.StringValue(org.DisplayName)
	data.Description = types.StringValue(org.Description)
	data.Icon = types.StringValue(org.Icon)
	data.CreatedAt = types.Int64Value(org.CreatedAt.Unix())
	data.UpdatedAt = types.Int64Value(org.UpdatedAt.Unix())
	workspaceSharing, err := fetchWorkspaceSharingValue(ctx, client, org.ID.String())
	if err != nil {
		resp.Diagnostics.AddError(
			"Client Error", fmt.Sprintf("Unable to get organization workspace sharing settings, got error: %s", err))
		return
	}
	data.WorkspaceSharing = workspaceSharing
	members, err := client.OrganizationMembers(ctx, org.ID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization members, got error: %s", err))
		return
	}
	memberIDs := make([]attr.Value, 0, len(members))
	for _, member := range members {
		memberIDs = append(memberIDs, UUIDValue(member.UserID))
	}
	data.Members = types.SetValueMust(UUIDType, memberIDs)

	defaultOrgMemberRoles, diags := defaultOrgMemberRolesValueFromAPI(ctx, org.DefaultOrgMemberRoles)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	data.DefaultOrgMemberRoles = defaultOrgMemberRoles

	// The config leaves the sync attributes null, and they stay null when
	// Coder does not let the token read them.
	orgSync, err := client.OrganizationIDPSyncSettings(ctx)
	if err == nil {
		claims := []attr.Value{}
		for claim, orgIDs := range orgSync.Mapping {
			if slices.Contains(orgIDs, org.ID) {
				claims = append(claims, types.StringValue(claim))
			}
		}
		data.OrgSyncIdpGroups = types.SetValueMust(types.StringType, claims)
	} else if !isForbiddenOrNotFound(err) {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization sync settings, got error: %s", err))
		return
	}

	groupSync, err := client.GroupIDPSyncSettings(ctx, org.ID.String())
	if err == nil {
		var regexFilter string
		if groupSync.RegexFilter != nil {
			regexFilter = groupSync.RegexFilter.String()
		}
		data.GroupSync = GroupSyncModel{
			Field:             stringValueOrNull(groupSync.Field),
			RegexFilter:       stringValueOrNull(regexFilter),
			AutoCreateMissing: types.BoolValue(groupSync.AutoCreateMissing),
			Mapping:           syncMappingValue(UUIDType, groupSync.Mapping, UUIDValue),
		}.ValueObject()
	} else if !isForbiddenOrNotFound(err) {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization group sync settings, got error: %s", err))
		return
	}

	roleSync, err := client.RoleIDPSyncSettings(ctx, org.ID.String())
	if err == nil {
		data.RoleSync = RoleSyncModel{
			Field:   stringValueOrNull(roleSync.Field),
			Mapping: syncMappingValue(types.StringType, roleSync.Mapping, types.StringValue),
		}.ValueObject()
	} else if !isForbiddenOrNotFound(err) {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get organization role sync settings, got error: %s", err))
		return
	}

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func isForbiddenOrNotFound(err error) bool {
	var sdkErr *codersdk.Error
	return errors.As(err, &sdkErr) &&
		(sdkErr.StatusCode() == http.StatusForbidden || sdkErr.StatusCode() == http.StatusNotFound)
}

func syncMappingValue[T any, V attr.Value](elemType attr.Type, mapping map[string][]T, value func(T) V) types.Map {
	claims := make(map[string]attr.Value, len(mapping))
	for claim, targets := range mapping {
		values := make([]attr.Value, 0, len(targets))
		for _, target := range targets {
			values = append(values, value(target))
		}
		claims[claim] = types.ListValueMust(elemType, values)
	}
	return types.MapValueMust(types.ListType{ElemType: elemType}, claims)
}

func (d *OrganizationDataSource) ConfigValidators(_ context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(
			path.MatchRoot("id"),
			path.MatchRoot("is_default"),
			path.MatchRoot("name"),
		),
	}
}
