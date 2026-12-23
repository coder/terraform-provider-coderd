package provider

import (
	"context"
	"fmt"
	"slices"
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

var _ resource.Resource = &NotificationTemplateMethodResource{}
var _ resource.ResourceWithImportState = &NotificationTemplateMethodResource{}
var _ resource.ResourceWithModifyPlan = &NotificationTemplateMethodResource{}

type NotificationTemplateMethodResource struct {
	*CoderdProviderData
}

type NotificationTemplateMethodResourceModel struct {
	ID           UUID         `tfsdk:"id"`
	TemplateName types.String `tfsdk:"template_name"`
	Method       types.String `tfsdk:"method"`
}

func NewNotificationTemplateMethodResource() resource.Resource {
	return &NotificationTemplateMethodResource{}
}

func (r *NotificationTemplateMethodResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_notification_template_method"
}

func (r *NotificationTemplateMethodResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Sets how Coder delivers one of its [notifications](https://coder.com/docs/admin/monitoring/notifications): by email (`smtp`) or by webhook (`webhook`). This is the delivery method on the **Notifications** page of the deployment settings. [Delivery preferences](https://coder.com/docs/admin/monitoring/notifications#delivery-preferences) are a Premium feature.\n\n" +
			"Use one resource per notification. The token must have permission to update notification templates, such as an `Owner` token.\n\n" +
			"~> **Warning**\nDestroying this resource sets the method to the deployment's current default, because Coder cannot clear it. A later change of the default then does not apply to this notification. Renaming the resource without a `moved` block can also leave the notification on the default.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "ID of the notification template.",
				CustomType:          UUIDType,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"template_name": schema.StringAttribute{
				MarkdownDescription: "Name of the notification as shown in the dashboard, such as `Workspace Created`. If the name does not exist, the plan fails and lists the available names.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"method": schema.StringAttribute{
				MarkdownDescription: "Delivery method: `smtp` or `webhook`. The deployment must have that method [configured](https://coder.com/docs/admin/monitoring/notifications#delivery-methods).",
				Required:            true,
				Validators: []validator.String{
					// Coder also accepts inbox, but its dashboard cannot show a template that has it.
					stringvalidator.OneOf("smtp", "webhook"),
				},
			},
		},
	}
}

func (r *NotificationTemplateMethodResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *NotificationTemplateMethodResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data NotificationTemplateMethodResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	templates, err := r.Client.GetSystemNotificationTemplates(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to list notification templates, got error: %s", err))
		return
	}

	i := slices.IndexFunc(templates, func(template codersdk.NotificationTemplate) bool {
		return template.ID == data.ID.ValueUUID()
	})
	if i < 0 {
		resp.Diagnostics.AddWarning("Client Warning", fmt.Sprintf("Notification template %s with ID %s not found. Marking as deleted.", data.TemplateName, data.ID.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	}

	data.TemplateName = types.StringValue(templates[i].Name)
	data.Method = stringValueOrNull(templates[i].Method)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *NotificationTemplateMethodResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data NotificationTemplateMethodResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	template, diags := r.lookup(ctx, data.TemplateName.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	data.ID = UUIDValue(template.ID)

	resp.Diagnostics.Append(r.put(ctx, data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *NotificationTemplateMethodResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data NotificationTemplateMethodResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(r.put(ctx, data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *NotificationTemplateMethodResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data NotificationTemplateMethodResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Coder refuses an empty method, so the template cannot follow the default again.
	methods, err := r.Client.GetNotificationDispatchMethods(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to get the default notification method, got error: %s", err))
		return
	}
	data.Method = types.StringValue(methods.DefaultNotificationMethod)
	resp.Diagnostics.Append(r.put(ctx, data)...)
}

func (r *NotificationTemplateMethodResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.CoderdProviderData == nil {
		return
	}

	var plan NotificationTemplateMethodResourceModel
	var managedName types.String
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("template_name"), &managedName)...)
	if resp.Diagnostics.HasError() || plan.TemplateName.IsUnknown() || plan.TemplateName.Equal(managedName) {
		return
	}

	templates, err := r.Client.GetSystemNotificationTemplates(ctx)
	if err != nil {
		// Create repeats the lookup and reports the error.
		tflog.Debug(ctx, "skipping notification template plan-time check", map[string]any{
			"error": err.Error(),
		})
		return
	}
	template, diags := findNotificationTemplate(templates, plan.TemplateName.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() || plan.Method.IsUnknown() {
		return
	}

	if template.Method != "" && template.Method != plan.Method.ValueString() {
		detail := fmt.Sprintf("The method of notification template %q is %q now, and applying will change it to %q. "+
			"The plan does not show this change because the method is not in the Terraform state.",
			template.Name, template.Method, plan.Method.ValueString())
		// Terraform refuses to import to an address that is already in state.
		if req.State.Raw.IsNull() {
			detail += fmt.Sprintf("\n\nTo see the change in the plan, first run `terraform import coderd_notification_template_method.<name> %q`.", template.Name)
		}
		resp.Diagnostics.AddAttributeWarning(path.Root("method"), "Overwriting an out-of-band value", detail)
	}
}

func (r *NotificationTemplateMethodResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	template, diags := r.lookup(ctx, req.ID)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), UUIDValue(template.ID))...)
}

func (r *NotificationTemplateMethodResource) lookup(ctx context.Context, name string) (codersdk.NotificationTemplate, diag.Diagnostics) {
	templates, err := r.Client.GetSystemNotificationTemplates(ctx)
	if err != nil {
		return codersdk.NotificationTemplate{}, diag.Diagnostics{
			diag.NewErrorDiagnostic("Client Error", fmt.Sprintf("Unable to list notification templates, got error: %s", err)),
		}
	}
	return findNotificationTemplate(templates, name)
}

func findNotificationTemplate(templates []codersdk.NotificationTemplate, name string) (codersdk.NotificationTemplate, diag.Diagnostics) {
	names := make([]string, 0, len(templates))
	for _, template := range templates {
		if template.Name == name {
			return template, nil
		}
		names = append(names, fmt.Sprintf("%q", template.Name))
	}
	slices.Sort(names)
	return codersdk.NotificationTemplate{}, diag.Diagnostics{
		diag.NewAttributeErrorDiagnostic(path.Root("template_name"), "Notification Template Not Found", fmt.Sprintf(
			"Coder has no notification template named %q. The available names are: %s.", name, strings.Join(names, ", "))),
	}
}

func (r *NotificationTemplateMethodResource) put(ctx context.Context, data NotificationTemplateMethodResourceModel) diag.Diagnostics {
	var diags diag.Diagnostics
	err := r.Client.UpdateNotificationTemplateMethod(ctx, data.ID.ValueUUID(), data.Method.ValueString())
	switch {
	case isHTTPNotFound(err):
		diags.AddError("Notification Template Not Found, Insufficient Permissions, or Unsupported Coder Build", fmt.Sprintf(
			"Unable to set the method of notification template %s to %s: Coder returned 404. "+
				"This requires a token that can update notification templates, such as an Owner token, "+
				"and an official Coder build, because a build without the enterprise code does not have this API. Original error: %s",
			data.TemplateName, data.Method, err))
	case err != nil:
		diags.AddError("Client Error", fmt.Sprintf("Unable to set the method of notification template %s to %s, got error: %s", data.TemplateName, data.Method, err))
	}
	return diags
}
