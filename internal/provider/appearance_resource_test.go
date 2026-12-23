package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sync"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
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

const appearanceResourceAddr = "coderd_appearance.test"

func testAppearanceConfig(url, token, settings string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_appearance" "test" {
%s
}
`, url, token, settings)
}

func checkAppearance(ctx context.Context, client *codersdk.Client, want codersdk.UpdateAppearanceConfig) resource.TestCheckFunc {
	return func(*terraform.State) error {
		live, err := client.Appearance(ctx)
		if err != nil {
			return err
		}
		got := codersdk.UpdateAppearanceConfig{
			ApplicationName:     live.ApplicationName,
			LogoURL:             live.LogoURL,
			AnnouncementBanners: live.AnnouncementBanners,
			CodernautsEnabled:   live.CodernautsEnabled,
		}
		if !assert.ObjectsAreEqual(want, got) {
			return fmt.Errorf("appearance in Coder is %+v, want %+v", got, want)
		}
		return nil
	}
}

func TestAccAppearanceResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "appearance_acc", integration.UseLicense)
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	hasCodernauts := semver.Compare(buildInfo.CanonicalVersion(), "v"+appearanceCodernautsMinVersion) >= 0

	config := func(settings string) string {
		return testAppearanceConfig(client.URL.String(), client.SessionToken(), settings)
	}
	setLive := func(appearance codersdk.UpdateAppearanceConfig) func() {
		return func() { require.NoError(t, client.UpdateAppearance(ctx, appearance)) }
	}
	updatesInPlace := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction(appearanceResourceAddr, plancheck.ResourceActionUpdate),
	}}

	first := codersdk.BannerConfig{Enabled: true, Message: "First", BackgroundColor: "#00ff00"}
	second := codersdk.BannerConfig{Enabled: true, Message: "Second", BackgroundColor: "#ABCDEF"}
	secondDisabled := second
	secondDisabled.Enabled = false
	dashboard := codersdk.BannerConfig{Enabled: true, Message: "From the dashboard", BackgroundColor: "#ff0000"}

	const (
		name         = "application_name = \"Example\"\n"
		logo         = "logo_url = \"https://example.com/logo.svg\"\n"
		firstBanner  = `{ message = "First", background_color = "#00ff00" }`
		secondBanner = `{ message = "Second", background_color = "#ABCDEF" }`
		reordered    = `announcement_banners = [
  { message = "Second", background_color = "#ABCDEF", enabled = false },
  ` + firstBanner + `,
]
`
		ignoreBanners = "lifecycle { ignore_changes = [announcement_banners] }\n"
	)

	created := codersdk.UpdateAppearanceConfig{
		ApplicationName:     "Example",
		LogoURL:             "https://example.com/logo.svg",
		AnnouncementBanners: []codersdk.BannerConfig{first, second},
	}
	updated := created
	updated.AnnouncementBanners = []codersdk.BannerConfig{secondDisabled, first}
	bannerRemoved := updated
	bannerRemoved.AnnouncementBanners = []codersdk.BannerConfig{first}
	unnamed := updated
	unnamed.ApplicationName = ""
	bannersChanged := unnamed
	bannersChanged.AnnouncementBanners = []codersdk.BannerConfig{dashboard}
	renamed := bannersChanged
	renamed.ApplicationName = "Example"
	withCodernauts := renamed
	withCodernauts.CodernautsEnabled = true

	setLive(codersdk.UpdateAppearanceConfig{
		ApplicationName:     "Old",
		AnnouncementBanners: []codersdk.BannerConfig{dashboard},
	})()

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: checkAppearance(ctx, client, codersdk.UpdateAppearanceConfig{
			AnnouncementBanners: []codersdk.BannerConfig{},
			CodernautsEnabled:   hasCodernauts,
		}),
		Steps: []resource.TestStep{
			{
				Config: config(name + logo + "announcement_banners = [" + firstBanner + ", " + secondBanner + "]"),
				Check:  checkAppearance(ctx, client, created),
			},
			{
				ResourceName:                         appearanceResourceAddr,
				ImportState:                          true,
				ImportStateId:                        appearanceImportID,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "application_name",
			},
			{
				Config:           config(name + logo + reordered),
				ConfigPlanChecks: updatesInPlace,
				Check:            checkAppearance(ctx, client, updated),
			},
			{
				PreConfig:        setLive(bannerRemoved),
				Config:           config(name + logo + reordered),
				ConfigPlanChecks: updatesInPlace,
				Check:            checkAppearance(ctx, client, updated),
			},
			{
				Config: config(logo + reordered),
				Check:  checkAppearance(ctx, client, unnamed),
			},
			{
				PreConfig: setLive(bannersChanged),
				Config:    config(name + logo + reordered + ignoreBanners),
				Check:     checkAppearance(ctx, client, renamed),
			},
			{
				SkipFunc: func() (bool, error) { return !hasCodernauts, nil },
				Config:   config(name + logo + reordered + ignoreBanners + "codernauts_enabled = true"),
				Check:    checkAppearance(ctx, client, withCodernauts),
			},
			{
				SkipFunc:    func() (bool, error) { return hasCodernauts, nil },
				Config:      config(name + logo + reordered + ignoreBanners + "codernauts_enabled = true"),
				ExpectError: regexp.MustCompile(regexp.QuoteMeta(appearanceCodernautsMinVersion)),
			},
		},
	})

	for _, color := range []string{"#00ff00", "#ABCDEF", "", "00ff00", "#0f0", "#00ff0g", "#00ff0000", "#00ff00\n", "green"} {
		t.Run(fmt.Sprintf("color %q", color), func(t *testing.T) {
			step := resource.TestStep{
				Config:             config(fmt.Sprintf("announcement_banners = [{ message = \"Text\", background_color = %q }]", color)),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			}
			err := client.UpdateAppearance(ctx, codersdk.UpdateAppearanceConfig{
				AnnouncementBanners: []codersdk.BannerConfig{{Message: "Text", BackgroundColor: color}},
			})
			if err != nil {
				var sdkErr *codersdk.Error
				require.True(t, errors.As(err, &sdkErr), err)
				require.Equal(t, http.StatusBadRequest, sdkErr.StatusCode())
				step.ExpectNonEmptyPlan = false
				step.ExpectError = regexp.MustCompile("Invalid Attribute Value Match")
			}
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

// fakeAppearance hides the stored values from a GET without a license, as
// Coder does.
type fakeAppearance struct {
	*httptest.Server
	mu         sync.Mutex
	stored     codersdk.AppearanceConfig
	unlicensed bool
	failing    bool
	puts       int
}

func newFakeAppearance(t *testing.T, stored codersdk.AppearanceConfig) *fakeAppearance {
	t.Helper()
	mock := newMockServer(nil)
	t.Cleanup(mock.Close)
	f := &fakeAppearance{stored: stored}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v2/entitlements":
			writeJSON(w, http.StatusOK, codersdk.Entitlements{Features: map[codersdk.FeatureName]codersdk.Feature{
				codersdk.FeatureAppearance: {Enabled: !f.unlicensed},
			}})
		case r.URL.Path != "/api/v2/appearance":
			mock.Config.Handler.ServeHTTP(w, r)
		case f.failing:
			writeJSON(w, http.StatusInternalServerError, codersdk.Response{Message: "Internal error."})
		case r.Method == http.MethodPut:
			f.puts++
			f.stored = codersdk.AppearanceConfig{}
			_ = json.NewDecoder(r.Body).Decode(&f.stored)
			writeJSON(w, http.StatusOK, f.stored)
		case f.unlicensed:
			writeJSON(w, http.StatusOK, codersdk.AppearanceConfig{})
		default:
			writeJSON(w, http.StatusOK, f.stored)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAppearance) setUnlicensed(unlicensed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unlicensed = unlicensed
}

func TestAccAppearanceResourceUnlicensed(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	srv := newFakeAppearance(t, codersdk.AppearanceConfig{CodernautsEnabled: true})
	srv.setUnlicensed(true)
	config := testAppearanceConfig(srv.URL, "test-token", `application_name = "Example"`)
	inState := []statecheck.StateCheck{
		statecheck.ExpectKnownValue(appearanceResourceAddr, tfjsonpath.New("application_name"), knownvalue.StringExact("Example")),
		statecheck.ExpectKnownValue(appearanceResourceAddr, tfjsonpath.New("codernauts_enabled"), knownvalue.Bool(true)),
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      config,
				ExpectError: regexp.MustCompile("Feature not enabled"),
			},
			{
				PreConfig: func() {
					assert.Zero(t, srv.puts)
					srv.setUnlicensed(false)
				},
				Config:            config,
				ConfigStateChecks: inState,
			},
			{
				PreConfig: func() { srv.setUnlicensed(true) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: inState,
			},
		},
	})
}

func TestAppearanceModifyPlan(t *testing.T) {
	t.Parallel()

	schemaResp := &fwresource.SchemaResponse{}
	NewAppearanceResource().Schema(t.Context(), fwresource.SchemaRequest{}, schemaResp)
	raw := func(t *testing.T, model *AppearanceResourceModel) tftypes.Value {
		t.Helper()
		if model == nil {
			return tftypes.NewValue(schemaResp.Schema.Type().TerraformType(t.Context()), nil)
		}
		plan := tfsdk.Plan{Schema: schemaResp.Schema}
		require.Empty(t, plan.Set(t.Context(), model))
		return plan.Raw
	}

	banners := func(messages ...types.String) types.List {
		values := []attr.Value{}
		for _, message := range messages {
			values = append(values, types.ObjectValueMust(appearanceBannerType.AttrTypes, map[string]attr.Value{
				"message":          message,
				"background_color": types.StringValue("#00ff00"),
				"enabled":          types.BoolValue(true),
			}))
		}
		return types.ListValueMust(appearanceBannerType, values)
	}
	live := codersdk.AppearanceConfig{
		ApplicationName: "Old",
		LogoURL:         "https://example.com/old.svg",
		AnnouncementBanners: []codersdk.BannerConfig{
			{Enabled: true, Message: "First", BackgroundColor: "#00ff00"},
			{Enabled: true, Message: "Second", BackgroundColor: "#00ff00"},
		},
	}
	same := &AppearanceResourceModel{
		ApplicationName:     types.StringValue("Old"),
		LogoURL:             types.StringValue("https://example.com/old.svg"),
		AnnouncementBanners: banners(types.StringValue("First"), types.StringValue("Second")),
		CodernautsEnabled:   types.BoolValue(false),
	}
	other := &AppearanceResourceModel{
		ApplicationName:     types.StringValue("New"),
		AnnouncementBanners: banners(),
		CodernautsEnabled:   types.BoolValue(true),
	}
	unknownChild := *same
	unknownChild.AnnouncementBanners = banners(types.StringUnknown())

	for name, tc := range map[string]struct {
		live            codersdk.AppearanceConfig
		unlicensed      bool
		failing         bool
		state, plan     *AppearanceResourceModel
		wantOverwritten string
	}{
		"create with other values": {
			live: live,
			plan: other,
			wantOverwritten: "application_name: \"Old\" -> \"New\"\n" +
				"logo_url: \"https://example.com/old.svg\" -> null\n" +
				"announcement_banners: the 2 current banners will be replaced\n" +
				"codernauts_enabled: false -> true",
		},
		"create with the live values": {live: live, plan: same},
		"nothing to lose":             {plan: same},
		"no license":                  {live: live, plan: other, unlicensed: true},
		"lookup fails":                {live: live, plan: other, failing: true},
		"destroy":                     {live: live, state: same},
		"update":                      {live: live, state: same, plan: other},
		"unknown values": {
			live: live,
			plan: &AppearanceResourceModel{
				ApplicationName:     types.StringUnknown(),
				LogoURL:             types.StringUnknown(),
				AnnouncementBanners: types.ListUnknown(appearanceBannerType),
				CodernautsEnabled:   types.BoolUnknown(),
			},
		},
		"unknown banner child": {live: live, plan: &unknownChild},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := newFakeAppearance(t, tc.live)
			srv.failing = tc.failing
			serverURL, err := url.Parse(srv.URL)
			require.NoError(t, err)
			data := &CoderdProviderData{Client: codersdk.New(serverURL)}
			// The server still returns the values, so only the license check
			// can keep the warning away.
			data.SetFeatures(map[codersdk.FeatureName]codersdk.Feature{codersdk.FeatureAppearance: {Enabled: !tc.unlicensed}})

			resp := &fwresource.ModifyPlanResponse{}
			(&AppearanceResource{data}).ModifyPlan(t.Context(), fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: schemaResp.Schema, Raw: raw(t, tc.plan)},
				State: tfsdk.State{Schema: schemaResp.Schema, Raw: raw(t, tc.state)},
			}, resp)

			if tc.wantOverwritten == "" {
				assert.Empty(t, resp.Diagnostics)
			} else if assert.Len(t, resp.Diagnostics, 1) {
				assert.Equal(t, "Overwriting existing settings", resp.Diagnostics[0].Summary())
				assert.Contains(t, resp.Diagnostics[0].Detail(), "\n\n"+tc.wantOverwritten+"\n\n")
				assert.Contains(t, resp.Diagnostics[0].Detail(), "terraform import coderd_appearance.<name> appearance")
			}
		})
	}
}
