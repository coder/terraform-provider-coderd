package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"golang.org/x/mod/semver"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/internal/codersdkvalidator"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ resource.Resource = &UserResource{}
var _ resource.ResourceWithImportState = &UserResource{}
var _ resource.ResourceWithValidateConfig = &UserResource{}
var _ resource.ResourceWithModifyPlan = &UserResource{}

// loginTypeNoneRestrictedVersion is the first Coder version that accepts
// login_type "none" only for service accounts.
const loginTypeNoneRestrictedVersion = "2.36.0"

// userEmailUpdateMinVersion is the first Coder version that can change the
// email of a user.
const userEmailUpdateMinVersion = "2.38.0"

func NewUserResource() resource.Resource {
	return &UserResource{}
}

// UserResource defines the resource implementation.
type UserResource struct {
	data *CoderdProviderData
}

// UserResourceModel describes the resource data model.
type UserResourceModel struct {
	ID UUID `tfsdk:"id"`

	Username         types.String `tfsdk:"username"`
	Name             types.String `tfsdk:"name"`
	Email            types.String `tfsdk:"email"`
	Roles            types.Set    `tfsdk:"roles"`      // owner, template-admin, user-admin, auditor (member is implicit)
	LoginType        types.String `tfsdk:"login_type"` // none, password, github, oidc
	Password         types.String `tfsdk:"password"`   // only when login_type is password
	Suspended        types.Bool   `tfsdk:"suspended"`
	IsServiceAccount types.Bool   `tfsdk:"is_service_account"`
}

func (r *UserResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user"
}

func (r *UserResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A user on the Coder deployment.",

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				CustomType:          UUIDType,
				Computed:            true,
				MarkdownDescription: "User ID",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"username": schema.StringAttribute{
				MarkdownDescription: "Username of the user.",
				Required:            true,
				Validators: []validator.String{
					codersdkvalidator.Name(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Display name of the user. Defaults to username.",
				Computed:            true,
				Optional:            true,
				Validators: []validator.String{
					codersdkvalidator.UserRealName(),
				},
			},
			"email": schema.StringAttribute{
				MarkdownDescription: "Email address of the user. Required unless `is_service_account` is `true`, in which case it must be omitted (service accounts have no email). " +
					"Changing it replaces the user, unless `update_email_in_place` is `true` in the provider's `features` block. An update in place requires a token of a user with the `owner` role, revokes the user's API keys, and is not possible for the user that owns the token. " +
					"A change in letter case only does not replace the user and is not sent to Coder. " +
					"For `github` and `oidc` users, Coder sets the email from the identity provider at each login, so update it here when it changes there.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"roles": schema.SetAttribute{
				MarkdownDescription: "Roles assigned to the user. Valid roles are `owner`, `template-admin`, `user-admin`, and `auditor`. If `null`, roles will not be managed by Terraform, and this attribute reports the roles the user has. This attribute must be null if the user is an OIDC user and role sync is configured",
				Optional:            true,
				Computed:            true,
				ElementType:         types.StringType,
				PlanModifiers: []planmodifier.Set{
					setplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.Set{
					setvalidator.ValueStringsAre(
						stringvalidator.OneOf("owner", "template-admin", "user-admin", "auditor"),
					),
				},
			},
			"login_type": schema.StringAttribute{
				MarkdownDescription: "Type of login for the user. Valid types are `none`, `password`, `github`, and `oidc`. " +
					"Defaults to `none` for a new user, which Coder v" + loginTypeNoneRestrictedVersion + " and later accept only for service accounts.",
				Computed: true,
				Optional: true,
				Validators: []validator.String{
					stringvalidator.OneOf("none", "password", "github", "oidc"),
				},
				// ModifyPlan sets the default. A schema default would also apply to
				// an existing user whose login type changed in Coder.
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplaceIfConfigured(),
				},
			},
			"password": schema.StringAttribute{
				MarkdownDescription: "Password for the user. Required when `login_type` is `password`. Passwords are saved into the state as plain text and should only be used for testing purposes.",
				Optional:            true,
				Sensitive:           true,
			},
			"suspended": schema.BoolAttribute{
				MarkdownDescription: "Whether the user is suspended.",
				Computed:            true,
				Optional:            true,
				Default:             booldefault.StaticBool(false),
			},
			"is_service_account": schema.BoolAttribute{
				MarkdownDescription: "Whether the user is a service account. Service accounts are admin-managed accounts that cannot log in interactively: they have no password or email and use `login_type` `none`. A service account does not consume a licensed user seat. Changing this attribute forces replacement.",
				Computed:            true,
				Optional:            true,
				Default:             booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{
					// Removing the attribute from a service account changes it too.
					boolplanmodifier.RequiresReplaceIf(func(_ context.Context, req planmodifier.BoolRequest, resp *boolplanmodifier.RequiresReplaceIfFuncResponse) {
						resp.RequiresReplace = !req.ConfigValue.IsNull() || req.StateValue.ValueBool()
					}, "Changing this attribute forces replacement.", "Changing this attribute forces replacement."),
				},
			},
		},
	}
}

func (r *UserResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

	r.data = data
}

func (r *UserResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data UserResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() || data.IsServiceAccount.IsUnknown() {
		return
	}

	emailKnown := !data.Email.IsUnknown()
	emailSet := emailKnown && !data.Email.IsNull() && data.Email.ValueString() != ""

	if data.IsServiceAccount.ValueBool() {
		// Service accounts cannot log in, so they carry no email or credentials
		// and must use login_type 'none' (enforced server-side).
		if emailSet {
			resp.Diagnostics.AddAttributeError(path.Root("email"),
				"Invalid Attribute Combination",
				"`email` must not be set when `is_service_account` is `true`.")
		}
		if !data.Password.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root("password"),
				"Invalid Attribute Combination",
				"`password` must not be set when `is_service_account` is `true`.")
		}
		// Compared as a string literal to match the schema default/validator and
		// avoid the deprecated codersdk.LoginTypeNone constant.
		if !data.LoginType.IsNull() && !data.LoginType.IsUnknown() &&
			data.LoginType.ValueString() != "none" {
			resp.Diagnostics.AddAttributeError(path.Root("login_type"),
				"Invalid Attribute Combination",
				"`login_type` must be `none` when `is_service_account` is `true`.")
		}
	} else if emailKnown && !emailSet {
		resp.Diagnostics.AddAttributeError(path.Root("email"),
			"Missing Required Attribute",
			"`email` is required when `is_service_account` is `false`.")
	}
}

// ModifyPlan sets the default login type of a new user, and fails the plan if
// the user cannot be created with its login type. Terraform plans a replacement
// as a create too, so this also runs before an existing account is deleted.
// For an existing user, it only handles a change of the email.
func (r *UserResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	if !req.State.Raw.IsNull() {
		var stateEmail, email types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("email"), &stateEmail)...)
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("email"), &email)...)
		if resp.Diagnostics.HasError() || email.IsNull() || (!email.IsUnknown() && strings.EqualFold(email.ValueString(), stateEmail.ValueString())) {
			return
		}
		// A RequiresReplaceIf on the attribute cannot see the setting, because the
		// framework takes the schema from an instance that was never configured.
		if !r.data.UpdateUserEmailInPlace {
			resp.RequiresReplace.Append(path.Root("email"))
		} else if !email.IsUnknown() {
			resp.Diagnostics.AddAttributeWarning(path.Root("email"), "Email Change Revokes API Keys",
				"Applying this change revokes all API keys of the user. This signs the user out and breaks automation that uses their tokens.")
		}
		return
	}

	var configLoginType, loginType, password types.String
	var isServiceAccount types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("login_type"), &configLoginType)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("login_type"), &loginType)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("password"), &password)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("is_service_account"), &isServiceAccount)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if configLoginType.IsNull() {
		loginType = types.StringValue("none")
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("login_type"), loginType)...)
	}

	if loginType.IsUnknown() {
		return
	}

	if loginType.ValueString() == string(codersdk.LoginTypePassword) {
		if password.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root("password"), "Missing Required Attribute",
				"Password is required when `login_type` is `password`.")
		}
		return
	}
	if !password.IsNull() && !password.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("password"), "Invalid Attribute Combination",
			"Password is only allowed when `login_type` is `password`.")
		return
	}

	if r.data == nil || loginType.ValueString() != "none" || isServiceAccount.IsUnknown() || isServiceAccount.ValueBool() {
		return
	}
	buildInfo, err := r.data.Client.BuildInfo(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get the Coder version, got error: %s", err))
		return
	}
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+loginTypeNoneRestrictedVersion) < 0 {
		return
	}
	resp.Diagnostics.AddAttributeError(path.Root("login_type"),
		"Login Type Requires a Service Account",
		"Coder v"+loginTypeNoneRestrictedVersion+" and later accept `login_type = \"none\"`, the default for a new user, only for service accounts.\n\n"+
			"For a new user, set `login_type` to `password`, `github` or `oidc`, or set `is_service_account = true`.\n\n"+
			"For a user that already exists, set `login_type = \"password\"`: upgrading Coder changed it from `none`.")
}

func (r *UserResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data UserResourceModel

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client := r.data.Client

	me, err := client.User(ctx, codersdk.Me)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get current user, got error: %s", err))
		return
	}
	if len(me.OrganizationIDs) < 1 {
		resp.Diagnostics.AddError("Client Error", "User is not associated with any organizations")
		return
	}

	tflog.Info(ctx, "creating user")
	loginType := codersdk.LoginType(data.LoginType.ValueString())
	user, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           data.Email.ValueString(),
		Username:        data.Username.ValueString(),
		Name:            data.Name.ValueString(),
		Password:        data.Password.ValueString(),
		UserLoginType:   loginType,
		OrganizationIDs: []uuid.UUID{me.OrganizationIDs[0]},
		ServiceAccount:  data.IsServiceAccount.ValueBool(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to create user, got error: %s", err))
		return
	}
	data.Email = types.StringValue(user.Email)
	data.IsServiceAccount = types.BoolValue(user.IsServiceAccount)
	tflog.Info(ctx, "successfully created user", map[string]any{
		"id": user.ID.String(),
	})
	data.ID = UUIDValue(user.ID)

	tflog.Info(ctx, "updating user profile")
	name := data.Username
	if data.Name.ValueString() != "" {
		name = data.Name
	}
	user, err = client.UpdateUserProfile(ctx, user.ID.String(), codersdk.UpdateUserProfileRequest{
		Username: data.Username.ValueString(),
		Name:     name.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update newly created user profile, got error: %s", err))
		return
	}
	tflog.Info(ctx, "successfully updated user profile")
	data.Name = types.StringValue(user.Name)

	if data.Roles.IsUnknown() {
		data.Roles = userRolesValue(user)
	} else {
		var roles []string
		resp.Diagnostics.Append(
			data.Roles.ElementsAs(ctx, &roles, false)...,
		)
		if resp.Diagnostics.HasError() {
			return
		}
		tflog.Info(ctx, "updating user roles", map[string]any{
			"new_roles": roles,
		})
		user, err = client.UpdateUserRoles(ctx, user.ID.String(), codersdk.UpdateRoles{
			Roles: roles,
		})
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update newly created user roles, got error: %s", err))
			return
		}
		tflog.Info(ctx, "successfully updated user roles")
	}

	if data.Suspended.ValueBool() {
		_, err = client.UpdateUserStatus(ctx, data.ID.ValueString(), codersdk.UserStatus("suspended"))
	}
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update user status, got error: %s", err))
		return
	}
	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *UserResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data UserResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	client := r.data.Client

	// Lookup by ID to handle imports
	user, err := client.User(ctx, data.ID.ValueString())
	if err != nil {
		if isNotFound(err) {
			resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("User with ID %q not found. Marking resource as deleted.", data.ID.ValueString()))
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get current user by ID, got error: %s", err))
		return
	}
	// Coder ignores the letter case of an email and refuses to change it, so a
	// difference in letter case only is not drift.
	if data.Email.IsNull() || !strings.EqualFold(data.Email.ValueString(), user.Email) {
		data.Email = types.StringValue(user.Email)
	}
	data.Name = types.StringValue(user.Name)
	data.Username = types.StringValue(user.Username)
	data.Roles = userRolesValue(user)
	data.LoginType = types.StringValue(string(user.LoginType))
	data.Suspended = types.BoolValue(user.Status == codersdk.UserStatusSuspended)
	data.IsServiceAccount = types.BoolValue(user.IsServiceAccount)

	// The user-by-ID API returns deleted users if the authorized user has
	// permission. It does not indicate whether the user is deleted or not.
	// The user-by-username API will never return deleted users.
	// So, we do another lookup by username before validating OrganizationIDs,
	// as deleted users may no longer have organization memberships.
	userByName, err := client.User(ctx, data.Username.ValueString())
	if err != nil {
		if isNotFound(err) {
			resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf(
				"User with username %q not found. Marking resource as deleted.",
				data.Username.ValueString()))
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get current user by username, got error: %s", err))
		return
	}
	if userByName.ID != data.ID.ValueUUID() {
		resp.Diagnostics.AddWarning("Client Error", fmt.Sprintf(
			"The username %q has been reassigned to a new user not managed by this Terraform resource. Marking resource as deleted.",
			user.Username))
		resp.State.RemoveResource(ctx)
		return
	}

	if len(user.OrganizationIDs) < 1 {
		resp.Diagnostics.AddError("Client Error", "User is not associated with any organizations")
		return
	}

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *UserResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data, state UserResourceModel

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	client := r.data.Client

	user, err := client.User(ctx, data.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get current user, got error: %s", err))
		return
	}
	if len(user.OrganizationIDs) < 1 {
		resp.Diagnostics.AddError("Client Error", "User is not associated with any organizations")
		return
	}

	name := data.Username
	if data.Name.ValueString() != "" {
		name = data.Name
	}
	tflog.Info(ctx, "updating user", map[string]any{
		"new_username": data.Username.ValueString(),
		"new_name":     name.ValueString(),
	})
	_, err = client.UpdateUserProfile(ctx, user.ID.String(), codersdk.UpdateUserProfileRequest{
		Username: data.Username.ValueString(),
		Name:     name.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update user profile, got error: %s", err))
		return
	}
	data.Name = name
	tflog.Info(ctx, "successfully updated user profile")

	if !data.Roles.Equal(state.Roles) {
		var roles []string
		resp.Diagnostics.Append(
			data.Roles.ElementsAs(ctx, &roles, false)...,
		)
		if resp.Diagnostics.HasError() {
			return
		}
		tflog.Info(ctx, "updating user roles", map[string]any{
			"new_roles": roles,
		})
		_, err = client.UpdateUserRoles(ctx, user.ID.String(), codersdk.UpdateRoles{
			Roles: roles,
		})
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update user roles, got error: %s", err))
			return
		}
		tflog.Info(ctx, "successfully updated user roles")
	}

	if data.LoginType.ValueString() == string(codersdk.LoginTypePassword) && !data.Password.IsNull() {
		tflog.Info(ctx, "updating password")
		err = client.UpdateUserPassword(ctx, user.ID.String(), codersdk.UpdateUserPasswordRequest{
			Password: data.Password.ValueString(),
		})
		if err != nil && !strings.Contains(err.Error(), "New password cannot match old password.") {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update password, got error: %s", err))
			return
		}
		tflog.Info(ctx, "successfully updated password")
	}

	var statusErr error
	if data.Suspended.ValueBool() {
		_, statusErr = client.UpdateUserStatus(ctx, data.ID.ValueString(), codersdk.UserStatus("suspended"))
	}
	if !data.Suspended.ValueBool() && user.Status == codersdk.UserStatusSuspended {
		_, statusErr = client.UpdateUserStatus(ctx, data.ID.ValueString(), codersdk.UserStatus("active"))
	}
	if statusErr != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update user status, got error: %s", statusErr))
		return
	}

	// An email that changed in Coder after the plan stays as it is, because the
	// plan did not show that the API keys would be revoked. The email goes last,
	// so that a refused email does not keep the user from being suspended.
	email := data.Email.ValueString()
	if !strings.EqualFold(email, state.Email.ValueString()) && !strings.EqualFold(email, user.Email) {
		tflog.Info(ctx, "updating user email")
		err = client.UpdateUserEmail(ctx, codersdk.UpdateUserEmailRequest{
			OldEmail: user.Email,
			NewEmail: email,
		})
		if isHTTPNotFound(err) {
			resp.Diagnostics.AddError("Insufficient Permissions or Unsupported Coder Version", fmt.Sprintf(
				"Unable to update user email. Changing it requires Coder v%s or later and a token of a user with the `owner` role. Original error: %s",
				userEmailUpdateMinVersion, err))
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update user email, got error: %s", err))
			return
		}
		tflog.Info(ctx, "successfully updated user email")
	}

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *UserResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data UserResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	client := r.data.Client

	tflog.Info(ctx, "deleting user")
	err := client.DeleteUser(ctx, data.ID.ValueUUID())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to delete user, got error: %s", err))
		return
	}
	tflog.Info(ctx, "successfully deleted user")
}

func userRolesValue(user codersdk.User) types.Set {
	roles := make([]attr.Value, 0, len(user.Roles))
	for _, role := range user.Roles {
		roles = append(roles, types.StringValue(role.Name))
	}
	return types.SetValueMust(types.StringType, roles)
}

// Req.ID can be either a UUID or a username.
func (r *UserResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	_, err := uuid.Parse(req.ID)
	if err == nil {
		resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
		return
	}
	client := r.data.Client
	user, err := client.User(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", "Invalid import ID format, expected a single UUID or a valid username")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), user.ID.String())...)
}
