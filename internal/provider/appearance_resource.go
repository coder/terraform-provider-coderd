package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &AppearanceResource{}
var _ resource.ResourceWithImportState = &AppearanceResource{}
var _ resource.ResourceWithModifyPlan = &AppearanceResource{}

const (
	appearanceCodernautsMinVersion = "2.38.0"

	appearanceImportID = "appearance"
)

type AppearanceResource struct {
	*CoderdProviderData
}

type AppearanceResourceModel struct {
	ApplicationName     types.String `tfsdk:"application_name"`
	LogoURL             types.String `tfsdk:"logo_url"`
	AnnouncementBanners types.List   `tfsdk:"announcement_banners"`
	CodernautsEnabled   types.Bool   `tfsdk:"codernauts_enabled"`
}

// appearanceBanner is codersdk.BannerConfig with tfsdk tags.
type appearanceBanner struct {
	Enabled         bool   `tfsdk:"enabled"`
	Message         string `tfsdk:"message"`
	BackgroundColor string `tfsdk:"background_color"`
}

var appearanceBannerType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"message":          types.StringType,
	"background_color": types.StringType,
	"enabled":          types.BoolType,
}}

func NewAppearanceResource() resource.Resource {
	return &AppearanceResource{}
}

func CheckAppearanceEntitlements(ctx context.Context, features map[codersdk.FeatureName]codersdk.Feature) (diags diag.Diagnostics) {
	if !features[codersdk.FeatureAppearance].Enabled {
		diags.AddError("Feature not enabled", "Your license is not entitled to use appearance settings.")
		return
	}
	return nil
}

func (r *AppearanceResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_appearance"
}

func (r *AppearanceResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages the [appearance](https://coder.com/docs/admin/setup/appearance) of the deployment: application name, logo and announcement banners. This is a Premium feature.\n\n" +
			"Declare this resource once per deployment. It manages the whole page, so a setting that you omit, except `codernauts_enabled`, gets Coder's default. " +
			"To keep the banners under control of the dashboard, import the resource and add `announcement_banners` to [`ignore_changes`](https://developer.hashicorp.com/terraform/language/meta-arguments/lifecycle#ignore_changes).\n\n" +
			"The token must have permission to update the deployment configuration, such as an `Owner` token.\n\n" +
			"~> **Warning**\nDestroying this resource resets the appearance to Coder's defaults.",
		Attributes: map[string]schema.Attribute{
			"application_name": schema.StringAttribute{
				MarkdownDescription: "Name shown on the login page. Defaults to Coder's own name.",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"logo_url": schema.StringAttribute{
				MarkdownDescription: "URL of the logo on the login page and in the dashboard. Defaults to the Coder logo.",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"announcement_banners": schema.ListNestedAttribute{
				MarkdownDescription: "Banners shown to all users, in this order.",
				Optional:            true,
				Computed:            true,
				Default:             listdefault.StaticValue(types.ListValueMust(appearanceBannerType, []attr.Value{})),
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"message": schema.StringAttribute{
							MarkdownDescription: "Text of the banner. Markdown is supported.",
							Required:            true,
						},
						"background_color": schema.StringAttribute{
							MarkdownDescription: "Background color, as `#` and six hexadecimal digits.",
							Required:            true,
							Validators: []validator.String{stringvalidator.RegexMatches(
								regexp.MustCompile(`^#[0-9a-fA-F]{6}$`), "must be `#` and six hexadecimal digits",
							)},
						},
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether the banner is shown. Defaults to `true`.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(true),
						},
					},
				},
			},
			"codernauts_enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the user menu links to the Codernauts game. If omitted, the current value stays. Requires a Coder deployment running v" + appearanceCodernautsMinVersion + " or later.",
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *AppearanceResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AppearanceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.FeatureEnabled(codersdk.FeatureAppearance) {
		resp.Diagnostics.AddWarning(
			"Appearance Not Refreshed",
			"Coder hides the appearance settings without a license that includes them. Terraform keeps the values from its state.",
		)
		return
	}

	data, diags := r.read(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AppearanceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	resp.Diagnostics.Append(r.apply(ctx, req.Plan, &resp.State)...)
}

func (r *AppearanceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.Append(r.apply(ctx, req.Plan, &resp.State)...)
}

func (r *AppearanceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	err := r.Client.UpdateAppearance(ctx, codersdk.UpdateAppearanceConfig{
		AnnouncementBanners: []codersdk.BannerConfig{},
		CodernautsEnabled:   true,
	})
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to reset the appearance, got error: %s", err))
	}
}

func (r *AppearanceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || !req.State.Raw.IsNull() ||
		r.CoderdProviderData == nil || !r.FeatureEnabled(codersdk.FeatureAppearance) {
		return
	}

	var plan AppearanceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	live, diags := r.read(ctx)
	if diags.HasError() {
		tflog.Debug(ctx, "skipping appearance plan-time check", map[string]any{"error": diags[0].Detail()})
		return
	}

	var overwritten []string
	compare := func(name string, live, planned attr.Value, change string) {
		// IsUnknown is false for a list with an unknown child.
		raw, err := planned.ToTerraformValue(ctx)
		if err == nil && raw.IsFullyKnown() && !live.IsNull() && !planned.Equal(live) {
			overwritten = append(overwritten, name+": "+change)
		}
	}
	compareStrings := func(name string, live, planned types.String) {
		compare(name, live, planned, PrintOrNull(live.ValueStringPointer())+" -> "+PrintOrNull(planned.ValueStringPointer()))
	}
	compareStrings("application_name", live.ApplicationName, plan.ApplicationName)
	compareStrings("logo_url", live.LogoURL, plan.LogoURL)
	if count := len(live.AnnouncementBanners.Elements()); count == 1 {
		compare("announcement_banners", live.AnnouncementBanners, plan.AnnouncementBanners, "the current banner will be replaced")
	} else if count > 1 {
		compare("announcement_banners", live.AnnouncementBanners, plan.AnnouncementBanners, fmt.Sprintf("the %d current banners will be replaced", count))
	}
	compare("codernauts_enabled", live.CodernautsEnabled, plan.CodernautsEnabled, fmt.Sprintf("%s -> %s", live.CodernautsEnabled, plan.CodernautsEnabled))

	if len(overwritten) > 0 {
		resp.Diagnostics.AddWarning(
			"Overwriting existing settings",
			"Coder has other values for these settings, and applying will overwrite them:\n\n"+
				strings.Join(overwritten, "\n")+"\n\n"+
				"Terraform does not show these changes as a diff because the settings are not in the Terraform state. "+
				"To see them in the plan, first run `terraform import coderd_appearance.<name> "+appearanceImportID+"`.",
		)
	}
}

func (r *AppearanceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID != appearanceImportID {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected `%s`, got %q.", appearanceImportID, req.ID))
		return
	}

	resp.Diagnostics.Append(CheckAppearanceEntitlements(ctx, r.Features())...)
	if resp.Diagnostics.HasError() {
		return
	}

	data, diags := r.read(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AppearanceResource) read(ctx context.Context) (data AppearanceResourceModel, diags diag.Diagnostics) {
	live, err := r.Client.Appearance(ctx)
	if err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to read the appearance, got error: %s", err))
		return data, diags
	}

	banners := make([]attr.Value, 0, len(live.AnnouncementBanners))
	for _, banner := range live.AnnouncementBanners {
		banners = append(banners, types.ObjectValueMust(appearanceBannerType.AttrTypes, map[string]attr.Value{
			"message":          types.StringValue(banner.Message),
			"background_color": types.StringValue(banner.BackgroundColor),
			"enabled":          types.BoolValue(banner.Enabled),
		}))
	}
	return AppearanceResourceModel{
		ApplicationName:     stringValueOrNull(live.ApplicationName),
		LogoURL:             stringValueOrNull(live.LogoURL),
		AnnouncementBanners: types.ListValueMust(appearanceBannerType, banners),
		CodernautsEnabled:   types.BoolValue(live.CodernautsEnabled),
	}, nil
}

// apply sends every setting, because Coder clears the ones that a request
// leaves out.
func (r *AppearanceResource) apply(ctx context.Context, plan tfsdk.Plan, state *tfsdk.State) diag.Diagnostics {
	diags := CheckAppearanceEntitlements(ctx, r.Features())
	if diags.HasError() {
		return diags
	}

	var data AppearanceResourceModel
	var planned []appearanceBanner
	diags.Append(plan.Get(ctx, &data)...)
	diags.Append(data.AnnouncementBanners.ElementsAs(ctx, &planned, false)...)
	if diags.HasError() {
		return diags
	}
	banners := make([]codersdk.BannerConfig, 0, len(planned))
	for _, banner := range planned {
		banners = append(banners, codersdk.BannerConfig(banner))
	}

	if data.CodernautsEnabled.IsUnknown() {
		live, readDiags := r.read(ctx)
		if readDiags.HasError() {
			return readDiags
		}
		data.CodernautsEnabled = live.CodernautsEnabled
	}

	err := r.Client.UpdateAppearance(ctx, codersdk.UpdateAppearanceConfig{
		ApplicationName:     data.ApplicationName.ValueString(),
		LogoURL:             data.LogoURL.ValueString(),
		AnnouncementBanners: banners,
		CodernautsEnabled:   data.CodernautsEnabled.ValueBool(),
	})
	if err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to update the appearance, got error: %s", err))
		return diags
	}

	stored, readDiags := r.read(ctx)
	if readDiags.HasError() {
		return readDiags
	}
	if data.CodernautsEnabled.ValueBool() && !stored.CodernautsEnabled.ValueBool() {
		diags.AddAttributeError(
			path.Root("codernauts_enabled"),
			"Codernauts setting not supported by this Coder deployment",
			"The Coder server accepted the request but did not persist `codernauts_enabled`. This setting requires Coder v"+appearanceCodernautsMinVersion+" or later. Upgrade Coder, or remove `codernauts_enabled`.",
		)
		return diags
	}
	diags.Append(state.Set(ctx, &stored)...)
	return diags
}
