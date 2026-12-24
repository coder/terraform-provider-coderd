package provider

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/internal/codersdkvalidator"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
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

// oauth2ProviderAppMinVersion is the first Coder release with `redirect_uris`
// and `scope` in the apps API, and with CODER_OAUTH2_PROVIDER_ENABLE.
const oauth2ProviderAppMinVersion = "2.38.0"

var _ resource.Resource = &OAuth2ProviderAppResource{}
var _ resource.ResourceWithImportState = &OAuth2ProviderAppResource{}
var _ resource.ResourceWithModifyPlan = &OAuth2ProviderAppResource{}

type OAuth2ProviderAppResource struct {
	*CoderdProviderData
}

type OAuth2ProviderAppResourceModel struct {
	ID           UUID         `tfsdk:"id"`
	Name         types.String `tfsdk:"name"`
	RedirectURIs types.List   `tfsdk:"redirect_uris"`
	Icon         types.String `tfsdk:"icon"`
	Scopes       types.Set    `tfsdk:"scopes"`
}

func NewOAuth2ProviderAppResource() resource.Resource {
	return &OAuth2ProviderAppResource{}
}

func (r *OAuth2ProviderAppResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oauth2_provider_app"
}

func (r *OAuth2ProviderAppResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> **Warning**\nThis resource is only compatible with Coder version [" + oauth2ProviderAppMinVersion + "](https://github.com/coder/coder/releases/tag/v" + oauth2ProviderAppMinVersion + ") and later.\n\n" +
			"Manages an application that signs users in through Coder, with Coder as the [OAuth2 provider](https://coder.com/docs/admin/integrations/oauth2-provider).\n\n" +
			"The OAuth2 provider is off by default. Set `CODER_OAUTH2_PROVIDER_ENABLE=true` on the Coder server to turn it on. " +
			"The token must belong to a user with the `Owner` role.\n\n" +
			"~> **Warning**\nDestroying an application deletes its client secrets and revokes the tokens that users gave it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "ID of the application. This is the OAuth2 client ID.",
				CustomType:          UUIDType,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Name that users see when they authorize the application.",
				Required:            true,
				Validators: []validator.String{
					codersdkvalidator.OAuth2AppName(),
				},
			},
			"redirect_uris": schema.ListAttribute{
				MarkdownDescription: "Addresses that Coder may send users back to. The first one is the default. " +
					"[Callback URL schemes](https://coder.com/docs/admin/integrations/oauth2-provider/callback-url-schemes) lists what is valid.",
				ElementType: types.StringType,
				Required:    true,
				Validators: []validator.List{
					listvalidator.SizeBetween(1, codersdk.OAuth2RedirectURIsMaxCount),
					listvalidator.UniqueValues(),
					listvalidator.NoNullValues(),
					listvalidator.ValueStringsAre(codersdkvalidator.OAuth2RedirectURI()),
				},
			},
			"icon": schema.StringAttribute{
				MarkdownDescription: "URL or path of the icon, for example `/icon/gitlab.svg`.",
				Optional:            true,
				Validators: []validator.String{
					// Coder answers 500 to a longer icon.
					stringvalidator.LengthBetween(1, 256),
				},
			},
			"scopes": schema.SetAttribute{
				MarkdownDescription: "[Scopes](https://coder.com/docs/admin/integrations/oauth2-provider/scopes) that the application may ask for, for example `coder:workspaces.access`. If omitted, it may ask for all.",
				ElementType:         types.StringType,
				Optional:            true,
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.NoNullValues(),
					oauth2ScopesValidator{},
				},
			},
		},
	}
}

func (r *OAuth2ProviderAppResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// ModifyPlan refuses new scopes that Coder does not list. Coder stores an
// unknown scope without an error, and then users cannot authorize the
// application. It stores an old name such as `all` as `coder:all`, which would
// not match the plan.
func (r *OAuth2ProviderAppResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Both are null if the plan or the state is null, as on a destroy.
	var planned, stored types.Set
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("scopes"), &planned)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("scopes"), &stored)...)
	if resp.Diagnostics.HasError() || r.CoderdProviderData == nil || planned.IsNull() || planned.IsUnknown() || planned.Equal(stored) {
		return
	}
	var names []types.String
	resp.Diagnostics.Append(planned.ElementsAs(ctx, &names, false)...)
	if resp.Diagnostics.HasError() {
		return
	}

	available, err := oauth2Scopes(ctx, r.Client)
	if err != nil {
		tflog.Debug(ctx, "skipping OAuth2 scope plan-time check", map[string]any{"error": err.Error()})
		return
	}
	for _, name := range names {
		if !name.IsUnknown() && !slices.Contains(available, codersdk.APIKeyScope(name.ValueString())) {
			resp.Diagnostics.AddAttributeError(path.Root("scopes").AtSetValue(name), "Unknown Scope", fmt.Sprintf(
				"This Coder deployment does not list the scope %q. Use a full name from `GET /api/v2/auth/scopes`, for example `coder:all` and not `all`.", name.ValueString()))
		}
	}
}

func (r *OAuth2ProviderAppResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data OAuth2ProviderAppResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	put, diags := data.putRequest(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "creating OAuth2 app", map[string]any{"name": put.Name})
	app, err := r.Client.PostOAuth2ProviderApp(ctx, codersdk.PostOAuth2ProviderAppRequest{
		Name:         put.Name,
		RedirectURIs: put.RedirectURIs,
		Icon:         put.Icon,
		Scope:        *put.Scope,
	})
	if err != nil {
		resp.Diagnostics.Append(oauth2ProviderAppDiag(fmt.Sprintf("create OAuth2 app %q", put.Name), err)...)
		return
	}

	resp.Diagnostics.Append(data.setApp(ctx, app)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OAuth2ProviderAppResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data OAuth2ProviderAppResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	app, err := findOAuth2ProviderApp(ctx, r.Client, data.ID.ValueUUID())
	if err != nil {
		resp.Diagnostics.Append(oauth2ProviderAppDiag("read OAuth2 app "+data.ID.ValueString(), err)...)
		return
	}
	if app == nil {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("OAuth2 app %s not found. Marking as deleted.", data.ID.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	}

	resp.Diagnostics.Append(data.setApp(ctx, *app)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OAuth2ProviderAppResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data OAuth2ProviderAppResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	put, diags := data.putRequest(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "updating OAuth2 app", map[string]any{"id": data.ID.ValueString()})
	app, err := r.Client.PutOAuth2ProviderApp(ctx, data.ID.ValueUUID(), put)
	if err != nil {
		resp.Diagnostics.Append(oauth2ProviderAppDiag("update OAuth2 app "+data.ID.ValueString(), err)...)
		return
	}

	resp.Diagnostics.Append(data.setApp(ctx, app)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OAuth2ProviderAppResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data OAuth2ProviderAppResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.Client.DeleteOAuth2ProviderApp(ctx, data.ID.ValueUUID())
	if isHTTPNotFound(err) {
		if app, findErr := findOAuth2ProviderApp(ctx, r.Client, data.ID.ValueUUID()); app == nil && findErr == nil {
			return
		}
	}
	if err != nil {
		resp.Diagnostics.Append(oauth2ProviderAppDiag("delete OAuth2 app "+data.ID.ValueString(), err)...)
	}
}

func (r *OAuth2ProviderAppResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// putRequest returns the request that makes the app in Coder equal to m. It
// always has a scope, because Coder keeps the stored one if it is omitted.
func (m OAuth2ProviderAppResourceModel) putRequest(ctx context.Context) (_ codersdk.PutOAuth2ProviderAppRequest, diags diag.Diagnostics) {
	var redirectURIs, scopes []string
	diags.Append(m.RedirectURIs.ElementsAs(ctx, &redirectURIs, false)...)
	diags.Append(m.Scopes.ElementsAs(ctx, &scopes, false)...)
	scope := strings.Join(scopes, " ")
	return codersdk.PutOAuth2ProviderAppRequest{
		Name:         m.Name.ValueString(),
		RedirectURIs: redirectURIs,
		Icon:         m.Icon.ValueString(),
		Scope:        &scope,
	}, diags
}

func (m *OAuth2ProviderAppResourceModel) setApp(ctx context.Context, app codersdk.OAuth2ProviderApp) (diags diag.Diagnostics) {
	m.ID = UUIDValue(app.ID)
	m.Name = types.StringValue(app.Name)
	m.RedirectURIs, diags = types.ListValueFrom(ctx, types.StringType, app.RedirectURIs)
	m.Icon = stringValueOrNull(app.Icon)
	m.Scopes = types.SetNull(types.StringType)
	// A scope of only spaces grants nothing, so it becomes an empty set.
	if app.Scope != "" {
		scopes, d := types.SetValueFrom(ctx, types.StringType, strings.Fields(app.Scope))
		diags.Append(d...)
		m.Scopes = scopes
	}
	return diags
}

// findOAuth2ProviderApp returns nil only if Coder no longer has the app. While
// the OAuth2 provider is off, every route answers 404, also the list.
func findOAuth2ProviderApp(ctx context.Context, client *codersdk.Client, id uuid.UUID) (*codersdk.OAuth2ProviderApp, error) {
	app, err := client.OAuth2ProviderApp(ctx, id)
	if err == nil {
		return &app, nil
	}
	if isHTTPNotFound(err) {
		_, err = client.OAuth2ProviderApps(ctx, codersdk.OAuth2ProviderAppFilter{})
	}
	return nil, err
}

// oauth2Scopes lists the scopes that the deployment has.
func oauth2Scopes(ctx context.Context, client *codersdk.Client) ([]codersdk.APIKeyScope, error) {
	res, err := client.Request(ctx, http.MethodGet, "/api/v2/auth/scopes", nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, codersdk.ReadBodyAsError(res)
	}
	var scopes codersdk.ExternalAPIKeyScopes
	err = codersdk.ReadBodyAsJSON(res, &scopes)
	return scopes.External, err
}

// oauth2ProviderAppDiag converts an error from the routes of apps and secrets
// into a diagnostic.
func oauth2ProviderAppDiag(action string, err error) (diags diag.Diagnostics) {
	summary := "Client Error"
	detail := fmt.Sprintf("Unable to %s, got error: %s", action, err)
	if isHTTPNotFound(err) {
		summary = "Not Found, Insufficient Permissions, or OAuth2 Provider Disabled"
		detail += "\n\nThe token must belong to a user with the `Owner` role. " +
			"The Coder server must have `CODER_OAUTH2_PROVIDER_ENABLE=true`, and version " + oauth2ProviderAppMinVersion + " or later."
	}
	diags.AddError(summary, detail)
	return diags
}

// oauth2ScopesValidator refuses scopes that Coder cannot store in its
// space-separated list.
type oauth2ScopesValidator struct{}

func (oauth2ScopesValidator) Description(context.Context) string {
	return "must be scope names without whitespace"
}

func (v oauth2ScopesValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v oauth2ScopesValidator) ValidateSet(ctx context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var scopes []types.String
	resp.Diagnostics.Append(req.ConfigValue.ElementsAs(ctx, &scopes, false)...)

	var names []string
	for _, scope := range scopes {
		if scope.IsNull() || scope.IsUnknown() {
			continue
		}
		name := scope.ValueString()
		if !slices.Equal(strings.Fields(name), []string{name}) {
			resp.Diagnostics.AddAttributeError(req.Path.AtSetValue(scope), "Invalid Scope", fmt.Sprintf("%q is not a scope name. A name has no whitespace.", name))
		}
		names = append(names, name)
	}
	if err := codersdk.ValidateOAuth2ScopeList(strings.Join(names, " ")); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Too Many Scopes", "The scopes, separated by spaces, "+err.Error()+".")
	}
}
