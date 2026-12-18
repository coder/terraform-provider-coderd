package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"text/template"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/require"
)

// Happy path: current version of Coder, necessary experiments
// enabled. All steps should pass, including the experimental ones.
func TestAccOrganizationResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "organization_acc", integration.UseLicense, integration.CoderExperiments("workspace-sharing"))
	_, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)
	runOrganizationResourceTest(t, client, true)
}

// Current version of Coder, no experiments enabled. Test all steps
// except the experimental ones (workspace sharing).
func TestAccOrganizationResourceNoExperiments(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "organization_acc_noexp", integration.UseLicense)
	_, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)

	runOrganizationResourceTest(t, client, false)
}

// Older version of coder (doesn't have the experiments). Test all
// steps except the experimental ones.
func TestAccOrganizationResourceBackwardCompatibility(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "organization_acc_back", integration.UseLicense, integration.CoderVersion("v2.29.5"))
	_, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)

	runOrganizationResourceTest(t, client, false)
}

// Coder v2.31 has the workspace sharing endpoint, but not the sharing
// mode: it ignores the mode in a request and turns sharing on.
func TestAccOrganizationResourceWorkspaceSharingUnsupported(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "organization_acc_sharing_unsupported", integration.UseLicense, integration.CoderVersion("v2.31.14"))

	cfg1 := testAccOrganizationResourceConfig{
		URL:         client.URL.String(),
		Token:       client.SessionToken(),
		Name:        new("example-org"),
		DisplayName: new("Example Organization"),
	}

	cfg2 := cfg1
	cfg2.WorkspaceSharing = new("none")

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      cfg2.String(t),
				ExpectError: regexp.MustCompile("Workspace Sharing Unsupported"),
			},
			// The failed create left the organization in state, tainted
			{
				Config: cfg1.String(t),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_organization.test", plancheck.ResourceActionReplace),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("workspace_sharing"), knownvalue.Null()),
				},
			},
			{
				PreConfig: func() {
					_, err := client.PatchWorkspaceSharingSettings(ctx, *cfg1.Name, codersdk.UpdateWorkspaceSharingSettingsRequest{
						SharingDisabled: true,
					})
					require.NoError(t, err)
				},
				Config:      cfg2.String(t),
				ExpectError: regexp.MustCompile("Workspace Sharing Unsupported"),
			},
			// The failed apply left sharing off
			{
				Config: cfg1.String(t),
				Check: func(*terraform.State) error {
					res, err := client.Request(ctx, http.MethodGet, "/api/v2/organizations/"+*cfg1.Name+"/settings/workspace-sharing", nil)
					if err != nil {
						return err
					}
					var settings struct {
						SharingDisabled bool `json:"sharing_disabled"`
					}
					err = json.NewDecoder(res.Body).Decode(&settings)
					_ = res.Body.Close()
					if err != nil {
						return err
					}
					if !settings.SharingDisabled {
						return errors.New("workspace sharing was turned on")
					}
					return nil
				},
			},
		},
	})
}

func runOrganizationResourceTest(t *testing.T, client *codersdk.Client, enableExperimentalSteps bool) {
	t.Helper()

	cfg1 := testAccOrganizationResourceConfig{
		URL:         client.URL.String(),
		Token:       client.SessionToken(),
		Name:        new("example-org"),
		DisplayName: new("Example Organization"),
		Description: new("This is an example organization"),
		Icon:        new("/icon/coder.svg"),
	}

	cfg2 := cfg1
	cfg2.Name = new("example-org-new")
	cfg2.DisplayName = new("Example Organization New")

	cfg3 := cfg2
	cfg3.OrgSyncIdpGroups = []string{"wibble", "wobble"}

	cfg4 := cfg3
	cfg4.OrgSyncIdpGroups = []string{"wibbley", "wobbley"}

	cfg5 := cfg4
	cfg5.GroupSync = new(codersdk.GroupSyncSettings{
		Field: "wibble",
		Mapping: map[string][]uuid.UUID{
			"wibble": {uuid.MustParse("6e57187f-6543-46ab-a62c-a10065dd4314")},
		},
	})
	cfg5.RoleSync = new(codersdk.RoleSyncSettings{
		Field: "wobble",
		Mapping: map[string][]string{
			"wobble": {"wobbly"},
		},
	})

	t.Run("CreateImportUpdateReadOk", func(t *testing.T) {
		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: func() []resource.TestStep {
				steps := []resource.TestStep{
					// Create and Read
					{
						Config: cfg1.String(t),
						ConfigStateChecks: []statecheck.StateCheck{
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("name"), knownvalue.StringExact("example-org")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("display_name"), knownvalue.StringExact("Example Organization")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("icon"), knownvalue.StringExact("/icon/coder.svg")),
						},
					},
					// Import
					{
						Config:            cfg1.String(t),
						ResourceName:      "coderd_organization.test",
						ImportState:       true,
						ImportStateVerify: true,
						ImportStateId:     *cfg1.Name,
					},
					// Update and Read
					{
						Config: cfg2.String(t),
						ConfigStateChecks: []statecheck.StateCheck{
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("name"), knownvalue.StringExact("example-org-new")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("display_name"), knownvalue.StringExact("Example Organization New")),
						},
					},
					// Add org sync
					{
						Config: cfg3.String(t),
						ConfigStateChecks: []statecheck.StateCheck{
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("org_sync_idp_groups").AtSliceIndex(0), knownvalue.StringExact("wibble")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("org_sync_idp_groups").AtSliceIndex(1), knownvalue.StringExact("wobble")),
						},
					},
					// Patch org sync
					{
						Config: cfg4.String(t),
						ConfigStateChecks: []statecheck.StateCheck{
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("org_sync_idp_groups").AtSliceIndex(0), knownvalue.StringExact("wibbley")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("org_sync_idp_groups").AtSliceIndex(1), knownvalue.StringExact("wobbley")),
						},
					},
					// Add group and role sync
					{
						Config: cfg5.String(t),
						ConfigStateChecks: []statecheck.StateCheck{
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("group_sync").AtMapKey("field"), knownvalue.StringExact("wibble")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("group_sync").AtMapKey("mapping").AtMapKey("wibble").AtSliceIndex(0), knownvalue.StringExact("6e57187f-6543-46ab-a62c-a10065dd4314")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("role_sync").AtMapKey("field"), knownvalue.StringExact("wobble")),
							statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("role_sync").AtMapKey("mapping").AtMapKey("wobble").AtSliceIndex(0), knownvalue.StringExact("wobbly")),
						},
					},
				}
				if enableExperimentalSteps {
					cfg6 := cfg5
					cfg6.WorkspaceSharing = new("none")

					cfg7 := cfg6
					cfg7.WorkspaceSharing = new("everyone")

					cfg8 := cfg7
					cfg8.DefaultOrgMemberRoles = new([]string{"organization-template-admin", "organization-workspace-access"})

					cfg9 := cfg8
					cfg9.WorkspaceSharing = new("service_accounts")

					steps = append(steps,
						// Disable workspace sharing for org
						resource.TestStep{
							Config: cfg6.String(t),
							ConfigStateChecks: []statecheck.StateCheck{
								statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("workspace_sharing"), knownvalue.StringExact("none")),
							},
						},
						// Re-enable workspace sharing for org
						resource.TestStep{
							Config: cfg7.String(t),
							ConfigStateChecks: []statecheck.StateCheck{
								statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("workspace_sharing"), knownvalue.StringExact("everyone")),
							},
						},
						// Set default_org_member_roles to a non-default value
						resource.TestStep{
							Config: cfg8.String(t),
							ConfigStateChecks: []statecheck.StateCheck{
								statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("default_org_member_roles"), knownvalue.SetExact([]knownvalue.Check{
									knownvalue.StringExact("organization-template-admin"),
									knownvalue.StringExact("organization-workspace-access"),
								})),
							},
						},
						// Share only the workspaces of service accounts
						resource.TestStep{
							Config: cfg9.String(t),
							ConfigStateChecks: []statecheck.StateCheck{
								statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("workspace_sharing"), knownvalue.StringExact("service_accounts")),
							},
						},
					)
				}
				return steps
			}(),
		})
	})

	if enableExperimentalSteps {
		t.Run("WorkspaceSharingChangedOutsideTerraform", func(t *testing.T) {
			ctx := t.Context()
			cfg1 := testAccOrganizationResourceConfig{
				URL:              client.URL.String(),
				Token:            client.SessionToken(),
				Name:             new("sharing-org"),
				DisplayName:      new("Sharing Organization"),
				WorkspaceSharing: new("everyone"),
			}
			cfg2 := cfg1
			cfg2.Icon = new("/icon/coder.svg")

			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				PreCheck:                 func() { testAccPreCheck(t) },
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				// Without a refresh, the plan of the second step does not
				// see the change made outside Terraform.
				AdditionalCLIOptions: &resource.AdditionalCLIOptions{
					Plan: resource.PlanOptions{NoRefresh: true},
				},
				Steps: []resource.TestStep{
					{
						Config: cfg1.String(t),
					},
					// An update that does not plan a workspace sharing
					// change leaves the server's value alone
					{
						PreConfig: func() {
							_, err := client.PatchWorkspaceSharingSettings(ctx, *cfg1.Name, codersdk.UpdateWorkspaceSharingSettingsRequest{
								ShareableWorkspaceOwners: codersdk.ShareableWorkspaceOwnersServiceAccounts,
							})
							require.NoError(t, err)
						},
						Config: cfg2.String(t),
						Check: func(*terraform.State) error {
							settings, err := client.WorkspaceSharingSettings(ctx, *cfg1.Name)
							if err != nil {
								return err
							}
							if settings.ShareableWorkspaceOwners != codersdk.ShareableWorkspaceOwnersServiceAccounts {
								return fmt.Errorf("workspace sharing was overwritten with %q", settings.ShareableWorkspaceOwners)
							}
							return nil
						},
					},
				},
			})
		})
	}

	t.Run("DefaultDisplayName", func(t *testing.T) {
		cfg1 := testAccOrganizationResourceConfig{
			URL:         client.URL.String(),
			Token:       client.SessionToken(),
			Name:        new("example-org"),
			Description: new("This is an example organization"),
			Icon:        new("/icon/coder.svg"),
		}
		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg1.String(t),
					ConfigStateChecks: []statecheck.StateCheck{
						statecheck.ExpectKnownValue("coderd_organization.test", tfjsonpath.New("display_name"), knownvalue.StringExact("example-org")),
					},
				},
			},
		})
	})
}

type testAccOrganizationResourceConfig struct {
	URL   string
	Token string

	Name             *string
	DisplayName      *string
	Description      *string
	Icon             *string
	WorkspaceSharing *string

	DefaultOrgMemberRoles *[]string

	OrgSyncIdpGroups []string
	GroupSync        *codersdk.GroupSyncSettings
	RoleSync         *codersdk.RoleSyncSettings
}

func (c testAccOrganizationResourceConfig) String(t *testing.T) string {
	t.Helper()
	tpl := `
provider coderd {
	url = "{{.URL}}"
	token = "{{.Token}}"
}

resource "coderd_organization" "test" {
	name              = {{orNull .Name}}
	display_name      = {{orNull .DisplayName}}
	description       = {{orNull .Description}}
	icon              = {{orNull .Icon}}
	workspace_sharing = {{orNull .WorkspaceSharing}}

	{{- if .DefaultOrgMemberRoles}}
	default_org_member_roles = [
		{{- range $role := .DefaultOrgMemberRoles }}
		"{{$role}}",
		{{- end}}
	]
	{{- end}}

	{{- if .OrgSyncIdpGroups}}
	org_sync_idp_groups = [
		{{- range $name := .OrgSyncIdpGroups }}
		"{{$name}}",
		{{- end}}
	]
	{{- end}}

	{{- if .GroupSync}}
	group_sync {
		field = "{{.GroupSync.Field}}"
		mapping = {
			{{- range $key, $value := .GroupSync.Mapping}}
			{{$key}} = {{printf "%q" $value}}
			{{- end}}
		}
	}
	{{- end}}

	{{- if .RoleSync}}
	role_sync {
		field = "{{.RoleSync.Field}}"
		mapping = {
			{{- range $key, $value := .RoleSync.Mapping}}
			{{$key}} = {{printf "%q" $value}}
			{{- end}}
		}
	}
	{{- end}}
}
`
	funcMap := template.FuncMap{
		"orNull": PrintOrNull,
	}

	buf := strings.Builder{}
	tmpl, err := template.New("organizationResource").Funcs(funcMap).Parse(tpl)
	require.NoError(t, err)

	err = tmpl.Execute(&buf, c)
	require.NoError(t, err)
	return buf.String()
}
