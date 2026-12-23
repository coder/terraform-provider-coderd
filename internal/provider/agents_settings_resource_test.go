package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

const (
	agentsSettingsResourceAddr = "coderd_agents_settings.test"
	agentsSettingsRoutePrefix  = "/api/v2/chats/config/"
)

func testAgentsSettingsConfig(url, token, settings string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_settings" "test" {
%s
}
`, url, token, settings)
}

type liveAgentsSettings struct {
	AutoArchiveDays, RetentionDays, DebugRetentionDays int32
	WorkspaceTTLMillis                                 int64
	AllowUserDebugLogging, AllowPersonalModelOverrides bool
	PlanModeInstructions                               string
	MaxUsesPerRun                                      int
	MaxOutputTokens                                    int64
}

func readLiveAgentsSettings(ctx context.Context, t *testing.T, client *codersdk.Client, hasAdvisor bool) liveAgentsSettings {
	t.Helper()
	autoArchive, err := client.GetChatAutoArchiveDays(ctx)
	require.NoError(t, err)
	retention, err := client.GetChatRetentionDays(ctx)
	require.NoError(t, err)
	debugRetention, err := client.GetChatDebugRetentionDays(ctx)
	require.NoError(t, err)
	ttl, err := client.GetChatWorkspaceTTL(ctx)
	require.NoError(t, err)
	debugLogging, err := client.GetChatDebugLogging(ctx)
	require.NoError(t, err)
	overrides, err := client.GetChatPersonalModelOverridesAdminSettings(ctx)
	require.NoError(t, err)
	planMode, err := client.GetChatPlanModeInstructions(ctx)
	require.NoError(t, err)
	var advisor codersdk.AdvisorConfig
	if hasAdvisor {
		advisor, err = client.GetChatAdvisorConfig(ctx)
		require.NoError(t, err)
	}
	return liveAgentsSettings{
		AutoArchiveDays:             autoArchive.AutoArchiveDays,
		RetentionDays:               retention.RetentionDays,
		DebugRetentionDays:          debugRetention.DebugRetentionDays,
		WorkspaceTTLMillis:          ttl.WorkspaceTTLMillis,
		AllowUserDebugLogging:       debugLogging.AllowUsers,
		AllowPersonalModelOverrides: overrides.AllowUsers,
		PlanModeInstructions:        planMode.PlanModeInstructions,
		MaxUsesPerRun:               advisor.MaxUsesPerRun,
		MaxOutputTokens:             advisor.MaxOutputTokens,
	}
}

func TestAccAgentsSettingsResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_settings_acc")
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	olderThan := func(version string) bool {
		return semver.Compare(buildInfo.CanonicalVersion(), "v"+version) < 0
	}
	if olderThan(agentsSettingsMinVersion) {
		t.Skipf("agents settings require Coder %s or later", agentsSettingsMinVersion)
	}
	hasAdvisor := !olderThan(agentsSettingsAdvisorMinVersion)

	require.NoError(t, client.UpdateChatRetentionDays(ctx, codersdk.UpdateChatRetentionDaysRequest{RetentionDays: 90}))
	require.NoError(t, client.UpdateChatDebugLogging(ctx, codersdk.UpdateChatDebugLoggingAllowUsersRequest{AllowUsers: true}))

	config := func(settings string) string {
		return testAgentsSettingsConfig(client.URL.String(), client.SessionToken(), settings)
	}
	checkLive := func(want liveAgentsSettings) resource.TestCheckFunc {
		return func(*terraform.State) error {
			if got := readLiveAgentsSettings(ctx, t, client, hasAdvisor); got != want {
				return fmt.Errorf("settings in Coder are %+v, want %+v", got, want)
			}
			return nil
		}
	}
	var advisorState knownvalue.Check = knownvalue.Null()
	if hasAdvisor {
		advisorState = knownvalue.ObjectExact(map[string]knownvalue.Check{
			"max_uses_per_run":  knownvalue.Int64Exact(0),
			"max_output_tokens": knownvalue.Int64Exact(0),
		})
	}

	created := liveAgentsSettings{
		AutoArchiveDays:             30,
		RetentionDays:               90,
		DebugRetentionDays:          30,
		WorkspaceTTLMillis:          3600000,
		AllowUserDebugLogging:       true,
		AllowPersonalModelOverrides: true,
		PlanModeInstructions:        "Ask first.",
	}
	updated := created
	updated.PlanModeInstructions = "Ask twice."
	zeroed := liveAgentsSettings{RetentionDays: 90}
	advised := zeroed
	advised.MaxUsesPerRun, advised.MaxOutputTokens = 3, 4096
	last := zeroed
	if hasAdvisor {
		last = advised
	}
	last.AutoArchiveDays = 7

	var omittedAreKnown []plancheck.PlanCheck
	for _, setting := range agentsSettings {
		if setting.name == "auto_archive_days" {
			continue
		}
		var known knownvalue.Check = knownvalue.NotNull()
		if setting.name == "advisor" && !hasAdvisor {
			known = knownvalue.Null()
		}
		omittedAreKnown = append(omittedAreKnown, plancheck.ExpectKnownValue(agentsSettingsResourceAddr, tfjsonpath.New(setting.name), known))
	}

	const zeroSettings = `
  auto_archive_days              = 0
  debug_retention_days           = 0
  workspace_ttl_ms               = 0
  allow_user_debug_logging       = false
  allow_personal_model_overrides = false
  plan_mode_instructions         = ""
`
	const advisorSettings = `advisor = { max_uses_per_run = 3, max_output_tokens = 4096 }`

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkLive(last),
		Steps: []resource.TestStep{
			{
				// The plan after this step must be empty, although Coder
				// drops the trailing newline.
				Config: config(`
  auto_archive_days              = 30
  workspace_ttl_ms               = 3600000
  allow_personal_model_overrides = true
  plan_mode_instructions         = "Ask first.\n"
`),
				Check: checkLive(created),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(agentsSettingsResourceAddr, tfjsonpath.New("retention_days"), knownvalue.Int32Exact(90)),
					statecheck.ExpectKnownValue(agentsSettingsResourceAddr, tfjsonpath.New("debug_retention_days"), knownvalue.Int32Exact(30)),
					statecheck.ExpectKnownValue(agentsSettingsResourceAddr, tfjsonpath.New("allow_user_debug_logging"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(agentsSettingsResourceAddr, tfjsonpath.New("advisor"), advisorState),
				},
			},
			{
				Config: config(`
  auto_archive_days              = 30
  workspace_ttl_ms               = 3600000
  allow_personal_model_overrides = true
  plan_mode_instructions         = "Ask twice."
`),
				Check: checkLive(updated),
			},
			{
				ResourceName:                         agentsSettingsResourceAddr,
				ImportState:                          true,
				ImportStateId:                        agentsSettingsImportID,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "retention_days",
			},
			{
				Config: config(zeroSettings),
				Check:  checkLive(zeroed),
			},
			{
				SkipFunc: func() (bool, error) { return !hasAdvisor, nil },
				Config:   config(zeroSettings + advisorSettings),
				Check:    checkLive(advised),
			},
			{
				SkipFunc:    func() (bool, error) { return hasAdvisor, nil },
				Config:      config(advisorSettings),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(regexp.QuoteMeta(agentsSettingsAdvisorMinVersion)),
			},
			{
				Config: config("auto_archive_days = 0"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				Config: config("auto_archive_days = 7"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: omittedAreKnown,
				},
				Check: checkLive(last),
			},
		},
	})
}

func TestAccAgentsSettingsResourceLimits(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_settings_limits_acc")
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+agentsSettingsMinVersion) < 0 {
		t.Skipf("agents settings require Coder %s or later", agentsSettingsMinVersion)
	}

	type sample struct {
		route, body, settings string
	}
	var samples []sample
	addNumbers := func(route, attribute string, values ...int64) {
		for _, value := range values {
			samples = append(samples, sample{route, fmt.Sprintf("{%q: %d}", attribute, value), fmt.Sprintf("%s = %d", attribute, value)})
		}
	}
	addNumbers("auto-archive-days", "auto_archive_days", -1, 0, 3650, 3651)
	addNumbers("retention-days", "retention_days", -1, 0, 3650, 3651)
	addNumbers("debug-retention-days", "debug_retention_days", -1, 0, 3650, 3651)
	addNumbers("workspace-ttl", "workspace_ttl_ms", -1, 0, 1, 59999, 60000, 2592000000, 2592000001)
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+agentsSettingsAdvisorMinVersion) >= 0 {
		for _, limits := range []string{
			`{"max_uses_per_run": 0, "max_output_tokens": 0}`,
			`{"max_uses_per_run": -1, "max_output_tokens": 0}`,
			`{"max_uses_per_run": 0, "max_output_tokens": -1}`,
		} {
			samples = append(samples, sample{"advisor", limits, "advisor = " + limits})
		}
	}

	for _, tc := range samples {
		t.Run(tc.settings, func(t *testing.T) {
			res, err := client.Request(ctx, http.MethodPut, agentsSettingsRoutePrefix+tc.route, json.RawMessage(tc.body))
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())

			step := resource.TestStep{
				Config:   testAgentsSettingsConfig(client.URL.String(), client.SessionToken(), tc.settings),
				PlanOnly: true,
			}
			if res.StatusCode == http.StatusBadRequest {
				step.ExpectError = regexp.MustCompile("Invalid Attribute Value")
			} else {
				require.Equal(t, http.StatusNoContent, res.StatusCode)
				step.ExpectNonEmptyPlan = true
			}
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

// fakeAgentsSettings accepts a PUT only for auto-archive-days. It answers 404
// for the missing route and 500 for the failing one.
type fakeAgentsSettings struct {
	*httptest.Server
	mu               sync.Mutex
	bodies           map[string]string
	missing, failing string
}

func newFakeAgentsSettings(t *testing.T) *fakeAgentsSettings {
	t.Helper()
	mock := newMockServer(nil)
	t.Cleanup(mock.Close)
	f := &fakeAgentsSettings{bodies: map[string]string{
		"auto-archive-days":        `{"auto_archive_days": 0}`,
		"retention-days":           `{"retention_days": 30}`,
		"debug-retention-days":     `{"debug_retention_days": 30}`,
		"workspace-ttl":            `{"workspace_ttl_ms": 0}`,
		"debug-logging":            `{"allow_users": false}`,
		"personal-model-overrides": `{"allow_users": false}`,
		"plan-mode-instructions":   `{"plan_mode_instructions": "Live text."}`,
		"advisor":                  `{"max_uses_per_run": 0, "max_output_tokens": 0}`,
	}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, ok := strings.CutPrefix(r.URL.Path, agentsSettingsRoutePrefix)
		if !ok {
			mock.Config.Handler.ServeHTTP(w, r)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case route == f.missing:
			writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
		case route == f.failing:
			writeJSON(w, http.StatusInternalServerError, codersdk.Response{Message: "Internal error."})
		case r.Method == http.MethodPut && route == "auto-archive-days":
			sent, _ := io.ReadAll(r.Body)
			f.bodies[route] = string(sent)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut:
			writeJSON(w, http.StatusForbidden, codersdk.Response{Message: "Forbidden."})
		default:
			writeJSON(w, http.StatusOK, json.RawMessage(f.bodies[route]))
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAgentsSettings) setMissing(route string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missing = route
}

func TestAccAgentsSettingsResourceRequests(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	srv := newFakeAgentsSettings(t)
	config := func(settings string) string {
		return testAgentsSettingsConfig(srv.URL, "test-token", settings)
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      config("advisor = { max_uses_per_run = 1 }"),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("max_output_tokens"),
			},
			{
				Config: config("auto_archive_days = 30"),
			},
			{
				// Fails if the update sends another setting.
				Config: config("auto_archive_days = 60"),
			},
			{
				PreConfig:   func() { srv.setMissing("retention-days") },
				Config:      config("auto_archive_days = 60"),
				ExpectError: regexp.MustCompile("Insufficient Permissions or Unsupported Coder Version"),
			},
			{
				PreConfig: func() { srv.setMissing("advisor") },
				Config:    config("auto_archive_days = 60"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(agentsSettingsResourceAddr, tfjsonpath.New("advisor"), knownvalue.Null()),
				},
			},
		},
	})
}

func TestAgentsSettingsModifyPlan(t *testing.T) {
	t.Parallel()

	schemaResp := &fwresource.SchemaResponse{}
	NewAgentsSettingsResource().Schema(t.Context(), fwresource.SchemaRequest{}, schemaResp)
	objType, ok := schemaResp.Schema.Type().TerraformType(t.Context()).(tftypes.Object)
	require.True(t, ok)

	settings := func(omitted any, values map[string]any) tftypes.Value {
		attributes := map[string]tftypes.Value{}
		for name, attributeType := range objType.AttributeTypes {
			value, ok := values[name]
			if !ok {
				value = omitted
			}
			attributes[name] = tftypes.NewValue(attributeType, value)
		}
		return tftypes.NewValue(objType, attributes)
	}
	planned := func(values map[string]any) tftypes.Value { return settings(tftypes.UnknownValue, values) }
	advisor := func(maxUsesPerRun, maxOutputTokens any) map[string]tftypes.Value {
		return map[string]tftypes.Value{
			"max_uses_per_run":  tftypes.NewValue(tftypes.Number, maxUsesPerRun),
			"max_output_tokens": tftypes.NewValue(tftypes.Number, maxOutputTokens),
		}
	}
	null := tftypes.NewValue(objType, nil)

	for name, tc := range map[string]struct {
		missing         string
		failing         string
		state           tftypes.Value
		plan            tftypes.Value
		wantOverwritten string
		wantNotFound    string
		wantVersion     string
	}{
		"create with other values": {
			state: null,
			plan: planned(map[string]any{
				"auto_archive_days":              90,
				"retention_days":                 30,
				"workspace_ttl_ms":               3600000,
				"allow_personal_model_overrides": true,
				"plan_mode_instructions":         "Planned text.",
				"advisor":                        advisor(5, 8192),
			}),
			wantOverwritten: "auto_archive_days: 0 -> 90\n" +
				"workspace_ttl_ms: 0 -> 3600000\n" +
				"allow_personal_model_overrides: false -> true\n" +
				"plan_mode_instructions: the text will be replaced\n" +
				`advisor: {"max_output_tokens":0,"max_uses_per_run":0} -> {"max_output_tokens":8192,"max_uses_per_run":5}`,
		},
		"create with the live values": {
			state: null,
			plan: planned(map[string]any{
				"retention_days":           30,
				"allow_user_debug_logging": false,
				"plan_mode_instructions":   "\nLive text.\r\n",
				"advisor":                  advisor(0, 0),
			}),
		},
		"create without access": {
			missing:      "debug-logging",
			state:        null,
			plan:         planned(map[string]any{"allow_user_debug_logging": true}),
			wantNotFound: "allow_user_debug_logging",
			wantVersion:  agentsSettingsMinVersion,
		},
		"new advisor on an old server": {
			missing:      "advisor",
			state:        settings(nil, map[string]any{"retention_days": 90}),
			plan:         settings(nil, map[string]any{"retention_days": 90, "advisor": advisor(5, 8192)}),
			wantNotFound: "advisor",
			wantVersion:  agentsSettingsAdvisorMinVersion,
		},
		"setting is already in state": {
			state: settings(nil, map[string]any{"retention_days": 90}),
			plan:  settings(nil, map[string]any{"retention_days": 60}),
		},
		"lookup fails": {
			failing: "retention-days",
			state:   null,
			plan:    planned(map[string]any{"retention_days": 90}),
		},
		"destroy": {
			state: settings(nil, map[string]any{"retention_days": 90}),
			plan:  null,
		},
		"unknown value": {
			state: null,
			plan:  planned(nil),
		},
		"unknown advisor child": {
			state: null,
			plan:  planned(map[string]any{"advisor": advisor(tftypes.UnknownValue, 8192)}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := newFakeAgentsSettings(t)
			srv.missing, srv.failing = tc.missing, tc.failing
			serverURL, err := url.Parse(srv.URL)
			require.NoError(t, err)

			r := &AgentsSettingsResource{CoderdProviderData: &CoderdProviderData{Client: codersdk.New(serverURL)}}
			resp := &fwresource.ModifyPlanResponse{}
			r.ModifyPlan(t.Context(), fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: schemaResp.Schema, Raw: tc.plan},
				State: tfsdk.State{Schema: schemaResp.Schema, Raw: tc.state},
			}, resp)

			if tc.wantNotFound == "" {
				assert.Empty(t, resp.Diagnostics.Errors())
			} else if assert.Len(t, resp.Diagnostics.Errors(), 1) {
				notFound := resp.Diagnostics.Errors()[0]
				assert.Equal(t, "Insufficient Permissions or Unsupported Coder Version", notFound.Summary())
				assert.Contains(t, notFound.Detail(), agentsSettingsRoutePrefix+tc.missing)
				assert.Contains(t, notFound.Detail(), tc.wantVersion)
				withPath, ok := notFound.(diag.DiagnosticWithPath)
				require.True(t, ok)
				assert.Equal(t, path.Root(tc.wantNotFound), withPath.Path())
			}

			warnings := resp.Diagnostics.Warnings()
			require.NotEmpty(t, warnings)
			assert.Equal(t, "Experimental Resource", warnings[0].Summary())
			if tc.wantOverwritten == "" {
				assert.Len(t, warnings, 1)
			} else if assert.Len(t, warnings, 2) {
				assert.Equal(t, "Overwriting existing settings", warnings[1].Summary())
				assert.Contains(t, warnings[1].Detail(), "\n\n"+tc.wantOverwritten+"\n\n")
				assert.Contains(t, warnings[1].Detail(), "terraform import coderd_agents_settings.<name> agents_settings")
			}
		})
	}
}
