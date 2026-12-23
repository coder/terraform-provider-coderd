package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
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

const agentsOrganizationSystemPromptResourceAddr = "coderd_agents_organization_system_prompt.test"

var (
	fakeDefaultOrgID = uuid.MustParse("00000000-0000-0000-0000-000000000002")
	fakeOtherOrgID   = uuid.MustParse("00000000-0000-0000-0000-000000000003")
)

type fakeOrgPromptCoderd struct {
	*httptest.Server

	mu        sync.Mutex
	prompts   map[uuid.UUID]string
	getStatus int
	putStatus int
}

func newFakeOrgPromptCoderd(t *testing.T) *fakeOrgPromptCoderd {
	t.Helper()

	f := &fakeOrgPromptCoderd{prompts: map[uuid.UUID]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.Close)
	return f
}

func (*fakeOrgPromptCoderd) organization(param string) (codersdk.Organization, bool) {
	orgs := []codersdk.Organization{
		{MinimalOrganization: codersdk.MinimalOrganization{ID: fakeDefaultOrgID, Name: "coder"}, IsDefault: true},
		{MinimalOrganization: codersdk.MinimalOrganization{ID: fakeOtherOrgID, Name: "engineering"}},
	}
	for _, org := range orgs {
		if param == org.ID.String() || param == org.Name ||
			(org.IsDefault && param == uuid.Nil.String()) {
			return org, true
		}
	}
	return codersdk.Organization{}, false
}

func (f *fakeOrgPromptCoderd) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v2/users/me":
		writeJSON(w, http.StatusOK, map[string]any{
			"id":               "00000000-0000-0000-0000-000000000001",
			"username":         "admin",
			"organization_ids": []string{fakeDefaultOrgID.String()},
		})
		return
	case "/api/v2/entitlements":
		writeJSON(w, http.StatusOK, codersdk.Entitlements{
			Features: map[codersdk.FeatureName]codersdk.Feature{},
		})
		return
	}

	orgPath, isOrgPath := strings.CutPrefix(r.URL.Path, "/api/v2/organizations/")
	param, rest, _ := strings.Cut(orgPath, "/")
	org, found := f.organization(param)
	if !isOrgPath || !found {
		writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
		return
	}

	switch {
	case rest == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, org)
	case rest == "chats/config/system-prompt" && r.Method == http.MethodGet:
		f.mu.Lock()
		status, prompt := f.getStatus, f.prompts[org.ID]
		f.mu.Unlock()
		if status != 0 {
			writeJSON(w, status, codersdk.Response{Message: errorMessage(status, "")})
			return
		}
		writeJSON(w, http.StatusOK, codersdk.OrganizationChatSystemPromptResponse{SystemPrompt: prompt})
	case rest == "chats/config/system-prompt" && r.Method == http.MethodPut:
		f.mu.Lock()
		status := f.putStatus
		f.mu.Unlock()
		if status != 0 {
			writeJSON(w, status, codersdk.Response{Message: errorMessage(status, "")})
			return
		}
		var req codersdk.UpdateOrganizationChatSystemPromptRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, codersdk.Response{Message: "Bad Request."})
			return
		}
		f.mu.Lock()
		f.prompts[org.ID] = codersdk.SanitizePromptText(req.SystemPrompt)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
	}
}

func (f *fakeOrgPromptCoderd) setPrompt(orgID uuid.UUID, prompt string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts[orgID] = prompt
}

func (f *fakeOrgPromptCoderd) prompt(orgID uuid.UUID) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prompts[orgID]
}

func agentsOrganizationSystemPromptConfig(url string, orgID uuid.UUID, prompt string) string {
	return oauth2SettingsProviderBlock(url) + fmt.Sprintf(`
resource "coderd_agents_organization_system_prompt" "test" {
	organization_id = %q
	system_prompt   = %q
}
`, orgID, prompt)
}

func TestAccAgentsOrganizationSystemPromptResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	f := newFakeOrgPromptCoderd(t)

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: agentsOrganizationSystemPromptConfig(f.URL, fakeDefaultOrgID, "Use the engineering templates.\n"),
				Check: func(*terraform.State) error {
					assert.Equal(t, "Use the engineering templates.", f.prompt(fakeDefaultOrgID))
					return nil
				},
			},
			{
				Config: agentsOrganizationSystemPromptConfig(f.URL, fakeDefaultOrgID, "Use the engineering templates.\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				Config: agentsOrganizationSystemPromptConfig(f.URL, fakeDefaultOrgID, "Use the platform templates."),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsOrganizationSystemPromptResourceAddr, plancheck.ResourceActionUpdate),
					},
				},
				Check: func(*terraform.State) error {
					assert.Equal(t, "Use the platform templates.", f.prompt(fakeDefaultOrgID))
					return nil
				},
			},
			{
				Config: agentsOrganizationSystemPromptConfig(f.URL, fakeOtherOrgID, "Use the platform templates."),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsOrganizationSystemPromptResourceAddr, plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: func(*terraform.State) error {
					assert.Empty(t, f.prompt(fakeDefaultOrgID), "replacing the resource must clear the previous organization")
					assert.Equal(t, "Use the platform templates.", f.prompt(fakeOtherOrgID))
					return nil
				},
			},
		},
	})

	require.Empty(t, f.prompt(fakeOtherOrgID), "destroy must clear the organization instructions")
}

func TestAccAgentsOrganizationSystemPromptImport(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	f := newFakeOrgPromptCoderd(t)
	f.setPrompt(fakeOtherOrgID, "configured in the dashboard")

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             agentsOrganizationSystemPromptConfig(f.URL, fakeOtherOrgID, "configured in the dashboard"),
				ResourceName:       agentsOrganizationSystemPromptResourceAddr,
				ImportState:        true,
				ImportStatePersist: true,
				ImportStateId:      "engineering",
			},
			{
				Config: agentsOrganizationSystemPromptConfig(f.URL, fakeOtherOrgID, "configured in the dashboard"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestAccAgentsOrganizationSystemPromptNotFound(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	f := newFakeOrgPromptCoderd(t)
	setStatuses := func(get, put int) func() {
		return func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.getStatus, f.putStatus = get, put
		}
	}
	cfg := agentsOrganizationSystemPromptConfig(f.URL, fakeDefaultOrgID, "prompt")
	notFound := regexp.MustCompile("Organization Not Found, Insufficient Permissions, or Unsupported Coder")

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				PreConfig:   setStatuses(0, http.StatusNotFound),
				Config:      cfg,
				ExpectError: notFound,
			},
			{
				PreConfig: setStatuses(0, 0),
				Config:    cfg,
			},
			{
				PreConfig:   setStatuses(http.StatusNotFound, 0),
				Config:      cfg,
				ExpectError: notFound,
			},
			{
				PreConfig: setStatuses(0, 0),
				Config:    cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestAccAgentsOrganizationSystemPromptRealCoderNoDrift(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_organization_system_prompt_acc")
	org, err := client.OrganizationByName(ctx, codersdk.DefaultOrganization)
	require.NoError(t, err)
	skipUnlessAgentsOrganizationSystemPromptEndpoint(ctx, t, client, org.ID)

	messyPrompt := "Use the engineering templates.\r\nPrefer Go.\u200b\n\n\n\nCite sources.\n"

	cfg := fmt.Sprintf(`
provider "coderd" {
  url   = %[1]q
  token = %[2]q
}

resource "coderd_agents_organization_system_prompt" "test" {
  organization_id = %[3]q
  system_prompt   = %[4]q
}
`, client.URL.String(), client.SessionToken(), org.ID, messyPrompt)

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: func(*terraform.State) error {
					live, err := client.OrganizationChatSystemPrompt(ctx, org.ID)
					if err != nil {
						return err
					}
					assert.Equal(t, codersdk.SanitizePromptText(messyPrompt), live.SystemPrompt)
					return nil
				},
			},
		},
	})

	live, err := client.OrganizationChatSystemPrompt(ctx, org.ID)
	require.NoError(t, err)
	require.Empty(t, live.SystemPrompt)
}

func skipUnlessAgentsOrganizationSystemPromptEndpoint(ctx context.Context, t *testing.T, client *codersdk.Client, orgID uuid.UUID) {
	t.Helper()
	_, err := client.OrganizationChatSystemPrompt(ctx, orgID)
	if isNotFound(err) {
		t.Skipf("organization system prompts require Coder %s or later: %s", agentsOrganizationSystemPromptMinVersion, err)
	}
	require.NoError(t, err, "probe organization chat system prompt endpoint")
}

func TestAgentsOrganizationSystemPromptModifyPlan(t *testing.T) {
	t.Parallel()

	objType := tftypes.Object{
		AttributeTypes: map[string]tftypes.Type{
			"organization_id": tftypes.String,
			"system_prompt":   tftypes.String,
		},
	}
	promptObject := func(orgID any, prompt any) tftypes.Value {
		return tftypes.NewValue(objType, map[string]tftypes.Value{
			"organization_id": tftypes.NewValue(tftypes.String, orgID),
			"system_prompt":   tftypes.NewValue(tftypes.String, prompt),
		})
	}
	nullObject := tftypes.NewValue(objType, nil)
	org := fakeOtherOrgID.String()

	for _, tc := range []struct {
		name         string
		livePrompt   string
		lookupStatus int
		plan         tftypes.Value
		state        tftypes.Value
		wantWarnings int
	}{
		{
			name:         "WarnsWhenOrganizationHasOtherPrompt",
			livePrompt:   "configured in the dashboard",
			plan:         promptObject(org, "from terraform"),
			state:        nullObject,
			wantWarnings: 2,
		},
		{
			name:         "WarnsWhenMovedToOrganizationWithOtherPrompt",
			livePrompt:   "configured in the dashboard",
			plan:         promptObject(org, "from terraform"),
			state:        promptObject(fakeDefaultOrgID.String(), "from terraform"),
			wantWarnings: 2,
		},
		{
			name:         "SilentWhenPromptMatchesModuloSanitization",
			livePrompt:   "from terraform",
			plan:         promptObject(org, "from terraform\n"),
			state:        nullObject,
			wantWarnings: 1,
		},
		{
			name:         "SilentWhenOrganizationHasNoPrompt",
			plan:         promptObject(org, "from terraform"),
			state:        nullObject,
			wantWarnings: 1,
		},
		{
			name:         "SilentWhenPriorStateExists",
			livePrompt:   "configured in the dashboard",
			plan:         promptObject(org, "from terraform"),
			state:        promptObject(org, "from terraform"),
			wantWarnings: 1,
		},
		{
			name:         "SilentOnDestroyPlan",
			livePrompt:   "configured in the dashboard",
			plan:         nullObject,
			state:        promptObject(org, "from terraform"),
			wantWarnings: 1,
		},
		{
			name:         "SilentWhenPromptUnknown",
			livePrompt:   "configured in the dashboard",
			plan:         promptObject(org, tftypes.UnknownValue),
			state:        nullObject,
			wantWarnings: 1,
		},
		{
			// An unknown ID reads as the nil UUID, which Coder resolves to
			// the default organization.
			name:         "SilentWhenOrganizationUnknown",
			plan:         promptObject(tftypes.UnknownValue, "from terraform"),
			state:        nullObject,
			wantWarnings: 1,
		},
		{
			name:         "SilentWhenLookupFails",
			livePrompt:   "configured in the dashboard",
			lookupStatus: http.StatusNotFound,
			plan:         promptObject(org, "from terraform"),
			state:        nullObject,
			wantWarnings: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			f := newFakeOrgPromptCoderd(t)
			f.setPrompt(fakeDefaultOrgID, "default organization prompt")
			f.setPrompt(fakeOtherOrgID, tc.livePrompt)
			f.mu.Lock()
			f.getStatus = tc.lookupStatus
			f.mu.Unlock()

			serverURL, err := url.Parse(f.URL)
			require.NoError(t, err)
			client := codersdk.New(serverURL)
			client.SetSessionToken("test-token")

			r := &AgentsOrganizationSystemPromptResource{
				CoderdProviderData: &CoderdProviderData{Client: client},
			}

			schemaResp := &fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
			require.Empty(t, schemaResp.Diagnostics)
			s := schemaResp.Schema

			resp := &fwresource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: s, Raw: tc.plan}}
			r.ModifyPlan(ctx, fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: s, Raw: tc.plan},
				State: tfsdk.State{Schema: s, Raw: tc.state},
			}, resp)

			assert.Empty(t, resp.Diagnostics.Errors(), "a plan-time advisory must never fail the plan")
			assert.Len(t, resp.Diagnostics.Warnings(), tc.wantWarnings)
		})
	}
}
