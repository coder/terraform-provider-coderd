package provider

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"text/template"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/require"
)

// Happy path: current version of Coder, necessary experiments
// enabled.  All checks should pass, including the experimental ones.
func TestAccOrganizationDataSource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "org_data_acc", integration.CoderExperiments("workspace-sharing"))
	firstUser, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)

	runOrganizationDataSourceTests(t, client, &firstUser, true)
}

// Current version of Coder, no experiments enabled. Perform all
// checks except the experimental ones (workspace sharing).
func TestAccOrganizationDataSourceNoExperiments(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "org_data_acc_noexp")
	firstUser, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)

	runOrganizationDataSourceTests(t, client, &firstUser, false)
}

// Older version of coder (doesn't have the experiments). Perform all
// checks except the experimental ones.
func TestAccOrganizationDataSourceBackwardCompatibility(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "org_data_acc_back", integration.CoderVersion("v2.29.5"))
	firstUser, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)

	runOrganizationDataSourceTests(t, client, &firstUser, false)
}

func TestAccOrganizationDataSourceSyncSettings(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "org_data_sync_acc")
	orgID := accDefaultOrganizationID(ctx, t, client)

	_, err := client.PatchGroupIDPSyncSettings(ctx, orgID.String(), codersdk.GroupSyncSettings{
		Field:             "groups",
		RegexFilter:       regexp.MustCompile("^dev-"),
		AutoCreateMissing: true,
		// The Everyone group has the ID of its organization.
		Mapping: map[string][]uuid.UUID{"dev-all": {orgID}},
	})
	require.NoError(t, err, "set group sync")
	_, err = client.PatchRoleIDPSyncSettings(ctx, orgID.String(), codersdk.RoleSyncSettings{
		Field:   "roles",
		Mapping: map[string][]string{"leads": {"organization-admin", "organization-auditor"}},
	})
	require.NoError(t, err, "set role sync")
	_, err = client.PatchOrganizationIDPSyncSettings(ctx, codersdk.OrganizationSyncSettings{
		Field: "organizations",
		Mapping: map[string][]uuid.UUID{
			"engineering": {uuid.New(), orgID},
			"platform":    {orgID},
			"sales":       {uuid.New()},
		},
	})
	require.NoError(t, err, "set organization sync")

	step := func(token string, orgSync, groupSync, roleSync knownvalue.Check) resource.TestStep {
		return resource.TestStep{
			Config: testAccOrganizationDataSourceConfig{
				URL:   client.URL.String(),
				Token: token,
				ID:    new(orgID.String()),
			}.String(t),
			ConfigStateChecks: organizationDataSourceStateChecks(map[string]knownvalue.Check{
				"display_name":        knownvalue.StringExact("Coder"),
				"org_sync_idp_groups": orgSync,
				"group_sync":          groupSync,
				"role_sync":           roleSync,
			}),
		}
	}
	userToken := func(username string, orgRoles ...string) string {
		const password = "SomeSecurePassword!"
		user, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
			Email:           username + "@coder.com",
			Username:        username,
			Password:        password,
			UserLoginType:   codersdk.LoginTypePassword,
			OrganizationIDs: []uuid.UUID{orgID},
		})
		require.NoError(t, err, "create %s", username)
		_, err = client.UpdateOrganizationMemberRoles(ctx, orgID, username, codersdk.UpdateRoles{Roles: orgRoles})
		require.NoError(t, err, "set the organization roles of %s", username)
		return accSessionToken(ctx, t, client, user.Email, password)
	}
	groupSync := knownvalue.ObjectExact(map[string]knownvalue.Check{
		"field":               knownvalue.StringExact("groups"),
		"regex_filter":        knownvalue.StringExact("^dev-"),
		"auto_create_missing": knownvalue.Bool(true),
		"mapping": knownvalue.MapExact(map[string]knownvalue.Check{
			"dev-all": knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact(orgID.String())}),
		}),
	})
	roleSync := knownvalue.ObjectExact(map[string]knownvalue.Check{
		"field": knownvalue.StringExact("roles"),
		"mapping": knownvalue.MapExact(map[string]knownvalue.Check{
			"leads": knownvalue.ListExact([]knownvalue.Check{
				knownvalue.StringExact("organization-admin"),
				knownvalue.StringExact("organization-auditor"),
			}),
		}),
	})
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			step(client.SessionToken(), knownvalue.SetExact([]knownvalue.Check{
				knownvalue.StringExact("engineering"),
				knownvalue.StringExact("platform"),
			}), groupSync, roleSync),
			step(userToken("org-admin", codersdk.RoleOrganizationAdmin), knownvalue.Null(), groupSync, roleSync),
			step(userToken("member"), knownvalue.Null(), knownvalue.Null(), knownvalue.Null()),
		},
	})
}

// A real Coder answers group sync and role sync alike, because both need the
// same permission, so only a fake one shows that each is read on its own.
func TestAccOrganizationDataSourceSyncSettingsErrors(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	var orgSyncStatus atomic.Int64
	orgSyncStatus.Store(http.StatusNotFound)
	mock := newMockServer(nil)
	defer mock.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path.Base(r.URL.Path) {
		case "organization":
			writeJSON(w, int(orgSyncStatus.Load()), codersdk.Response{Message: "No organization sync."})
		case "groups":
			writeJSON(w, http.StatusForbidden, codersdk.Response{Message: "Forbidden."})
		case "roles":
			writeJSON(w, http.StatusOK, codersdk.RoleSyncSettings{Field: "roles"})
		case "members":
			writeJSON(w, http.StatusOK, []codersdk.OrganizationMemberWithUserData{})
		default:
			mock.Config.Handler.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()

	config := testAccOrganizationDataSourceConfig{
		URL:   srv.URL,
		Token: "test-token",
		ID:    new("00000000-0000-0000-0000-000000000001"),
	}.String(t)
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				ConfigStateChecks: organizationDataSourceStateChecks(map[string]knownvalue.Check{
					"org_sync_idp_groups": knownvalue.Null(),
					"group_sync":          knownvalue.Null(),
					"role_sync": knownvalue.ObjectExact(map[string]knownvalue.Check{
						"field":   knownvalue.StringExact("roles"),
						"mapping": knownvalue.MapExact(map[string]knownvalue.Check{}),
					}),
				}),
			},
			{
				PreConfig:   func() { orgSyncStatus.Store(http.StatusInternalServerError) },
				Config:      config,
				ExpectError: regexp.MustCompile("Unable to get organization sync settings"),
			},
		},
	})
}

func organizationDataSourceStateChecks(want map[string]knownvalue.Check) []statecheck.StateCheck {
	checks := make([]statecheck.StateCheck, 0, len(want))
	for attribute, check := range want {
		checks = append(checks, statecheck.ExpectKnownValue("data.coderd_organization.test", tfjsonpath.New(attribute), check))
	}
	return checks
}

func runOrganizationDataSourceTests(t *testing.T, client *codersdk.Client, firstUser *codersdk.User, enableExperimentalChecks bool) {
	t.Helper()
	checks := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr("data.coderd_organization.test", "id", firstUser.OrganizationIDs[0].String()),
		resource.TestCheckResourceAttr("data.coderd_organization.test", "is_default", "true"),
		resource.TestCheckResourceAttr("data.coderd_organization.test", "name", "coder"),
		resource.TestCheckResourceAttr("data.coderd_organization.test", "members.#", "1"),
		resource.TestCheckTypeSetElemAttr("data.coderd_organization.test", "members.*", firstUser.ID.String()),
		resource.TestCheckResourceAttrSet("data.coderd_organization.test", "created_at"),
		resource.TestCheckResourceAttrSet("data.coderd_organization.test", "updated_at"),
	}
	if enableExperimentalChecks {
		checks = append(checks, resource.TestCheckResourceAttrSet("data.coderd_organization.test", "workspace_sharing"))
	}
	defaultCheckFn := resource.ComposeAggregateTestCheckFunc(checks...)

	t.Run("DefaultOrgByIDOk", func(t *testing.T) {
		cfg := testAccOrganizationDataSourceConfig{
			URL:   client.URL.String(),
			Token: client.SessionToken(),
			ID:    new(firstUser.OrganizationIDs[0].String()),
		}
		org, err := client.Organization(t.Context(), firstUser.OrganizationIDs[0])
		require.NoError(t, err)
		defaultRoles := make([]knownvalue.Check, 0, len(org.DefaultOrgMemberRoles))
		for _, role := range org.DefaultOrgMemberRoles {
			defaultRoles = append(defaultRoles, knownvalue.StringExact(role))
		}
		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg.String(t),
					Check:  defaultCheckFn,
					ConfigStateChecks: organizationDataSourceStateChecks(map[string]knownvalue.Check{
						"display_name":             knownvalue.StringExact("Coder"),
						"description":              knownvalue.StringExact("Builtin default organization."),
						"icon":                     knownvalue.StringExact(""),
						"default_org_member_roles": knownvalue.SetExact(defaultRoles),
						"org_sync_idp_groups":      knownvalue.SetExact([]knownvalue.Check{}),
						"group_sync": knownvalue.ObjectExact(map[string]knownvalue.Check{
							"field":               knownvalue.Null(),
							"regex_filter":        knownvalue.Null(),
							"auto_create_missing": knownvalue.Bool(false),
							"mapping":             knownvalue.MapExact(map[string]knownvalue.Check{}),
						}),
						"role_sync": knownvalue.ObjectExact(map[string]knownvalue.Check{
							"field":   knownvalue.Null(),
							"mapping": knownvalue.MapExact(map[string]knownvalue.Check{}),
						}),
					}),
				},
			},
		})
	})

	t.Run("DefaultOrgByNameOk", func(t *testing.T) {
		cfg := testAccOrganizationDataSourceConfig{
			URL:   client.URL.String(),
			Token: client.SessionToken(),
			Name:  new("coder"),
		}
		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg.String(t),
					Check:  defaultCheckFn,
				},
			},
		})
	})

	t.Run("DefaultOrgByIsDefaultOk", func(t *testing.T) {
		cfg := testAccOrganizationDataSourceConfig{
			URL:       client.URL.String(),
			Token:     client.SessionToken(),
			IsDefault: new(true),
		}
		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg.String(t),
					Check:  defaultCheckFn,
				},
			},
		})
	})

	t.Run("InvalidAttributesError", func(t *testing.T) {
		cfg := testAccOrganizationDataSourceConfig{
			URL:       client.URL.String(),
			Token:     client.SessionToken(),
			IsDefault: new(true),
			Name:      new("coder"),
		}
		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:      cfg.String(t),
					ExpectError: regexp.MustCompile(`Exactly one of these attributes must be configured: \[id,is\_default,name\]`),
				},
			},
		})
	})

	// TODO: Non-default org tests
}

type testAccOrganizationDataSourceConfig struct {
	URL   string
	Token string

	ID        *string
	Name      *string
	IsDefault *bool
}

func (c testAccOrganizationDataSourceConfig) String(t *testing.T) string {
	tpl := `
provider coderd {
	url = "{{.URL}}"
	token = "{{.Token}}"
}

data "coderd_organization" "test" {
	id         = {{orNull .ID}}
	name       = {{orNull .Name}}
	is_default = {{orNull .IsDefault}}
}
`

	funcMap := template.FuncMap{
		"orNull": PrintOrNull,
	}

	buf := strings.Builder{}
	tmpl, err := template.New("groupDataSource").Funcs(funcMap).Parse(tpl)
	require.NoError(t, err)

	err = tmpl.Execute(&buf, c)
	require.NoError(t, err)
	return buf.String()
}
