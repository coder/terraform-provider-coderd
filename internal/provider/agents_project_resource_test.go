package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

const agentsProjectResourceAddr = "coderd_agents_project.test"

func testAgentsProjectConfig(url, token, organizationID, attributes string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_project" "test" {
  organization_id = %q
%s
}
`, url, token, organizationID, attributes)
}

func testAgentsProjectACLConfig(users, groups string) string {
	return fmt.Sprintf("\n  acl = {\n    users  = [%s]\n    groups = [%s]\n  }", users, groups)
}

func testAgentsProjectACLEntry(id, role string) string {
	return fmt.Sprintf("{ id = %q, role = %q },", id, role)
}

func testAgentsProjectTemplatesConfig(ids, defaultTemplate string) string {
	return fmt.Sprintf("\n  template_ids = [%s]\n  default_template = %s", ids, defaultTemplate)
}

func startCoderWithProjects(ctx context.Context, t *testing.T, name, experiments string) *codersdk.Client {
	t.Helper()
	client := integration.StartCoder(ctx, t, name, integration.CoderExperiments(experiments))
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+agentsProjectMinVersion) < 0 {
		t.Skipf("projects require Coder %s or later", agentsProjectMinVersion)
	}
	return client
}

func TestAccAgentsProjectResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := startCoderWithProjects(ctx, t, "agents_project_acc", string(codersdk.ExperimentChatProjectSharing))
	org := accDefaultOrganization(ctx, t, client)

	const email = "project-owner@coder.com"
	member, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           email,
		Username:        "project-owner",
		Password:        accUserPassword,
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{org.ID},
	})
	require.NoError(t, err, "create an organization member")
	memberToken := accSessionToken(ctx, t, client, email)

	// A normal member manages the project, so the lookup of a deleted project
	// works only if it asks about projects of this owner.
	t.Run("Lifecycle", func(t *testing.T) {
		memberClient := codersdk.New(client.URL)
		memberClient.SetSessionToken(memberToken)
		exp := codersdk.NewExperimentalClient(memberClient)
		config := func(attributes string) string {
			return testAgentsProjectConfig(client.URL.String(), memberToken, org.ID.String(), attributes)
		}
		created := config(`
  name         = "Backend"
  description  = "Work on the API."
  icon         = "/emojis/1f680.png"
  instructions = <<-EOT
    Run the tests.


    Then open a pull request.
  EOT`)
		renamed := config(`
  name         = "API"
  description  = "Work on the API."
  icon         = "/emojis/1f680.png"
  instructions = "Run the tests."`)
		minimal := config(`
  name = "API"`)

		onlyProject := func() (codersdk.ChatProject, error) {
			projects, err := exp.ListChatProjects(ctx)
			if err == nil && len(projects) != 1 {
				err = fmt.Errorf("Coder has the projects %+v, want one", projects)
			}
			if err != nil {
				return codersdk.ChatProject{}, err
			}
			return projects[0], nil
		}
		check := func(name, description, icon, instructions string) resource.TestCheckFunc {
			return func(s *terraform.State) error {
				project, err := onlyProject()
				if err != nil {
					return err
				}
				stored, err := exp.ChatProjectInstructions(ctx, org.ID, project.ID)
				if err != nil {
					return err
				}
				want := []string{name, description, icon, instructions}
				if got := []string{project.Name, project.Description, project.Icon, stored.Instructions}; !slices.Equal(got, want) {
					return fmt.Errorf("Coder has the project %q, want %q", got, want)
				}
				return resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(agentsProjectResourceAddr, "id", project.ID.String()),
					resource.TestCheckResourceAttr(agentsProjectResourceAddr, "owner_id", member.ID.String()),
				)(s)
			}
		}
		expect := func(action plancheck.ResourceActionType, checks ...plancheck.PlanCheck) resource.ConfigPlanChecks {
			return resource.ConfigPlanChecks{PreApply: append(checks, plancheck.ExpectResourceAction(agentsProjectResourceAddr, action))}
		}

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			CheckDestroy: func(*terraform.State) error {
				projects, err := exp.ListChatProjects(ctx)
				if err == nil && len(projects) > 0 {
					err = fmt.Errorf("projects in Coder after the destroy: %+v", projects)
				}
				return err
			},
			Steps: []resource.TestStep{
				{
					Config: created,
					Check:  check("Backend", "Work on the API.", "/emojis/1f680.png", "Run the tests.\n\nThen open a pull request."),
				},
				{
					Config: renamed,
					ConfigPlanChecks: expect(plancheck.ResourceActionUpdate,
						plancheck.ExpectKnownValue(agentsProjectResourceAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
						plancheck.ExpectKnownValue(agentsProjectResourceAddr, tfjsonpath.New("owner_id"), knownvalue.NotNull()),
					),
					Check: check("API", "Work on the API.", "/emojis/1f680.png", "Run the tests."),
				},
				{
					ResourceName:        agentsProjectResourceAddr,
					ImportState:         true,
					ImportStateVerify:   true,
					ImportStateIdPrefix: org.Name + "/",
				},
				{
					ResourceName:  agentsProjectResourceAddr,
					ImportState:   true,
					ImportStateId: org.Name + "/API",
					ExpectError:   regexp.MustCompile("Invalid Import ID"),
				},
				{
					PreConfig: func() {
						project, err := onlyProject()
						require.NoError(t, err)
						_, err = exp.UpdateChatProjectInstructions(ctx, org.ID, project.ID, codersdk.UpdateChatProjectInstructionsRequest{Instructions: "Skip the tests."})
						require.NoError(t, err, "change the instructions outside Terraform")
					},
					Config:           renamed,
					ConfigPlanChecks: expect(plancheck.ResourceActionUpdate),
					Check:            check("API", "Work on the API.", "/emojis/1f680.png", "Run the tests."),
				},
				{
					Config:           minimal,
					ConfigPlanChecks: expect(plancheck.ResourceActionUpdate),
					Check:            check("API", "", "", ""),
				},
				{
					PreConfig: func() {
						project, err := onlyProject()
						require.NoError(t, err)
						require.NoError(t, exp.DeleteChatProject(ctx, org.ID, project.ID), "delete the project outside Terraform")
					},
					Config:           minimal,
					ConfigPlanChecks: expect(plancheck.ResourceActionCreate),
					Check:            check("API", "", "", ""),
				},
			},
		})
	})

	t.Run("Sharing", func(t *testing.T) {
		admin, err := client.User(ctx, codersdk.Me)
		require.NoError(t, err)
		guest, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
			Email:           "project-guest@coder.com",
			Username:        "project-guest",
			Password:        accUserPassword,
			UserLoginType:   codersdk.LoginTypePassword,
			OrganizationIDs: []uuid.UUID{org.ID},
		})
		require.NoError(t, err, "create the user to share with")

		memberClient := codersdk.New(client.URL)
		memberClient.SetSessionToken(memberToken)
		exp := codersdk.NewExperimentalClient(memberClient)
		config := func(token, acl string) string {
			return testAgentsProjectConfig(client.URL.String(), token, org.ID.String(), `  name = "Shared"`+acl)
		}
		entry := testAgentsProjectACLEntry
		// Coder returns IDs in lower case.
		guestID := strings.ToUpper(guest.ID.String())
		guestIsAdmin := config(memberToken, testAgentsProjectACLConfig(entry(guestID, "admin"), entry(org.ID.String(), "use")))

		type roles = map[uuid.UUID]codersdk.ChatProjectRole
		var projectID uuid.UUID
		check := func(users, groups roles) resource.TestCheckFunc {
			return func(s *terraform.State) error {
				projectID = uuid.MustParse(s.RootModule().Resources[agentsProjectResourceAddr].Primary.ID)
				acl, err := exp.ChatProjectACL(ctx, org.ID, projectID)
				if err != nil {
					return err
				}
				gotUsers, gotGroups := roles{}, roles{}
				for _, user := range acl.Users {
					gotUsers[user.ID] = user.Role
				}
				for _, group := range acl.Groups {
					gotGroups[group.ID] = group.Role
				}
				if !maps.Equal(gotUsers, users) || !maps.Equal(gotGroups, groups) {
					return fmt.Errorf("Coder has the users %v and groups %v, want %v and %v", gotUsers, gotGroups, users, groups)
				}
				return nil
			}
		}
		expectUpdate := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(agentsProjectResourceAddr, plancheck.ResourceActionUpdate),
		}}
		ownerRefused := regexp.MustCompile("Project Owner in Access List")

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: `resource "terraform_data" "unknown" {}` + config(memberToken, testAgentsProjectACLConfig(
						entry(member.ID.String(), "use")+`{ id = terraform_data.unknown.id, role = "use" }`, "")),
					PlanOnly:    true,
					ExpectError: ownerRefused,
				},
				{
					Config:      config(memberToken, testAgentsProjectACLConfig(entry(guest.ID.String(), "use")+entry(guestID, "admin"), "")),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile("Conflicting Roles"),
				},
				{
					Config: config(memberToken, testAgentsProjectACLConfig(entry(guestID, "use")+entry(admin.ID.String(), "use"), entry(org.ID.String(), "use"))),
					Check:  check(roles{guest.ID: "use", admin.ID: "use"}, roles{org.ID: "use"}),
				},
				{
					Config:           guestIsAdmin,
					ConfigPlanChecks: expectUpdate,
					Check:            check(roles{guest.ID: "admin"}, roles{org.ID: "use"}),
				},
				{
					PreConfig: func() {
						require.NoError(t, exp.UpdateChatProjectACL(ctx, org.ID, projectID, codersdk.UpdateChatProjectACL{
							UserRoles: map[string]codersdk.ChatProjectRole{admin.ID.String(): codersdk.ChatProjectRoleUse},
						}), "share the project outside Terraform")
					},
					Config:           guestIsAdmin,
					ConfigPlanChecks: expectUpdate,
					Check:            check(roles{guest.ID: "admin"}, roles{org.ID: "use"}),
				},
				{
					// The admin is not the owner, so this fails only if the plan
					// compares the list with the owner in state.
					Config:      config(client.SessionToken(), testAgentsProjectACLConfig(entry(member.ID.String(), "use"), "")),
					PlanOnly:    true,
					ExpectError: ownerRefused,
				},
				{
					Config:           config(memberToken, testAgentsProjectACLConfig("", "")),
					ConfigPlanChecks: expectUpdate,
					Check:            check(roles{}, roles{}),
				},
				{
					Config: guestIsAdmin,
					Check:  check(roles{guest.ID: "admin"}, roles{org.ID: "use"}),
				},
				{
					Config:           config(memberToken, ""),
					ConfigPlanChecks: expectUpdate,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckNoResourceAttr(agentsProjectResourceAddr, "acl.users.#"),
						check(roles{guest.ID: "admin"}, roles{org.ID: "use"}),
					),
				},
				{
					// The state has no acl here, so an import that reads the
					// list fails.
					ResourceName:        agentsProjectResourceAddr,
					ImportState:         true,
					ImportStateVerify:   true,
					ImportStateIdPrefix: org.Name + "/",
				},
				{
					Config:           guestIsAdmin,
					ConfigPlanChecks: expectUpdate,
					Check:            check(roles{guest.ID: "admin"}, roles{org.ID: "use"}),
				},
			},
		})
	})

	t.Run("Templates", func(t *testing.T) {
		buildInfo, err := client.BuildInfo(ctx)
		require.NoError(t, err)
		if semver.Compare(buildInfo.CanonicalVersion(), "v"+agentsProjectTemplatesMinVersion) < 0 {
			t.Skipf("templates in a project require Coder %s or later", agentsProjectTemplatesMinVersion)
		}

		directory := t.TempDir()
		require.NoError(t, os.WriteFile(path.Join(directory, "main.tf"), []byte(`
terraform {
  required_providers {
    coder = {
      source = "coder/coder"
    }
  }
}

data "coder_parameter" "region" {
  name    = "region"
  default = "eu"
}

data "coder_workspace_preset" "us" {
  name       = "US"
  parameters = { region = "us" }
}
`), 0o600))
		create := func(name string) (templateID, presetID uuid.UUID) {
			version, _, err := newVersion(ctx, client, newVersionRequest{
				OrganizationID: org.ID,
				Version:        &TemplateVersion{Directory: types.StringValue(directory)},
			})
			require.NoError(t, err, "create a template version")
			template, err := client.CreateTemplate(ctx, org.ID, codersdk.CreateTemplateRequest{Name: name, VersionID: version.ID})
			require.NoError(t, err, "create a template")
			presets, err := client.TemplateVersionPresets(ctx, version.ID)
			require.NoError(t, err)
			require.Len(t, presets, 1)
			return template.ID, presets[0].ID
		}
		first, _ := create("first")
		second, _ := create("second")
		third, thirdPreset := create("third")

		exp := codersdk.NewExperimentalClient(client)
		config := func(attributes string) string {
			return testAgentsProjectConfig(client.URL.String(), client.SessionToken(), org.ID.String(), "  name = \"Templates\""+attributes)
		}
		templates := testAgentsProjectTemplatesConfig
		limitedTo := func(ids, defaultTemplate string) string {
			return config("\n  limit_templates = true" + templates(ids, defaultTemplate))
		}
		inUS := func(id string) string {
			return fmt.Sprintf(`{ template_id = %q, parameters = { region = "us" } }`, id)
		}
		firstInUS := inUS(first.String())
		var steps []resource.TestStep
		for _, refused := range []struct{ attributes, wantError string }{
			{templates(fmt.Sprintf("%q", second), firstInUS), "Default Template Is Not Attached"},
			{"\n  default_template = " + firstInUS, "Default Template Is Not Attached"},
			{
				templates(fmt.Sprintf("%q", third), fmt.Sprintf(`{ template_id = %q, preset_id = %q, parameters = { region = "us" } }`, third, thirdPreset)),
				"Invalid Attribute Combination",
			},
		} {
			steps = append(steps, resource.TestStep{Config: config(refused.attributes), PlanOnly: true, ExpectError: regexp.MustCompile(refused.wantError)})
		}
		for _, unknown := range []string{
			templates(fmt.Sprintf("%q, terraform_data.unknown.id", second), firstInUS),
			templates(fmt.Sprintf("%q", second), "{ template_id = terraform_data.unknown.id }"),
			templates(fmt.Sprintf("%q", second), `terraform_data.unknown.id == "" ? null : `+firstInUS),
		} {
			steps = append(steps, resource.TestStep{
				Config:             `resource "terraform_data" "unknown" {}` + config(unknown),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			})
		}

		var projectID uuid.UUID
		check := func(limit bool, defaultTemplate *codersdk.ChatProjectDefaultTemplate, templateIDs ...uuid.UUID) resource.TestCheckFunc {
			return func(s *terraform.State) error {
				projectID = uuid.MustParse(s.RootModule().Resources[agentsProjectResourceAddr].Primary.ID)
				project, err := exp.GetChatProject(ctx, org.ID, projectID)
				if err != nil {
					return err
				}
				var got []uuid.UUID
				for _, template := range project.Templates {
					got = append(got, template.ID)
				}
				if project.LimitTemplates != limit || !agentsACLIDSet(got).Equal(agentsACLIDSet(templateIDs)) || !reflect.DeepEqual(project.DefaultTemplate, defaultTemplate) {
					return fmt.Errorf("Coder has the project %+v, want the limit %t, the templates %v and the default %+v", project, limit, templateIDs, defaultTemplate)
				}
				return nil
			}
		}
		expectUpdate := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(agentsProjectResourceAddr, plancheck.ResourceActionUpdate),
		}}
		us := map[string]string{"region": "us"}
		secondAndThird := fmt.Sprintf("%q, %q", second, third)
		withPreset := limitedTo(secondAndThird, fmt.Sprintf("{ template_id = %q, preset_id = %q }", third, thirdPreset))

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: append(steps,
				resource.TestStep{
					// Coder returns IDs in lower case.
					Config: limitedTo(strings.ToUpper(fmt.Sprintf("%q, %q", first, second)), inUS(strings.ToUpper(first.String()))),
					Check:  check(true, &codersdk.ChatProjectDefaultTemplate{TemplateID: first, Parameters: us}, first, second),
				},
				resource.TestStep{
					Config:           limitedTo(secondAndThird, inUS(third.String())),
					ConfigPlanChecks: expectUpdate,
					Check:            check(true, &codersdk.ChatProjectDefaultTemplate{TemplateID: third, Parameters: us}, second, third),
				},
				resource.TestStep{
					Config:           limitedTo(secondAndThird, "null"),
					ConfigPlanChecks: expectUpdate,
					Check:            check(true, nil, second, third),
				},
				resource.TestStep{
					Config:           withPreset,
					ConfigPlanChecks: expectUpdate,
					Check:            check(true, &codersdk.ChatProjectDefaultTemplate{TemplateID: third, PresetID: &thirdPreset}, second, third),
				},
				resource.TestStep{
					ResourceName:        agentsProjectResourceAddr,
					ImportState:         true,
					ImportStateVerify:   true,
					ImportStateIdPrefix: org.Name + "/",
				},
				resource.TestStep{
					PreConfig: func() {
						require.NoError(t, exp.AttachChatProjectTemplate(ctx, org.ID, projectID, first), "attach a template outside Terraform")
					},
					Config:           withPreset,
					ConfigPlanChecks: expectUpdate,
					Check:            check(true, &codersdk.ChatProjectDefaultTemplate{TemplateID: third, PresetID: &thirdPreset}, second, third),
				},
				resource.TestStep{
					Config:           config(""),
					ConfigPlanChecks: expectUpdate,
					Check:            check(false, nil),
				},
			),
		})
	})

	// The plan must fail exactly when Coder refuses a value, or stores another
	// name or icon than it was sent.
	t.Run("Rules", func(t *testing.T) {
		exp := codersdk.NewExperimentalClient(client)
		for _, tc := range []struct {
			attribute, value string
			onlyPlanRefuses  bool
		}{
			{attribute: "name", value: ""},
			{attribute: "name", value: " "},
			{attribute: "name", value: " a"},
			{attribute: "name", value: "a "},
			{attribute: "name", value: "\u00a0a"},
			{attribute: "name", value: "a\nb"},
			{attribute: "name", value: strings.Repeat("a", 64)},
			{attribute: "name", value: strings.Repeat("a", 65)},
			{attribute: "name", value: strings.Repeat("é", 64)},
			// Coder takes "" for no description and for no icon. In Terraform,
			// only an omitted attribute means that.
			{attribute: "description", value: "", onlyPlanRefuses: true},
			{attribute: "description", value: strings.Repeat("a", 1024)},
			{attribute: "description", value: strings.Repeat("a", 1025)},
			{attribute: "description", value: strings.Repeat("é", 1024)},
			{attribute: "icon", value: "", onlyPlanRefuses: true},
			{attribute: "icon", value: strings.Repeat("a", 256)},
			{attribute: "icon", value: strings.Repeat("a", 257)},
			{attribute: "icon", value: strings.Repeat("é", 256)},
			{attribute: "icon", value: " /x.png"},
			{attribute: "instructions", value: ""},
			{attribute: "instructions", value: " "},
			{attribute: "instructions", value: "\u200b"},
			{attribute: "instructions", value: "a\u200bb"},
		} {
			t.Run(fmt.Sprintf("%s %.12q of %d bytes", tc.attribute, tc.value, len(tc.value)), func(t *testing.T) {
				req := codersdk.CreateChatProjectRequest{Name: "project"}
				attributes := fmt.Sprintf("  %s = %q", tc.attribute, tc.value)
				switch tc.attribute {
				case "name":
					req.Name = tc.value
				case "description":
					req.Description = tc.value
				case "icon":
					req.Icon = tc.value
				}
				if tc.attribute != "name" {
					attributes += "\n  name = \"project\""
				}

				project, err := exp.CreateChatProject(ctx, org.ID, req)
				if err == nil {
					defer func() {
						assert.NoError(t, exp.DeleteChatProject(ctx, org.ID, project.ID), "delete the project")
					}()
				}
				if err == nil && tc.attribute == "instructions" {
					_, err = exp.UpdateChatProjectInstructions(ctx, org.ID, project.ID, codersdk.UpdateChatProjectInstructionsRequest{Instructions: tc.value})
				}
				if err != nil {
					var apiErr *codersdk.Error
					require.ErrorAs(t, err, &apiErr)
					require.Equal(t, http.StatusBadRequest, apiErr.StatusCode(), "Coder must refuse the value, got: %s", err)
				}

				step := resource.TestStep{
					Config:             testAgentsProjectConfig(client.URL.String(), client.SessionToken(), org.ID.String(), attributes),
					PlanOnly:           true,
					ExpectNonEmptyPlan: true,
				}
				accepted := err == nil && project.Name == req.Name && project.Icon == req.Icon
				if tc.onlyPlanRefuses {
					require.True(t, accepted, "Coder must accept the value, got: %v", err)
				}
				if !accepted || tc.onlyPlanRefuses {
					step.ExpectError = regexp.MustCompile("Invalid Attribute Value")
				}
				resource.Test(t, resource.TestCase{
					IsUnitTest:               true,
					ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
					Steps:                    []resource.TestStep{step},
				})
			})
		}
	})

	t.Run("TokenCannotRead", func(t *testing.T) {
		config := func(token string) string {
			return testAgentsProjectConfig(client.URL.String(), token, org.ID.String(), `  name = "Private"`)
		}
		notFound := regexp.MustCompile("Agents Project Not Found, Insufficient Permissions, or Unsupported Coder")
		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: config(client.SessionToken()),
				},
				{
					Config:      config(memberToken),
					PlanOnly:    true,
					ExpectError: notFound,
				},
				{
					Config:      config(memberToken),
					Destroy:     true,
					ExpectError: notFound,
				},
				{
					Config:   config(client.SessionToken()),
					PlanOnly: true,
				},
			},
		})
	})
}

func TestAccAgentsProjectResourceSharingIsOff(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := startCoderWithProjects(ctx, t, "agents_project_sharing_off_acc", "")
	org := accDefaultOrganization(ctx, t, client)
	config := func(acl string) string {
		return testAgentsProjectConfig(client.URL.String(), client.SessionToken(), org.ID.String(), `  name = "Private"`+acl)
	}
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config(""),
			},
			{
				Config:      config(testAgentsProjectACLConfig("", testAgentsProjectACLEntry(org.ID.String(), "use"))),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("CODER_EXPERIMENTS=chat-project-sharing"),
			},
		},
	})
}

func TestAgentsProjectResource(t *testing.T) {
	t.Parallel()

	const refusal = "Chat sharing is disabled for this deployment."
	mock := newMockServer(nil)
	t.Cleanup(mock.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path.Base(r.URL.Path) == "acl" {
			writeJSON(w, http.StatusForbidden, codersdk.Response{Message: refusal})
			return
		}
		if path.Base(path.Dir(r.URL.Path)) == "projects" {
			writeJSON(w, http.StatusOK, codersdk.ChatProject{HiddenTemplateCount: 2})
			return
		}
		mock.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	serverURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	r := &AgentsProjectResource{data: &CoderdProviderData{Client: codersdk.New(serverURL)}}
	var schemaResp fwresource.SchemaResponse
	r.Schema(t.Context(), fwresource.SchemaRequest{}, &schemaResp)

	owner := uuid.New()
	model := func(organizationID uuid.UUID, sharedWith ...uuid.UUID) *AgentsProjectResourceModel {
		var stored codersdk.ChatProjectACL
		for _, id := range sharedWith {
			stored.Users = append(stored.Users, codersdk.ChatProjectUser{MinimalUser: codersdk.MinimalUser{ID: id}, Role: codersdk.ChatProjectRoleUse})
		}
		acl, diags := types.ObjectValueFrom(t.Context(), agentsProjectACLAttrTypes, newAgentsProjectACL(stored))
		require.Empty(t, diags)
		return &AgentsProjectResourceModel{
			ID:             UUIDValue(uuid.New()),
			OrganizationID: UUIDValue(organizationID),
			OwnerID:        UUIDValue(owner),
			Name:           types.StringValue("a"),
			ACL:            acl,
			// As in the state of an import.
			TemplateIDs:     types.SetNull(UUIDType),
			DefaultTemplate: types.ObjectNull(agentsProjectDefaultTemplateAttrTypes),
		}
	}
	empty := tftypes.NewValue(schemaResp.Schema.Type().TerraformType(t.Context()), nil)
	state := tfsdk.State{Schema: schemaResp.Schema, Raw: empty}
	require.Empty(t, state.Set(t.Context(), model(uuid.New(), uuid.New())))

	t.Run("Read", func(t *testing.T) {
		t.Parallel()

		resp := &fwresource.ReadResponse{State: state}
		r.Read(t.Context(), fwresource.ReadRequest{State: state}, resp)
		require.Empty(t, resp.Diagnostics.Errors())
		require.Len(t, resp.Diagnostics.Warnings(), 2)
		assert.Contains(t, resp.Diagnostics.Warnings()[0].Detail(), refusal)
		assert.Contains(t, resp.Diagnostics.Warnings()[1].Detail(), "2 attached templates that the token cannot see")
		var read AgentsProjectResourceModel
		require.Empty(t, resp.State.Get(t.Context(), &read))
		assert.Equal(t, agentsACLIDSet(nil), read.TemplateIDs, "null differs from the default, so the next plan is not empty")
	})

	modifyPlan := func(t *testing.T, state tfsdk.State, planned *AgentsProjectResourceModel) diag.Diagnostics {
		plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: empty}
		require.Empty(t, plan.Set(t.Context(), planned))
		resp := &fwresource.ModifyPlanResponse{}
		r.ModifyPlan(t.Context(), fwresource.ModifyPlanRequest{Plan: plan, State: state}, resp)
		return resp.Diagnostics
	}

	// The user of the token owns the new project, so the old owner needs an
	// entry.
	t.Run("ReplacedProjectSharedWithOldOwner", func(t *testing.T) {
		t.Parallel()

		assert.Empty(t, modifyPlan(t, state, model(uuid.New(), owner)).Errors())
	})

	t.Run("RemovedACLWarns", func(t *testing.T) {
		t.Parallel()

		organizationID := uuid.New()
		withoutACL := func(organizationID uuid.UUID) *AgentsProjectResourceModel {
			planned := model(organizationID)
			planned.ACL = types.ObjectNull(agentsProjectACLAttrTypes)
			return planned
		}
		shared := tfsdk.State{Schema: schemaResp.Schema, Raw: empty}
		require.Empty(t, shared.Set(t.Context(), model(organizationID, uuid.New())))
		notShared := tfsdk.State{Schema: schemaResp.Schema, Raw: empty}
		require.Empty(t, notShared.Set(t.Context(), model(organizationID)))

		staysShared := func(diags diag.Diagnostics) bool {
			return slices.ContainsFunc(diags, func(d diag.Diagnostic) bool { return d.Summary() == "Project Stays Shared" })
		}
		assert.True(t, staysShared(modifyPlan(t, shared, withoutACL(organizationID))))
		assert.False(t, staysShared(modifyPlan(t, notShared, withoutACL(organizationID))), "nobody has access")
		assert.False(t, staysShared(modifyPlan(t, shared, withoutACL(uuid.New()))), "the replacement deletes the project")
	})
}

// TestAccAgentsProjectResourceFailures covers what Terraform keeps in state
// and does next after a request that failed.
func TestAccAgentsProjectResourceFailures(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	attributes := func(name, instructions string) string {
		return fmt.Sprintf("  name = %q\n  instructions = %q", name, instructions)
	}
	const notFound = "Agents Project Not Found, Insufficient Permissions, or Unsupported Coder"
	const user1, user2, user3, user4 = "00000000-0000-0000-0000-0000000000a1", "00000000-0000-0000-0000-0000000000a2",
		"00000000-0000-0000-0000-0000000000a3", "00000000-0000-0000-0000-0000000000a4"
	entry := testAgentsProjectACLEntry
	oldACL := testAgentsProjectACLConfig(entry(user1, "use")+entry(user2, "use")+entry(user3, "use"), "")
	newACL := testAgentsProjectACLConfig(entry(user1, "admin")+entry(user2, "use")+entry(user4, "use"), "")
	const patchToNewACL = `PATCH acl {"user_roles":{"` + user1 + `":"admin","` + user3 + `":"","` + user4 + `":"use"}}`
	const template1, template2 = "00000000-0000-0000-0000-0000000000b1", "00000000-0000-0000-0000-0000000000b2"
	// The last template is the default.
	templates := func(ids ...string) string {
		return testAgentsProjectTemplatesConfig(`"`+strings.Join(ids, `", "`)+`"`, fmt.Sprintf("{ template_id = %q }", ids[len(ids)-1]))
	}
	const patchToTemplate2 = `PATCH project {"default_template":{"template_id":"` + template2 + `"}}`
	for name, tc := range map[string]struct {
		before     string         // Applied while every request works.
		fail       map[string]int // The status of each request that fails.
		config     string         // Applied, or destroyed, during the failure.
		destroy    bool
		wantError  string
		wantState  string // The configuration that the state then matches.
		wantAction plancheck.ResourceActionType
		wantWrites []string // From the failure to the end of the test.
		// Both lists of experiments. Without one for sharing, they are the
		// lists of a Coder version that shares projects without an experiment.
		experiments codersdk.Experiments
		// During the failure, Coder drops the template settings without an
		// error.
		dropsTemplates bool
	}{
		"InstructionsAtCreate": {
			fail:       map[string]int{"PUT instructions": http.StatusInternalServerError},
			config:     attributes("a", "old") + testAgentsProjectACLConfig(entry(user1, "use"), ""),
			wantError:  "Unable to update the instructions",
			wantAction: plancheck.ResourceActionReplace,
			wantWrites: []string{
				`POST projects {"name":"a","description":""}`,
				`PUT instructions {"instructions":"old"}`,
				`DELETE project`,
				`POST projects {"name":"a","description":""}`,
				`PUT instructions {"instructions":"old"}`,
				`PATCH acl {"user_roles":{"` + user1 + `":"use"}}`,
				`DELETE project`,
			},
		},
		"ACLAtCreate": {
			fail:       map[string]int{"PATCH acl": http.StatusInternalServerError},
			config:     attributes("a", "old") + oldACL,
			wantError:  "Unable to update the access list",
			wantAction: plancheck.ResourceActionReplace,
		},
		"ACLAtUpdate": {
			before:     attributes("a", "old") + oldACL,
			fail:       map[string]int{"PATCH acl": http.StatusInternalServerError},
			config:     attributes("b", "new") + newACL,
			wantError:  "Unable to update the access list",
			wantState:  attributes("a", "old") + oldACL,
			wantAction: plancheck.ResourceActionUpdate,
			wantWrites: []string{
				patchToNewACL,
				patchToNewACL,
				`PATCH project {"name":"b"}`,
				`PUT instructions {"instructions":"new"}`,
				`DELETE project`,
			},
		},
		"ProjectAtUpdate": {
			before:     attributes("a", "old") + oldACL,
			fail:       map[string]int{"PATCH project": http.StatusInternalServerError},
			config:     attributes("b", "old") + newACL,
			wantError:  "Unable to update project",
			wantState:  attributes("a", "old") + newACL,
			wantAction: plancheck.ResourceActionUpdate,
		},
		"ACLRefusedAtRename": {
			before:     attributes("a", "old") + oldACL,
			fail:       map[string]int{"GET acl": http.StatusForbidden},
			config:     attributes("b", "old") + oldACL,
			wantAction: plancheck.ResourceActionNoop,
			wantWrites: []string{`PATCH project {"name":"b"}`, `DELETE project`},
		},
		"ACLRefusedAtRemoval": {
			before:     attributes("a", "old") + oldACL,
			fail:       map[string]int{"GET acl": http.StatusForbidden},
			config:     attributes("a", "old"),
			wantAction: plancheck.ResourceActionNoop,
			wantWrites: []string{`DELETE project`},
		},
		"ACLUnreadable": {
			before:     attributes("a", "old") + oldACL,
			fail:       map[string]int{"GET acl": http.StatusInternalServerError},
			config:     attributes("a", "old") + oldACL,
			wantError:  "Unable to read the access list",
			wantAction: plancheck.ResourceActionNoop,
		},
		"BothExperimentRequests": {
			fail:       map[string]int{"GET available": http.StatusInternalServerError, "GET experiments": http.StatusInternalServerError},
			config:     attributes("a", "old") + oldACL,
			wantAction: plancheck.ResourceActionNoop,
		},
		"EnabledExperimentsRequest": {
			experiments: codersdk.Experiments{codersdk.ExperimentChatProjectSharing},
			fail:        map[string]int{"GET experiments": http.StatusInternalServerError},
			config:      attributes("a", "old") + oldACL,
			wantAction:  plancheck.ResourceActionNoop,
		},
		"InstructionsAtUpdate": {
			before:     attributes("a", "old"),
			fail:       map[string]int{"PUT instructions": http.StatusInternalServerError},
			config:     attributes("b", "new"),
			wantError:  "Unable to update the instructions",
			wantState:  attributes("b", "old"),
			wantAction: plancheck.ResourceActionUpdate,
			wantWrites: []string{
				`PATCH project {"name":"b"}`,
				`PUT instructions {"instructions":"new"}`,
				`PUT instructions {"instructions":"new"}`,
				`DELETE project`,
			},
		},
		"NothingAtRename": { // No request fails.
			before:     attributes("a", "old") + templates(template1),
			config:     attributes("b", "old") + templates(template1),
			wantAction: plancheck.ResourceActionNoop,
			wantWrites: []string{`PATCH project {"name":"b"}`, `DELETE project`},
		},
		"AttachOnOldVersion": {
			before:     attributes("a", "old"),
			fail:       map[string]int{"PUT " + template2: http.StatusNotFound},
			config:     attributes("a", "old") + templates(template2),
			wantError:  `2\.40\.0`,
			wantState:  attributes("a", "old"),
			wantAction: plancheck.ResourceActionUpdate,
			wantWrites: []string{`PUT ` + template2, `PUT ` + template2, patchToTemplate2, `DELETE project`},
		},
		"ProjectAfterAttach": {
			before:     attributes("a", "old") + templates(template1),
			fail:       map[string]int{"PATCH project": http.StatusInternalServerError},
			config:     attributes("a", "old") + templates(template2),
			wantError:  "Unable to update project",
			wantState:  attributes("a", "old") + templates(template2, template1),
			wantAction: plancheck.ResourceActionUpdate,
		},
		"DetachedOutsideTerraform": {
			before:     attributes("a", "old") + templates(template1),
			fail:       map[string]int{"DELETE " + template1: http.StatusNotFound},
			config:     attributes("a", "old") + templates(template2),
			wantAction: plancheck.ResourceActionNoop,
			wantWrites: []string{`PUT ` + template2, patchToTemplate2, `DELETE ` + template1, `DELETE project`},
		},
		"TemplatesAtCreateOnOldVersion": {
			dropsTemplates: true,
			config:         attributes("a", "old") + templates(template1),
			wantError:      `2\.40\.0`,
			wantAction:     plancheck.ResourceActionReplace,
		},
		"LimitOnOldVersion": {
			before:         attributes("a", "old"),
			dropsTemplates: true,
			config:         attributes("a", "old") + "\n  limit_templates = true",
			wantError:      `2\.40\.0`,
			wantState:      attributes("a", "old"),
			wantAction:     plancheck.ResourceActionUpdate,
		},
		"ReadWithoutPermission": {
			before:     attributes("a", "old"),
			fail:       map[string]int{"GET project": http.StatusNotFound},
			config:     attributes("a", "old"),
			wantError:  notFound,
			wantAction: plancheck.ResourceActionNoop,
		},
		"ReadAndPermissionCheck": {
			before:     attributes("a", "old"),
			fail:       map[string]int{"GET project": http.StatusNotFound, "POST authcheck": http.StatusInternalServerError},
			config:     attributes("a", "old"),
			wantError:  notFound,
			wantAction: plancheck.ResourceActionNoop,
		},
		"Delete": {
			before:     attributes("a", "old"),
			fail:       map[string]int{"DELETE project": http.StatusNotFound},
			config:     attributes("a", "old"),
			destroy:    true,
			wantError:  notFound,
			wantAction: plancheck.ResourceActionNoop,
		},
		"CreateOnOldVersion": {
			fail:       map[string]int{"POST projects": http.StatusNotFound},
			config:     attributes("a", "old"),
			wantError:  notFound,
			wantAction: plancheck.ResourceActionCreate,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			project := codersdk.ChatProject{ID: uuid.New(), OwnerID: uuid.New()}
			var instructions codersdk.ChatProjectInstructions
			var acl codersdk.UpdateChatProjectACL
			var mu sync.Mutex
			var fail map[string]int
			var writes []string
			var dropsTemplates bool
			mock := newMockServer(nil)
			defer mock.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				request := r.Method + " " + strings.Replace(path.Base(r.URL.Path), project.ID.String(), "project", 1)
				if r.Method != http.MethodGet {
					writes = append(writes, strings.TrimSpace(request+" "+string(body)))
				}
				if path.Base(r.URL.Path) == "acl" {
					assert.Contains(t, tc.before+tc.config, "acl = {", "%s for a project without acl", request)
				}
				isTemplate := path.Base(path.Dir(r.URL.Path)) == "templates"
				if isTemplate && r.Method == http.MethodDelete { // Also if the answer is 404.
					project.Templates = slices.DeleteFunc(project.Templates, func(template codersdk.ChatProjectTemplate) bool {
						return template.ID.String() == path.Base(r.URL.Path)
					})
				}
				if status, ok := fail[request]; ok {
					message := "Internal error."
					if status == http.StatusNotFound {
						message = "Route not found."
					}
					writeJSON(w, status, codersdk.Response{Message: message})
					return
				}
				if isTemplate {
					if r.Method == http.MethodPut {
						project.Templates = append(project.Templates, codersdk.ChatProjectTemplate{ID: uuid.MustParse(path.Base(r.URL.Path))})
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				switch request {
				case "POST projects":
					var created codersdk.CreateChatProjectRequest
					assert.NoError(t, json.Unmarshal(body, &created))
					assert.NoError(t, json.Unmarshal(body, &project))
					if !dropsTemplates {
						for _, id := range created.TemplateIDs {
							project.Templates = append(project.Templates, codersdk.ChatProjectTemplate{ID: id})
						}
					} else {
						project.DefaultTemplate = nil
					}
					writeJSON(w, http.StatusCreated, project)
				case "GET project":
					writeJSON(w, http.StatusOK, project)
				case "PATCH project":
					assert.NoError(t, json.Unmarshal(body, &project))
					if dropsTemplates {
						project.LimitTemplates = false
					}
					writeJSON(w, http.StatusOK, project)
				case "DELETE project":
					w.WriteHeader(http.StatusNoContent)
				case "GET instructions":
					writeJSON(w, http.StatusOK, instructions)
				case "PUT instructions":
					assert.NoError(t, json.Unmarshal(body, &instructions))
					writeJSON(w, http.StatusOK, instructions)
				case "GET acl":
					var stored codersdk.ChatProjectACL
					for id, role := range acl.UserRoles {
						stored.Users = append(stored.Users, codersdk.ChatProjectUser{MinimalUser: codersdk.MinimalUser{ID: uuid.MustParse(id)}, Role: role})
					}
					writeJSON(w, http.StatusOK, stored)
				case "PATCH acl":
					assert.NoError(t, json.Unmarshal(body, &acl)) // Keeps the other entries.
					maps.DeleteFunc(acl.UserRoles, func(_ string, role codersdk.ChatProjectRole) bool { return role == codersdk.ChatProjectRoleDeleted })
					w.WriteHeader(http.StatusNoContent)
				case "GET available":
					writeJSON(w, http.StatusOK, codersdk.AvailableExperiments{Safe: tc.experiments})
				case "GET experiments":
					writeJSON(w, http.StatusOK, tc.experiments)
				case "POST authcheck":
					writeJSON(w, http.StatusOK, codersdk.AuthorizationResponse{"read": false})
				default:
					mock.Config.Handler.ServeHTTP(w, r)
				}
			}))
			defer srv.Close()
			startFailure := func() {
				mu.Lock()
				defer mu.Unlock()
				fail, writes, dropsTemplates = tc.fail, nil, tc.dropsTemplates
			}
			endFailure := func() {
				mu.Lock()
				defer mu.Unlock()
				fail, dropsTemplates = nil, false
			}
			config := func(attributes string) string {
				return testAgentsProjectConfig(srv.URL, "test-token", agentsSkillMockOrganizationID, attributes)
			}

			var steps []resource.TestStep
			if tc.before != "" {
				steps = append(steps, resource.TestStep{Config: config(tc.before)})
			}
			failing := resource.TestStep{PreConfig: startFailure, Config: config(tc.config), Destroy: tc.destroy}
			if tc.wantError != "" {
				failing.ExpectError = regexp.MustCompile(tc.wantError)
			}
			steps = append(steps, failing)
			if tc.wantState != "" {
				// The first plan of this step does not refresh the state.
				steps = append(steps, resource.TestStep{PreConfig: endFailure, Config: config(tc.wantState), PlanOnly: true})
			}
			steps = append(steps, resource.TestStep{
				PreConfig: endFailure,
				Config:    config(tc.config),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(agentsProjectResourceAddr, tc.wantAction),
				}},
			})
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    steps,
			})
			if tc.wantWrites != nil {
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, tc.wantWrites, writes)
			}
		})
	}
}
