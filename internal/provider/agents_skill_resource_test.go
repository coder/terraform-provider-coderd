package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/require"
)

const agentsSkillResourceAddr = "coderd_agents_skill.test"

func TestParseAgentsSkillFrontmatter(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		content            string
		wantName           string
		wantModelInvocable bool
		wantErr            string
	}{
		"minimal": {
			content:            "---\nname: deploy\n---\nBody.\n",
			wantName:           "deploy",
			wantModelInvocable: true,
		},
		"byte order mark and CRLF": {
			content:            "\xef\xbb\xbf---\r\nname: deploy\r\ndisable-model-invocation: true\r\n---\r\nBody.\r\n",
			wantName:           "deploy",
			wantModelInvocable: false,
		},
		"block scalar name": {
			content:            "---\nname: |\n  deploy\ndescription: Deploys.\n---\nBody.\n",
			wantName:           "deploy",
			wantModelInvocable: true,
		},
		"model invocation disabled": {
			content:            "---\nname: deploy\ndisable-model-invocation: true\n---\nBody.\n",
			wantName:           "deploy",
			wantModelInvocable: false,
		},
		"model invocation not disabled": {
			content:            "---\nname: deploy\ndisable-model-invocation: false\n---\nBody.\n",
			wantName:           "deploy",
			wantModelInvocable: true,
		},
		// The server only honors a YAML boolean, so these stay invocable.
		"model invocation key is the string yes": {
			content:            "---\nname: deploy\ndisable-model-invocation: yes\n---\nBody.\n",
			wantName:           "deploy",
			wantModelInvocable: true,
		},
		"model invocation key is a quoted string": {
			content:            "---\nname: deploy\ndisable-model-invocation: \"true\"\n---\nBody.\n",
			wantName:           "deploy",
			wantModelInvocable: true,
		},
		"no frontmatter": {
			content: "Body.\n",
			wantErr: "missing opening frontmatter delimiter",
		},
		"unclosed frontmatter": {
			content: "---\nname: deploy\nBody.\n",
			wantErr: "missing closing frontmatter delimiter",
		},
		"invalid YAML": {
			content: "---\nname: [deploy\n---\nBody.\n",
			wantErr: "parse frontmatter YAML",
		},
		"missing name": {
			content: "---\ndescription: Deploys.\n---\nBody.\n",
			wantErr: "missing the required \"name\" field",
		},
		"name is not a string": {
			content: "---\nname: 123\n---\nBody.\n",
			wantErr: "\"name\" must be a string",
		},
		"no body": {
			content: "---\nname: deploy\n---\n \n",
			wantErr: "no instructions after the frontmatter",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			gotName, gotModelInvocable, err := parseAgentsSkillFrontmatter(tc.content)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantName, gotName)
			require.Equal(t, tc.wantModelInvocable, gotModelInvocable)
		})
	}
}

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
  name    = %s
  content = %s
}
`, srv.URL, tc.nameExpr, tc.contentExpr) + tc.extra,
				PlanOnly: !tc.apply,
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

// The provider repeats the server's SKILL.md rules so that a bad file fails
// at plan time. Only the server knows those rules, so each file is sent to it
// first: the plan must fail exactly when the server refuses the file.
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

	const head = "---\nname: deploy\n---\n"
	described := func(description string) string {
		return "---\nname: deploy\ndescription: " + description + "\n---\nBody.\n"
	}
	named := func(name string) string {
		return "---\nname: " + name + "\n---\nBody.\n"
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
	} {
		t.Run(label, func(t *testing.T) {
			step := resource.TestStep{
				Config:   testAgentsSkillConfig(client.URL.String(), client.SessionToken(), tc.name, tc.content, ""),
				PlanOnly: true,
			}
			skill, err := exp.CreateOrganizationSkill(ctx, org.ID, codersdk.CreateSkillRequest{Content: tc.content})
			if err == nil {
				require.NoError(t, exp.DeleteOrganizationSkill(ctx, org.ID, skill.Name), "delete the skill")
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
			Config:      testAgentsSkillConfig(srv.URL, "test-token", "deploy", testAgentsSkillContent("deploy", "", "Body."), ""),
			ExpectError: regexp.MustCompile("Unsupported Coder Version"),
		}},
	})
}

// TestAccAgentsSkillResourceCreateFollowUpFails covers a request that fails
// after Coder has stored the new skill. The skill must stay in state, tainted,
// so that the next apply replaces it.
func TestAccAgentsSkillResourceCreateFollowUpFails(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	for name, tc := range map[string]struct {
		extra     string
		fail      string
		wantError string
	}{
		"ACLUpdate": {
			extra:     "acl = {\n    users  = [\"11111111-1111-1111-1111-111111111111\"]\n    groups = []\n  }",
			fail:      "PATCH /deploy/acl",
			wantError: "Unable to update skill access",
		},
		"TurnOff": {
			extra:     "enabled = false",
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
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, route, ok := strings.Cut(r.URL.Path, "/skills")
				if !ok {
					mock.Config.Handler.ServeHTTP(w, r)
					return
				}
				request := r.Method + " " + route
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

			config := testAgentsSkillConfig(srv.URL, "test-token", "deploy", content, tc.extra)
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
		return testAgentsSkillConfig(client.URL.String(), client.SessionToken(), name, content, extra)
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
					resource.TestCheckResourceAttr(agentsSkillResourceAddr, "organization_id", org.ID.String()),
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
						plancheck.ExpectKnownValue(agentsSkillResourceAddr, tfjsonpath.New("organization_id"), knownvalue.StringExact(org.ID.String())),
						plancheck.ExpectKnownValue(agentsSkillResourceAddr, tfjsonpath.New("model_invocable"), knownvalue.Bool(true)),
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

func testAgentsSkillContent(name, frontmatter, body string) string {
	return "---\nname: " + name + "\ndescription: Test skill.\n" + frontmatter + "---\n\n" + body + "\n"
}

func testAgentsSkillConfig(url, token, name, content, extra string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_skill" "test" {
  name    = %q
  content = %q
  %s
}
`, url, token, name, content, extra)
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
	checks := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr(agentsSkillResourceAddr, "acl.users.#", strconv.Itoa(len(users))),
		resource.TestCheckResourceAttr(agentsSkillResourceAddr, "acl.groups.#", strconv.Itoa(len(groups))),
	}
	for _, id := range users {
		checks = append(checks, resource.TestCheckTypeSetElemAttr(agentsSkillResourceAddr, "acl.users.*", id.String()))
	}
	for _, id := range groups {
		checks = append(checks, resource.TestCheckTypeSetElemAttr(agentsSkillResourceAddr, "acl.groups.*", id.String()))
	}
	checks = append(checks, func(*terraform.State) error {
		acl, err := exp.OrganizationSkillACL(ctx, organizationID, name)
		if err != nil {
			return err
		}
		var gotUsers, gotGroups []uuid.UUID
		for _, user := range acl.Users {
			gotUsers = append(gotUsers, user.ID)
		}
		for _, group := range acl.Groups {
			gotGroups = append(gotGroups, group.ID)
		}
		got, want := agentsACLValue(gotUsers, gotGroups), agentsACLValue(users, groups)
		if !got.Equal(want) {
			return fmt.Errorf("access list of skill %q on the server is %s, want %s", name, got, want)
		}
		return nil
	})
	return resource.ComposeAggregateTestCheckFunc(checks...)
}
