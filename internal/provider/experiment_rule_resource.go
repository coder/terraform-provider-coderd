package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/coder/coder/v2/codersdk"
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

var _ resource.Resource = &ExperimentRuleResource{}
var _ resource.ResourceWithImportState = &ExperimentRuleResource{}
var _ resource.ResourceWithModifyPlan = &ExperimentRuleResource{}
var _ resource.ResourceWithValidateConfig = &ExperimentRuleResource{}

const experimentRuleMinVersion = "2.38.0"

type ExperimentRuleResource struct {
	*CoderdProviderData
}

type ExperimentRuleResourceModel struct {
	Experiment types.String `tfsdk:"experiment"`
	Mode       types.String `tfsdk:"mode"`
	Condition  types.String `tfsdk:"condition"`
}

func NewExperimentRuleResource() resource.Resource {
	return &ExperimentRuleResource{}
}

func (r *ExperimentRuleResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_experiment_rule"
}

func (r *ExperimentRuleResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> This resource is experimental. Changes are expected, and it is not recommended for production use.\n\n" +
			"~> **Warning**\nThis resource is only compatible with Coder version [" + experimentRuleMinVersion + "](https://github.com/coder/coder/releases/tag/v" + experimentRuleMinVersion + ") and later.\n\n" +
			"Manages the [runtime rule](https://coder.com/docs/reference/feature-stages#target-experiments-at-runtime) of a Coder experiment, which turns the experiment on or off without a restart, for every user or for some. Requires the Owner role.\n\n" +
			"If Coder already has a different rule for the experiment, the plan fails. Import that rule to manage it with Terraform.\n\n" +
			"~> **Warning**\nDestroying this resource restores the startup default of the experiment, which can turn it on for every user. To keep it off, set `mode` to `off` instead. Renaming this resource without a `moved` block can also restore the default.",
		Attributes: map[string]schema.Attribute{
			"experiment": schema.StringAttribute{
				MarkdownDescription: "Name of the experiment, for example `chat-automations`. Only some experiments accept rules, and which ones depends on the Coder version.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"mode": schema.StringAttribute{
				MarkdownDescription: "`on` or `off` for every user, or `condition` to turn the experiment on only for users that match `condition`.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.OneOf(
						string(codersdk.ExperimentRuleModeOn),
						string(codersdk.ExperimentRuleModeOff),
						string(codersdk.ExperimentRuleModeCondition),
					),
				},
			},
			"condition": schema.StringAttribute{
				MarkdownDescription: "[CEL](https://cel.dev) expression that decides whether the experiment is on for a user, for example `\"coder/beta-testers\" in user.groups`. Required when `mode` is `condition`, and not allowed otherwise.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
		},
	}
}

func (r *ExperimentRuleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data ExperimentRuleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	// Both rules read both values.
	if resp.Diagnostics.HasError() || data.Mode.IsUnknown() || data.Condition.IsUnknown() {
		return
	}

	isCondition := data.Mode.ValueString() == string(codersdk.ExperimentRuleModeCondition)
	if isCondition && data.Condition.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("condition"),
			"Missing Required Attribute",
			"`condition` is required when `mode` is `condition`.")
	}
	if !isCondition && !data.Condition.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("condition"),
			"Invalid Attribute Combination",
			"`condition` must not be set unless `mode` is `condition`.")
	}
}

func (r *ExperimentRuleResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *ExperimentRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data ExperimentRuleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	experiment := data.Experiment.ValueString()
	entries, err := codersdk.NewExperimentalClient(r.Client).ExperimentRules(ctx)
	if err != nil {
		resp.Diagnostics.Append(experimentRuleDiag("read", experiment, err)...)
		return
	}

	rule, accepted := findExperimentRule(entries, experiment)
	if rule.Mode == string(codersdk.ExperimentRuleModeInherit) {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Rule of experiment %q not found. Marking as deleted.", experiment))
		resp.State.RemoveResource(ctx)
		return
	}
	if !accepted {
		resp.Diagnostics.AddWarning("Experiment Rule Has No Effect", fmt.Sprintf(
			"The running Coder version does not accept rules for experiment %q, so the rule has no effect.", experiment))
	}

	data.setRule(rule)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *ExperimentRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data ExperimentRuleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	entries, err := codersdk.NewExperimentalClient(r.Client).ExperimentRules(ctx)
	if err != nil {
		resp.Diagnostics.Append(experimentRuleDiag("read", data.Experiment.ValueString(), err)...)
		return
	}
	resp.Diagnostics.Append(checkNewExperimentRule(data, entries)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.put(ctx, "create", &data, entries)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *ExperimentRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data ExperimentRuleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	entries, err := codersdk.NewExperimentalClient(r.Client).ExperimentRules(ctx)
	if err != nil {
		resp.Diagnostics.Append(experimentRuleDiag("read", data.Experiment.ValueString(), err)...)
		return
	}

	resp.Diagnostics.Append(r.put(ctx, "update", &data, entries)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *ExperimentRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data ExperimentRuleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	experiment := data.Experiment.ValueString()
	entries, err := codersdk.NewExperimentalClient(r.Client).ExperimentRules(ctx)
	if err != nil {
		resp.Diagnostics.Append(experimentRuleDiag("read", experiment, err)...)
		return
	}
	rule, accepted := findExperimentRule(entries, experiment)
	if rule.Mode == string(codersdk.ExperimentRuleModeInherit) || !accepted {
		return
	}

	// The API has no DELETE.
	data.Mode = types.StringValue(string(codersdk.ExperimentRuleModeInherit))
	data.Condition = types.StringNull()
	resp.Diagnostics.Append(r.put(ctx, "reset", &data, entries)...)
}

// put replaces the rule listed in entries with data and updates data from the
// response.
func (r *ExperimentRuleResource) put(ctx context.Context, action string, data *ExperimentRuleResourceModel, entries []codersdk.ExperimentRuleEntry) diag.Diagnostics {
	experiment := data.Experiment.ValueString()
	current, _ := findExperimentRule(entries, experiment)
	rule, err := codersdk.NewExperimentalClient(r.Client).PutExperimentRule(ctx, codersdk.Experiment(experiment), codersdk.PutExperimentRuleRequest{
		Mode:             codersdk.ExperimentRuleMode(data.Mode.ValueString()),
		Condition:        data.Condition.ValueString(),
		ExpectedRevision: current.Revision,
	})
	if err != nil {
		return experimentRuleDiag(action, experiment, err)
	}

	data.setRule(rule)
	return nil
}

func (r *ExperimentRuleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	resp.Diagnostics.AddWarning(
		"Experimental Resource",
		"coderd_experiment_rule is experimental. Changes are expected, and it is not recommended for production use.",
	)

	if req.Plan.Raw.IsNull() {
		return
	}

	var plan ExperimentRuleResourceModel
	var managedExperiment types.String
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("experiment"), &managedExperiment)...)
	if resp.Diagnostics.HasError() || plan.Experiment.IsUnknown() || plan.Experiment.Equal(managedExperiment) {
		return
	}

	entries, err := codersdk.NewExperimentalClient(r.Client).ExperimentRules(ctx)
	if isHTTPNotFound(err) {
		resp.Diagnostics.Append(experimentRuleDiag("read", plan.Experiment.ValueString(), err)...)
		return
	}
	if err != nil {
		// Create repeats the check and reports the error.
		tflog.Debug(ctx, "skipping experiment rule plan-time check", map[string]any{
			"error": err.Error(),
		})
		return
	}
	resp.Diagnostics.Append(checkNewExperimentRule(plan, entries)...)
}

func (r *ExperimentRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("experiment"), req, resp)
}

func (m *ExperimentRuleResourceModel) setRule(rule codersdk.ExperimentRule) {
	m.Mode = types.StringValue(rule.Mode)
	m.Condition = stringValueOrNull(rule.Condition)
}

// findExperimentRule returns the rule of an experiment, and whether the
// deployment accepts rules for it. Without a stored rule it returns mode
// inherit, which Coder treats the same, and revision 0, which Coder expects in
// the first PUT.
func findExperimentRule(entries []codersdk.ExperimentRuleEntry, experiment string) (codersdk.ExperimentRule, bool) {
	accepted := false
	for _, entry := range entries {
		if entry.Experiment != experiment {
			continue
		}
		accepted = !entry.Ignored
		if entry.Rule != nil {
			return *entry.Rule, accepted
		}
	}
	return codersdk.ExperimentRule{Mode: string(codersdk.ExperimentRuleModeInherit)}, accepted
}

// checkNewExperimentRule returns an error when Terraform must not create the
// planned rule. An equal rule is adopted.
func checkNewExperimentRule(plan ExperimentRuleResourceModel, entries []codersdk.ExperimentRuleEntry) diag.Diagnostics {
	var diags diag.Diagnostics
	experiment := plan.Experiment.ValueString()

	rule, accepted := findExperimentRule(entries, experiment)
	if !accepted {
		var names []string
		for _, entry := range entries {
			if !entry.Ignored {
				names = append(names, "`"+entry.Experiment+"`")
			}
		}
		diags.AddAttributeError(path.Root("experiment"), "Experiment Does Not Accept Rules", fmt.Sprintf(
			"This Coder deployment does not accept rules for experiment %q. It accepts rules for: %s.",
			experiment, strings.Join(names, ", ")))
		return diags
	}

	if rule.Mode == string(codersdk.ExperimentRuleModeInherit) || plan.Mode.IsUnknown() || plan.Condition.IsUnknown() {
		return diags
	}
	live := plan
	live.setRule(rule)
	if !plan.Mode.Equal(live.Mode) || !plan.Condition.Equal(live.Condition) {
		diags.AddAttributeError(path.Root("experiment"), "Experiment Rule Already Exists", fmt.Sprintf(
			"Coder already has a different rule for experiment %q. Terraform does not overwrite a rule that it does not manage. "+
				"To manage the existing rule, import it with the ID `%s`, then set the values that you want.",
			experiment, experiment))
	}
	return diags
}

// experimentRuleDiag converts an error from the experiment rules API into a
// diagnostic. Coder answers 403 when the token lacks access, so a 404 means
// that the deployment has no experiment rules API.
func experimentRuleDiag(action, experiment string, err error) diag.Diagnostics {
	var diags diag.Diagnostics
	if isHTTPNotFound(err) {
		diags.AddError("Unsupported Coder Version", fmt.Sprintf(
			"Unable to %s the rule of experiment %q: the deployment returned 404 for /api/experimental/experiments/rules. "+
				"This resource requires Coder version %s or later. Original error: %s",
			action, experiment, experimentRuleMinVersion, err))
		return diags
	}
	diags.AddError("Client Error", fmt.Sprintf("Unable to %s the rule of experiment %q, got error: %s", action, experiment, err))
	return diags
}
