package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"

	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// aiGatewayKeyMinVersion is the first Coder release with `coder ai-gateway
// start`, which uses the keys. The keys API is one release older.
const aiGatewayKeyMinVersion = "2.36.0"

var _ resource.Resource = &AIGatewayKeyResource{}
var _ resource.ResourceWithConfigure = &AIGatewayKeyResource{}

type AIGatewayKeyResource struct {
	*CoderdProviderData
}

type AIGatewayKeyResourceModel struct {
	ID   UUID         `tfsdk:"id"`
	Name types.String `tfsdk:"name"`
	Key  types.String `tfsdk:"key"`
}

func NewAIGatewayKeyResource() resource.Resource {
	return &AIGatewayKeyResource{}
}

func (r *AIGatewayKeyResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_ai_gateway_key"
}

func (r *AIGatewayKeyResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> **Warning**\nThis resource is only compatible with Coder version [" + aiGatewayKeyMinVersion + "](https://github.com/coder/coder/releases/tag/v" + aiGatewayKeyMinVersion + ") and later.\n\n" +
			"Manages a key that a [standalone AI Gateway](https://coder.com/docs/ai-coder/ai-gateway/standalone) uses to authenticate to Coder. This is a Premium feature.\n\n" +
			"The token must belong to a user with the `Owner` role.\n\n" +
			"~> **Warning**\nA gateway stops within 60 seconds after its key is deleted, and it reads a new key only when it starts. " +
			"To [rotate a key](https://coder.com/docs/ai-coder/ai-gateway/auth#rotate-a-gateway-key), use `create_before_destroy` and the pod annotation as in the example, and change `name`. " +
			"Terraform then restarts the gateway with the new key before it deletes the old one.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "ID of the key.",
				CustomType:          UUIDType,
				Computed:            true,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the key: lowercase letters, numbers and single hyphens, at most 64 characters. Changing it creates a new key.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtMost(64),
					stringvalidator.RegexMatches(regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`), "must be lowercase letters and numbers, separated by single hyphens"),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"key": schema.StringAttribute{
				MarkdownDescription: "The key, for `CODER_AI_GATEWAY_KEY` of the gateway. It is stored in the Terraform state.",
				Computed:            true,
				Sensitive:           true,
			},
		},
	}
}

func (r *AIGatewayKeyResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AIGatewayKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data AIGatewayKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(CheckAIBridgeEntitlements(ctx, r.Features())...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "creating AI Gateway key", map[string]any{"name": data.Name.ValueString()})
	key, err := r.Client.CreateAIGatewayKey(ctx, codersdk.CreateAIGatewayKeyRequest{Name: data.Name.ValueString()})
	if err != nil {
		resp.Diagnostics.Append(aiGatewayKeyDiag("create", data, err)...)
		return
	}

	data.ID = UUIDValue(key.ID)
	data.Name = types.StringValue(key.Name)
	data.Key = types.StringValue(key.Key)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AIGatewayKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data AIGatewayKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	keys, err := r.Client.ListAIGatewayKeys(ctx)
	if err != nil {
		resp.Diagnostics.Append(aiGatewayKeyDiag("read", data, err)...)
		return
	}
	// A key never changes, so the state stays as it is while Coder has the key.
	if !slices.ContainsFunc(keys, func(key codersdk.AIGatewayKey) bool { return key.ID == data.ID.ValueUUID() }) {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("AI Gateway key %q not found. Marking as deleted.", data.Name.ValueString()))
		resp.State.RemoveResource(ctx)
	}
}

func (r *AIGatewayKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// AI Gateway keys are immutable, updating is always invalid.
	resp.Diagnostics.AddError("Invalid Update", "Terraform is attempting to update a resource which must be replaced")
}

func (r *AIGatewayKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data AIGatewayKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.Client.DeleteAIGatewayKey(ctx, data.ID.ValueUUID())
	if err != nil && !isHTTPNotFound(err) {
		resp.Diagnostics.Append(aiGatewayKeyDiag("delete", data, err)...)
	}
}

// aiGatewayKeyDiag converts an error from the keys API into a diagnostic. The
// list and the create return 404 only if Coder has no keys API, and Delete
// does not report a 404.
func aiGatewayKeyDiag(action string, data AIGatewayKeyResourceModel, err error) (diags diag.Diagnostics) {
	summary := "Client Error"
	detail := fmt.Sprintf("Unable to %s AI Gateway key %q, got error: %s", action, data.Name.ValueString(), err)
	if isHTTPNotFound(err) {
		summary = "Unsupported Coder Version"
		detail += "\n\n`coderd_ai_gateway_key` requires Coder version " + aiGatewayKeyMinVersion + " or later. Upgrade the deployment, or remove the resource from your configuration."
	}
	diags.AddError(summary, detail)
	return diags
}
