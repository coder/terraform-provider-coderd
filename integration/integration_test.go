package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

// TestIntegration performs an integration test against an ephemeral Coder deployment.
// For each directory containing a `main.tf` under `/integration`, performs the following:
// - Creates a temporary Coder instance running in Docker
// - Runs the `main.tf` specified in the given test directory against the Coder deployment
// - Asserts the state of the deployment via `codersdk`.
func TestIntegration(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "1" {
		t.Skip("Skipping integration tests during tf acceptance tests")
	}
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	timeoutStr := os.Getenv("TIMEOUT_MINS")
	if timeoutStr == "" {
		timeoutStr = "10"
	}
	timeoutMins, err := strconv.Atoi(timeoutStr)
	require.NoError(t, err, "invalid value specified for timeout")
	ctx, cancel := context.WithTimeout(t.Context(), time.Duration(timeoutMins)*time.Minute)
	t.Cleanup(cancel)

	tfrcPath := setupProvider(t)

	for _, tt := range []struct {
		name       string
		preF       func(testing.TB, *codersdk.Client)
		assertF    func(testing.TB, *codersdk.Client)
		minVersion string
	}{
		{
			name: "user-test",
			preF: func(t testing.TB, c *codersdk.Client) {
				me, err := c.User(ctx, codersdk.Me)
				assert.NoError(t, err)
				user1, err := c.CreateUser(ctx, codersdk.CreateUserRequest{
					Email:           "test2@coder.com",
					Username:        "ethan",
					Password:        "SomeSecurePassword!",
					UserLoginType:   "password",
					OrganizationIDs: []uuid.UUID{me.OrganizationIDs[0]},
				})
				assert.NoError(t, err)
				group, err := c.CreateGroup(ctx, me.OrganizationIDs[0], codersdk.CreateGroupRequest{
					Name:           "bosses",
					QuotaAllowance: 200,
				})
				assert.NoError(t, err)
				_, err = c.PatchGroup(ctx, group.ID, codersdk.PatchGroupRequest{
					AddUsers: []string{user1.ID.String()},
				})
				assert.NoError(t, err)
			},
			assertF: func(t testing.TB, c *codersdk.Client) {
				// Check user fields.
				user, err := c.User(ctx, "dean")
				assert.NoError(t, err)
				assert.Equal(t, "dean", user.Username)
				assert.Equal(t, "Dean Coolguy", user.Name)
				assert.Equal(t, "test@coder.com", user.Email)
				roles := make([]string, len(user.Roles))
				for i, role := range user.Roles {
					roles[i] = role.Name
				}
				assert.ElementsMatch(t, []string{"owner", "template-admin"}, roles)
				assert.Equal(t, codersdk.LoginTypePassword, user.LoginType)
				assert.Contains(t, []codersdk.UserStatus{codersdk.UserStatusActive, codersdk.UserStatusDormant}, user.Status)

				// Test password.
				newClient := codersdk.New(c.URL)
				res, err := newClient.LoginWithPassword(ctx, codersdk.LoginWithPasswordRequest{
					Email:    "test@coder.com",
					Password: "SomeSecurePassword!",
				})
				assert.NoError(t, err)
				newClient.SetSessionToken(res.SessionToken)
				user, err = newClient.User(ctx, codersdk.Me)
				assert.NoError(t, err)
				assert.Equal(t, "dean", user.Username)

				// Check group
				defaultOrg, err := c.OrganizationByName(ctx, "coder")
				assert.NoError(t, err)
				group, err := c.GroupByOrgAndName(ctx, defaultOrg.ID, "employees")
				assert.NoError(t, err)
				assert.Len(t, group.Members, 3)
				assert.Equal(t, group.QuotaAllowance, 100)
			},
		},
		{
			name: "org-group-sync-test",
			preF: func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				org, err := c.OrganizationByName(ctx, "test-org-group-sync")
				assert.NoError(t, err)
				assert.Equal(t, "test-org-group-sync", org.Name)
				assert.Equal(t, "Test Organization for Group Sync", org.DisplayName)

				testGroup, err := c.GroupByOrgAndName(ctx, org.ID, "test-group")
				assert.NoError(t, err)
				assert.Equal(t, "test-group", testGroup.Name)
				assert.Equal(t, "Test Group", testGroup.DisplayName)
				assert.Equal(t, 50, testGroup.QuotaAllowance)

				adminGroup, err := c.GroupByOrgAndName(ctx, org.ID, "admin-group")
				assert.NoError(t, err)
				assert.Equal(t, "admin-group", adminGroup.Name)
				assert.Equal(t, "Admin Group", adminGroup.DisplayName)
				assert.Equal(t, 100, adminGroup.QuotaAllowance)

				// Verify group sync settings
				groupSync, err := c.GroupIDPSyncSettings(ctx, org.ID.String())
				assert.NoError(t, err)
				assert.Equal(t, "groups", groupSync.Field)
				assert.NotNil(t, groupSync.RegexFilter)
				assert.Equal(t, "test_.*|admin_.*", groupSync.RegexFilter.String())
				assert.False(t, groupSync.AutoCreateMissing)

				assert.Contains(t, groupSync.Mapping, "test_developers")
				assert.Contains(t, groupSync.Mapping, "admin_users")
				assert.Contains(t, groupSync.Mapping, "mixed_group")

				assert.Contains(t, groupSync.Mapping["test_developers"], testGroup.ID)
				assert.Contains(t, groupSync.Mapping["admin_users"], adminGroup.ID)
				assert.Contains(t, groupSync.Mapping["mixed_group"], testGroup.ID)
				assert.Contains(t, groupSync.Mapping["mixed_group"], adminGroup.ID)
			},
		},
		{
			name: "template-port-share-test",
			preF: func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				templates, err := c.Templates(ctx, codersdk.TemplateFilter{})
				require.NoError(t, err)
				require.Len(t, templates, 1)
				require.Equal(t, "port-share-test", templates[0].Name)
				require.Equal(t, codersdk.WorkspaceAgentPortShareLevelOrganization, templates[0].MaxPortShareLevel)
			},
		},
		{
			name: "template-test",
			preF: func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				defaultOrg, err := c.OrganizationByName(ctx, "coder")
				assert.NoError(t, err)
				user, err := c.User(ctx, "ethan")
				require.NoError(t, err)

				// Check template metadata
				templates, err := c.Templates(ctx, codersdk.TemplateFilter{})
				require.NoError(t, err)
				require.Len(t, templates, 1)
				require.Equal(t, "example-template", templates[0].Name)
				require.False(t, templates[0].AllowUserAutostart)
				require.False(t, templates[0].AllowUserAutostop)

				// Check versions
				versions, err := c.TemplateVersionsByTemplate(ctx, codersdk.TemplateVersionsByTemplateRequest{
					TemplateID: templates[0].ID,
				})
				require.NoError(t, err)
				require.Len(t, versions, 2)
				require.NotEmpty(t, versions[0].ID)
				require.Equal(t, templates[0].ID, *versions[0].TemplateID)
				require.Equal(t, templates[0].ActiveVersionID, versions[0].ID)

				// Check ACL
				acl, err := c.TemplateACL(ctx, templates[0].ID)
				require.NoError(t, err)
				require.Len(t, acl.Groups, 1)
				require.Equal(t, codersdk.TemplateRoleUse, acl.Groups[0].Role)
				require.Equal(t, defaultOrg.ID, acl.Groups[0].ID)
				require.Len(t, acl.Users, 1)
				require.Equal(t, codersdk.TemplateRoleAdmin, acl.Users[0].Role)
				require.Equal(t, user.ID, acl.Users[0].ID)
			},
		},
		{
			name:       "agents-model-test",
			minVersion: "v2.37.0",
			preF:       func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				providers, err := c.AIProviders(ctx, codersdk.AIProvidersFilter{})
				require.NoError(t, err)
				require.Len(t, providers, 2)

				organizations, err := c.Organizations(ctx)
				require.NoError(t, err)
				require.NotEmpty(t, organizations)

				exp := codersdk.NewExperimentalClient(c)
				configs, err := exp.ChatModels(ctx, organizations[0].ID)
				require.NoError(t, err)

				providerTypeByID := make(map[uuid.UUID]string, len(providers))
				for _, p := range providers {
					providerTypeByID[p.ID] = string(p.Type)
				}

				// model -> {provider type, expected model_config JSON} (mirrors main.tf).
				want := map[string]struct{ provider, config string }{
					"claude-opus-4-8": {"anthropic", `{
						"max_output_tokens": 128000,
						"reasoning_effort": {
							"default": "high",
								"max": "high"
							},
							"provider_options": {
								"anthropic": {
									"send_reasoning": true
								}
						}
						}`},
					"claude-sonnet-4-6": {"anthropic", `{
							"reasoning_effort": {
								"default": "max",
								"max": "max"
							},
							"provider_options": {
							"anthropic": {
									"send_reasoning": true,
									"web_search_enabled": true,
									"thinking": {
										"budget_tokens": 16000
									}
							}
							}
						}`},
					"gpt-5.5": {"openai", `{
							"reasoning_effort": {
								"default": "xhigh",
							"max": "xhigh"
						},
							"provider_options": {
								"openai": {
									"parallel_tool_calls": false,
									"reasoning_summary": "detailed",
								"text_verbosity": "high",
									"web_search_enabled": true,
								"search_context_size": "medium"
							}
						}
					}`},
					"gpt-5.4-mini": {"openai", `{
						"reasoning_effort": {
							"default": "medium",
							"max": "medium"
						}
					}`},
				}
				require.Len(t, configs.Models, len(want))

				var defaults []string
				for _, m := range configs.Models {
					if m.IsDefault {
						defaults = append(defaults, m.Model)
					}
					acl, err := c.ChatModelACL(ctx, organizations[0].ID, m.ID)
					require.NoError(t, err)
					assert.Empty(t, acl.Users, "model %s", m.Model)
					require.Len(t, acl.Groups, 1, "model %s", m.Model)
					if m.Model == "claude-opus-4-8" {
						assert.Equal(t, "agents-users", acl.Groups[0].Name)
					} else {
						assert.Equal(t, organizations[0].ID, acl.Groups[0].ID, "model %s keeps the default Everyone entry", m.Model)
					}
					w, ok := want[m.Model]
					require.True(t, ok, "unexpected model %s", m.Model)
					assert.Equal(t, w.provider, providerTypeByID[m.AIProviderID])
					require.NotNil(t, m.ModelConfig)
					var wantConfig codersdk.ChatModelCallConfig
					require.NoError(t, json.Unmarshal([]byte(w.config), &wantConfig))
					gotConfig := *m.ModelConfig
					// Since coder/coder#33762, Coder returns the levels at or below
					// reasoning_effort.max, which depend on the model, and not the max.
					if gotConfig.ReasoningEffort != nil && gotConfig.ReasoningEffort.Max == nil {
						wantConfig.ReasoningEffort.Max = nil
						gotConfig.Capabilities.ReasoningEfforts = nil
					}
					if diff := cmp.Diff(wantConfig, gotConfig); diff != "" {
						t.Errorf("model_config for %s mismatch (-want +got):\n%s", m.Model, diff)
					}
				}
				// coderd_agents_default_model.default points at claude_sonnet, which
				// demotes the auto-promoted claude_opus, so Sonnet is the sole default.
				assert.Equal(t, []string{"claude-sonnet-4-6"}, defaults)

				prices, err := exp.ListAIModelPrices(ctx, codersdk.AIModelPricesFilter{
					Source: codersdk.AIModelPriceSourceFilterCustom,
				})
				require.NoError(t, err)
				require.Len(t, prices, 1)
				assert.Equal(t, "anthropic", prices[0].Provider)
				assert.Equal(t, "claude-sonnet-4-6", prices[0].Model)
			},
		},
		{
			name:       "agents-skill-test",
			minVersion: "v2.39.0",
			preF:       func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				organizations, err := c.Organizations(ctx)
				require.NoError(t, err)
				require.NotEmpty(t, organizations)

				exp := codersdk.NewExperimentalClient(c)
				skill, err := exp.OrganizationSkillByName(ctx, organizations[0].ID, "deploy-checklist")
				require.NoError(t, err)
				assert.Equal(t, "Checks to run before a production deploy.", skill.Description)
				assert.True(t, skill.Enabled)
				assert.True(t, skill.ModelInvocable)
				acl, err := exp.OrganizationSkillACL(ctx, organizations[0].ID, skill.Name)
				require.NoError(t, err)
				assert.Empty(t, acl.Users)
				require.Len(t, acl.Groups, 1)
				assert.Equal(t, "release-managers", acl.Groups[0].Name)
			},
		},
		{
			name:       "agents-mcp-server-test",
			minVersion: "v2.37.0",
			preF:       func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				organizations, err := c.Organizations(ctx)
				require.NoError(t, err)
				require.NotEmpty(t, organizations)

				servers, err := c.MCPServerConfigs(ctx, organizations[0].ID)
				require.NoError(t, err)
				require.Len(t, servers, 1)
				assert.Equal(t, "internal-search", servers[0].Slug)
				assert.True(t, servers[0].Enabled)
				acl, err := c.MCPServerConfigACL(ctx, organizations[0].ID, servers[0].ID)
				require.NoError(t, err)
				assert.Empty(t, acl.Users)
				require.Len(t, acl.Groups, 1)
				assert.Equal(t, "search-users", acl.Groups[0].Name)
			},
		},
		{
			name:       "ai-budget-test",
			minVersion: "v2.36.0",
			preF:       func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				me, err := c.User(ctx, codersdk.Me)
				require.NoError(t, err)
				group, err := c.GroupByOrgAndName(ctx, me.OrganizationIDs[0], "engineering")
				require.NoError(t, err)
				user, err := c.User(ctx, "alice")
				require.NoError(t, err)

				// The override takes precedence over the group budget.
				status, err := c.UserAISpendStatus(ctx, user.ID)
				require.NoError(t, err)
				require.NotNil(t, status.EffectiveGroupID)
				assert.Equal(t, group.ID, *status.EffectiveGroupID)
				assert.Equal(t, &codersdk.AIBudgetLimit{
					SpendLimitMicros: 200000000,
					LimitSource:      codersdk.AIBudgetLimitSourceUserOverride,
				}, status.EffectiveBudget)
			},
		},
		{
			name:       "bedrock-protocol-test",
			minVersion: "v2.36.0",
			preF:       func(t testing.TB, c *codersdk.Client) {},
			assertF: func(t testing.TB, c *codersdk.Client) {
				providers, err := c.AIProviders(ctx, codersdk.AIProvidersFilter{})
				require.NoError(t, err)

				var bedrock *codersdk.AIProvider
				for i := range providers {
					if providers[i].Name == "bedrock-protocol" {
						bedrock = &providers[i]
						break
					}
				}
				require.NotNil(t, bedrock, "bedrock-protocol provider missing")
				require.NotNil(t, bedrock.Settings.Bedrock, "bedrock-protocol must have bedrock settings")
				// The explicit mantle protocol set in main.tf must round-trip through
				// the API, and the provider must not require model/small_fast_model.
				require.Equal(t, codersdk.AIProviderBedrockProtocolMantle, bedrock.Settings.Bedrock.Protocol)
				require.Equal(t, "us-east-1", bedrock.Settings.Bedrock.Region)
				require.Empty(t, bedrock.Settings.Bedrock.Model, "mantle passes the client model through and needs no model field")
				require.Empty(t, bedrock.Settings.Bedrock.SmallFastModel, "mantle passes the client model through and needs no small_fast_model field")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := StartCoder(ctx, t, tt.name, UseLicense)
			if tt.minVersion != "" {
				buildInfo, err := client.BuildInfo(ctx)
				require.NoError(t, err, "fetch buildinfo")
				canonical := buildInfo.CanonicalVersion()
				if semver.Compare(canonical, tt.minVersion) < 0 {
					t.Skipf("test requires Coder %s or later, deployment is %s", tt.minVersion, canonical)
				}
			}
			wd, err := os.Getwd()
			require.NoError(t, err)
			srcDir := filepath.Join(wd, tt.name)
			// Delete all .tfstate files
			err = filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
				if filepath.Ext(path) == ".tfstate" {
					return os.Remove(path)
				}
				return nil
			})
			require.NoError(t, err)
			tfCmd := exec.CommandContext(ctx, "terraform", "-chdir="+srcDir, "apply", "-auto-approve")
			tfCmd.Env = append(tfCmd.Env, "TF_CLI_CONFIG_FILE="+tfrcPath)
			tfCmd.Env = append(tfCmd.Env, "CODER_URL="+client.URL.String())
			tfCmd.Env = append(tfCmd.Env, "CODER_SESSION_TOKEN="+client.SessionToken())
			var buf bytes.Buffer
			tfCmd.Stdout = &buf
			tfCmd.Stderr = &buf
			tt.preF(t, client)
			if err := tfCmd.Run(); !assert.NoError(t, err) {
				t.Log(buf.String())
				t.FailNow()
			}
			tt.assertF(t, client)
		})
	}
}

func setupProvider(t testing.TB) string {
	// Ensure the binary is built
	binPath, err := filepath.Abs("../terraform-provider-coderd")
	require.NoError(t, err)
	if _, err := os.Stat(binPath); os.IsNotExist(err) {
		t.Fatalf("not found: %q - please build the provider first", binPath)
	}
	// Create a terraformrc to point to our freshly built provider!
	cwd, err := os.Getwd()
	require.NoError(t, err)
	tfrcPath := filepath.Join(cwd, "integration.tfrc")
	provPath, err := filepath.Abs("..")
	require.NoError(t, err)
	testTerraformrc := fmt.Sprintf(`provider_installation {
dev_overrides {
	"coder/coderd" = %q
	}
	direct{}
}`, provPath)
	err = os.WriteFile(tfrcPath, []byte(testTerraformrc), 0o644)
	require.NoError(t, err, "write terraformrc to tempdir")
	t.Cleanup(func() {
		// _ = os.Remove(tfrcPath)
	})
	return tfrcPath
}
