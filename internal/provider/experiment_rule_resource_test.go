package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

func TestAccExperimentRuleResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "experiment_rule_acc")
	exp := codersdk.NewExperimentalClient(client)
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+experimentRuleMinVersion) < 0 {
		t.Skipf("experiment rules require Coder %s or later", experimentRuleMinVersion)
	}

	// Every Coder version with the rules API accepts rules for this experiment.
	const experiment = "example"
	const addr = "coderd_experiment_rule.test"
	const condition = "'coder/beta-testers' in user.groups"
	config := func(experiment, attributes string) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_experiment_rule" "test" {
  experiment = %q
  %s
}
`, client.URL.String(), client.SessionToken(), experiment, attributes)
	}
	putLive := func(mode codersdk.ExperimentRuleMode, condition string) error {
		entries, err := exp.ExperimentRules(ctx)
		if err != nil {
			return err
		}
		current, _ := findExperimentRule(entries, experiment)
		_, err = exp.PutExperimentRule(ctx, experiment, codersdk.PutExperimentRuleRequest{
			Mode:             mode,
			Condition:        condition,
			ExpectedRevision: current.Revision,
		})
		return err
	}
	checkLive := func(mode codersdk.ExperimentRuleMode, condition string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			entries, err := exp.ExperimentRules(ctx)
			if err != nil {
				return err
			}
			live, _ := findExperimentRule(entries, experiment)
			if live.Mode != string(mode) || live.Condition != condition {
				return fmt.Errorf("the rule in Coder is mode %q, condition %q, want mode %q, condition %q", live.Mode, live.Condition, mode, condition)
			}
			return nil
		}
	}
	expectAction := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{
			PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, action)},
		}
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkLive(codersdk.ExperimentRuleModeInherit, ""),
		Steps: []resource.TestStep{
			{
				Config: config(experiment, fmt.Sprintf("mode = \"condition\"\n  condition = %q", condition)),
				Check:  checkLive(codersdk.ExperimentRuleModeCondition, condition),
			},
			{
				ResourceName:                         addr,
				ImportState:                          true,
				ImportStateId:                        experiment,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "experiment",
			},
			{
				Config:           config(experiment, `mode = "off"`),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            checkLive(codersdk.ExperimentRuleModeOff, ""),
			},
			{
				PreConfig: func() {
					require.NoError(t, putLive(codersdk.ExperimentRuleModeOn, ""), "change the rule outside Terraform")
				},
				Config:           config(experiment, `mode = "off"`),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            checkLive(codersdk.ExperimentRuleModeOff, ""),
			},
			{
				PreConfig: func() {
					require.NoError(t, putLive(codersdk.ExperimentRuleModeInherit, ""), "reset the rule outside Terraform")
				},
				Config:           config(experiment, `mode = "off"`),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionCreate),
				Check:            checkLive(codersdk.ExperimentRuleModeOff, ""),
			},
		},
	})

	// Terraform must not overwrite this rule.
	require.NoError(t, putLive(codersdk.ExperimentRuleModeOn, ""))
	// Terraform plans again right before Create, so only a failed lookup, which
	// the plan skips, leaves the check to Create.
	r, sch := newTestExperimentRuleResource(t, client)
	createResp := &fwresource.CreateResponse{State: tfsdk.State{Schema: sch}}
	r.Create(ctx, fwresource.CreateRequest{
		Plan: tfsdk.Plan{Schema: sch, Raw: experimentRuleValue(experiment, "off", nil)},
	}, createResp)
	require.Len(t, createResp.Diagnostics.Errors(), 1)
	require.Equal(t, "Experiment Rule Already Exists", createResp.Diagnostics.Errors()[0].Summary())
	require.NoError(t, checkLive(codersdk.ExperimentRuleModeOn, "")(nil))
	for name, step := range map[string]resource.TestStep{
		"different rule": {
			Config:      config(experiment, `mode = "off"`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile("Experiment Rule Already Exists"),
		},
		"different rule and mode is unknown until apply": {
			Config: config(experiment, "mode = terraform_data.mode.output\n  condition = \"true\"") + `
resource "terraform_data" "mode" {
  input = "condition"
}
`,
			ExpectError: regexp.MustCompile("Experiment Rule Already Exists"),
		},
		"different rule and condition is unknown until apply": {
			Config: config(experiment, "mode = \"off\"\n  condition = terraform_data.test.id == \"\" ? \"true\" : null") + `
resource "terraform_data" "test" {}
`,
			ExpectError: regexp.MustCompile("Experiment Rule Already Exists"),
		},
		"experiment does not accept rules": {
			Config:      config("oauth2", `mode = "on"`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile("(?s)Experiment Does Not Accept Rules.*`example`"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				CheckDestroy:             checkLive(codersdk.ExperimentRuleModeOn, ""),
				Steps:                    []resource.TestStep{step},
			})
		})
	}

	// The plan must fail exactly when Coder refuses the rule.
	for _, tc := range []struct {
		mode      codersdk.ExperimentRuleMode
		condition string
	}{
		{"on", ""},
		{"off", ""},
		{"condition", "true"},
		{"condition", ""},
		{"on", "true"},
		{"off", "true"},
		{"sometimes", ""},
	} {
		t.Run(fmt.Sprintf("mode %s with condition %q", tc.mode, tc.condition), func(t *testing.T) {
			attributes := fmt.Sprintf("mode = %q", tc.mode)
			if tc.condition != "" {
				attributes += fmt.Sprintf("\n  condition = %q", tc.condition)
			}
			step := resource.TestStep{
				Config:   config(experiment, attributes),
				PlanOnly: true,
			}
			if err := putLive(tc.mode, tc.condition); err == nil {
				step.ExpectNonEmptyPlan = true
			} else {
				var apiErr *codersdk.Error
				require.ErrorAs(t, err, &apiErr)
				require.Equal(t, "Invalid experiment rule.", apiErr.Message)
				step.ExpectError = regexp.MustCompile("Missing Required Attribute|Invalid Attribute Combination|Invalid Attribute Value")
			}
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

func TestExperimentRuleModifyPlan(t *testing.T) {
	t.Parallel()

	null := tftypes.NewValue(experimentRuleObjectType, nil)
	unknown := tftypes.UnknownValue
	for name, tc := range map[string]struct {
		lookupStatus int
		state        tftypes.Value
		plan         tftypes.Value
		wantError    string
	}{
		"destroy":                           {state: experimentRuleValue("example", "on", nil), plan: null},
		"unknown experiment":                {state: null, plan: experimentRuleValue(unknown, "off", nil)},
		"unknown mode":                      {state: null, plan: experimentRuleValue("example", unknown, nil)},
		"unknown condition":                 {state: null, plan: experimentRuleValue("example", "condition", unknown)},
		"lookup fails":                      {lookupStatus: http.StatusForbidden, state: null, plan: experimentRuleValue("example", "off", nil)},
		"no rules API":                      {lookupStatus: http.StatusNotFound, state: null, plan: experimentRuleValue("example", "off", nil), wantError: "Unsupported Coder Version"},
		"move to one with a different rule": {state: experimentRuleValue("other", "off", nil), plan: experimentRuleValue("example", "off", nil), wantError: "Experiment Rule Already Exists"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, sch := newTestExperimentRuleResource(t, newFakeExperimentRuleClient(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.lookupStatus != 0 {
					writeJSON(w, tc.lookupStatus, codersdk.Response{Message: "Refused."})
					return
				}
				writeJSON(w, http.StatusOK, []codersdk.ExperimentRuleEntry{
					{Experiment: "example", Rule: &codersdk.ExperimentRule{Mode: "on", Revision: 1}},
				})
			}))

			resp := &fwresource.ModifyPlanResponse{}
			r.ModifyPlan(t.Context(), fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: sch, Raw: tc.plan},
				State: tfsdk.State{Schema: sch, Raw: tc.state},
			}, resp)

			if tc.wantError == "" {
				assert.Empty(t, resp.Diagnostics.Errors())
				return
			}
			require.Len(t, resp.Diagnostics.Errors(), 1)
			assert.Equal(t, tc.wantError, resp.Diagnostics.Errors()[0].Summary())
		})
	}
}

// Coder lists a rule as ignored after an upgrade to a version that does not
// accept rules for the experiment, and refuses to change it.
func TestExperimentRuleIgnored(t *testing.T) {
	t.Parallel()

	r, sch := newTestExperimentRuleResource(t, newFakeExperimentRuleClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusBadRequest, codersdk.Response{Message: `Experiment "retired" does not accept runtime rules.`})
			return
		}
		writeJSON(w, http.StatusOK, []codersdk.ExperimentRuleEntry{
			{Experiment: "example"},
			{Experiment: "retired", Rule: &codersdk.ExperimentRule{Mode: "condition", Condition: "true", Revision: 1}, Ignored: true},
		})
	}))
	state := tfsdk.State{Schema: sch, Raw: experimentRuleValue("retired", "condition", "true")}

	readResp := &fwresource.ReadResponse{State: state}
	r.Read(t.Context(), fwresource.ReadRequest{State: state}, readResp)
	assert.Empty(t, readResp.Diagnostics.Errors())
	assert.Len(t, readResp.Diagnostics.Warnings(), 1)
	assert.True(t, readResp.State.Raw.Equal(state.Raw), "state after Read: %s", readResp.State.Raw)

	deleteResp := &fwresource.DeleteResponse{State: state}
	r.Delete(t.Context(), fwresource.DeleteRequest{State: state}, deleteResp)
	assert.Empty(t, deleteResp.Diagnostics.Errors())
}

var experimentRuleObjectType = tftypes.Object{
	AttributeTypes: map[string]tftypes.Type{
		"experiment": tftypes.String,
		"mode":       tftypes.String,
		"condition":  tftypes.String,
	},
}

func experimentRuleValue(experiment, mode, condition any) tftypes.Value {
	return tftypes.NewValue(experimentRuleObjectType, map[string]tftypes.Value{
		"experiment": tftypes.NewValue(tftypes.String, experiment),
		"mode":       tftypes.NewValue(tftypes.String, mode),
		"condition":  tftypes.NewValue(tftypes.String, condition),
	})
}

func newFakeExperimentRuleClient(t *testing.T, handler http.HandlerFunc) *codersdk.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	serverURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return codersdk.New(serverURL)
}

func newTestExperimentRuleResource(t *testing.T, client *codersdk.Client) (*ExperimentRuleResource, schema.Schema) {
	t.Helper()
	r := &ExperimentRuleResource{CoderdProviderData: &CoderdProviderData{Client: client}}
	resp := &fwresource.SchemaResponse{}
	r.Schema(t.Context(), fwresource.SchemaRequest{}, resp)
	return r, resp.Schema
}
