package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

const agentsSkillSettingsResourceAddr = "coderd_agents_skill_settings.test"

func testAgentsSkillSettingsConfig(url, token, organizationID string, membersCanDisableSkills bool) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_skill_settings" "test" {
  organization_id            = %q
  members_can_disable_skills = %t
}
`, url, token, organizationID, membersCanDisableSkills)
}

func TestAccAgentsSkillSettingsResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_skill_settings_acc")
	exp := codersdk.NewExperimentalClient(client)
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+agentsSkillSettingsMinVersion) < 0 {
		t.Skipf("organization skill settings require Coder %s or later", agentsSkillSettingsMinVersion)
	}
	org, err := client.OrganizationByName(ctx, codersdk.DefaultOrganization)
	require.NoError(t, err)

	config := func(membersCanDisableSkills bool) string {
		return testAgentsSkillSettingsConfig(client.URL.String(), client.SessionToken(), org.ID.String(), membersCanDisableSkills)
	}
	checkLive := func(want bool) func(*terraform.State) error {
		return func(*terraform.State) error {
			settings, err := exp.OrganizationSkillSettings(ctx, org.ID)
			if err != nil {
				return err
			}
			if settings.MembersCanDisableSkills != want {
				return fmt.Errorf("members_can_disable_skills in Coder is %t, want %t", settings.MembersCanDisableSkills, want)
			}
			return nil
		}
	}
	expectUpdate := resource.ConfigPlanChecks{
		PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(agentsSkillSettingsResourceAddr, plancheck.ResourceActionUpdate),
		},
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkLive(false),
		Steps: []resource.TestStep{
			{
				Config: config(true),
				Check:  checkLive(true),
			},
			{
				ResourceName:                         agentsSkillSettingsResourceAddr,
				ImportState:                          true,
				ImportStateId:                        org.Name,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "organization_id",
			},
			{
				Config:           config(false),
				ConfigPlanChecks: expectUpdate,
				Check:            checkLive(false),
			},
			{
				PreConfig: func() {
					_, err := exp.UpdateOrganizationSkillSettings(ctx, org.ID, codersdk.UpdateOrganizationSkillSettingsRequest{
						MembersCanDisableSkills: true,
					})
					require.NoError(t, err, "change the setting outside Terraform")
				},
				Config:           config(false),
				ConfigPlanChecks: expectUpdate,
				Check:            checkLive(false),
			},
			{
				// Destroy must have a true to reset.
				Config: config(true),
				Check:  checkLive(true),
			},
		},
	})
}

func TestAccAgentsSkillSettingsResourceNotFound(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	var notFound atomic.Bool
	mock := newMockServer(nil)
	defer mock.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/skill-settings") {
			mock.Config.Handler.ServeHTTP(w, r)
			return
		}
		if notFound.Load() {
			writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
			return
		}
		writeJSON(w, http.StatusOK, codersdk.OrganizationSkillSettings{MembersCanDisableSkills: true})
	}))
	defer srv.Close()

	config := testAgentsSkillSettingsConfig(srv.URL, "test-token", fakeOtherOrgID.String(), true)
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig:   func() { notFound.Store(true) },
				Config:      config,
				ExpectError: regexp.MustCompile("Organization Not Found, Insufficient Permissions, or Unsupported Coder"),
			},
			{
				PreConfig: func() { notFound.Store(false) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestAgentsSkillSettingsModifyPlan(t *testing.T) {
	t.Parallel()

	objType := tftypes.Object{
		AttributeTypes: map[string]tftypes.Type{
			"organization_id":            tftypes.String,
			"members_can_disable_skills": tftypes.Bool,
		},
	}
	settings := func(orgID, membersCanDisableSkills any) tftypes.Value {
		return tftypes.NewValue(objType, map[string]tftypes.Value{
			"organization_id":            tftypes.NewValue(tftypes.String, orgID),
			"members_can_disable_skills": tftypes.NewValue(tftypes.Bool, membersCanDisableSkills),
		})
	}
	null := tftypes.NewValue(objType, nil)
	org, otherOrg := fakeOtherOrgID.String(), fakeDefaultOrgID.String()

	for name, tc := range map[string]struct {
		live        bool
		lookupFails bool
		state       tftypes.Value
		plan        tftypes.Value
		wantWarning bool
	}{
		"create turns a live true off":      {live: true, state: null, plan: settings(org, false), wantWarning: true},
		"move turns a live true off":        {live: true, state: settings(otherOrg, false), plan: settings(org, false), wantWarning: true},
		"live value is the default":         {live: false, state: null, plan: settings(org, false)},
		"planned value matches a live true": {live: true, state: null, plan: settings(org, true)},
		"organization is already in state":  {live: true, state: settings(org, true), plan: settings(org, false)},
		"destroy":                           {live: true, state: settings(org, true), plan: null},
		"unknown value":                     {live: true, state: null, plan: settings(org, tftypes.UnknownValue)},
		"lookup fails":                      {lookupFails: true, state: null, plan: settings(org, false)},
		// An unknown ID reads as the nil UUID, which Coder resolves to the
		// default organization. The server below answers for every ID.
		"unknown organization": {live: true, state: null, plan: settings(tftypes.UnknownValue, false)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.lookupFails {
					writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
					return
				}
				writeJSON(w, http.StatusOK, codersdk.OrganizationSkillSettings{MembersCanDisableSkills: tc.live})
			}))
			defer srv.Close()
			serverURL, err := url.Parse(srv.URL)
			require.NoError(t, err)

			ctx := t.Context()
			r := &AgentsSkillSettingsResource{CoderdProviderData: &CoderdProviderData{Client: codersdk.New(serverURL)}}
			schemaResp := &fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)

			resp := &fwresource.ModifyPlanResponse{}
			r.ModifyPlan(ctx, fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: schemaResp.Schema, Raw: tc.plan},
				State: tfsdk.State{Schema: schemaResp.Schema, Raw: tc.state},
			}, resp)

			wantWarnings := 1 // "Experimental Resource"
			if tc.wantWarning {
				wantWarnings = 2
			}
			assert.Empty(t, resp.Diagnostics.Errors())
			assert.Len(t, resp.Diagnostics.Warnings(), wantWarnings)
		})
	}
}
