package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/internal/codersdkvalidator"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const (
	// agentsModelMinVersion is the first Coder release that includes the
	// organization-scoped chat model API.
	agentsModelMinVersion = "2.37.0"
	// agentsModelReasoningModelMinVersion is the first Coder release with
	// openai_config.reasoning_model.
	agentsModelReasoningModelMinVersion = "2.38.0"
	// agentsModelReasoningModelOnlyVersions are the Coder releases that take
	// openai_config.reasoning_model but not capabilities.reasoning.
	agentsModelReasoningModelOnlyVersions = "v2.38 to v2.40"
	// agentsModelReasoningEffortMaxOnlyVersions are the Coder releases that
	// take reasoning_effort.max but not capabilities.reasoning_efforts.
	agentsModelReasoningEffortMaxOnlyVersions = "v2.37 to v2.40"
)

var (
	_ resource.Resource                = &AgentsModelResource{}
	_ resource.ResourceWithConfigure   = &AgentsModelResource{}
	_ resource.ResourceWithImportState = &AgentsModelResource{}
	_ resource.ResourceWithModifyPlan  = &AgentsModelResource{}
)

func NewAgentsModelResource() resource.Resource {
	return &AgentsModelResource{}
}

type AgentsModelResource struct {
	data *CoderdProviderData
}

func (r *AgentsModelResource) experimentalClient() *codersdk.ExperimentalClient {
	return codersdk.NewExperimentalClient(r.data.Client)
}

func (r *AgentsModelResource) acl(organizationID, modelID uuid.UUID) agentsACL[codersdk.ChatRole] {
	client := r.data.Client
	return agentsACL[codersdk.ChatRole]{
		noun:        "Agents model",
		roleRead:    codersdk.ChatRoleRead,
		roleDeleted: codersdk.ChatRoleDeleted,
		get: func(ctx context.Context) (users, groups []uuid.UUID, err error) {
			acl, err := client.ChatModelACL(ctx, organizationID, modelID)
			users = agentsACLIDs(acl.Users, func(user codersdk.ChatUser) uuid.UUID { return user.ID })
			groups = agentsACLIDs(acl.Groups, func(group codersdk.ChatGroup) uuid.UUID { return group.ID })
			return users, groups, err
		},
		patch: func(ctx context.Context, userRoles, groupRoles map[string]codersdk.ChatRole) error {
			return client.UpdateChatModelACL(ctx, organizationID, modelID, codersdk.UpdateChatModelACLRequest{
				UserRoles:  userRoles,
				GroupRoles: groupRoles,
			})
		},
	}
}

// resolveOrganizationID returns organization_id from state, falling back to
// the planned (configured) value: state written by provider versions that
// predate organization-scoped chat models lacks it, and Coder 2.37 removed the
// compatibility route that could recover it server-side (coder/coder#28632).
// Configuring organization_id adopts such a model in place; the org-scoped API
// call then verifies the value and the state write-back records it.
func resolveOrganizationID(state, plan UUID, modelID uuid.UUID, diags *diag.Diagnostics) uuid.UUID {
	if !state.IsNull() && !state.IsUnknown() {
		return state.ValueUUID()
	}
	if !plan.IsNull() && !plan.IsUnknown() {
		return plan.ValueUUID()
	}
	diags.AddError(
		"Missing Organization ID",
		legacyAgentsModelStateDetail(modelID),
	)
	return uuid.Nil
}

const agentsModelOrganizationRequiresReplaceDescription = "Requires replace if configured and the prior state already records an organization."

// agentsModelOrganizationRequiresReplace forces replacement when a configured
// organization_id changes, except when prior state records none: such state
// predates organization-scoped chat models, and adopting the configured value
// is an in-place update, not a move.
func agentsModelOrganizationRequiresReplace(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
	resp.RequiresReplace = !req.ConfigValue.IsNull() && !req.StateValue.IsNull()
}

func legacyAgentsModelStateDetail(modelID uuid.UUID) string {
	return fmt.Sprintf(
		"State for Agents model %s predates organization-scoped chat models and does not record its organization. "+
			"Set `organization_id` on the resource and run `terraform apply` to adopt it in place.",
		modelID,
	)
}

type AgentsModelResourceModel struct {
	ID                   UUID                   `tfsdk:"id"`
	OrganizationID       UUID                   `tfsdk:"organization_id"`
	AIProviderID         UUID                   `tfsdk:"ai_provider_id"`
	ProviderType         types.String           `tfsdk:"provider_type"`
	Model                types.String           `tfsdk:"model"`
	DisplayName          types.String           `tfsdk:"display_name"`
	Enabled              types.Bool             `tfsdk:"enabled"`
	ContextLimit         types.Int64            `tfsdk:"context_limit"`
	CompressionThreshold types.Int64            `tfsdk:"compression_threshold"`
	ModelConfig          agentsModelConfigValue `tfsdk:"model_config"`
	ACL                  types.Object           `tfsdk:"acl"`
	CreatedAt            types.Int64            `tfsdk:"created_at"`
	UpdatedAt            types.Int64            `tfsdk:"updated_at"`
}

func (r *AgentsModelResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_model"
}

func (r *AgentsModelResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_model is experimental. Changes are expected, and it is not recommended for production use.",
	)
}

func (r *AgentsModelResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are to be expected, and we recommend using it with caution in production environments.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsModelMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsModelMinVersion + ") and later.\n\n" +
			"Configures an organization-scoped, admin-managed chat model for Coder Agents, binding a model identifier to a configured AI provider (see `coderd_ai_provider`) along with context, compression, and optional JSON tuning settings. Import IDs use `<organization-name>/<id>`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Agents model configuration ID.",
				CustomType:          UUIDType,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"organization_id": schema.StringAttribute{
				MarkdownDescription: "Organization ID that owns the Agents model configuration. Defaults to the provider default organization ID.",
				CustomType:          UUIDType,
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIf(
						agentsModelOrganizationRequiresReplace,
						agentsModelOrganizationRequiresReplaceDescription,
						agentsModelOrganizationRequiresReplaceDescription,
					),
				},
			},
			"ai_provider_id": schema.StringAttribute{
				MarkdownDescription: "AI provider ID that backs this model. Usually this is `coderd_ai_provider.<name>.id`. Updating it re-derives the read-only `provider_type` from the referenced provider.",
				CustomType:          UUIDType,
				Required:            true,
			},
			"provider_type": schema.StringAttribute{
				MarkdownDescription: "Provider type derived by Coder from `ai_provider_id`, for example `openai`, `anthropic`, or `bedrock`.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					useStateForUnknownUnlessChanged("ai_provider_id"),
				},
			},
			"model": schema.StringAttribute{
				MarkdownDescription: "Model identifier to use with the referenced provider.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"display_name": schema.StringAttribute{
				MarkdownDescription: "Display name shown in Coder.",
				Optional:            true,
				Computed:            true,
				// Reject "" since Coder ignores a blank update and keeps the prior value, causing drift.
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					codersdkvalidator.DisplayName(),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether this model configuration is enabled. Defaults to true.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"context_limit": schema.Int64Attribute{
				MarkdownDescription: "Maximum context window for this model. Must be greater than zero.",
				Required:            true,
				Validators: []validator.Int64{
					int64validator.AtLeast(1),
				},
			},
			"compression_threshold": schema.Int64Attribute{
				MarkdownDescription: "Percentage of the context window at which Coder should compact chat context. Defaults to 70 and must be between 0 and 100.",
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(70),
				Validators: []validator.Int64{
					int64validator.Between(0, 100),
				},
			},
			// JSON, not typed attributes: ChatModelCallConfig is large, evolving,
			// and its provider_options is a tagged union Terraform can't express.
			"model_config": schema.StringAttribute{
				MarkdownDescription: "Optional JSON blob of per-call tuning for the model, such as `max_output_tokens`, `temperature`, `top_p`, and `provider_options`. See the field reference (including per-provider `provider_options`) at https://pkg.go.dev/github.com/coder/coder/v2/codersdk#ChatModelCallConfig. On Coder " + agentsModelReasoningModelOnlyVersions + ", set `openai_config.reasoning_model` instead of `capabilities.reasoning`. On Coder " + agentsModelReasoningEffortMaxOnlyVersions + ", set `reasoning_effort.max` instead of `capabilities.reasoning_efforts`.",
				CustomType:          agentsModelConfigType{},
				Optional:            true,
				Validators: []validator.String{
					agentsModelConfigNotEmptyValidator{},
					agentsModelConfigNoDroppedKeysValidator{},
				},
			},
			"acl": agentsACLAttribute("model", "Owners and organization admins"),
			"created_at": schema.Int64Attribute{
				MarkdownDescription: "Creation timestamp as Unix seconds.",
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"updated_at": schema.Int64Attribute{
				MarkdownDescription: "Last update timestamp as Unix seconds.",
				Computed:            true,
				// Deliberately NO UseStateForUnknown: unlike created_at, updated_at is
				// mutable. The server sets it to NOW() on every update, so pinning the
				// prior value makes a real update fail with "inconsistent result after
				// apply" whenever the update crosses a one-second boundary (the planned
				// timestamp != the server's fresh timestamp). The cosmetic post-refresh
				// "known after apply" on imported state is the correct tradeoff.
			},
		},
	}
}

func (r *AgentsModelResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AgentsModelResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan AgentsModelResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.OrganizationID.IsNull() || plan.OrganizationID.IsUnknown() {
		plan.OrganizationID = UUIDValue(r.data.DefaultOrganizationID)
	}
	createReq := plan.createRequest(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "creating Agents model")
	organizationID := plan.OrganizationID.ValueUUID()
	modelConfig, err := r.createChatModelWithRetry(ctx, organizationID, createReq)
	if err != nil {
		resp.Diagnostics.Append(r.agentsModelCreateDiag(ctx, organizationID, err)...)
		return
	}

	providerType := r.lookupProviderType(ctx, modelConfig, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	acl := r.acl(organizationID, modelConfig.ID).sync(ctx, plan.ACL, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() && !plan.ACL.IsUnknown() {
		refreshed, err := r.experimentalClient().ChatModel(ctx, organizationID, modelConfig.ID)
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read Agents model after updating its access list, got error: %s", err))
		} else {
			modelConfig = refreshed
		}
	}
	checkReasoningDropped(plan, modelConfig, &resp.Diagnostics)
	checkReasoningEffortsDropped(plan, modelConfig, &resp.Diagnostics)
	// Save state even on error so Terraform taints the model instead of
	// orphaning it.
	state := stateFromModelConfig(modelConfig, providerType, acl, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AgentsModelResource) lookupProviderType(ctx context.Context, config codersdk.ChatModel, diags *diag.Diagnostics) string {
	provider, err := r.data.Client.AIProvider(ctx, config.AIProviderID.String())
	if err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to read AI provider %s to derive provider_type, got error: %s", config.AIProviderID, err))
		return ""
	}
	return string(provider.Type)
}

// createChatModelWithRetry retries CreateChatModel on the 409
// default-election race. coder/coder#27968 now serializes default election
// server-side, so the retry is likely vestigial but harmless.
func (r *AgentsModelResource) createChatModelWithRetry(ctx context.Context, organizationID uuid.UUID, req codersdk.CreateChatModelRequest) (codersdk.ChatModel, error) {
	const maxAttempts = 10
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		config, err := r.experimentalClient().CreateChatModel(ctx, organizationID, req)
		if err == nil {
			return config, nil
		}
		var sdkErr *codersdk.Error
		if !errors.As(err, &sdkErr) || sdkErr.StatusCode() != http.StatusConflict {
			return codersdk.ChatModel{}, err
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return codersdk.ChatModel{}, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 100 * time.Millisecond):
		}
	}
	return codersdk.ChatModel{}, lastErr
}

func (r *AgentsModelResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state AgentsModelResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	modelConfigID := state.ID.ValueUUID()
	if state.OrganizationID.IsNull() || state.OrganizationID.IsUnknown() {
		// Legacy state predating organization-scoped chat models. Read can't
		// see config, so skip the refresh and let the subsequent apply adopt
		// the configured organization_id.
		resp.Diagnostics.AddWarning(
			"Legacy Agents Model State",
			legacyAgentsModelStateDetail(modelConfigID),
		)
		return
	}
	organizationID := state.OrganizationID.ValueUUID()
	config, err := r.experimentalClient().ChatModel(ctx, organizationID, modelConfigID)
	if err != nil {
		if isNotFound(err) {
			resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Agents model with ID %s not found. Marking as deleted.", modelConfigID.String()))
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read Agents model, got error: %s", err))
		return
	}

	providerType := r.lookupProviderType(ctx, config, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	acl := r.acl(organizationID, modelConfigID).read(ctx, state.ACL, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	refreshed := stateFromModelConfig(config, providerType, acl, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &refreshed)...)
}

func (r *AgentsModelResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state AgentsModelResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	updateReq := plan.updateRequest(state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "updating Agents model", map[string]any{"id": state.ID.ValueString()})
	organizationID := resolveOrganizationID(state.OrganizationID, plan.OrganizationID, state.ID.ValueUUID(), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// Write the ACL first: it bumps updated_at, so the model response below
	// carries the final value.
	acl := r.acl(organizationID, state.ID.ValueUUID()).update(ctx, plan.ACL, state.ACL, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	var modelConfig codersdk.ChatModel
	var err error
	if updateReq == (codersdk.UpdateChatModelRequest{}) {
		modelConfig, err = r.experimentalClient().ChatModel(ctx, organizationID, state.ID.ValueUUID())
	} else {
		modelConfig, err = r.experimentalClient().UpdateChatModel(ctx, organizationID, state.ID.ValueUUID(), updateReq)
	}
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update Agents model, got error: %s", err))
		return
	}

	providerType := r.lookupProviderType(ctx, modelConfig, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	updated := stateFromModelConfig(modelConfig, providerType, acl, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	checkReasoningDropped(plan, modelConfig, &resp.Diagnostics)
	checkReasoningEffortsDropped(plan, modelConfig, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &updated)...)
}

func (r *AgentsModelResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state AgentsModelResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "deleting Agents model", map[string]any{"id": state.ID.ValueString()})
	organizationID := resolveOrganizationID(state.OrganizationID, NewUUIDNull(), state.ID.ValueUUID(), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.experimentalClient().DeleteChatModel(ctx, organizationID, state.ID.ValueUUID()); err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to delete Agents model, got error: %s", err))
		return
	}
}

func (r *AgentsModelResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) != 2 {
		resp.Diagnostics.AddError("Invalid Import ID", "Expected `<organization-name>/<id>`.")
		return
	}
	org, err := r.data.Client.OrganizationByName(ctx, parts[0])
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Failed to get organization %q: %s", parts[0], err))
		return
	}
	id, err := uuid.Parse(parts[1])
	if err != nil {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Unable to parse Agents model ID as UUID: %s", err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org.ID.String())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id.String())...)
}

func (r *AgentsModelResource) agentsModelCreateDiag(ctx context.Context, organizationID uuid.UUID, createErr error) diag.Diagnostics {
	var diags diag.Diagnostics

	var sdkErr *codersdk.Error
	if !errors.As(createErr, &sdkErr) || sdkErr.StatusCode() != http.StatusNotFound {
		diags.AddError("Client Error", fmt.Sprintf("Unable to create Agents model, got error: %s", createErr))
		return diags
	}

	createEndpoint := fmt.Sprintf("/api/v2/organizations/%s/chats/models", organizationID)
	probeEndpoint := fmt.Sprintf("/api/v2/organizations/%s/chats/models", r.data.DefaultOrganizationID)
	_, probeErr := r.experimentalClient().ChatModels(ctx, r.data.DefaultOrganizationID)
	if probeErr == nil {
		diags.AddError(
			"Invalid Agents Model Organization",
			fmt.Sprintf("Unable to create the Agents model: the deployment returned 404 for %s, but the same endpoint is available for the provider's default organization. "+
				"Organization %s may not exist or the token may not have access to it. Original error: %s",
				createEndpoint, organizationID, createErr),
		)
		return diags
	}

	var probeSDKErr *codersdk.Error
	if errors.As(probeErr, &probeSDKErr) && probeSDKErr.StatusCode() == http.StatusNotFound {
		diags.AddError(
			"Agents Model Endpoint Unavailable",
			fmt.Sprintf("Unable to create the Agents model: the deployment returned 404 for %s, and the capability probe returned 404 for %s. "+
				"This resource requires Coder version %s or later; upgrade the deployment, or remove "+
				"`coderd_agents_model` from your configuration. Original error: %s. Probe error: %s",
				createEndpoint, probeEndpoint, agentsModelMinVersion, createErr, probeErr),
		)
		return diags
	}

	diags.AddError(
		"Client Error",
		fmt.Sprintf("Unable to create the Agents model, and unable to determine whether the endpoint is supported because the capability probe for %s also failed. Original error: %s. Probe error: %s",
			probeEndpoint, createErr, probeErr),
	)
	return diags
}

// A Coder server drops a reasoning override it does not take under the key
// the config uses, so Terraform reports an inconsistent result. Fail loudly
// instead (mirrors checkIconDropped).
func checkReasoningDropped(plan AgentsModelResourceModel, model codersdk.ChatModel, diags *diag.Diagnostics) {
	config := agentsModelDecodeConfig(plan.ModelConfig, diags)
	want := agentsModelConfigReasoning(config)
	if want == nil {
		return
	}
	if got := agentsModelConfigReasoning(model.ModelConfig); got != nil && *got == *want {
		return
	}
	if config.Capabilities.Reasoning != nil {
		diags.AddAttributeError(
			path.Root("model_config"),
			"capabilities.reasoning not supported by this Coder deployment",
			"The Coder server accepted the request but did not persist `capabilities.reasoning`, which means it predates the setting. On Coder "+agentsModelReasoningModelOnlyVersions+", set `openai_config.reasoning_model` instead.",
		)
		return
	}
	diags.AddAttributeError(
		path.Root("model_config"),
		"openai_config.reasoning_model not stored by this Coder deployment",
		"The Coder server accepted the request but did not persist `openai_config.reasoning_model`. Either the model does not take OpenAI's reasoning request shape (a Claude model, for example), where the setting has no effect, or the Coder deployment is older than v"+agentsModelReasoningModelMinVersion+". Remove `openai_config.reasoning_model`.",
	)
}

// Coder returns a list for every list it stores, so none in the response means
// the server predates the setting and dropped it.
func checkReasoningEffortsDropped(plan AgentsModelResourceModel, model codersdk.ChatModel, diags *diag.Diagnostics) {
	config := agentsModelDecodeConfig(plan.ModelConfig, diags)
	if config == nil || len(config.Capabilities.ReasoningEfforts) == 0 {
		return
	}
	if model.ModelConfig != nil && len(model.ModelConfig.Capabilities.ReasoningEfforts) > 0 {
		return
	}
	diags.AddAttributeError(
		path.Root("model_config"),
		"capabilities.reasoning_efforts not supported by this Coder deployment",
		"The Coder server accepted the request but did not persist `capabilities.reasoning_efforts`, which means it predates the setting. On Coder "+agentsModelReasoningEffortMaxOnlyVersions+", remove it and set `reasoning_effort.max` instead.",
	)
}

func (m AgentsModelResourceModel) createRequest(diags *diag.Diagnostics) codersdk.CreateChatModelRequest {
	aiProviderID := m.AIProviderID.ValueUUID()
	req := codersdk.CreateChatModelRequest{
		AIProviderID:         &aiProviderID,
		Model:                m.Model.ValueString(),
		DisplayName:          m.DisplayName.ValueString(),
		Enabled:              new(m.Enabled.ValueBool()),
		ContextLimit:         new(m.ContextLimit.ValueInt64()),
		CompressionThreshold: new(int32(m.CompressionThreshold.ValueInt64())),
		ModelConfig:          agentsModelDecodeConfig(m.ModelConfig, diags),
	}
	return req
}

func (m AgentsModelResourceModel) updateRequest(state AgentsModelResourceModel, diags *diag.Diagnostics) codersdk.UpdateChatModelRequest {
	var req codersdk.UpdateChatModelRequest
	if !m.AIProviderID.Equal(state.AIProviderID) {
		aiProviderID := m.AIProviderID.ValueUUID()
		req.AIProviderID = &aiProviderID
	}
	if !m.Model.Equal(state.Model) {
		req.Model = m.Model.ValueString()
	}
	if !m.DisplayName.Equal(state.DisplayName) {
		req.DisplayName = m.DisplayName.ValueString()
	}
	if !m.Enabled.Equal(state.Enabled) {
		req.Enabled = new(m.Enabled.ValueBool())
	}
	if !m.ContextLimit.Equal(state.ContextLimit) {
		req.ContextLimit = new(m.ContextLimit.ValueInt64())
	}
	if !m.CompressionThreshold.Equal(state.CompressionThreshold) {
		req.CompressionThreshold = new(int32(m.CompressionThreshold.ValueInt64()))
	}
	if !m.ModelConfig.Equal(state.ModelConfig) {
		if m.ModelConfig.IsNull() {
			// Send an empty object so Coder clears the stored tuning config.
			req.ModelConfig = &codersdk.ChatModelCallConfig{}
		} else {
			req.ModelConfig = agentsModelDecodeConfig(m.ModelConfig, diags)
		}
	}
	return req
}

func stateFromModelConfig(config codersdk.ChatModel, providerType string, acl types.Object, diags *diag.Diagnostics) AgentsModelResourceModel {
	return AgentsModelResourceModel{
		ID:                   UUIDValue(config.ID),
		OrganizationID:       UUIDValue(config.OrganizationID),
		AIProviderID:         UUIDValue(config.AIProviderID),
		ProviderType:         types.StringValue(providerType),
		Model:                types.StringValue(config.Model),
		DisplayName:          types.StringValue(config.DisplayName),
		Enabled:              types.BoolValue(config.Enabled),
		ContextLimit:         types.Int64Value(config.ContextLimit),
		CompressionThreshold: types.Int64Value(int64(config.CompressionThreshold)),
		ModelConfig:          agentsModelConfigToState(config.ModelConfig, diags),
		ACL:                  acl,
		CreatedAt:            types.Int64Value(config.CreatedAt.Unix()),
		UpdatedAt:            types.Int64Value(config.UpdatedAt.Unix()),
	}
}

// agentsModelDecodeConfig decodes the model_config JSON string into the SDK
// type. Null or unknown values become nil so the field is omitted from the
// request and Coder keeps its existing value.
func agentsModelDecodeConfig(v agentsModelConfigValue, diags *diag.Diagnostics) *codersdk.ChatModelCallConfig {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	var config codersdk.ChatModelCallConfig
	if err := json.Unmarshal([]byte(v.ValueString()), &config); err != nil {
		diags.AddAttributeError(path.Root("model_config"), "Invalid Model Config", fmt.Sprintf("Unable to decode `model_config`: %s", err))
		return nil
	}
	return &config
}

// agentsModelConfigToState serializes the model_config returned by Coder back
// into a normalized JSON string. Coder returns null when no tuning config is
// set, which maps to a null attribute.
func agentsModelConfigToState(remote *codersdk.ChatModelCallConfig, diags *diag.Diagnostics) agentsModelConfigValue {
	if remote == nil {
		return newAgentsModelConfigNull()
	}
	encoded, err := json.Marshal(remote)
	if err != nil {
		diags.AddError("Model Config Error", fmt.Sprintf("Unable to encode returned model_config: %s", err))
		return newAgentsModelConfigNull()
	}
	// Sort keys alphabetically so the stored value matches the user's jsonencode
	// config byte-for-byte; otherwise the first plan after import is a spurious
	// update (see agentsModelConfigSortedJSON).
	sorted, err := agentsModelConfigSortedJSON(encoded)
	if err != nil {
		diags.AddError("Model Config Error", fmt.Sprintf("Unable to normalize returned model_config: %s", err))
		return newAgentsModelConfigNull()
	}
	return newAgentsModelConfigValue(sorted)
}
