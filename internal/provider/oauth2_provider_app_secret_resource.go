package provider

import (
	"context"
	"fmt"
	"slices"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &OAuth2ProviderAppSecretResource{}
var _ resource.ResourceWithConfigure = &OAuth2ProviderAppSecretResource{}

type OAuth2ProviderAppSecretResource struct {
	*CoderdProviderData
}

type OAuth2ProviderAppSecretResourceModel struct {
	ID           UUID         `tfsdk:"id"`
	AppID        UUID         `tfsdk:"app_id"`
	ClientSecret types.String `tfsdk:"client_secret"`
}

func NewOAuth2ProviderAppSecretResource() resource.Resource {
	return &OAuth2ProviderAppSecretResource{}
}

func (r *OAuth2ProviderAppSecretResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oauth2_provider_app_secret"
}

func (r *OAuth2ProviderAppSecretResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> **Warning**\nThis resource is only compatible with Coder version [" + oauth2ProviderAppMinVersion + "](https://github.com/coder/coder/releases/tag/v" + oauth2ProviderAppMinVersion + ") and later.\n\n" +
			"Creates a client secret for a `coderd_oauth2_provider_app`.\n\n" +
			"To rotate the secret, use `create_before_destroy` as in the example, and run `terraform apply -replace=coderd_oauth2_provider_app_secret.example`. " +
			"Terraform then creates the new secret before it deletes the old one. If the application reads the secret only when it starts, restart it too.\n\n" +
			"~> **Warning**\nDestroying or rotating a secret revokes the tokens that were issued with it, so users must authorize the application again.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "ID of the secret.",
				CustomType:          UUIDType,
				Computed:            true,
			},
			"app_id": schema.StringAttribute{
				MarkdownDescription: "ID of the application. Changing it creates a new secret.",
				CustomType:          UUIDType,
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"client_secret": schema.StringAttribute{
				MarkdownDescription: "The client secret. It is stored in the Terraform state.",
				Computed:            true,
				Sensitive:           true,
			},
		},
	}
}

func (r *OAuth2ProviderAppSecretResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *OAuth2ProviderAppSecretResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data OAuth2ProviderAppSecretResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "creating OAuth2 app secret", map[string]any{"app_id": data.AppID.ValueString()})
	secret, err := r.Client.PostOAuth2ProviderAppSecret(ctx, data.AppID.ValueUUID())
	if err != nil {
		resp.Diagnostics.Append(oauth2ProviderAppDiag("create a secret for OAuth2 app "+data.AppID.ValueString(), err)...)
		return
	}

	data.ID = UUIDValue(secret.ID)
	data.ClientSecret = types.StringValue(secret.ClientSecretFull)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OAuth2ProviderAppSecretResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data OAuth2ProviderAppSecretResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// A secret never changes, so the state stays as it is while Coder has it.
	exists, err := oauth2ProviderAppSecretExists(ctx, r.Client, data.AppID.ValueUUID(), data.ID.ValueUUID())
	if err != nil {
		resp.Diagnostics.Append(oauth2ProviderAppDiag("read OAuth2 app secret "+data.ID.ValueString(), err)...)
		return
	}
	if !exists {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("OAuth2 app secret %s not found. Marking as deleted.", data.ID.ValueString()))
		resp.State.RemoveResource(ctx)
	}
}

func (r *OAuth2ProviderAppSecretResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// Secrets are immutable, updating is always invalid.
	resp.Diagnostics.AddError("Invalid Update", "Terraform is attempting to update a resource which must be replaced")
}

func (r *OAuth2ProviderAppSecretResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data OAuth2ProviderAppSecretResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.Client.DeleteOAuth2ProviderAppSecret(ctx, data.AppID.ValueUUID(), data.ID.ValueUUID())
	if isHTTPNotFound(err) {
		if exists, findErr := oauth2ProviderAppSecretExists(ctx, r.Client, data.AppID.ValueUUID(), data.ID.ValueUUID()); !exists && findErr == nil {
			return
		}
	}
	if err != nil {
		resp.Diagnostics.Append(oauth2ProviderAppDiag("delete OAuth2 app secret "+data.ID.ValueString(), err)...)
	}
}

// oauth2ProviderAppSecretExists returns false without an error only if Coder
// no longer has the secret, which is also the case if the app is gone.
func oauth2ProviderAppSecretExists(ctx context.Context, client *codersdk.Client, appID, id uuid.UUID) (bool, error) {
	secrets, err := client.OAuth2ProviderAppSecrets(ctx, appID)
	if isHTTPNotFound(err) {
		if app, appErr := findOAuth2ProviderApp(ctx, client, appID); app == nil {
			return false, appErr
		}
	}
	return slices.ContainsFunc(secrets, func(secret codersdk.OAuth2ProviderAppSecret) bool { return secret.ID == id }), err
}
