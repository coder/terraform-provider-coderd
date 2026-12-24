package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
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

func TestAccAgentsProjectResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_project_acc")
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+agentsProjectMinVersion) < 0 {
		t.Skipf("projects require Coder %s or later", agentsProjectMinVersion)
	}
	org := accDefaultOrganization(ctx, t, client)

	const email, password = "project-owner@coder.com", "SomeSecurePassword!"
	member, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           email,
		Username:        "project-owner",
		Password:        password,
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{org.ID},
	})
	require.NoError(t, err, "create an organization member")
	memberToken := accSessionToken(ctx, t, client, email, password)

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
	for name, tc := range map[string]struct {
		before     string         // Applied while every request works.
		fail       map[string]int // The status of each request that fails.
		config     string         // Applied, or destroyed, during the failure.
		destroy    bool
		wantError  string
		wantState  string // The configuration that the state then matches.
		wantAction plancheck.ResourceActionType
		wantWrites []string // From the failure to the end of the test.
	}{
		"InstructionsAtCreate": {
			fail:       map[string]int{"PUT instructions": http.StatusInternalServerError},
			config:     attributes("a", "old"),
			wantError:  "Unable to update the instructions",
			wantAction: plancheck.ResourceActionReplace,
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
			before:     attributes("a", "old"),
			config:     attributes("b", "old"),
			wantAction: plancheck.ResourceActionNoop,
			wantWrites: []string{`PATCH project {"name":"b"}`, `DELETE project`},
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
			var mu sync.Mutex
			var fail map[string]int
			var writes []string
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
				if status, ok := fail[request]; ok {
					message := "Internal error."
					if status == http.StatusNotFound {
						message = "Route not found."
					}
					writeJSON(w, status, codersdk.Response{Message: message})
					return
				}
				switch request {
				case "POST projects":
					assert.NoError(t, json.Unmarshal(body, &project))
					writeJSON(w, http.StatusCreated, project)
				case "GET project":
					writeJSON(w, http.StatusOK, project)
				case "PATCH project":
					assert.NoError(t, json.Unmarshal(body, &project))
					writeJSON(w, http.StatusOK, project)
				case "DELETE project":
					w.WriteHeader(http.StatusNoContent)
				case "GET instructions":
					writeJSON(w, http.StatusOK, instructions)
				case "PUT instructions":
					assert.NoError(t, json.Unmarshal(body, &instructions))
					writeJSON(w, http.StatusOK, instructions)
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
				fail, writes = tc.fail, nil
			}
			endFailure := func() {
				mu.Lock()
				defer mu.Unlock()
				fail = nil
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
