package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

const aiGatewayKeyResourceAddr = "coderd_ai_gateway_key.test"

func testAIGatewayKeyConfig(url, token, name string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_ai_gateway_key" "test" {
  name = %q

  lifecycle {
    create_before_destroy = true
  }
}
`, url, token, name)
}

func TestAccAIGatewayKeyResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "ai_gateway_key_acc", integration.UseLicense)
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+aiGatewayKeyMinVersion) < 0 {
		t.Skipf("AI Gateway keys require Coder %s or later", aiGatewayKeyMinVersion)
	}

	t.Run("Lifecycle", func(t *testing.T) {
		config := func(name string) string {
			return testAIGatewayKeyConfig(client.URL.String(), client.SessionToken(), name)
		}
		// checkOnlyKey fails unless Coder has one key, and the state has its
		// name, ID and secret.
		checkOnlyKey := func(name string) resource.TestCheckFunc {
			return func(s *terraform.State) error {
				keys, err := client.ListAIGatewayKeys(ctx)
				if err != nil {
					return err
				}
				if len(keys) != 1 || keys[0].Name != name {
					return fmt.Errorf("keys in Coder are %+v, want only %q", keys, name)
				}
				return resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(aiGatewayKeyResourceAddr, "id", keys[0].ID.String()),
					resource.TestMatchResourceAttr(aiGatewayKeyResourceAddr, "key", regexp.MustCompile("^"+regexp.QuoteMeta(keys[0].KeyPrefix)+".+")),
				)(s)
			}
		}
		expect := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
			return resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(aiGatewayKeyResourceAddr, action)},
			}
		}

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			CheckDestroy: func(*terraform.State) error {
				keys, err := client.ListAIGatewayKeys(ctx)
				if err == nil && len(keys) > 0 {
					err = fmt.Errorf("keys in Coder after the destroy: %+v", keys)
				}
				return err
			},
			Steps: []resource.TestStep{
				{
					Config: config("standalone-1"),
					Check:  checkOnlyKey("standalone-1"),
				},
				{
					Config:           config("standalone-2"),
					ConfigPlanChecks: expect(plancheck.ResourceActionCreateBeforeDestroy),
					Check:            checkOnlyKey("standalone-2"),
				},
				{
					PreConfig: func() {
						keys, err := client.ListAIGatewayKeys(ctx)
						require.NoError(t, err)
						require.Len(t, keys, 1)
						require.NoError(t, client.DeleteAIGatewayKey(ctx, keys[0].ID), "delete the key outside Terraform")
					},
					Config:           config("standalone-2"),
					ConfigPlanChecks: expect(plancheck.ResourceActionCreate),
					Check:            checkOnlyKey("standalone-2"),
				},
			},
		})
	})

	t.Run("NameRules", func(t *testing.T) {
		schemaResp := &fwresource.SchemaResponse{}
		NewAIGatewayKeyResource().Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
		attribute, ok := schemaResp.Schema.Attributes["name"].(schema.StringAttribute)
		require.True(t, ok)

		for _, name := range []string{
			"1", "new", strings.Repeat("a", 64),
			"", strings.Repeat("a", 65), "New", "a b", "a_b", "-a", "a-", "a--b", "é",
		} {
			key, serverErr := client.CreateAIGatewayKey(ctx, codersdk.CreateAIGatewayKeyRequest{Name: name})
			if serverErr == nil {
				require.NoError(t, client.DeleteAIGatewayKey(ctx, key.ID), "delete key %q", name)
			} else {
				var apiErr *codersdk.Error
				require.ErrorAs(t, serverErr, &apiErr)
				require.Equal(t, http.StatusBadRequest, apiErr.StatusCode(), "Coder must refuse the name %q itself, got: %s", name, serverErr)
			}

			resp := &validator.StringResponse{}
			for _, v := range attribute.Validators {
				v.ValidateString(ctx, validator.StringRequest{Path: path.Root("name"), ConfigValue: types.StringValue(name)}, resp)
			}
			assert.Equal(t, serverErr != nil, resp.Diagnostics.HasError(),
				"name %q: Coder answers %v, the provider answers %v", name, serverErr, resp.Diagnostics)
		}
	})
}

func TestAccAIGatewayKeyResourceNotFound(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	const keysPath = "/api/v2/ai-gateway/keys"
	key := codersdk.CreateAIGatewayKeyResponse{ID: uuid.New(), Name: "standalone", Key: "secret"}
	var unsupported atomic.Bool
	mock := newMockServer(nil)
	defer mock.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v2/entitlements":
			writeJSON(w, http.StatusOK, codersdk.Entitlements{
				Features: map[codersdk.FeatureName]codersdk.Feature{codersdk.FeatureAIBridge: {Enabled: true}},
			})
		case !strings.HasPrefix(r.URL.Path, keysPath):
			mock.Config.Handler.ServeHTTP(w, r)
		case unsupported.Load() || r.Method == http.MethodDelete:
			writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Route not found."})
		case r.Method == http.MethodPost:
			writeJSON(w, http.StatusCreated, key)
		default:
			writeJSON(w, http.StatusOK, []codersdk.AIGatewayKey{{ID: key.ID, Name: key.Name}})
		}
	}))
	defer srv.Close()

	config := testAIGatewayKeyConfig(srv.URL, "test-token", key.Name)
	namesVersion := regexp.MustCompile(`(?s)Unsupported Coder Version.*` + regexp.QuoteMeta(aiGatewayKeyMinVersion))
	// The destroy at the end gets a 404 from the DELETE.
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				PreConfig:   func() { unsupported.Store(true) },
				Config:      config,
				ExpectError: namesVersion,
			},
			{
				PreConfig: func() { unsupported.Store(false) },
				Config:    config,
			},
			{
				PreConfig:   func() { unsupported.Store(true) },
				Config:      config,
				PlanOnly:    true,
				ExpectError: namesVersion,
			},
			{
				PreConfig: func() { unsupported.Store(false) },
				Config:    config,
				PlanOnly:  true,
			},
		},
	})
}
