package provider

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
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

func TestAccAgentsModelOverrideResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_model_override_acc")
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	olderThan := func(version string) bool {
		return semver.Compare(buildInfo.CanonicalVersion(), "v"+version) < 0
	}
	if olderThan(agentsModelOverrideMinVersion) {
		t.Skipf("model overrides require Coder %s or later", agentsModelOverrideMinVersion)
	}

	org := accDefaultOrganization(ctx, t, client)
	aiProvider := createAccAgentsModelAIProvider(ctx, t, client)
	createModel := func(name string) string {
		model, err := codersdk.NewExperimentalClient(client).CreateChatModel(ctx, org.ID, codersdk.CreateChatModelRequest{
			AIProviderID: &aiProvider.ID,
			Model:        name,
			ContextLimit: new(int64(200000)),
			ModelConfig: &codersdk.ChatModelCallConfig{
				ReasoningEffort: &codersdk.ChatModelReasoningEffortConfig{Default: new("medium"), Max: new("high")},
			},
		})
		require.NoError(t, err, "create model %s", name)
		return model.ID.String()
	}
	sonnet, opus := createModel("claude-sonnet-4-6"), createModel("claude-opus-4-6")

	setLive := func(req codersdk.UpdateChatModelOverrideRequest) {
		_, err := client.UpdateOrganizationChatModelOverride(ctx, org.ID, codersdk.ChatModelOverrideContextExplore, req)
		require.NoError(t, err, "change the override outside Terraform")
	}
	requireLive := func(modelID string, reasoningEffort *string) {
		live, err := client.OrganizationChatModelOverrides(ctx, org.ID)
		require.NoError(t, err)
		require.Equal(t, []codersdk.ChatModelOverrideResponse{{
			Context:         codersdk.ChatModelOverrideContextExplore,
			ModelConfigID:   modelID,
			ReasoningEffort: reasoningEffort,
		}}, live.Overrides)
	}
	checkLive := func(modelID string, reasoningEffort *string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			requireLive(modelID, reasoningEffort)
			return nil
		}
	}

	// modelID is an HCL expression.
	override := func(name, overrideContext, modelID, extra string) string {
		return fmt.Sprintf(`
resource "coderd_agents_model_override" %q {
  organization_id = %q
  context         = %q
  model_id        = %s
  %s
}
`, name, org.ID, overrideContext, modelID, extra)
	}
	providerConfig := fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}
`, client.URL, client.SessionToken())
	sonnetLow := providerConfig + override("test", "explore", strconv.Quote(sonnet), `reasoning_effort = "low"`)
	opusHigh := providerConfig + override("test", "explore", strconv.Quote(opus), `reasoning_effort = "high"`)
	opusOnly := providerConfig + override("test", "explore", strconv.Quote(opus), "")

	const addr = "coderd_agents_model_override.test"
	expectAction := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{
			PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, action)},
		}
	}
	alreadyExists := regexp.MustCompile("Agents Model Override Already Exists")

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			live, err := client.OrganizationChatModelOverrides(ctx, org.ID)
			require.NoError(t, err)
			require.Empty(t, live.Overrides)
			return nil
		},
		Steps: []resource.TestStep{
			{
				PreConfig:   func() { setLive(codersdk.UpdateChatModelOverrideRequest{ModelConfigID: opus}) },
				Config:      sonnetLow,
				PlanOnly:    true,
				ExpectError: alreadyExists,
			},
			{
				// The model ID is unknown at plan time, so the apply must refuse.
				PreConfig: func() { requireLive(opus, nil) },
				Config: providerConfig + override("test", "explore", "terraform_data.model.output", "") + fmt.Sprintf(`
resource "terraform_data" "model" {
  input = %q
}
`, sonnet),
				ExpectError: alreadyExists,
			},
			{
				// Create adopts an equal override.
				PreConfig: func() {
					requireLive(opus, nil)
					setLive(codersdk.UpdateChatModelOverrideRequest{ModelConfigID: sonnet, ReasoningEffort: new("low")})
				},
				Config:           sonnetLow,
				ConfigPlanChecks: expectAction(plancheck.ResourceActionCreate),
				Check:            checkLive(sonnet, new("low")),
			},
			{
				ResourceName:                         addr,
				ImportState:                          true,
				ImportStateId:                        org.Name + "/explore",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "organization_id",
			},
			{
				ResourceName:  addr,
				ImportState:   true,
				ImportStateId: org.Name + "/root",
				ExpectError:   regexp.MustCompile("Invalid Import ID"),
			},
			{
				Config:           opusHigh,
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            checkLive(opus, new("high")),
			},
			{
				Config:           opusOnly,
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            checkLive(opus, nil),
			},
			{
				PreConfig:        func() { setLive(codersdk.UpdateChatModelOverrideRequest{}) },
				Config:           opusHigh,
				ConfigPlanChecks: expectAction(plancheck.ResourceActionCreate),
				Check:            checkLive(opus, new("high")),
			},
			{
				// Coder runs without the experiment that computer_use needs.
				SkipFunc:    func() (bool, error) { return olderThan(agentsModelOverrideComputerUseMinVersion), nil },
				Config:      opusHigh + override("computer_use", "computer_use", strconv.Quote(opus), ""),
				ExpectError: regexp.MustCompile(string(codersdk.ExperimentChatVirtualDesktop)),
			},
			{
				// The same for advisor on an older Coder.
				SkipFunc:    func() (bool, error) { return !olderThan(agentsModelOverrideAdvisorVersion), nil },
				Config:      opusHigh + override("advisor", "advisor", strconv.Quote(opus), ""),
				ExpectError: regexp.MustCompile(agentsModelOverrideAdvisorExperiment),
			},
		},
	})
}

// newAgentsModelOverrideTestResource returns a resource whose Coder answers
// every request with status and body, and its schema.
func newAgentsModelOverrideTestResource(t *testing.T, status int, body any) (*AgentsModelOverrideResource, schema.Schema) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, status, body)
	}))
	t.Cleanup(srv.Close)
	serverURL, err := url.Parse(srv.URL)
	require.NoError(t, err)

	r := &AgentsModelOverrideResource{CoderdProviderData: &CoderdProviderData{Client: codersdk.New(serverURL)}}
	schemaResp := &fwresource.SchemaResponse{}
	r.Schema(t.Context(), fwresource.SchemaRequest{}, schemaResp)
	return r, schemaResp.Schema
}

var agentsModelOverrideTestType = tftypes.Object{
	AttributeTypes: map[string]tftypes.Type{
		"organization_id":  tftypes.String,
		"context":          tftypes.String,
		"model_id":         tftypes.String,
		"reasoning_effort": tftypes.String,
	},
}

func agentsModelOverrideTestValue(organizationID, overrideContext, modelID, reasoningEffort any) tftypes.Value {
	return tftypes.NewValue(agentsModelOverrideTestType, map[string]tftypes.Value{
		"organization_id":  tftypes.NewValue(tftypes.String, organizationID),
		"context":          tftypes.NewValue(tftypes.String, overrideContext),
		"model_id":         tftypes.NewValue(tftypes.String, modelID),
		"reasoning_effort": tftypes.NewValue(tftypes.String, reasoningEffort),
	})
}

func TestAgentsModelOverrideModifyPlan(t *testing.T) {
	t.Parallel()

	value := agentsModelOverrideTestValue
	null := tftypes.NewValue(agentsModelOverrideTestType, nil)
	unknown := tftypes.UnknownValue
	org, otherOrg := fakeOtherOrgID.String(), fakeDefaultOrgID.String()
	liveModel, otherModel := uuid.NewString(), uuid.NewString()

	// Coder has these overrides in every organization. An unknown context reads
	// as "", so only an override of "" shows that the check does not run then.
	live := codersdk.ChatModelOverridesResponse{Overrides: []codersdk.ChatModelOverrideResponse{
		{Context: codersdk.ChatModelOverrideContextExplore, ModelConfigID: liveModel, ReasoningEffort: new("low")},
		{Context: "", ModelConfigID: liveModel},
	}}

	for name, tc := range map[string]struct {
		lookupStatus int
		state        tftypes.Value
		plan         tftypes.Value
		wantConflict bool
		wantNotFound bool
	}{
		"create with another model":         {state: null, plan: value(org, "explore", otherModel, "low"), wantConflict: true},
		"create with another effort":        {state: null, plan: value(org, "explore", liveModel, nil), wantConflict: true},
		"move from another context":         {state: value(org, "general", otherModel, nil), plan: value(org, "explore", otherModel, nil), wantConflict: true},
		"move from another organization":    {state: value(otherOrg, "explore", otherModel, nil), plan: value(org, "explore", otherModel, nil), wantConflict: true},
		"equal override":                    {state: null, plan: value(org, "explore", liveModel, "low")},
		"no override of the context":        {state: null, plan: value(org, "general", otherModel, nil)},
		"organization and context in state": {state: value(org, "explore", liveModel, "low"), plan: value(org, "explore", otherModel, nil)},
		"destroy":                           {state: value(org, "explore", otherModel, nil), plan: null},
		"lookup fails":                      {lookupStatus: http.StatusInternalServerError, state: null, plan: value(org, "explore", otherModel, nil)},
		"no overrides API":                  {lookupStatus: http.StatusNotFound, state: null, plan: value(org, "explore", otherModel, nil), wantNotFound: true},
		"unknown organization":              {state: null, plan: value(unknown, "explore", otherModel, nil)},
		"unknown context":                   {state: null, plan: value(org, unknown, otherModel, nil)},
		"unknown model":                     {state: null, plan: value(org, "explore", unknown, "low")},
		"unknown effort":                    {state: null, plan: value(org, "explore", liveModel, unknown)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status := cmp.Or(tc.lookupStatus, http.StatusOK)
			r, s := newAgentsModelOverrideTestResource(t, status, live)

			resp := &fwresource.ModifyPlanResponse{}
			r.ModifyPlan(t.Context(), fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: s, Raw: tc.plan},
				State: tfsdk.State{Schema: s, Raw: tc.state},
			}, resp)

			if tc.wantNotFound {
				require.Len(t, resp.Diagnostics.Errors(), 1)
				assert.Contains(t, resp.Diagnostics.Errors()[0].Summary(), "Unsupported Coder Version")
				return
			}
			if !tc.wantConflict {
				assert.Empty(t, resp.Diagnostics.Errors())
				return
			}
			require.Len(t, resp.Diagnostics.Errors(), 1)
			assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), "`"+org+"/explore`")
		})
	}
}

func TestAgentsModelOverrideReadNotFound(t *testing.T) {
	t.Parallel()

	r, s := newAgentsModelOverrideTestResource(t, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
	state := tfsdk.State{Schema: s, Raw: agentsModelOverrideTestValue(fakeOtherOrgID.String(), "explore", uuid.NewString(), nil)}

	resp := &fwresource.ReadResponse{State: state}
	r.Read(t.Context(), fwresource.ReadRequest{State: state}, resp)

	require.Len(t, resp.Diagnostics.Errors(), 1)
	assert.Equal(t, "Organization Not Found, Insufficient Permissions, or Unsupported Coder Version", resp.Diagnostics.Errors()[0].Summary())
	assert.False(t, resp.State.Raw.IsNull(), "a 404 must keep the resource in state")
}

func TestAgentsModelOverrideCreateConflict(t *testing.T) {
	t.Parallel()

	r, s := newAgentsModelOverrideTestResource(t, http.StatusOK, codersdk.ChatModelOverridesResponse{
		Overrides: []codersdk.ChatModelOverrideResponse{{Context: codersdk.ChatModelOverrideContextExplore, ModelConfigID: uuid.NewString()}},
	})
	plan := tfsdk.Plan{Schema: s, Raw: agentsModelOverrideTestValue(fakeOtherOrgID.String(), "explore", uuid.NewString(), nil)}

	resp := &fwresource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(t.Context(), fwresource.CreateRequest{Plan: plan}, resp)

	require.Len(t, resp.Diagnostics.Errors(), 1)
	assert.Equal(t, "Agents Model Override Already Exists", resp.Diagnostics.Errors()[0].Summary())
}
