package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

const (
	oauth2AppAddr    = "coderd_oauth2_provider_app.test"
	oauth2SecretAddr = "coderd_oauth2_provider_app_secret.test"
)

func testOAuth2ProviderAppConfig(url, token, appAttributes, appID string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_oauth2_provider_app" "test" {
%s
}

resource "coderd_oauth2_provider_app_secret" "test" {
  app_id = %s

  lifecycle {
    create_before_destroy = true
  }
}
`, url, token, appAttributes, appID)
}

func TestAccOAuth2ProviderAppResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "oauth2_provider_app_acc", integration.EnableOAuth2Provider)
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+oauth2ProviderAppMinVersion) < 0 {
		t.Skipf("OAuth2 apps require Coder %s or later", oauth2ProviderAppMinVersion)
	}

	t.Run("Lifecycle", func(t *testing.T) {
		config := func(appAttributes string) string {
			return testOAuth2ProviderAppConfig(client.URL.String(), client.SessionToken(), appAttributes, oauth2AppAddr+".id")
		}
		minimal := config(`
  name          = "My App"
  redirect_uris = ["https://a.example.com/cb", "https://b.example.com/cb"]`)
		full := config(`
  name          = "My Renamed App"
  redirect_uris = ["https://b.example.com/cb", "https://a.example.com/cb"]
  icon          = "/icon/coder.svg"
  scopes        = ["workspace:ssh", "coder:workspaces.access"]`)

		onlyApp := func() (codersdk.OAuth2ProviderApp, error) {
			apps, err := client.OAuth2ProviderApps(ctx, codersdk.OAuth2ProviderAppFilter{})
			if err == nil && len(apps) != 1 {
				err = fmt.Errorf("Coder has the apps %+v, want one", apps)
			}
			if err != nil {
				return codersdk.OAuth2ProviderApp{}, err
			}
			return apps[0], nil
		}
		var unmanagedSecret uuid.UUID
		// check fails unless Coder has one app, equal to want, with one secret
		// next to unmanagedSecret, and the state has the ID of the app, and
		// the ID and the end of the secret.
		check := func(want codersdk.OAuth2ProviderApp) resource.TestCheckFunc {
			return func(s *terraform.State) error {
				app, err := onlyApp()
				if err != nil {
					return err
				}
				got := codersdk.OAuth2ProviderApp{Name: app.Name, RedirectURIs: app.RedirectURIs, Icon: app.Icon, Scope: app.Scope}
				if !reflect.DeepEqual(got, want) {
					return fmt.Errorf("Coder has the app %+v, want %+v", got, want)
				}
				secrets, err := client.OAuth2ProviderAppSecrets(ctx, app.ID)
				if err != nil {
					return err
				}
				managed := slices.DeleteFunc(slices.Clone(secrets), func(secret codersdk.OAuth2ProviderAppSecret) bool { return secret.ID == unmanagedSecret })
				if len(managed) != 1 || (unmanagedSecret != uuid.Nil && len(secrets) != 2) {
					return fmt.Errorf("Coder has the secrets %+v, want one next to %q", secrets, unmanagedSecret)
				}
				return resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(oauth2AppAddr, "id", app.ID.String()),
					resource.TestCheckResourceAttr(oauth2SecretAddr, "id", managed[0].ID.String()),
					resource.TestMatchResourceAttr(oauth2SecretAddr, "client_secret", regexp.MustCompile(".+"+regexp.QuoteMeta(managed[0].ClientSecretTruncated)+"$")),
				)(s)
			}
		}
		fullApp := codersdk.OAuth2ProviderApp{
			Name:         "My Renamed App",
			RedirectURIs: []string{"https://b.example.com/cb", "https://a.example.com/cb"},
			Icon:         "/icon/coder.svg",
			Scope:        "coder:workspaces.access workspace:ssh",
		}
		minimalApp := codersdk.OAuth2ProviderApp{
			Name:         "My App",
			RedirectURIs: []string{"https://a.example.com/cb", "https://b.example.com/cb"},
		}
		expect := func(app, secret plancheck.ResourceActionType) resource.ConfigPlanChecks {
			return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(oauth2AppAddr, app),
				plancheck.ExpectResourceAction(oauth2SecretAddr, secret),
			}}
		}

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			CheckDestroy: func(*terraform.State) error {
				apps, err := client.OAuth2ProviderApps(ctx, codersdk.OAuth2ProviderAppFilter{})
				if err == nil && len(apps) > 0 {
					err = fmt.Errorf("apps in Coder after the destroy: %+v", apps)
				}
				return err
			},
			Steps: []resource.TestStep{
				{
					Config: minimal,
					Check:  check(minimalApp),
				},
				{
					Config:      strings.Replace(full, "workspace:ssh", "workspace:sssh", 1),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(`(?s)Unknown Scope.*"workspace:sssh"`),
				},
				{
					Config:           full,
					ConfigPlanChecks: expect(plancheck.ResourceActionUpdate, plancheck.ResourceActionNoop),
					Check:            check(fullApp),
				},
				{
					ResourceName:      oauth2AppAddr,
					ImportState:       true,
					ImportStateVerify: true,
				},
				{
					Config:           minimal,
					ConfigPlanChecks: expect(plancheck.ResourceActionUpdate, plancheck.ResourceActionNoop),
					Check:            check(minimalApp),
				},
				{
					// Spaces are a list without names, which grants nothing.
					PreConfig: func() {
						app, err := onlyApp()
						require.NoError(t, err)
						_, err = client.PutOAuth2ProviderApp(ctx, app.ID, codersdk.PutOAuth2ProviderAppRequest{Name: app.Name, Scope: new(" ")})
						require.NoError(t, err, "store a scope without names")
					},
					Config:           minimal,
					ConfigPlanChecks: expect(plancheck.ResourceActionUpdate, plancheck.ResourceActionNoop),
					Check:            check(minimalApp),
				},
				{
					PreConfig: func() {
						app, err := onlyApp()
						require.NoError(t, err)
						secret, err := client.PostOAuth2ProviderAppSecret(ctx, app.ID)
						require.NoError(t, err, "create a secret outside Terraform")
						unmanagedSecret = secret.ID
					},
					Taint:            []string{oauth2SecretAddr},
					Config:           minimal,
					ConfigPlanChecks: expect(plancheck.ResourceActionNoop, plancheck.ResourceActionCreateBeforeDestroy),
					Check:            check(minimalApp),
				},
				{
					PreConfig: func() {
						app, err := onlyApp()
						require.NoError(t, err)
						secrets, err := client.OAuth2ProviderAppSecrets(ctx, app.ID)
						require.NoError(t, err)
						for _, secret := range secrets {
							require.NoError(t, client.DeleteOAuth2ProviderAppSecret(ctx, app.ID, secret.ID), "delete the secret outside Terraform")
						}
						unmanagedSecret = uuid.Nil
					},
					Config:           minimal,
					ConfigPlanChecks: expect(plancheck.ResourceActionNoop, plancheck.ResourceActionCreate),
					Check:            check(minimalApp),
				},
				{
					PreConfig: func() {
						app, err := onlyApp()
						require.NoError(t, err)
						require.NoError(t, client.DeleteOAuth2ProviderApp(ctx, app.ID), "delete the app outside Terraform")
					},
					Config:           minimal,
					ConfigPlanChecks: expect(plancheck.ResourceActionCreate, plancheck.ResourceActionCreate),
					Check:            check(minimalApp),
				},
			},
		})
	})

	// The provider must refuse an app exactly when Coder refuses it, or stores
	// something else than it was sent.
	t.Run("Rules", func(t *testing.T) {
		schemaResp := &fwresource.SchemaResponse{}
		NewOAuth2ProviderAppResource().Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
		configType := schemaResp.Schema.Type().TerraformType(ctx)
		server, err := testAccProtoV6ProviderFactories["coderd"]()
		require.NoError(t, err)

		type sample struct {
			name, icon   string
			uris, scopes []string
		}
		uris := []string{"https://a.example.com/cb"}
		manyURIs := make([]string, codersdk.OAuth2RedirectURIsMaxCount+1)
		for i := range manyURIs {
			manyURIs[i] = fmt.Sprintf("https://%d.example.com", i)
		}
		manyScopes := make([]string, codersdk.OAuth2ScopeListMaxNames+1)
		for i := range manyScopes {
			manyScopes[i] = fmt.Sprintf("workspace:%d", i)
		}
		samples := []sample{
			{name: "app", uris: []string{}},
			{name: "app", uris: manyURIs},
			{name: "app", uris: manyURIs[1:]},
			{name: "app", uris: []string{uris[0], uris[0]}},
			{name: "app", uris: uris, icon: strings.Repeat("a", 256)},
			{name: "app", uris: uris, icon: strings.Repeat("a", 257)},
			{name: "app", uris: uris, scopes: manyScopes},
			{name: "app", uris: uris, scopes: manyScopes[1:]},
			{name: "app", uris: uris, scopes: []string{"coder:all workspace:ssh"}},
			{name: "app", uris: uris, scopes: []string{""}},
		}
		for _, name := range []string{"My App", strings.Repeat("a", 64), strings.Repeat("a", 65), strings.Repeat("é", 33), "", " a", "a "} {
			samples = append(samples, sample{name: name, uris: uris})
		}
		for _, uri := range []string{
			"https://a.example.com", "http://localhost", "http://app.localhost", "http://a.example.com",
			"myapp://cb", "mailto:a@b.c", "javascript:alert(1)", "urn:ietf:wg:oauth:2.0:oob", "urn:ietf:wg:oauth:2.0:oob#",
			"https://a.example.com/cb#a", "https://a.example.com/" + strings.Repeat("a", 2049-len("https://a.example.com/")),
			"/relative", "not a url", "",
		} {
			samples = append(samples, sample{name: "app", uris: []string{uri}})
		}

		for _, s := range samples {
			app, serverErr := client.PostOAuth2ProviderApp(ctx, codersdk.PostOAuth2ProviderAppRequest{
				Name: s.name, RedirectURIs: s.uris, Icon: s.icon, Scope: strings.Join(s.scopes, " "),
			})
			stored := serverErr == nil && slices.Equal(app.RedirectURIs, s.uris) && slices.Equal(strings.Fields(app.Scope), s.scopes)

			values := map[string]tftypes.Value{
				"id":            tftypes.NewValue(tftypes.String, nil),
				"name":          tftypes.NewValue(tftypes.String, s.name),
				"redirect_uris": testStringsValue(tftypes.List{ElementType: tftypes.String}, s.uris),
				"icon":          tftypes.NewValue(tftypes.String, nil),
				"scopes":        tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, nil),
			}
			if s.icon != "" {
				values["icon"] = tftypes.NewValue(tftypes.String, s.icon)
			}
			if s.scopes != nil {
				values["scopes"] = testStringsValue(tftypes.Set{ElementType: tftypes.String}, s.scopes)
			}
			config, err := tfprotov6.NewDynamicValue(configType, tftypes.NewValue(configType, values))
			require.NoError(t, err)
			resp, err := server.ValidateResourceConfig(ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: "coderd_oauth2_provider_app", Config: &config})
			require.NoError(t, err)
			assert.Equal(t, stored, len(resp.Diagnostics) == 0, "sample %+v: Coder answers %+v, %v", s, app, serverErr)
		}
	})
}

func testStringsValue(typ tftypes.Type, elements []string) tftypes.Value {
	values := make([]tftypes.Value, 0, len(elements))
	for _, element := range elements {
		values = append(values, tftypes.NewValue(tftypes.String, element))
	}
	return tftypes.NewValue(typ, values)
}

// A 404 does not prove that an app or a secret is gone.
func TestAccOAuth2ProviderAppResourceNotFound(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	const (
		providerOn = iota
		providerOff
		providerOffAtDelete
		deleteForbidden
	)
	const appsPath = "/api/v2/oauth2-provider/apps"
	app := codersdk.OAuth2ProviderApp{ID: uuid.New(), Name: "app", RedirectURIs: []string{"https://a.example.com"}}
	secretID := uuid.New()
	var mode atomic.Int32
	mock := newMockServer(nil)
	defer mock.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, appsPath) {
			mock.Config.Handler.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodDelete {
			mode.CompareAndSwap(providerOffAtDelete, providerOff)
		}
		switch route := r.Method + strings.TrimPrefix(r.URL.Path, appsPath); {
		case mode.Load() == providerOff || (r.Method == http.MethodDelete && mode.Load() == deleteForbidden):
			writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Route not found."})
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case route == "GET":
			writeJSON(w, http.StatusOK, []codersdk.OAuth2ProviderApp{app})
		case route == "POST":
			writeJSON(w, http.StatusCreated, app)
		case route == "GET/"+app.ID.String():
			writeJSON(w, http.StatusOK, app)
		case route == "POST/"+app.ID.String()+"/secrets":
			writeJSON(w, http.StatusCreated, codersdk.OAuth2ProviderAppSecretFull{ID: secretID, ClientSecretFull: "secret"})
		case route == "GET/"+app.ID.String()+"/secrets":
			writeJSON(w, http.StatusOK, []codersdk.OAuth2ProviderAppSecret{{ID: secretID}})
		default:
			t.Errorf("unexpected request %s", route)
		}
	}))
	defer srv.Close()

	// The secret does not refer to the app resource, so that Terraform reads
	// and deletes both, also if one fails.
	config := testOAuth2ProviderAppConfig(srv.URL, "test-token", `
  name          = "app"
  redirect_uris = ["https://a.example.com"]`, fmt.Sprintf("%q", app.ID))
	bothFail := regexp.MustCompile(`(?s)(Not Found, Insufficient Permissions, or OAuth2 Provider Disabled.*CODER_OAUTH2_PROVIDER_ENABLE.*){2}`)
	bothStay := resource.TestStep{
		PreConfig: func() { mode.Store(providerOn) },
		Config:    config,
		PlanOnly:  true,
	}
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig:   func() { mode.Store(providerOff) },
				Config:      config,
				PlanOnly:    true,
				ExpectError: bothFail,
			},
			bothStay,
			{
				PreConfig:   func() { mode.Store(providerOffAtDelete) },
				Config:      config,
				Destroy:     true,
				ExpectError: bothFail,
			},
			bothStay,
			{
				PreConfig:   func() { mode.Store(deleteForbidden) },
				Config:      config,
				Destroy:     true,
				ExpectError: bothFail,
			},
			bothStay,
		},
	})
}

func TestAccOAuth2ProviderAppResourceUnknownValues(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	mock := newMockServer(nil)
	defer mock.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/scopes" {
			writeJSON(w, http.StatusOK, codersdk.ExternalAPIKeyScopes{External: []codersdk.APIKeyScope{"coder:all"}})
			return
		}
		mock.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	config := func(redirectURIs, scopes string) string {
		return testOAuth2ProviderAppConfig(srv.URL, "test-token", fmt.Sprintf(`
  name          = "app"
  redirect_uris = %s
  scopes        = %s`, redirectURIs, scopes), oauth2AppAddr+".id") + `
resource "terraform_data" "unknown" {
  input = "a"
}
`
	}
	const unknown = "terraform_data.unknown.output"
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             config("["+unknown+"]", "toset(["+unknown+"])"),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config:             config("split(\",\", "+unknown+")", "toset(split(\",\", "+unknown+"))"),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config:      config(`["https://a.example.com"]`, "["+unknown+`, "coder:all", "wrong"]`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)does not have the scope\s+"wrong"`),
			},
		},
	})
}
