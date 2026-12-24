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

const (
	agentsProjectSkillResourceAddr = "coderd_agents_project_skill.test"
	agentsProjectSkillNotFound     = "Agents Project or Skill Not Found, Insufficient Permissions, or Unsupported"
)

// testAgentsProjectSkill returns the resource without a provider block.
// projectID is an expression.
func testAgentsProjectSkill(organizationID, projectID, content, attributes string) string {
	return fmt.Sprintf(`
resource "coderd_agents_project_skill" "test" {
  organization_id = %q
  project_id      = %s
  name            = "deploy"
  content         = %q
  %s
}
`, organizationID, projectID, content, attributes)
}

func testAgentsProjectSkillConfig(url, token, organizationID string, projectID uuid.UUID, content, attributes string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}
`, url, token) + testAgentsProjectSkill(organizationID, fmt.Sprintf("%q", projectID), content, attributes)
}

func TestAccAgentsProjectSkillResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_project_skill_acc", integration.CoderExperiments(string(codersdk.ExperimentChatProjectSharing)))
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	version := buildInfo.CanonicalVersion()
	if semver.Compare(version, "v"+agentsProjectSkillMinVersion) < 0 {
		t.Skipf("project skills require Coder %s or later", agentsProjectSkillMinVersion)
	}
	hasDisplayName := semver.Compare(version, "v"+agentsProjectSkillDisplayNameMinVersion) >= 0
	org := accDefaultOrganization(ctx, t, client)
	exp := codersdk.NewExperimentalClient(client)

	const email = "skill-author@coder.com"
	member, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           email,
		Username:        "skill-author",
		Password:        accUserPassword,
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{org.ID},
	})
	require.NoError(t, err, "create an organization member")
	memberToken := accSessionToken(ctx, t, client, email)

	initial := testAgentsSkillContent("deploy", "", "Run the deploy checklist.")

	// A normal member manages the skill, so the lookup of a deleted project
	// works only if it asks about projects of this owner.
	t.Run("Lifecycle", func(t *testing.T) {
		memberClient := codersdk.New(client.URL)
		memberClient.SetSessionToken(memberToken)
		exp := codersdk.NewExperimentalClient(memberClient)
		config := func(content, attributes string) string {
			return testAgentsProjectConfig(client.URL.String(), memberToken, org.ID.String(), `  name = "Backend"`) +
				testAgentsProjectSkill(org.ID.String(), agentsProjectResourceAddr+".id", content, attributes)
		}
		edited := testAgentsSkillContent("deploy", "", "Run the deploy checklist, then post in #releases.")
		manualOnly := testAgentsSkillContent("deploy", "disable-model-invocation: true\n", "Run the deploy checklist.")

		projectID := func() (uuid.UUID, error) {
			projects, err := exp.ListChatProjects(ctx)
			if err == nil && len(projects) != 1 {
				err = fmt.Errorf("Coder has the projects %+v, want one", projects)
			}
			if err != nil {
				return uuid.Nil, err
			}
			return projects[0].ID, nil
		}
		check := func(want codersdk.Skill) resource.TestCheckFunc {
			return func(*terraform.State) error {
				id, err := projectID()
				if err != nil {
					return err
				}
				got, err := exp.ChatProjectSkill(ctx, org.ID, id, "deploy")
				if err != nil {
					return err
				}
				if got.Content != want.Content || got.Enabled != want.Enabled || got.ModelInvocable != want.ModelInvocable ||
					got.Action != want.Action || got.DisplayName != want.DisplayName {
					return fmt.Errorf("Coder has the skill %+v, want %+v", got, want)
				}
				return nil
			}
		}
		expect := func(project, skill plancheck.ResourceActionType, checks ...plancheck.PlanCheck) resource.ConfigPlanChecks {
			return resource.ConfigPlanChecks{PreApply: append(checks,
				plancheck.ExpectResourceAction(agentsProjectResourceAddr, project),
				plancheck.ExpectResourceAction(agentsProjectSkillResourceAddr, skill),
			)}
		}

		withDisplayName := resource.TestStep{
			Config: config(edited, "action = true\n  display_name = \"Deploy now\""),
			Check:  check(codersdk.Skill{Content: edited, SkillMetadata: codersdk.SkillMetadata{Enabled: true, ModelInvocable: true, Action: true, DisplayName: "Deploy now"}}),
		}
		if !hasDisplayName {
			withDisplayName.ExpectError = regexp.MustCompile(`requires\s+Coder\s+v2.40.0`)
		}
		importID := func(format string) resource.ImportStateIdFunc {
			return func(*terraform.State) (string, error) {
				id, err := projectID()
				return strings.NewReplacer("ORG", org.Name, "PROJECT", id.String()).Replace(format), err
			}
		}

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: config(initial, "enabled = false\n  action = true"),
					Check:  check(codersdk.Skill{Content: initial, SkillMetadata: codersdk.SkillMetadata{ModelInvocable: true, Action: true}}),
				},
				{
					Config: config(edited, "action = true"),
					ConfigPlanChecks: expect(plancheck.ResourceActionNoop, plancheck.ResourceActionUpdate,
						plancheck.ExpectKnownValue(agentsProjectSkillResourceAddr, tfjsonpath.New("id"), knownvalue.NotNull()),
					),
					Check: check(codersdk.Skill{Content: edited, SkillMetadata: codersdk.SkillMetadata{Enabled: true, ModelInvocable: true, Action: true}}),
				},
				withDisplayName,
				{
					ResourceName:      agentsProjectSkillResourceAddr,
					ImportState:       true,
					ImportStateVerify: true,
					ImportStateIdFunc: importID("ORG/PROJECT/deploy"),
				},
				{
					ResourceName:      agentsProjectSkillResourceAddr,
					ImportState:       true,
					ImportStateIdFunc: importID("ORG/PROJECT"),
					ExpectError:       regexp.MustCompile("Invalid Import ID"),
				},
				{
					ResourceName:      agentsProjectSkillResourceAddr,
					ImportState:       true,
					ImportStateIdFunc: importID("ORG/Backend/deploy"),
					ExpectError:       regexp.MustCompile(`"Backend" is\s+not\s+a\s+project\s+ID`),
				},
				{
					Config: config(manualOnly, ""),
					ConfigPlanChecks: expect(plancheck.ResourceActionNoop, plancheck.ResourceActionUpdate,
						plancheck.ExpectKnownValue(agentsProjectSkillResourceAddr, tfjsonpath.New("model_invocable"), knownvalue.Bool(false)),
					),
					Check: check(codersdk.Skill{Content: manualOnly, SkillMetadata: codersdk.SkillMetadata{Enabled: true}}),
				},
				{
					PreConfig: func() {
						id, err := projectID()
						require.NoError(t, err)
						_, err = exp.UpdateChatProjectSkill(ctx, org.ID, id, "deploy", codersdk.UpdateSkillRequest{Action: new(true)})
						require.NoError(t, err, "change the skill outside Terraform")
					},
					// Without the frontmatter key, Coder would keep the stored
					// model_invocable.
					Config:           config(edited, ""),
					ConfigPlanChecks: expect(plancheck.ResourceActionNoop, plancheck.ResourceActionUpdate),
					Check:            check(codersdk.Skill{Content: edited, SkillMetadata: codersdk.SkillMetadata{Enabled: true, ModelInvocable: true}}),
				},
				{
					PreConfig: func() {
						id, err := projectID()
						require.NoError(t, err)
						require.NoError(t, exp.DeleteChatProjectSkill(ctx, org.ID, id, "deploy"), "delete the skill outside Terraform")
					},
					Config:           config(initial, ""),
					ConfigPlanChecks: expect(plancheck.ResourceActionNoop, plancheck.ResourceActionCreate),
				},
				{
					PreConfig: func() {
						id, err := projectID()
						require.NoError(t, err)
						require.NoError(t, exp.DeleteChatProject(ctx, org.ID, id), "delete the project outside Terraform")
					},
					Config:           config(initial, ""),
					ConfigPlanChecks: expect(plancheck.ResourceActionCreate, plancheck.ResourceActionCreate),
					Check:            check(codersdk.Skill{Content: initial, SkillMetadata: codersdk.SkillMetadata{Enabled: true, ModelInvocable: true}}),
				},
			},
		})
	})

	// The plan must fail exactly when Coder refuses a value, or stores another
	// display name than it was sent. TestAccAgentsSkillResourceContentRules
	// has the other samples of content.
	t.Run("Rules", func(t *testing.T) {
		project, err := exp.CreateChatProject(ctx, org.ID, codersdk.CreateChatProjectRequest{Name: "Rules"})
		require.NoError(t, err, "create a project")
		for _, tc := range []struct {
			attribute, value string
			onlyPlanRefuses  bool
		}{
			{attribute: "content", value: "Body.\n"},
			// Coder takes "" for no display name. In Terraform, only an
			// omitted attribute means that.
			{attribute: "display_name", value: "", onlyPlanRefuses: true},
			{attribute: "display_name", value: " "},
			{attribute: "display_name", value: " a"},
			{attribute: "display_name", value: "a "},
			{attribute: "display_name", value: "\u00a0a"},
			{attribute: "display_name", value: "a\nb"},
			{attribute: "display_name", value: "a\tb"},
			{attribute: "display_name", value: "a\u0085b"},
			{attribute: "display_name", value: "a\u2028b"},
			{attribute: "display_name", value: "a\u2029b"},
			{attribute: "display_name", value: "a\u00a0b"},
			{attribute: "display_name", value: strings.Repeat("a", codersdk.MaxSkillDisplayNameLength)},
			{attribute: "display_name", value: strings.Repeat("a", codersdk.MaxSkillDisplayNameLength+1)},
			{attribute: "display_name", value: strings.Repeat("é", codersdk.MaxSkillDisplayNameLength)},
		} {
			t.Run(fmt.Sprintf("%s %.12q of %d bytes", tc.attribute, tc.value, len(tc.value)), func(t *testing.T) {
				req := codersdk.CreateSkillRequest{Content: initial}
				attributes := ""
				if tc.attribute == "content" {
					req.Content = tc.value
				} else {
					if !hasDisplayName {
						t.Skipf("display_name requires Coder %s or later", agentsProjectSkillDisplayNameMinVersion)
					}
					req.DisplayName = &tc.value
					attributes = fmt.Sprintf("display_name = %q", tc.value)
				}

				skill, err := exp.CreateChatProjectSkill(ctx, org.ID, project.ID, req)
				if err == nil {
					require.NoError(t, exp.DeleteChatProjectSkill(ctx, org.ID, project.ID, skill.Name), "delete the skill")
				} else {
					var apiErr *codersdk.Error
					require.ErrorAs(t, err, &apiErr)
					require.Equal(t, http.StatusBadRequest, apiErr.StatusCode(), "Coder must refuse the value, got: %s", err)
				}

				step := resource.TestStep{
					Config:             testAgentsProjectSkillConfig(client.URL.String(), client.SessionToken(), org.ID.String(), project.ID, req.Content, attributes),
					PlanOnly:           true,
					ExpectNonEmptyPlan: true,
				}
				accepted := err == nil && (req.DisplayName == nil || skill.DisplayName == *req.DisplayName)
				if tc.onlyPlanRefuses {
					require.True(t, accepted, "Coder must accept the value, got: %v", err)
				}
				if !accepted || tc.onlyPlanRefuses {
					step.ExpectError = regexp.MustCompile("Invalid Attribute Value|Invalid Skill Content")
				}
				resource.Test(t, resource.TestCase{
					IsUnitTest:               true,
					ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
					Steps:                    []resource.TestStep{step},
				})
			})
		}
	})

	// The project is not in the configuration, because its error would hide
	// the error of the skill.
	t.Run("OtherToken", func(t *testing.T) {
		project, err := exp.CreateChatProject(ctx, org.ID, codersdk.CreateChatProjectRequest{Name: "Private"})
		require.NoError(t, err, "create a project")
		config := func(token string) string {
			return testAgentsProjectSkillConfig(client.URL.String(), token, org.ID.String(), project.ID, initial, "")
		}
		notFound := regexp.MustCompile(agentsProjectSkillNotFound)
		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			CheckDestroy: func(*terraform.State) error {
				skills, err := exp.ChatProjectSkills(ctx, org.ID, project.ID)
				if err == nil && len(skills) > 0 {
					err = fmt.Errorf("skills in Coder after the destroy: %+v", skills)
				}
				return err
			},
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
					// Now the token can read the project and the skill, but
					// Coder still answers 404 to every change.
					PreConfig: func() {
						require.NoError(t, exp.UpdateChatProjectACL(ctx, org.ID, project.ID, codersdk.UpdateChatProjectACL{
							UserRoles: map[string]codersdk.ChatProjectRole{member.ID.String(): codersdk.ChatProjectRoleUse},
						}), "share the project")
					},
					Config:   config(memberToken),
					PlanOnly: true,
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

// TestAccAgentsProjectSkillResourceRequests covers the requests that the
// provider sends, and what Terraform does next after one that failed.
func TestAccAgentsProjectSkillResourceRequests(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	// The ID in every answer of newMockServer.
	const organizationID = "00000000-0000-0000-0000-000000000001"
	const (
		action      = "action = true\n  "
		displayName = "display_name = \"Deploy\"\n  "
	)
	unsupported := `requires\s+Coder\s+v2.40.0`
	for name, tc := range map[string]struct {
		imported     bool   // The first step imports the skill.
		before       string // The first step applies these attributes.
		attributes   string // Applied, or destroyed, during the failure.
		destroy      bool
		noRefresh    bool
		fail         map[string]int // The status of each request that fails.
		oldVersion   bool           // Coder does not know display_name during the failure.
		wantError    string
		wantAction   plancheck.ResourceActionType // After the failure.
		wantRequests []string                     // Repeated ones count once.
	}{
		"ChangeAction": {
			before:       displayName,
			attributes:   displayName + action,
			wantAction:   plancheck.ResourceActionNoop,
			wantRequests: []string{"GET project", "POST skills", "GET deploy", `PATCH deploy {"action":true}`, "GET deploy", "DELETE deploy"},
		},
		"ChangeDisplayName": {
			before:       action,
			attributes:   action + displayName,
			wantAction:   plancheck.ResourceActionNoop,
			wantRequests: []string{"GET project", "POST skills", "GET deploy", `PATCH deploy {"display_name":"Deploy"}`, "GET deploy", "DELETE deploy"},
		},
		"Import": {
			imported:     true,
			wantAction:   plancheck.ResourceActionNoop,
			wantRequests: []string{"GET project", "GET deploy", "DELETE deploy"},
		},
		"TurnOffAtCreate": {
			attributes: "enabled = false",
			fail:       map[string]int{"PATCH deploy": http.StatusInternalServerError},
			wantError:  `Unable to turn off skill "deploy"`,
			wantAction: plancheck.ResourceActionReplace,
		},
		"GoneAtDelete": {
			before:     action,
			attributes: action,
			destroy:    true,
			noRefresh:  true,
			fail:       map[string]int{"DELETE deploy": http.StatusNotFound, "GET deploy": http.StatusNotFound},
			wantAction: plancheck.ResourceActionCreate,
		},
		"DisplayNameAtCreateOnOldVersion": {
			attributes: displayName,
			oldVersion: true,
			wantError:  unsupported,
			wantAction: plancheck.ResourceActionReplace,
		},
		"DisplayNameOnOldVersion": {
			before:     action,
			attributes: action + displayName,
			oldVersion: true,
			wantError:  unsupported,
			wantAction: plancheck.ResourceActionUpdate,
		},
		"DisplayNameAndActionOnOldVersion": {
			attributes: action + displayName,
			before:     "enabled = true",
			oldVersion: true,
			wantError:  unsupported,
			wantAction: plancheck.ResourceActionUpdate,
			wantRequests: []string{
				"GET project", "POST skills", "GET deploy",
				`PATCH deploy {"action":true,"display_name":"Deploy"}`, "GET deploy",
				`PATCH deploy {"display_name":"Deploy"}`, "GET deploy", "DELETE deploy",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			content := testAgentsSkillContent("deploy", "", "Body.")
			project := codersdk.ChatProject{ID: uuid.New(), OwnerID: uuid.New()}
			skill := codersdk.Skill{
				SkillMetadata: codersdk.SkillMetadata{ID: uuid.New(), Name: "deploy", Enabled: true, ModelInvocable: true},
				Content:       content,
			}
			var mu sync.Mutex
			var fail map[string]int
			var oldVersion bool
			var requests []string
			mock := newMockServer(nil)
			defer mock.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.Path, "/chats/projects/") {
					mock.Config.Handler.ServeHTTP(w, r)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				request := r.Method + " " + strings.Replace(path.Base(r.URL.Path), project.ID.String(), "project", 1)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				logged := request
				if r.Method == http.MethodPatch {
					logged += " " + strings.TrimSpace(string(body))
				}
				requests = append(requests, logged)
				if status, ok := fail[request]; ok {
					writeJSON(w, status, codersdk.Response{Message: http.StatusText(status)})
					return
				}
				if len(body) > 0 {
					fields := map[string]json.RawMessage{}
					assert.NoError(t, json.Unmarshal(body, &fields))
					if oldVersion {
						delete(fields, "display_name")
					}
					if len(fields) == 0 {
						writeJSON(w, http.StatusBadRequest, codersdk.Response{Message: "No skill fields to update."})
						return
					}
					body, err = json.Marshal(fields)
					assert.NoError(t, err)
				}
				switch request {
				case "GET project":
					writeJSON(w, http.StatusOK, project)
				case "POST skills":
					skill.Enabled, skill.DisplayName = true, ""
					assert.NoError(t, json.Unmarshal(body, &skill))
					writeJSON(w, http.StatusCreated, skill)
				case "PATCH deploy":
					assert.NoError(t, json.Unmarshal(body, &skill))
					writeJSON(w, http.StatusOK, skill)
				case "GET deploy":
					writeJSON(w, http.StatusOK, skill)
				case "DELETE deploy":
					w.WriteHeader(http.StatusNoContent)
				default:
					assert.Fail(t, "unexpected request", request)
				}
			}))
			defer srv.Close()
			startFailure := func() {
				mu.Lock()
				defer mu.Unlock()
				fail, oldVersion = tc.fail, tc.oldVersion
			}
			endFailure := func() {
				mu.Lock()
				defer mu.Unlock()
				fail, oldVersion = nil, false
			}
			config := func(attributes string) string {
				return testAgentsProjectSkillConfig(srv.URL, "test-token", organizationID, project.ID, content, attributes)
			}

			var steps []resource.TestStep
			if tc.imported {
				steps = append(steps, resource.TestStep{
					Config:             config(tc.attributes),
					ResourceName:       agentsProjectSkillResourceAddr,
					ImportState:        true,
					ImportStateId:      "coder/" + project.ID.String() + "/deploy",
					ImportStatePersist: true,
				})
			}
			if tc.before != "" {
				steps = append(steps, resource.TestStep{Config: config(tc.before)})
			}
			failing := resource.TestStep{PreConfig: startFailure, Config: config(tc.attributes), Destroy: tc.destroy}
			if tc.wantError != "" {
				failing.ExpectError = regexp.MustCompile(tc.wantError)
			}
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				AdditionalCLIOptions:     &resource.AdditionalCLIOptions{Plan: resource.PlanOptions{NoRefresh: tc.noRefresh}},
				Steps: append(steps, failing, resource.TestStep{
					PreConfig: endFailure,
					Config:    config(tc.attributes),
					ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsProjectSkillResourceAddr, tc.wantAction),
					}},
				}),
			})
			if tc.wantRequests != nil {
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, tc.wantRequests, slices.Compact(requests))
			}
		})
	}
}
