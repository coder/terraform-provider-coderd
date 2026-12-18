package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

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
	"golang.org/x/mod/semver"
)

const (
	agentsSkillResourceAddr       = "coderd_agents_skill.test"
	agentsSkillMockOrganizationID = "00000000-0000-0000-0000-000000000002"
)

func TestAccAgentsSkillResourceValidation(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	const unknownContent = `
resource "terraform_data" "content" {
  input = "---\nname: other\n---\nBody.\n"
}
`
	for name, tc := range map[string]struct {
		nameExpr    string
		contentExpr string
		extra       string
		apply       bool
		planChecks  []plancheck.PlanCheck
		wantError   string
	}{
		"name differs from frontmatter": {
			nameExpr:    `"deploy"`,
			contentExpr: strconv.Quote(testAgentsSkillContent("other", "", "Body.")),
			wantError:   "Skill Name Mismatch",
		},
		"unknown name is deferred": {
			nameExpr:    "terraform_data.name.output",
			contentExpr: strconv.Quote(testAgentsSkillContent("deploy", "", "Body.")),
			extra: `
resource "terraform_data" "name" {
  input = "deploy"
}
`,
		},
		"unknown content is deferred": {
			nameExpr:    `"deploy"`,
			contentExpr: "terraform_data.content.output",
			extra:       unknownContent,
			planChecks: []plancheck.PlanCheck{
				plancheck.ExpectUnknownValue(agentsSkillResourceAddr, tfjsonpath.New("model_invocable")),
			},
		},
		"name is checked while content is unknown": {
			nameExpr:    `"Deploy_Skill"`,
			contentExpr: "terraform_data.content.output",
			extra:       unknownContent,
			wantError:   "must be lowercase alphanumeric words separated by hyphens",
		},
		"name length is checked while content is unknown": {
			nameExpr:    strconv.Quote(strings.Repeat("a", 257)),
			contentExpr: "terraform_data.content.output",
			extra:       unknownContent,
			wantError:   "string length must be at most 256",
		},
		// Coder names the skill from the frontmatter, so a mismatch that is
		// only known at apply time must fail before the create request. The
		// mock server would fail that request with a different error.
		"unknown content is validated at apply": {
			nameExpr:    `"deploy"`,
			contentExpr: "terraform_data.content.output",
			extra:       unknownContent,
			apply:       true,
			wantError:   "Skill Name Mismatch",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := newMockServer(nil)
			defer srv.Close()

			step := resource.TestStep{
				Config: fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = "test-token"
}

resource "coderd_agents_skill" "test" {
  organization_id = %q
  name            = %s
  content         = %s
}
`, srv.URL, agentsSkillMockOrganizationID, tc.nameExpr, tc.contentExpr) + tc.extra,
				PlanOnly:         !tc.apply,
				ConfigPlanChecks: resource.ConfigPlanChecks{PostApplyPostRefresh: tc.planChecks},
			}
			if tc.wantError != "" {
				step.ExpectError = regexp.MustCompile(tc.wantError)
			} else {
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

// The provider checks a SKILL.md with the rules of the Coder SDK it was built
// with, and the server can be older or newer than that SDK. So each file is
// sent to the server first: the plan must fail exactly when the server refuses
// the file.
func TestAccAgentsSkillResourceContentRules(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_skill_rules_acc")
	exp := codersdk.NewExperimentalClient(client)
	organizations, err := client.Organizations(ctx)
	require.NoError(t, err, "list organizations")
	require.NotEmpty(t, organizations, "first user must belong to an organization")
	org := organizations[0]

	if _, err := exp.OrganizationSkills(ctx, org.ID); isHTTPNotFound(err) {
		t.Skip("deployment does not support organization skills")
	}
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "read the Coder version")
	version := buildInfo.CanonicalVersion()

	const head = "---\nname: deploy\n---\n"
	described := func(description string) string {
		return "---\nname: deploy\ndescription: " + description + "\n---\nBody.\n"
	}
	named := func(name string) string {
		return "---\nname: " + name + "\n---\nBody.\n"
	}
	keyed := func(value string) string {
		return "---\nname: deploy\ndisable-model-invocation:" + value + "\n---\nBody.\n"
	}
	longName := strings.Repeat("a", 256)
	for label, tc := range map[string]struct {
		name    string
		content string
	}{
		"minimal":                               {"deploy", head + "Body.\n"},
		"byte order mark and CRLF":              {"deploy", "\xef\xbb\xbf---\r\nname: deploy\r\n---\r\nBody.\r\n"},
		"content of 64 KiB":                     {"deploy", head + strings.Repeat("a", 64*1024-len(head))},
		"name of 256 bytes":                     {longName, named(longName)},
		"name ends in a line break":             {"deploy", named("|\n  deploy\nlicense: MIT")},
		"description of 4096 bytes":             {"deploy", described(strings.Repeat("a", 4096))},
		"description ends in a line break":      {"deploy", described("|\n  " + strings.Repeat("a", 4096) + "\nlicense: MIT")},
		"instructions between comments":         {"deploy", head + "<!-- a -->\nBody.\n<!-- b -->\n"},
		"no frontmatter":                        {"deploy", "Body.\n"},
		"unclosed frontmatter":                  {"deploy", "---\nname: deploy\nBody.\n"},
		"frontmatter is not YAML":               {"deploy", named("[deploy")},
		"no name":                               {"deploy", "---\ndescription: Deploys.\n---\nBody.\n"},
		"name is a number":                      {"123", named("123")},
		"name is not kebab case":                {"Deploy_Skill", named("Deploy_Skill")},
		"name of 257 bytes":                     {longName + "a", named(longName + "a")},
		"multibyte content over 64 KiB":         {"deploy", head + strings.Repeat("語", 64*1024/3)},
		"multibyte description over 4096 bytes": {"deploy", described(strings.Repeat("語", 4096/3+1))},
		"description is a number":               {"deploy", described("123")},
		"description has no value":              {"deploy", described("")},
		"only whitespace after the frontmatter": {"deploy", head + " \n"},
		"only a comment after the frontmatter":  {"deploy", head + "<!-- todo -->\n"},
		"frontmatter is a flow mapping":         {"deploy", "---\n{name: deploy}\n---\nBody.\n"},
		"invocation key is the string yes":      {"deploy", keyed(" yes")},
		"invocation key has no value":           {"deploy", keyed("")},
		"invocation key is a list":              {"deploy", keyed(" [true]")},
		"invocation key is a map":               {"deploy", keyed(" {a: true}")},
		"invocation key is anchored":            {"deploy", keyed(" &a true")},
	} {
		t.Run(label, func(t *testing.T) {
			step := resource.TestStep{
				Config:   testAgentsSkillConfig(client.URL.String(), client.SessionToken(), org.ID.String(), tc.name, tc.content, ""),
				PlanOnly: true,
			}
			skill, err := exp.CreateOrganizationSkill(ctx, org.ID, codersdk.CreateSkillRequest{Content: tc.content})
			if err == nil {
				require.NoError(t, exp.DeleteOrganizationSkill(ctx, org.ID, skill.Name), "delete the skill")
				// The SDK applies this rule to every server, so the plan
				// fails for a file that an older server accepts.
				if _, err := codersdk.ParseSkillContent(tc.content); errors.Is(err, codersdk.ErrSkillInvocationKeyInvalid) && semver.Compare(version, "v2.40.0") < 0 {
					t.Skipf("Coder %s accepts this file; the invocation key rule is new in v2.40.0", version)
				}
				step.ExpectNonEmptyPlan = true
			} else {
				var apiErr *codersdk.Error
				require.ErrorAs(t, err, &apiErr)
				require.Equal(t, http.StatusBadRequest, apiErr.StatusCode(), "the server must refuse the file, got: %s", err)
				t.Logf("Coder refuses this file: %s %s", apiErr.Message, apiErr.Detail)
				step.ExpectError = regexp.MustCompile("Invalid Skill Content|Invalid Attribute Value")
			}
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

func TestAccAgentsSkillResourceUnsupportedVersion(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	mock := newMockServer(nil)
	defer mock.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/skills") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Route not found."}`))
			return
		}
		mock.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      testAgentsSkillConfig(srv.URL, "test-token", agentsSkillMockOrganizationID, "deploy", testAgentsSkillContent("deploy", "", "Body."), ""),
			ExpectError: regexp.MustCompile("Unsupported Coder Version"),
		}},
	})
}

// TestAccAgentsSkillResourceCreateFollowUpFails covers a request that fails
// after Coder has stored the new skill. The skill must stay in state, tainted,
// so that the next apply replaces it. Until then the skill exists, so a
// failure to turn it off must not also leave it shared with everyone.
func TestAccAgentsSkillResourceCreateFollowUpFails(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	const acl = "acl = {\n    users  = [\"11111111-1111-1111-1111-111111111111\"]\n    groups = []\n  }"
	for name, tc := range map[string]struct {
		extra     string
		fail      string
		wantError string
	}{
		"ACLUpdate": {
			extra:     acl,
			fail:      "PATCH /deploy/acl",
			wantError: "Unable to update skill access",
		},
		"TurnOff": {
			extra:     "enabled = false\n  " + acl,
			fail:      "PATCH /deploy",
			wantError: "unable to turn it off",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			content := testAgentsSkillContent("deploy", "", "Body.")
			skill := codersdk.Skill{
				SkillMetadata: codersdk.SkillMetadata{ID: uuid.New(), Name: "deploy", Enabled: true, ModelInvocable: true},
				Content:       content,
			}
			mock := newMockServer(nil)
			defer mock.Close()
			var mu sync.Mutex
			var requests []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, route, ok := strings.Cut(r.URL.Path, "/skills")
				if !ok {
					mock.Config.Handler.ServeHTTP(w, r)
					return
				}
				request := r.Method + " " + route
				mu.Lock()
				requests = append(requests, request)
				mu.Unlock()
				status, body := http.StatusOK, any(skill)
				switch {
				case request == tc.fail:
					status, body = http.StatusInternalServerError, codersdk.Response{Message: "Internal error."}
				case r.Method == http.MethodPost:
					status = http.StatusCreated
				case r.Method == http.MethodDelete, request == "PATCH /deploy/acl":
					status, body = http.StatusNoContent, nil
				case request == "GET /deploy/acl":
					body = codersdk.OrganizationSkillACL{}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if body != nil {
					_ = json.NewEncoder(w).Encode(body)
				}
			}))
			defer srv.Close()

			config := testAgentsSkillConfig(srv.URL, "test-token", agentsSkillMockOrganizationID, "deploy", content, tc.extra)
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config:      config,
						ExpectError: regexp.MustCompile(tc.wantError),
					},
					{
						Config:             config,
						PlanOnly:           true,
						ExpectNonEmptyPlan: true,
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PostApplyPostRefresh: []plancheck.PlanCheck{
								plancheck.ExpectResourceAction(agentsSkillResourceAddr, plancheck.ResourceActionReplace),
							},
						},
					},
				},
			})
			mu.Lock()
			defer mu.Unlock()
			require.Contains(t, requests, "PATCH /deploy/acl")
		})
	}
}

func TestAccAgentsSkillResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_skill_acc")
	exp := codersdk.NewExperimentalClient(client)
	organizations, err := client.Organizations(ctx)
	require.NoError(t, err, "list organizations")
	require.NotEmpty(t, organizations, "first user must belong to an organization")
	org := organizations[0]

	if _, err := exp.OrganizationSkills(ctx, org.ID); isHTTPNotFound(err) {
		t.Skip("deployment does not support organization skills")
	}

	config := func(name, content, extra string) string {
		return testAgentsSkillConfig(client.URL.String(), client.SessionToken(), org.ID.String(), name, content, extra)
	}
	initial := testAgentsSkillContent("deploy", "", "Run the deploy checklist.")
	edited := testAgentsSkillContent("deploy", "", "Run the deploy checklist, then post in #releases.")
	manualOnly := testAgentsSkillContent("deploy", "disable-model-invocation: true\n", "Run the deploy checklist, then post in #releases.")
	renamed := testAgentsSkillContent("deploy-v2", "", "Run the deploy checklist, then post in #releases.")

	member, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           "skill-acl@coder.com",
		Username:        "skill-acl",
		Password:        "SomeSecurePassword!",
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{org.ID},
	})
	require.NoError(t, err, "create an organization member")
	memberOnly := fmt.Sprintf(`acl = {
    users  = [%q]
    groups = []
  }`, member.ID)
	everyone, justMember := []uuid.UUID{org.ID}, []uuid.UUID{member.ID}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			skills, err := exp.OrganizationSkills(ctx, org.ID)
			if err != nil {
				return err
			}
			if len(skills) != 0 {
				return fmt.Errorf("expected no organization skills after destroy, got %v", skills)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				// The create request cannot turn a skill off, so this
				// exercises the follow-up update.
				Config: config("deploy", initial, "enabled = false"),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAgentsSkill(ctx, exp, org.ID, "deploy", initial, false, true),
					checkAgentsSkillACL(ctx, exp, org.ID, "deploy", nil, everyone),
				),
			},
			{
				Config: config("deploy", initial, ""),
				Check:  checkAgentsSkill(ctx, exp, org.ID, "deploy", initial, true, true),
			},
			{
				Config: config("deploy", initial, memberOnly),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsSkillResourceAddr, plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAgentsSkill(ctx, exp, org.ID, "deploy", initial, true, true),
					checkAgentsSkillACL(ctx, exp, org.ID, "deploy", justMember, nil),
				),
			},
			{
				// With acl removed from the configuration, Terraform leaves
				// the list as it is.
				Config: config("deploy", edited, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsSkillResourceAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(agentsSkillResourceAddr, tfjsonpath.New("model_invocable"), knownvalue.Bool(true)),
						plancheck.ExpectKnownValue(agentsSkillResourceAddr, tfjsonpath.New("acl"), knownvalue.ObjectExact(map[string]knownvalue.Check{
							"users":  knownvalue.SetExact([]knownvalue.Check{knownvalue.StringExact(member.ID.String())}),
							"groups": knownvalue.SetExact([]knownvalue.Check{}),
						})),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAgentsSkill(ctx, exp, org.ID, "deploy", edited, true, true),
					checkAgentsSkillACL(ctx, exp, org.ID, "deploy", justMember, nil),
				),
			},
			{
				Config: config("deploy", manualOnly, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectKnownValue(agentsSkillResourceAddr, tfjsonpath.New("model_invocable"), knownvalue.Bool(false)),
					},
				},
				Check: checkAgentsSkill(ctx, exp, org.ID, "deploy", manualOnly, true, false),
			},
			{
				// Coder 2.40 and later return content rewritten to agree with
				// the stored setting, so the setting must follow the file.
				Config: config("deploy", edited, ""),
				Check:  checkAgentsSkill(ctx, exp, org.ID, "deploy", edited, true, true),
			},
			{
				ResourceName:      agentsSkillResourceAddr,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateId:     org.Name + "/deploy",
			},
			{
				PreConfig: func() {
					_, err := exp.UpdateOrganizationSkill(ctx, org.ID, "deploy", codersdk.UpdateSkillRequest{
						Enabled:        new(false),
						ModelInvocable: new(false),
					})
					require.NoError(t, err, "change the skill outside Terraform")
					require.NoError(t, exp.UpdateOrganizationSkillACL(ctx, org.ID, "deploy", codersdk.UpdateOrganizationSkillACLRequest{
						GroupRoles: map[string]codersdk.OrganizationSkillRole{org.ID.String(): codersdk.OrganizationSkillRoleRead},
					}), "change the access list outside Terraform")
				},
				Config: config("deploy", edited, memberOnly),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsSkillResourceAddr, plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAgentsSkill(ctx, exp, org.ID, "deploy", edited, true, true),
					checkAgentsSkillACL(ctx, exp, org.ID, "deploy", justMember, nil),
				),
			},
			{
				Config: config("deploy-v2", renamed, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsSkillResourceAddr, plancheck.ResourceActionReplace),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAgentsSkill(ctx, exp, org.ID, "deploy-v2", renamed, true, true),
					checkAgentsSkillACL(ctx, exp, org.ID, "deploy-v2", nil, everyone),
					func(*terraform.State) error {
						if _, err := exp.OrganizationSkillByName(ctx, org.ID, "deploy"); !isNotFound(err) {
							return fmt.Errorf("expected the replaced skill to be deleted, got error: %v", err)
						}
						return nil
					},
				),
			},
			{
				PreConfig: func() {
					require.NoError(t, exp.DeleteOrganizationSkill(ctx, org.ID, "deploy-v2"), "delete the skill outside Terraform")
				},
				Config: config("deploy-v2", renamed, memberOnly),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(agentsSkillResourceAddr, plancheck.ResourceActionCreate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAgentsSkill(ctx, exp, org.ID, "deploy-v2", renamed, true, true),
					checkAgentsSkillACL(ctx, exp, org.ID, "deploy-v2", justMember, nil),
				),
			},
		},
	})
}

// TestAccAgentsSkillResourceTokenCannotShare covers a token that can create,
// read, update and delete skills, but not share them. Coder does not show
// such a token the access list of a skill.
func TestAccAgentsSkillResourceTokenCannotShare(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	// A custom role needs a license.
	client := integration.StartCoder(ctx, t, "agents_skill_no_share_acc", integration.UseLicense)
	exp := codersdk.NewExperimentalClient(client)
	org := accDefaultOrganization(ctx, t, client)
	if _, err := exp.OrganizationSkills(ctx, org.ID); isHTTPNotFound(err) {
		t.Skip("deployment does not support organization skills")
	}

	const email, password = "skill-editor@coder.com", "SomeSecurePassword!"
	editor, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           email,
		Username:        "skill-editor",
		Password:        password,
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{org.ID},
	})
	require.NoError(t, err, "create an organization member")
	role, err := client.CreateOrganizationRole(ctx, codersdk.Role{
		Name:           "skill-editor",
		OrganizationID: org.ID.String(),
		OrganizationPermissions: codersdk.CreatePermissions(map[codersdk.RBACResource][]codersdk.RBACAction{
			codersdk.ResourceOrganizationSkill: {codersdk.ActionCreate, codersdk.ActionRead, codersdk.ActionUpdate, codersdk.ActionDelete},
		}),
	})
	require.NoError(t, err, "create a role that cannot share skills")
	_, err = client.UpdateOrganizationMemberRoles(ctx, org.ID, editor.ID.String(), codersdk.UpdateRoles{Roles: []string{role.Name}})
	require.NoError(t, err, "give the member the role")
	editorToken := accSessionToken(ctx, t, client, email, password)

	config := func(token, content, extra string) string {
		return testAgentsSkillConfig(client.URL.String(), token, org.ID.String(), "deploy", content, extra)
	}
	initial := testAgentsSkillContent("deploy", "", "Run the deploy checklist.")
	edited := testAgentsSkillContent("deploy", "", "Run the deploy checklist, then post in #releases.")
	editorOnly := fmt.Sprintf(`acl = {
    users  = [%q]
    groups = []
  }`, editor.ID)
	justEditor := []uuid.UUID{editor.ID}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config(editorToken, initial, ""),
				Check:  checkAgentsSkill(ctx, exp, org.ID, "deploy", initial, true, true),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(agentsSkillResourceAddr, tfjsonpath.New("acl"), knownvalue.Null()),
				},
			},
			{
				Config: config(client.SessionToken(), initial, editorOnly),
				Check:  checkAgentsSkillACL(ctx, exp, org.ID, "deploy", justEditor, nil),
			},
			{
				// State keeps the list that the token cannot read.
				Config: config(editorToken, edited, editorOnly),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAgentsSkill(ctx, exp, org.ID, "deploy", edited, true, true),
					checkAgentsSkillACL(ctx, exp, org.ID, "deploy", justEditor, nil),
				),
			},
		},
	})
}

func testAgentsSkillContent(name, frontmatter, body string) string {
	return "---\nname: " + name + "\ndescription: Test skill.\n" + frontmatter + "---\n\n" + body + "\n"
}

func testAgentsSkillConfig(url, token, organizationID, name, content, extra string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_skill" "test" {
  organization_id = %q
  name            = %q
  content         = %q
  %s
}
`, url, token, organizationID, name, content, extra)
}

func checkAgentsSkill(ctx context.Context, exp *codersdk.ExperimentalClient, organizationID uuid.UUID, name, content string, enabled, modelInvocable bool) resource.TestCheckFunc {
	return resource.ComposeAggregateTestCheckFunc(
		resource.TestCheckResourceAttr(agentsSkillResourceAddr, "enabled", strconv.FormatBool(enabled)),
		resource.TestCheckResourceAttr(agentsSkillResourceAddr, "model_invocable", strconv.FormatBool(modelInvocable)),
		func(*terraform.State) error {
			skill, err := exp.OrganizationSkillByName(ctx, organizationID, name)
			if err != nil {
				return err
			}
			if skill.Content != content || skill.Enabled != enabled || skill.ModelInvocable != modelInvocable {
				return fmt.Errorf("skill %q on the server has enabled=%t model_invocable=%t content=%q, want enabled=%t model_invocable=%t content=%q",
					name, skill.Enabled, skill.ModelInvocable, skill.Content, enabled, modelInvocable, content)
			}
			return nil
		},
	)
}

func checkAgentsSkillACL(ctx context.Context, exp *codersdk.ExperimentalClient, organizationID uuid.UUID, name string, users, groups []uuid.UUID) resource.TestCheckFunc {
	return checkAgentsACL(agentsSkillResourceAddr, users, groups, func() (users, groups []uuid.UUID, err error) {
		acl, err := exp.OrganizationSkillACL(ctx, organizationID, name)
		for _, user := range acl.Users {
			users = append(users, user.ID)
		}
		for _, group := range acl.Groups {
			groups = append(groups, group.ID)
		}
		return users, groups, err
	})
}
