package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework-validators/int32validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/objectvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int32planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &AgentsSettingsResource{}
var _ resource.ResourceWithImportState = &AgentsSettingsResource{}
var _ resource.ResourceWithModifyPlan = &AgentsSettingsResource{}

const (
	agentsSettingsMinVersion        = "2.37.0"
	agentsSettingsAdvisorMinVersion = "2.40.0"

	agentsSettingsImportID = "agents_settings"
)

type AgentsSettingsResource struct {
	*CoderdProviderData
}

type AgentsSettingsResourceModel struct {
	AutoArchiveDays             types.Int32                 `tfsdk:"auto_archive_days"`
	RetentionDays               types.Int32                 `tfsdk:"retention_days"`
	DebugRetentionDays          types.Int32                 `tfsdk:"debug_retention_days"`
	WorkspaceTTLMillis          types.Int64                 `tfsdk:"workspace_ttl_ms"`
	AllowUserDebugLogging       types.Bool                  `tfsdk:"allow_user_debug_logging"`
	AllowPersonalModelOverrides types.Bool                  `tfsdk:"allow_personal_model_overrides"`
	PlanModeInstructions        agentsSystemPromptTextValue `tfsdk:"plan_mode_instructions"`
	Advisor                     types.Object                `tfsdk:"advisor"`
}

type agentsAdvisorModel struct {
	MaxUsesPerRun   types.Int64 `tfsdk:"max_uses_per_run"`
	MaxOutputTokens types.Int64 `tfsdk:"max_output_tokens"`
}

var agentsAdvisorAttrTypes = map[string]attr.Type{
	"max_uses_per_run":  types.Int64Type,
	"max_output_tokens": types.Int64Type,
}

// agentsSetting is one attribute, which Coder serves on an endpoint of its own.
type agentsSetting struct {
	name       string
	minVersion string
	value      func(m *AgentsSettingsResourceModel) attr.Value
	// read stores the live value in m.
	read func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error
	// write sends the value in m to Coder.
	write func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error
}

var agentsSettings = []agentsSetting{
	{
		name:       "auto_archive_days",
		minVersion: agentsSettingsMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.AutoArchiveDays },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatAutoArchiveDays(ctx)
			m.AutoArchiveDays = types.Int32Value(live.AutoArchiveDays)
			return err
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			return c.UpdateChatAutoArchiveDays(ctx, codersdk.UpdateChatAutoArchiveDaysRequest{AutoArchiveDays: m.AutoArchiveDays.ValueInt32()})
		},
	},
	{
		name:       "retention_days",
		minVersion: agentsSettingsMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.RetentionDays },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatRetentionDays(ctx)
			m.RetentionDays = types.Int32Value(live.RetentionDays)
			return err
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			return c.UpdateChatRetentionDays(ctx, codersdk.UpdateChatRetentionDaysRequest{RetentionDays: m.RetentionDays.ValueInt32()})
		},
	},
	{
		name:       "debug_retention_days",
		minVersion: agentsSettingsMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.DebugRetentionDays },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatDebugRetentionDays(ctx)
			m.DebugRetentionDays = types.Int32Value(live.DebugRetentionDays)
			return err
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			return c.UpdateChatDebugRetentionDays(ctx, codersdk.UpdateChatDebugRetentionDaysRequest{DebugRetentionDays: m.DebugRetentionDays.ValueInt32()})
		},
	},
	{
		name:       "workspace_ttl_ms",
		minVersion: agentsSettingsMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.WorkspaceTTLMillis },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatWorkspaceTTL(ctx)
			m.WorkspaceTTLMillis = types.Int64Value(live.WorkspaceTTLMillis)
			return err
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			return c.UpdateChatWorkspaceTTL(ctx, codersdk.UpdateChatWorkspaceTTLRequest{WorkspaceTTLMillis: m.WorkspaceTTLMillis.ValueInt64()})
		},
	},
	{
		name:       "allow_user_debug_logging",
		minVersion: agentsSettingsMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.AllowUserDebugLogging },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatDebugLogging(ctx)
			m.AllowUserDebugLogging = types.BoolValue(live.AllowUsers)
			return err
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			return c.UpdateChatDebugLogging(ctx, codersdk.UpdateChatDebugLoggingAllowUsersRequest{AllowUsers: m.AllowUserDebugLogging.ValueBool()})
		},
	},
	{
		name:       "allow_personal_model_overrides",
		minVersion: agentsSettingsMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.AllowPersonalModelOverrides },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatPersonalModelOverridesAdminSettings(ctx)
			m.AllowPersonalModelOverrides = types.BoolValue(live.AllowUsers)
			return err
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			return c.UpdateChatPersonalModelOverridesAdminSettings(ctx, codersdk.UpdateChatPersonalModelOverridesAdminSettingsRequest{AllowUsers: m.AllowPersonalModelOverrides.ValueBool()})
		},
	},
	{
		name:       "plan_mode_instructions",
		minVersion: agentsSettingsMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.PlanModeInstructions },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatPlanModeInstructions(ctx)
			m.PlanModeInstructions = newAgentsSystemPromptTextValue(live.PlanModeInstructions)
			return err
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			return c.UpdateChatPlanModeInstructions(ctx, codersdk.UpdateChatPlanModeInstructionsRequest{PlanModeInstructions: m.PlanModeInstructions.ValueString()})
		},
	},
	{
		name:       "advisor",
		minVersion: agentsSettingsAdvisorMinVersion,
		value:      func(m *AgentsSettingsResourceModel) attr.Value { return m.Advisor },
		read: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			live, err := c.GetChatAdvisorConfig(ctx)
			if err != nil {
				m.Advisor = types.ObjectNull(agentsAdvisorAttrTypes)
				return err
			}
			m.Advisor = types.ObjectValueMust(agentsAdvisorAttrTypes, map[string]attr.Value{
				"max_uses_per_run":  types.Int64Value(int64(live.MaxUsesPerRun)),
				"max_output_tokens": types.Int64Value(live.MaxOutputTokens),
			})
			return nil
		},
		write: func(ctx context.Context, c *codersdk.Client, m *AgentsSettingsResourceModel) error {
			var advisor agentsAdvisorModel
			if diags := m.Advisor.As(ctx, &advisor, basetypes.ObjectAsOptions{}); diags.HasError() {
				return fmt.Errorf("decode advisor: %v", diags)
			}
			return c.UpdateChatAdvisorConfig(ctx, codersdk.UpdateAdvisorConfigRequest{
				MaxUsesPerRun:   int(advisor.MaxUsesPerRun.ValueInt64()),
				MaxOutputTokens: advisor.MaxOutputTokens.ValueInt64(),
			})
		},
	},
}

func NewAgentsSettingsResource() resource.Resource {
	return &AgentsSettingsResource{}
}

func (r *AgentsSettingsResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_settings"
}

func (r *AgentsSettingsResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	days := func(description string) schema.Int32Attribute {
		return schema.Int32Attribute{
			MarkdownDescription: description,
			Optional:            true,
			Computed:            true,
			PlanModifiers:       []planmodifier.Int32{int32planmodifier.UseStateForUnknown()},
			Validators:          []validator.Int32{int32validator.Between(0, 3650)},
		}
	}
	allow := func(description string) schema.BoolAttribute {
		return schema.BoolAttribute{
			MarkdownDescription: description,
			Optional:            true,
			Computed:            true,
			PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
		}
	}
	advisorLimit := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{
			MarkdownDescription: description + " Required if `advisor` is set.",
			Optional:            true,
			Computed:            true,
			Validators:          []validator.Int64{int64validator.AtLeast(0)},
		}
	}

	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + agentsSettingsMinVersion + "](https://github.com/coder/coder/releases/tag/v" + agentsSettingsMinVersion + ") and later.\n\n" +
			"Manages the deployment-wide settings of [Coder Agents](https://coder.com/docs/coder-agents/platform-controls). Set only the settings that you want to manage. `coderd_agents_system_prompt` manages the system prompt.\n\n" +
			"Declare this resource once per deployment. The token must have permission to update the deployment configuration, such as an `Owner` token.\n\n" +
			"~> **Warning**\nRemoving a setting from the configuration, or destroying this resource, keeps its current value in Coder.",
		Attributes: map[string]schema.Attribute{
			"auto_archive_days": days("Days without activity after which Coder [archives a chat](https://coder.com/docs/coder-agents/platform-controls/chat-auto-archive), at most `3650`. " +
				"`0` (Coder's default) turns it off."),
			"retention_days": days("Days after which Coder [permanently deletes an archived chat](https://coder.com/docs/coder-agents/platform-controls/chat-retention), at most `3650`. " +
				"`0` keeps archived chats. Coder's default is `30`."),
			"debug_retention_days": days("Days that Coder keeps [chat debug data](https://coder.com/docs/coder-agents/platform-controls/chat-debug-retention), at most `3650`. " +
				"`0` keeps it forever. Coder's default is `30`."),
			"workspace_ttl_ms": schema.Int64Attribute{
				MarkdownDescription: "Autostop time in milliseconds for workspaces that Coder Agents creates. " +
					"With `0` (Coder's default), they use the autostop time of their template. Other values must be from `60000` (1 minute) to `2592000000` (30 days).",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
				Validators: []validator.Int64{int64validator.Any(
					int64validator.OneOf(0),
					int64validator.Between(time.Minute.Milliseconds(), (30*24*time.Hour).Milliseconds()),
				)},
			},
			"allow_user_debug_logging": allow("Whether users can turn on [debug logging](https://coder.com/docs/coder-agents/platform-controls/chat-debug-logging) for their own chats. " +
				"Coder's default is `false`."),
			"allow_personal_model_overrides": allow("Whether users can choose [their own models](https://coder.com/docs/coder-agents/models) for their chats. " +
				"Coder's default is `false`."),
			"plan_mode_instructions": schema.StringAttribute{
				MarkdownDescription: "Text that Coder adds to chats in plan mode, in addition to its built-in planning instructions. Empty by default. Coder trims the text, so the first plan after an import can show an update that changes nothing.",
				CustomType:          agentsSystemPromptTextType{},
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"advisor": schema.SingleNestedAttribute{
				MarkdownDescription: "Limits of the [advisor](https://coder.com/docs/coder-agents/platform-controls/advisor). Requires a Coder deployment running v" + agentsSettingsAdvisorMinVersion + " or later.",
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				// The children are Computed for the reason in agentsACLAttribute.
				// Two validators, because one stops at the first unknown child.
				Validators: []validator.Object{
					objectvalidator.AlsoRequires(path.MatchRelative().AtName("max_uses_per_run")),
					objectvalidator.AlsoRequires(path.MatchRelative().AtName("max_output_tokens")),
				},
				Attributes: map[string]schema.Attribute{
					"max_uses_per_run":  advisorLimit("Advisor calls per chat turn. `0` (Coder's default) sets no limit."),
					"max_output_tokens": advisorLimit("Tokens per advisor answer. `0` (Coder's default) uses the built-in limit of 16,384."),
				},
			},
		},
	}
}

func (r *AgentsSettingsResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *AgentsSettingsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data AgentsSettingsResourceModel
	resp.Diagnostics.Append(r.readAll(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsSettingsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data AgentsSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.apply(ctx, &data, &AgentsSettingsResourceModel{})...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsSettingsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data, state AgentsSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.apply(ctx, &data, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsSettingsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	// Resetting retention_days to its default of 30 would make Coder
	// permanently delete archived chats.
	resp.Diagnostics.AddWarning(
		"Coder Agents Settings Not Reset",
		"The resource is removed from the Terraform state, but the settings keep their current values in Coder.",
	)
}

func (r *AgentsSettingsResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_agents_settings is experimental. Changes are expected, and it is not recommended for production use.",
	)

	if req.Plan.Raw.IsNull() || r.CoderdProviderData == nil {
		return
	}

	var plan, state AgentsSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	var overwritten []string
	for _, setting := range agentsSettings {
		planned := setting.value(&plan)
		// IsUnknown is false for an object with an unknown child.
		raw, err := planned.ToTerraformValue(ctx)
		if err != nil || raw.IsNull() || !raw.IsFullyKnown() || !setting.value(&state).IsNull() {
			continue
		}

		var current AgentsSettingsResourceModel
		err = setting.read(ctx, r.Client, &current)
		if isHTTPNotFound(err) {
			resp.Diagnostics.Append(agentsSettingDiag("read", setting, err)...)
			continue
		}
		if err != nil {
			tflog.Debug(ctx, "skipping agents settings plan-time check", map[string]any{
				"setting": setting.name,
				"error":   err.Error(),
			})
			continue
		}

		live := setting.value(&current)
		same, change := planned.Equal(live), fmt.Sprintf("%s -> %s", live, planned)
		if text, ok := planned.(agentsSystemPromptTextValue); ok {
			same, _ = text.StringSemanticEquals(ctx, current.PlanModeInstructions)
			change = "the text will be replaced"
		}
		if !same {
			overwritten = append(overwritten, setting.name+": "+change)
		}
	}

	if len(overwritten) > 0 {
		resp.Diagnostics.AddWarning(
			"Overwriting existing settings",
			"Coder has other values for these settings, and applying will overwrite them:\n\n"+
				strings.Join(overwritten, "\n")+"\n\n"+
				"Terraform does not show these changes as a diff because the settings are not in the Terraform state. "+
				"To see them in the plan, first run `terraform import coderd_agents_settings.<name> "+agentsSettingsImportID+"`.",
		)
	}
}

func (r *AgentsSettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID != agentsSettingsImportID {
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected `%s`, got %q.", agentsSettingsImportID, req.ID))
		return
	}

	// The framework rejects an import that leaves every attribute null.
	var data AgentsSettingsResourceModel
	resp.Diagnostics.Append(r.readAll(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AgentsSettingsResource) readAll(ctx context.Context, data *AgentsSettingsResourceModel) diag.Diagnostics {
	for _, setting := range agentsSettings {
		if diags := r.read(ctx, setting, data); diags.HasError() {
			return diags
		}
	}
	return nil
}

func (r *AgentsSettingsResource) read(ctx context.Context, setting agentsSetting, data *AgentsSettingsResourceModel) diag.Diagnostics {
	err := setting.read(ctx, r.Client, data)
	if isHTTPNotFound(err) && setting.minVersion != agentsSettingsMinVersion {
		// Coder is older than this setting, and setting.read left it null.
		return nil
	}
	if err != nil {
		return agentsSettingDiag("read", setting, err)
	}
	return nil
}

// apply writes the settings whose planned value differs from state. It reads
// only the settings that the plan leaves unknown: a second read of the others
// could return a concurrent change, which Terraform reports as an inconsistent
// result.
func (r *AgentsSettingsResource) apply(ctx context.Context, plan, state *AgentsSettingsResourceModel) diag.Diagnostics {
	for _, setting := range agentsSettings {
		planned := setting.value(plan)
		if planned.IsUnknown() {
			if diags := r.read(ctx, setting, plan); diags.HasError() {
				return diags
			}
			continue
		}
		if planned.Equal(setting.value(state)) {
			continue
		}
		if err := setting.write(ctx, r.Client, plan); err != nil {
			return agentsSettingDiag("update", setting, err)
		}
	}
	return nil
}

func agentsSettingDiag(action string, setting agentsSetting, err error) diag.Diagnostics {
	var diags diag.Diagnostics
	attribute := path.Root(setting.name)

	if isHTTPNotFound(err) {
		diags.AddAttributeError(attribute, "Insufficient Permissions or Unsupported Coder Version", fmt.Sprintf(
			"Unable to %s `%s`: the deployment returned 404. "+
				"This setting requires Coder version %s or later, and a token with permission to update the deployment configuration. "+
				"Original error: %s",
			action, setting.name, setting.minVersion, err))
		return diags
	}

	diags.AddAttributeError(attribute, "Client Error", fmt.Sprintf("Unable to %s `%s`, got error: %s", action, setting.name, err))
	return diags
}
