package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const notificationTemplateMethodResourceAddr = "coderd_notification_template_method.test"

func testNotificationTemplateMethodConfig(url, token, templateName, method string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_notification_template_method" "test" {
  template_name = %q
  method        = %q
}
`, url, token, templateName, method)
}

func TestAccNotificationTemplateMethodResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	const created, deleted = "Workspace Created", "Workspace Deleted"
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "notification_template_method_acc")

	template := func(name string) (codersdk.NotificationTemplate, error) {
		templates, err := client.GetSystemNotificationTemplates(ctx)
		if err != nil {
			return codersdk.NotificationTemplate{}, err
		}
		i := slices.IndexFunc(templates, func(tmpl codersdk.NotificationTemplate) bool { return tmpl.Name == name })
		if i < 0 {
			return codersdk.NotificationTemplate{}, fmt.Errorf("Coder has no notification template %q", name)
		}
		return templates[i], nil
	}
	checkLive := func(name, want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			tmpl, err := template(name)
			if err != nil {
				return err
			}
			if tmpl.Method != want {
				return fmt.Errorf("method of %q in Coder is %q, want %q", name, tmpl.Method, want)
			}
			return nil
		}
	}
	config := func(name, method string) string {
		return testNotificationTemplateMethodConfig(client.URL.String(), client.SessionToken(), name, method)
	}
	expectAction := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{
			PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(notificationTemplateMethodResourceAddr, action)},
		}
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkLive(deleted, "smtp"),
		Steps: []resource.TestStep{
			{
				Config:      config("No Such Notification", "webhook"),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`"Workspace\s+Created"`),
			},
			{
				Config:      config(created, "inbox"),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("Invalid Attribute Value Match"),
			},
			{
				Config: config(created, "webhook"),
				Check:  checkLive(created, "webhook"),
			},
			{
				ResourceName:      notificationTemplateMethodResourceAddr,
				ImportState:       true,
				ImportStateId:     created,
				ImportStateVerify: true,
			},
			{
				PreConfig: func() {
					tmpl, err := template(created)
					require.NoError(t, err)
					require.NoError(t, client.UpdateNotificationTemplateMethod(ctx, tmpl.ID, "smtp"), "change the method outside Terraform")
				},
				Config:           config(created, "webhook"),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            checkLive(created, "webhook"),
			},
			{
				Config:           config(deleted, "webhook"),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionReplace),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkLive(created, "smtp"),
					checkLive(deleted, "webhook"),
				),
			},
			{
				Config:           config(deleted, "smtp"),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            checkLive(deleted, "smtp"),
			},
			{
				// Destroy must have a webhook to reset.
				Config: config(deleted, "webhook"),
				Check:  checkLive(deleted, "webhook"),
			},
		},
	})
}

func TestAccNotificationTemplateMethodResourceRead(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	const oldName, newName = "Old Name", "New Name"
	template := codersdk.NotificationTemplate{ID: uuid.New(), Name: oldName}
	listStatus := http.StatusOK

	mock := newMockServer(nil)
	defer mock.Close()
	// Terraform sends no request while PreConfig changes these variables.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/templates/system") && listStatus != http.StatusOK:
			writeJSON(w, listStatus, codersdk.Response{Message: "Not Found."})
		case strings.HasSuffix(r.URL.Path, "/templates/system"):
			writeJSON(w, http.StatusOK, []codersdk.NotificationTemplate{template})
		case strings.HasSuffix(r.URL.Path, "/dispatch-methods"):
			writeJSON(w, http.StatusOK, codersdk.NotificationMethodsResponse{DefaultNotificationMethod: "smtp"})
		case strings.HasSuffix(r.URL.Path, "/"+template.ID.String()+"/method"):
			var req codersdk.UpdateNotificationTemplateMethod
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			template.Method = req.Method
			writeJSON(w, http.StatusOK, codersdk.Response{})
		default:
			mock.Config.Handler.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()

	config := func(name string) string {
		return testNotificationTemplateMethodConfig(srv.URL, "test-token", name, "webhook")
	}
	expectEmptyPlan := resource.ConfigPlanChecks{
		PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
	}
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config(oldName),
			},
			{
				PreConfig:   func() { listStatus = http.StatusNotFound },
				Config:      config(oldName),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("Unable to list notification templates"),
			},
			{
				PreConfig:        func() { listStatus = http.StatusOK },
				Config:           config(oldName),
				ConfigPlanChecks: expectEmptyPlan,
			},
			{
				PreConfig:   func() { template.Name = newName },
				Config:      config(oldName),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`"New Name"`),
			},
			{
				Config:           config(newName),
				ConfigPlanChecks: expectEmptyPlan,
			},
			{
				// A Coder version that no longer has the ID.
				PreConfig: func() { template.ID = uuid.New() },
				Config:    config(newName),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(notificationTemplateMethodResourceAddr, plancheck.ResourceActionCreate),
					},
				},
			},
		},
	})
}

func TestNotificationTemplateMethodModifyPlan(t *testing.T) {
	t.Parallel()

	objType := tftypes.Object{
		AttributeTypes: map[string]tftypes.Type{
			"id":            tftypes.String,
			"template_name": tftypes.String,
			"method":        tftypes.String,
		},
	}
	values := func(templateName, method any) tftypes.Value {
		return tftypes.NewValue(objType, map[string]tftypes.Value{
			"id":            tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			"template_name": tftypes.NewValue(tftypes.String, templateName),
			"method":        tftypes.NewValue(tftypes.String, method),
		})
	}
	null := tftypes.NewValue(objType, nil)
	unknown := tftypes.UnknownValue
	const name, otherName = "Workspace Created", "Workspace Deleted"

	for testName, tc := range map[string]struct {
		live         string
		listFails    bool
		state        tftypes.Value
		plan         tftypes.Value
		wantWarnings int
		wantError    bool
	}{
		"create replaces a live method":      {live: "webhook", state: null, plan: values(name, "smtp"), wantWarnings: 1},
		"name change replaces a live method": {live: "webhook", state: values(otherName, "smtp"), plan: values(name, "smtp"), wantWarnings: 1},
		"live method matches":                {live: "smtp", state: null, plan: values(name, "smtp")},
		// The other template has a different method in every case.
		"no live method":                    {live: "", state: null, plan: values(name, "smtp")},
		"update of the method":              {live: "webhook", state: values(name, "webhook"), plan: values(name, "smtp")},
		"destroy":                           {live: "webhook", state: values(name, "smtp"), plan: null},
		"list fails":                        {listFails: true, state: null, plan: values(name, "smtp")},
		"name does not exist":               {state: null, plan: values("Nope", "smtp"), wantError: true},
		"unknown name":                      {live: "webhook", state: null, plan: values(unknown, "smtp")},
		"unknown method":                    {live: "webhook", state: null, plan: values(name, unknown)},
		"unknown method for a missing name": {state: null, plan: values("Nope", unknown), wantError: true},
	} {
		t.Run(testName, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.listFails {
					writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
					return
				}
				writeJSON(w, http.StatusOK, []codersdk.NotificationTemplate{
					{ID: uuid.New(), Name: otherName, Method: "webhook"},
					{ID: uuid.New(), Name: name, Method: tc.live},
				})
			}))
			defer srv.Close()
			serverURL, err := url.Parse(srv.URL)
			require.NoError(t, err)

			ctx := t.Context()
			r := &NotificationTemplateMethodResource{CoderdProviderData: &CoderdProviderData{Client: codersdk.New(serverURL)}}
			schemaResp := &fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)

			resp := &fwresource.ModifyPlanResponse{}
			r.ModifyPlan(ctx, fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: schemaResp.Schema, Raw: tc.plan},
				State: tfsdk.State{Schema: schemaResp.Schema, Raw: tc.state},
			}, resp)

			if assert.Len(t, resp.Diagnostics.Warnings(), tc.wantWarnings) && tc.wantWarnings > 0 {
				hasImportHint := strings.Contains(resp.Diagnostics.Warnings()[0].Detail(), "terraform import")
				assert.Equal(t, tc.state.IsNull(), hasImportHint, "import only works for an address that is not in state")
			}
			if tc.wantError {
				require.Len(t, resp.Diagnostics.Errors(), 1)
				assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), `"Workspace Created", "Workspace Deleted"`)
				return
			}
			assert.Empty(t, resp.Diagnostics.Errors())
		})
	}
}
