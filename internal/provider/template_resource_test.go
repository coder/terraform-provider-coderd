package provider

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/config"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	cp "github.com/otiai10/copy"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

// mustVariablesToSet converts a []Variable to a types.Set for use in tests,
// panicking if the conversion fails.
func mustVariablesToSet(vars []Variable) types.Set {
	s, diags := variablesToSet(context.Background(), vars)
	if diags.HasError() {
		panic(fmt.Sprintf("mustVariablesToSet: %v", diags.Errors()))
	}
	return s
}

func TestTemplateResourceReconcileVersionedMetadata(t *testing.T) {
	t.Parallel()

	t.Run("overwrites all versioned fields", func(t *testing.T) {
		t.Parallel()

		state := TemplateResourceModel{
			MaxPortShareLevel:       types.StringValue("owner"),
			CORSBehavior:            types.StringValue("simple"),
			UseClassicParameterFlow: types.BoolValue(true),
			AgentsAllowed:           types.BoolValue(false),
			AllowWorkspaceRenames:   types.BoolValue(false),
		}
		state.reconcileVersionedMetadata(&codersdk.Template{
			MaxPortShareLevel:       codersdk.WorkspaceAgentPortShareLevelPublic,
			CORSBehavior:            codersdk.CORSBehaviorPassthru,
			UseClassicParameterFlow: false,
			AgentsAllowed:           true,
			AllowWorkspaceRenames:   true,
		})

		require.Equal(t, "public", state.MaxPortShareLevel.ValueString())
		require.Equal(t, "passthru", state.CORSBehavior.ValueString())
		require.False(t, state.UseClassicParameterFlow.ValueBool())
		require.True(t, state.AgentsAllowed.ValueBool())
		require.True(t, state.AllowWorkspaceRenames.ValueBool())
	})

	t.Run("empty CORS behavior", func(t *testing.T) {
		t.Parallel()

		state := TemplateResourceModel{CORSBehavior: types.StringValue("simple")}
		state.reconcileVersionedMetadata(&codersdk.Template{})

		require.True(t, state.CORSBehavior.IsNull())
	})
}

func TestTemplateResourceBoolRequests(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name                    string
		useClassicParameterFlow types.Bool
		agentsAllowed           types.Bool
		allowWorkspaceRenames   types.Bool
		wantClassic             *bool
		wantAgents              *bool
		wantRenames             *bool
	}{
		{
			name:                    "classic unknown, agents true, renames false",
			useClassicParameterFlow: types.BoolUnknown(),
			agentsAllowed:           types.BoolValue(true),
			allowWorkspaceRenames:   types.BoolValue(false),
			wantAgents:              new(true),
			wantRenames:             new(false),
		},
		{
			name:                    "classic true, agents unknown, renames null",
			useClassicParameterFlow: types.BoolValue(true),
			agentsAllowed:           types.BoolUnknown(),
			allowWorkspaceRenames:   types.BoolNull(),
			wantClassic:             new(true),
		},
		{
			name:                    "classic null, agents false, renames true",
			useClassicParameterFlow: types.BoolNull(),
			agentsAllowed:           types.BoolValue(false),
			allowWorkspaceRenames:   types.BoolValue(true),
			wantAgents:              new(false),
			wantRenames:             new(true),
		},
		{
			name:                    "classic false, agents null, renames unknown",
			useClassicParameterFlow: types.BoolValue(false),
			agentsAllowed:           types.BoolNull(),
			allowWorkspaceRenames:   types.BoolUnknown(),
			wantClassic:             new(false),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			model := TemplateResourceModel{
				AutostopRequirement: types.ObjectValueMust(autostopRequirementTypeAttr, map[string]attr.Value{
					"days_of_week": types.SetValueMust(types.StringType, []attr.Value{}),
					"weeks":        types.Int64Value(1),
				}),
				AutostartPermittedDaysOfWeek: types.SetValueMust(types.StringType, []attr.Value{}),
				UseClassicParameterFlow:      tc.useClassicParameterFlow,
				AgentsAllowed:                tc.agentsAllowed,
				AllowWorkspaceRenames:        tc.allowWorkspaceRenames,
				ACL:                          types.ObjectNull(aclTypeAttr),
			}

			var updateDiags diag.Diagnostics
			updateReq := model.toUpdateRequest(t.Context(), &updateDiags)
			require.False(t, updateDiags.HasError(), updateDiags.Errors())
			require.Equal(t, tc.wantClassic, updateReq.UseClassicParameterFlow)
			require.Equal(t, tc.wantAgents, updateReq.AgentsAllowed)
			require.Equal(t, tc.wantRenames, updateReq.AllowWorkspaceRenames)

			createResp := frameworkresource.CreateResponse{}
			createReq := model.toCreateRequest(t.Context(), &createResp, uuid.New(), false)
			require.False(t, createResp.Diagnostics.HasError(), createResp.Diagnostics.Errors())
			require.Equal(t, tc.wantClassic, createReq.UseClassicParameterFlow)
			require.Equal(t, tc.wantAgents, createReq.AgentsAllowed)
			require.Equal(t, tc.wantRenames, createReq.AllowWorkspaceRenames)
		})
	}
}

func TestTemplateResourceACLRoleSchemaValidation(t *testing.T) {
	t.Parallel()

	directory := "."
	cfg := testAccTemplateResourceConfig{
		URL:            "http://127.0.0.1",
		Token:          "test-token",
		OrganizationID: new(uuid.NewString()),
		Name:           new("example-template"),
		Versions: new([]testAccTemplateVersionConfig{
			{
				Directory: &directory,
				Active:    new(true),
			},
		}),
		ACL: testAccTemplateACLConfig{
			GroupACL: []testAccTemplateKeyValueConfig{
				{
					Key:   new("00000000-0000-0000-0000-000000000000"),
					Value: new("owner"),
				},
			},
		},
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      cfg.String(t),
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
		},
	})
}

func TestTemplateResourceDescriptionSchemaValidation(t *testing.T) {
	t.Parallel()

	directory := "."
	cfg := testAccTemplateResourceConfig{
		URL:            "http://127.0.0.1",
		Token:          "test-token",
		OrganizationID: new(uuid.NewString()),
		Name:           new("example-template"),
		Description:    new(strings.Repeat("a", 128)),
		Versions: new([]testAccTemplateVersionConfig{
			{
				Directory: &directory,
				Active:    new(true),
			},
		}),
		ACL: testAccTemplateACLConfig{
			null: true,
		},
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      cfg.String(t),
				ExpectError: regexp.MustCompile(`must be at most 127`),
			},
		},
	})
}

func TestAccTemplateResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_acc")
	firstUser, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)

	exTemplateOne := t.TempDir()
	err = cp.Copy("../../integration/template-test/example-template", exTemplateOne)
	require.NoError(t, err)

	exTemplateTwo := t.TempDir()
	err = cp.Copy("../../integration/template-test/example-template-2", exTemplateTwo)
	require.NoError(t, err)

	t.Run("BasicUsage", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateOne,
					Active:    new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{
				null: true,
			},
			AllowWorkspaceRenames: new(true),
		}

		cfg2 := cfg1
		cfg2.Versions = new(slices.Clone(*cfg2.Versions))
		cfg2.Name = new("example-template-new")
		(*cfg2.Versions)[0].Directory = &exTemplateTwo
		(*cfg2.Versions)[0].Name = new("new")

		cfg3 := cfg2
		cfg3.Versions = new(slices.Clone(*cfg3.Versions))
		cfg3.Versions = new(append(*cfg3.Versions, testAccTemplateVersionConfig{
			Name:      new("legacy-template"),
			Directory: &exTemplateOne,
			Active:    new(false),
			TerraformVariables: []testAccTemplateKeyValueConfig{
				{
					Key:   new("name"),
					Value: new("world"),
				},
			},
		}))

		cfg4 := cfg3
		cfg4.Versions = new(slices.Clone(*cfg4.Versions))
		(*cfg4.Versions)[0].Active = new(false)
		(*cfg4.Versions)[1].Active = new(true)

		cfg5 := cfg4
		cfg5.Versions = new(slices.Clone(*cfg5.Versions))
		(*cfg5.Versions)[0], (*cfg5.Versions)[1] = (*cfg5.Versions)[1], (*cfg5.Versions)[0]

		cfg6 := cfg4
		cfg6.Versions = new(slices.Clone((*cfg6.Versions)[1:]))

		cfg7 := cfg6
		cfg7.AllowWorkspaceRenames = new(false)

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				// Init, creates the first version
				{
					Config: cfg1.String(t),
					Check: resource.ComposeTestCheckFunc(
						resource.TestCheckResourceAttrSet("coderd_template.test", "id"),
						resource.TestCheckResourceAttr("coderd_template.test", "display_name", "example-template"),
						resource.TestCheckResourceAttr("coderd_template.test", "description", ""),
						resource.TestCheckResourceAttr("coderd_template.test", "organization_id", firstUser.OrganizationIDs[0].String()),
						resource.TestCheckResourceAttr("coderd_template.test", "icon", ""),
						resource.TestCheckResourceAttr("coderd_template.test", "default_ttl_ms", "0"),
						resource.TestCheckResourceAttr("coderd_template.test", "activity_bump_ms", "3600000"),
						resource.TestCheckResourceAttr("coderd_template.test", "auto_stop_requirement.days_of_week.#", "0"),
						resource.TestCheckResourceAttr("coderd_template.test", "auto_stop_requirement.weeks", "1"),
						resource.TestCheckResourceAttr("coderd_template.test", "auto_start_permitted_days_of_week.#", "7"),
						resource.TestCheckResourceAttr("coderd_template.test", "allow_user_cancel_workspace_jobs", "true"),
						resource.TestCheckResourceAttr("coderd_template.test", "allow_user_auto_start", "true"),
						resource.TestCheckResourceAttr("coderd_template.test", "allow_user_auto_stop", "true"),
						resource.TestCheckResourceAttr("coderd_template.test", "failure_ttl_ms", "0"),
						resource.TestCheckResourceAttr("coderd_template.test", "time_til_dormant_ms", "0"),
						resource.TestCheckResourceAttr("coderd_template.test", "time_til_dormant_autodelete_ms", "0"),
						resource.TestCheckResourceAttr("coderd_template.test", "require_active_version", "false"),
						resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "public"),
						resource.TestCheckResourceAttr("coderd_template.test", "use_classic_parameter_flow", "false"),
						resource.TestCheckResourceAttr("coderd_template.test", "allow_workspace_renames", "true"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"name":           regexp.MustCompile(".+"),
							"id":             regexp.MustCompile(".+"),
							"directory_hash": regexp.MustCompile(".+"),
							"message":        regexp.MustCompile(""),
						}),
						testAccCheckNumTemplateVersions(ctx, client, 1),
					),
				},
				// Modify template contents. Creates a second version.
				{
					Config: cfg1.String(t),
					PreConfig: func() {
						file := fmt.Sprintf("%s/terraform.tfvars", *(*cfg1.Versions)[0].Directory)
						newFile := []byte("name = \"world2\"")
						err := os.WriteFile(file, newFile, 0644)
						require.NoError(t, err)
					},
					Check: testAccCheckNumTemplateVersions(ctx, client, 2),
					// Version should be updated, checked at the end
				},
				// Undo modification. Creates a third version since it differs from the last apply
				{
					Config: cfg1.String(t),
					PreConfig: func() {
						file := fmt.Sprintf("%s/terraform.tfvars", *(*cfg1.Versions)[0].Directory)
						newFile := []byte("name = \"world\"")
						err := os.WriteFile(file, newFile, 0644)
						require.NoError(t, err)
					},
					Check: testAccCheckNumTemplateVersions(ctx, client, 3),
				},
				// Import by ID
				{
					Config:            cfg1.String(t),
					ResourceName:      "coderd_template.test",
					ImportState:       true,
					ImportStateVerify: true,
					// In the real world, `versions` needs to be added to the configuration after importing
					// We can't import ACL as we can't currently differentiate between managed and unmanaged ACL
					ImportStateVerifyIgnore: []string{"versions", "acl"},
				},
				// Import by org name and template name
				{
					ResourceName:            "coderd_template.test",
					ImportState:             true,
					ImportStateVerify:       true,
					ImportStateId:           "default/example-template",
					ImportStateVerifyIgnore: []string{"versions", "acl"},
				},
				// Change existing version directory & name, update template metadata. Creates a fourth version.
				{
					Config: cfg2.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttrSet("coderd_template.test", "id"),
						resource.TestCheckResourceAttr("coderd_template.test", "name", "example-template-new"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"name": regexp.MustCompile("new"),
						}),
						testAccCheckNumTemplateVersions(ctx, client, 4),
					),
				},
				// Append version. Creates a fifth version
				{
					Config: cfg3.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "2"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"name": regexp.MustCompile("legacy-template"),
						}),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"name": regexp.MustCompile("new"),
						}),
						testAccCheckNumTemplateVersions(ctx, client, 5),
					),
				},
				// Change active version
				{
					Config: cfg4.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "2"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("true"),
							"name":   regexp.MustCompile("legacy-template"),
						}),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("false"),
							"name":   regexp.MustCompile("new"),
						}),
					),
				},
				// Swap versions in-place
				{
					Config: cfg5.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "2"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("true"),
							"name":   regexp.MustCompile("legacy-template"),
						}),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("false"),
							"name":   regexp.MustCompile("new"),
						}),
					),
				},
				// Delete version at index 0
				{
					Config: cfg6.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "1"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("true"),
							"name":   regexp.MustCompile("legacy-template"),
						}),
					),
				},
				// Change only allow_workspace_renames
				{
					Config: cfg7.String(t),
					Check:  resource.TestCheckResourceAttr("coderd_template.test", "allow_workspace_renames", "false"),
				},
				// Resource deleted
			},
		})
	})

	t.Run("IdenticalVersions", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template2"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateTwo,
					TerraformVariables: []testAccTemplateKeyValueConfig{
						{
							Key:   new("name"),
							Value: new("world"),
						},
					},
					Active: new(true),
				},
				{
					// Auto-generated version name
					Directory: &exTemplateTwo,
					TerraformVariables: []testAccTemplateKeyValueConfig{
						{
							Key:   new("name"),
							Value: new("world"),
						},
					},
					Active: new(false),
				},
			}),
			ACL: testAccTemplateACLConfig{
				null: true,
			},
		}

		cfg2 := cfg1
		cfg2.Versions = new(slices.Clone(*cfg2.Versions))
		(*cfg2.Versions)[1].Name = new("new-name")

		cfg3 := cfg2
		cfg3.Versions = new(slices.Clone(*cfg3.Versions))
		(*cfg3.Versions)[0].Name = new("new-name-one")
		(*cfg3.Versions)[1].Name = new("new-name-two")
		(*cfg3.Versions)[0], (*cfg3.Versions)[1] = (*cfg3.Versions)[1], (*cfg3.Versions)[0]

		cfg4 := cfg1
		cfg4.Versions = new(slices.Clone(*cfg4.Versions))
		(*cfg4.Versions)[0].Directory = &exTemplateOne

		cfg5 := cfg4
		cfg5.Versions = new(slices.Clone(*cfg5.Versions))
		(*cfg5.Versions)[1].Directory = &exTemplateOne

		cfg6 := cfg5
		cfg6.Versions = new(slices.Clone(*cfg6.Versions))
		(*cfg6.Versions)[0].TerraformVariables = []testAccTemplateKeyValueConfig{
			{
				Key:   new("name"),
				Value: new("world2"),
			},
		}

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				// Create two identical versions
				{
					Config: cfg1.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 2),
					),
				},
				// Change the name of the second version
				{
					Config: cfg2.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "2"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("true"),
							"name":   regexp.MustCompile(".+"),
						}),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("false"),
							"name":   regexp.MustCompile("^new-name$"),
						}),
					),
				},
				// Swap the two versions, give them both new names
				{
					Config: cfg3.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "2"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("true"),
							"name":   regexp.MustCompile("^new-name-one$"),
						}),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("false"),
							"name":   regexp.MustCompile("^new-name-two$"),
						}),
						testAccCheckNumTemplateVersions(ctx, client, 2),
					),
				},
				// Change the first version's contents
				{
					Config: cfg4.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 3),
					),
				},
				// Change the second version's contents to match the first
				{
					Config: cfg5.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 4),
					),
				},
				// Update the Terraform variables of the first version
				{
					Config: cfg6.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 5),
					),
				},
			},
		})
	})

	t.Run("AutoGenNameUpdateTFVars", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template3"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateTwo,
					TerraformVariables: []testAccTemplateKeyValueConfig{
						{
							Key:   new("name"),
							Value: new("world"),
						},
					},
					Active: new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{
				null: true,
			},
		}

		cfg2 := cfg1
		cfg2.Versions = new(slices.Clone(*cfg2.Versions))
		(*cfg2.Versions)[0].TerraformVariables = []testAccTemplateKeyValueConfig{
			{
				Key:   new("name"),
				Value: new("world2"),
			},
		}

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg1.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 1),
					),
				},
				{
					Config: cfg2.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 2),
					),
				},
			},
		})
	})

	t.Run("CreateWithNoActiveVersionErrors", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateOne,
					Active:    new(false),
				},
			}),
			ACL: testAccTemplateACLConfig{
				null: true,
			},
		}

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg1.String(t),
					// PlanOnly asserts this is caught by the versions plan
					// modifier during `terraform plan`, not deferred to
					// `terraform apply`
					PlanOnly:    true,
					ExpectError: regexp.MustCompile("At least one template version must be active when creating"),
				},
			},
		})
	})

	t.Run("AmbiguousActiveVersionResolvedByModifying", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateOne,
					Active:    new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{
				null: true,
			},
		}

		cfg2 := cfg1
		cfg2.Versions = new(slices.Clone(*cfg2.Versions))
		(*cfg2.Versions)[0].Active = new(false)

		cfg3 := cfg2
		cfg3.Versions = new(slices.Clone(*cfg3.Versions))
		(*cfg3.Versions)[0].Directory = &exTemplateTwo

		cfg2b := cfg1
		cfg2b.Versions = new(slices.Clone(*cfg2b.Versions))
		cfg2b.Versions = new(append(*cfg2b.Versions, testAccTemplateVersionConfig{
			Directory: &exTemplateTwo,
			Active:    new(false),
		}))

		cfg3b := cfg2b
		cfg3b.Versions = new(slices.Clone(*cfg3b.Versions))
		(*cfg3b.Versions)[1].Active = new(true)

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg1.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 1),
					),
				},
				// With an unmodified version deactivated, it's not clear what
				// the active version should be.
				{
					Config:      cfg2.String(t),
					ExpectError: regexp.MustCompile("Plan could not determine which version should be active."),
				},
				// If we modify the version, a new version will be created on `coderd`,
				// and the old version can remain active.
				{
					Config: cfg3.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 2),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("false"),
						}),
					),
				},
			},
		})
	})

	t.Run("AmbiguousActiveVersionResolvedByCreatingNewVersion", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateOne,
					Active:    new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{
				null: true,
			},
		}

		cfg2 := cfg1
		cfg2.Versions = new(slices.Clone(*cfg2.Versions))
		(*cfg2.Versions)[0].Active = new(false)
		cfg2.Versions = new(append(*cfg2.Versions, testAccTemplateVersionConfig{
			Directory: &exTemplateTwo,
			Active:    new(false),
		}))

		cfg3 := cfg2
		cfg3.Versions = new(slices.Clone(*cfg3.Versions))
		(*cfg3.Versions)[1].Active = new(true)

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg1.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 1),
					),
				},
				// Adding a new version that's not active doesn't help
				{
					Config:      cfg2.String(t),
					ExpectError: regexp.MustCompile("Plan could not determine which version should be active."),
				},
				// Making that new version active will fix the issue
				{
					Config: cfg3.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 2),
					),
				},
			},
		})
	})

	t.Run("PushNewInactiveVersion", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateOne,
					Active:    new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{
				null: true,
			},
		}

		cfg2 := cfg1
		cfg2.Versions = new(slices.Clone(*cfg2.Versions))
		(*cfg2.Versions)[0].Active = new(false)
		(*cfg2.Versions)[0].Directory = &exTemplateTwo

		cfg3 := cfg2
		cfg3.Versions = new(slices.Clone(*cfg3.Versions))
		(*cfg3.Versions)[0].Active = new(true)

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				// Create one active version
				{
					Config: cfg1.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 1),
					),
				},
				// Modify an existing version, make it inactive
				{
					Config: cfg2.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 2),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("false"),
						}),
					),
				},
				// Make that modification active
				{
					Config: cfg3.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckNumTemplateVersions(ctx, client, 2),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
							"active": regexp.MustCompile("true"),
						}),
					),
				},
			},
		})
	})

	t.Run("InvalidMaxPortShareLevel", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					Directory: &exTemplateOne,
					Active:    new(true),
				},
			}),
			ACL:               testAccTemplateACLConfig{null: true},
			MaxPortShareLevel: new("invalid"),
		}

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:      cfg1.String(t),
					ExpectError: regexp.MustCompile(`value must be one of`),
				},
			},
		})
	})
}

func TestAccTemplateResourceAgentsAllowed(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_agents_allowed_acc")
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "fetch buildinfo")
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+templateAgentsAllowedMinVersion) < 0 {
		t.Skipf("test requires Coder v%s or later, deployment is %s", templateAgentsAllowedMinVersion, buildInfo.CanonicalVersion())
	}

	directory := t.TempDir()
	err = cp.Copy("../../integration/template-test/example-template", directory)
	require.NoError(t, err)

	cfgOmitted := testAccTemplateResourceConfig{
		URL:            client.URL.String(),
		Token:          client.SessionToken(),
		OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
		Name:           new("agents-allowed-template"),
		Versions: new([]testAccTemplateVersionConfig{
			{
				Directory: &directory,
				Active:    new(true),
			},
		}),
		ACL: testAccTemplateACLConfig{null: true},
	}
	cfgFalse := cfgOmitted
	cfgFalse.AgentsAllowed = new(false)
	cfgTrue := cfgFalse
	cfgTrue.AgentsAllowed = new(true)
	cfgOmittedAgain := cfgTrue
	cfgOmittedAgain.AgentsAllowed = nil

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfgOmitted.String(t),
				Check:  resource.TestCheckResourceAttr("coderd_template.test", "agents_allowed", "true"),
			},
			{
				Config: cfgFalse.String(t),
				Check:  resource.TestCheckResourceAttr("coderd_template.test", "agents_allowed", "false"),
			},
			{
				Config: cfgTrue.String(t),
				Check:  resource.TestCheckResourceAttr("coderd_template.test", "agents_allowed", "true"),
			},
			{
				// Omitting the attribute again preserves the prior state value.
				Config:   cfgOmittedAgain.String(t),
				PlanOnly: true,
			},
		},
	})
}

// TestAccTemplateResourceOptionalVersions covers PLAT-288: `versions` is
// optional, so `coderd_template` can manage a template's settings without
// owning its version lifecycle. A template still can't be *created* without
// at least one version (Coderd has no concept of a versionless template), so
// that case is expected to keep failing with a clear error.
func TestAccTemplateResourceOptionalVersions(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_optional_versions_acc")

	exTemplate := t.TempDir()
	err := cp.Copy("../../integration/template-test/example-template", exTemplate)
	require.NoError(t, err)

	t.Run("CreateWithoutVersionsErrors", func(t *testing.T) {
		cfg := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("no-versions-template"),
			ACL:            testAccTemplateACLConfig{null: true},
		}

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:   cfg.String(t),
					PlanOnly: true,
					// Terraform's CLI diagnostic renderer word-wraps long error
					// text with real newlines, so `.` must match them too.
					ExpectError: regexp.MustCompile("(?s)At least one template version.*is required when.*creating"),
				},
			},
		})
	})

	t.Run("ImportThenPlanWithoutActiveVersionDoesNotError", func(t *testing.T) {
		firstUser, err := client.User(ctx, codersdk.Me)
		require.NoError(t, err)
		orgID := firstUser.OrganizationIDs[0]

		// Create the template directly via the API rather than through
		// Terraform: a resource.Test call destroys everything it created
		// once it returns, which would delete the template before the
		// import step below ever got to see it.
		version, _, err := newVersion(ctx, client, newVersionRequest{
			OrganizationID: orgID,
			Version: &TemplateVersion{
				Directory:          types.StringValue(exTemplate),
				TerraformVariables: emptyVariableSet(),
				ProvisionerTags:    emptyVariableSet(),
			},
		})
		require.NoError(t, err)
		tpl, err := client.CreateTemplate(ctx, orgID, codersdk.CreateTemplateRequest{
			Name:      "import-no-active-template",
			VersionID: version.ID,
		})
		require.NoError(t, err)

		cfgManaged := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new(tpl.Name),
			Versions: new([]testAccTemplateVersionConfig{
				{
					Directory: &exTemplate,
					Active:    new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{null: true},
		}

		// Describes the same template post-import, without marking any
		// version active. The template already has an active version on
		// the server; this config is just adopting it, not creating it.
		cfgReimported := cfgManaged
		cfgReimported.Versions = new(slices.Clone(*cfgReimported.Versions))
		(*cfgReimported.Versions)[0].Active = new(false)

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				// Import into brand new state. `Create` never runs for this
				// resource instance, so there's no private-state record of
				// any tracked version -- exactly the scenario that broke the
				// old private-state-is-nil creation heuristic.
				{
					Config:             cfgManaged.String(t),
					ResourceName:       "coderd_template.test",
					ImportState:        true,
					ImportStateId:      tpl.ID.String(),
					ImportStatePersist: true,
				},
				// The first plan after import must not demand an active
				// version just because there's no tracked private state:
				// req.State.Raw.IsNull() (unlike the old private-state-is-nil
				// heuristic it replaced) correctly recognizes this isn't a
				// Create, since prior state already exists from the import.
				// A non-empty plan is expected, since Terraform is now
				// tracking this version for the first time.
				{
					Config:             cfgReimported.String(t),
					PlanOnly:           true,
					ExpectNonEmptyPlan: true,
				},
			},
		})
	})

	t.Run("SettingsOnlyManagementAfterDroppingVersions", func(t *testing.T) {
		firstUser, err := client.User(ctx, codersdk.Me)
		require.NoError(t, err)
		orgID := firstUser.OrganizationIDs[0]

		cfgManaged := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("settings-only-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					Directory: &exTemplate,
					Active:    new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{null: true},
		}

		cfgUnmanaged := cfgManaged
		cfgUnmanaged.Versions = nil

		cfgUnmanagedWithNewDescription := cfgUnmanaged
		cfgUnmanagedWithNewDescription.Description = new("now managed by an external pipeline")

		// Captured from state in the first step's Check, then used both to
		// simulate the pipeline's out-of-band push (PreConfig runs before a
		// step's plan/apply and has no access to *terraform.State, so the ID
		// has to be threaded through this way) and to verify against the
		// Coderd API directly in the last step.
		var templateID uuid.UUID
		var pipelineVersionID uuid.UUID
		captureTemplateID := func(s *terraform.State) error {
			rs, ok := s.RootModule().Resources["coderd_template.test"]
			if !ok {
				return fmt.Errorf("coderd_template.test not found in state")
			}
			id, err := uuid.Parse(rs.Primary.ID)
			if err != nil {
				return fmt.Errorf("failed to parse template id %q: %w", rs.Primary.ID, err)
			}
			templateID = id
			return nil
		}

		// Simulates the customer's own CI pipeline calling `coder templates
		// push --activate` outside of Terraform, after Terraform has stopped
		// tracking any version for this template.
		pushAndActivateExternalVersion := func() {
			version := TemplateVersion{
				Directory:          types.StringValue(exTemplate),
				TerraformVariables: emptyVariableSet(),
				ProvisionerTags:    emptyVariableSet(),
			}
			versionResp, logs, err := newVersion(ctx, client, newVersionRequest{
				Version:        &version,
				OrganizationID: orgID,
				TemplateID:     &templateID,
			})
			require.NoError(t, err, "%v", logs)
			require.NoError(t, markActive(ctx, client, templateID, versionResp.ID))
			pipelineVersionID = versionResp.ID
		}

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfgManaged.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttrSet("coderd_template.test", "id"),
						resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "1"),
						testAccCheckNumTemplateVersions(ctx, client, 1),
						captureTemplateID,
					),
				},
				// The team switches to a custom pipeline for pushing versions;
				// Terraform is told to stop tracking versions entirely.
				{
					Config: cfgUnmanaged.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckNoResourceAttr("coderd_template.test", "versions"),
						testAccCheckNumTemplateVersions(ctx, client, 1),
					),
				},
				// The pipeline pushes and activates a new version, entirely
				// outside Terraform. Terraform's config is unchanged, so the
				// next plan/apply should be a no-op: it isn't tracking any
				// version, so there's nothing to reconcile or fight over.
				{
					PreConfig: pushAndActivateExternalVersion,
					Config:    cfgUnmanaged.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckNoResourceAttr("coderd_template.test", "versions"),
						testAccCheckNumTemplateVersions(ctx, client, 2),
					),
				},
				// Terraform updates a setting. Only the setting should change:
				// the pipeline's active version must survive untouched.
				{
					Config: cfgUnmanagedWithNewDescription.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "description", "now managed by an external pipeline"),
						resource.TestCheckNoResourceAttr("coderd_template.test", "versions"),
						testAccCheckNumTemplateVersions(ctx, client, 2),
						func(*terraform.State) error {
							tmpl, err := client.Template(ctx, templateID)
							if err != nil {
								return err
							}
							if tmpl.ActiveVersionID != pipelineVersionID {
								return fmt.Errorf("expected pipeline-pushed version %s to remain active, got %s", pipelineVersionID, tmpl.ActiveVersionID)
							}
							return nil
						},
					),
				},
			},
		})
	})
}

func TestAccTemplateResourceEnterprise(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_resource_acc", integration.UseLicense)
	firstUser, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)

	group, err := client.CreateGroup(ctx, firstUser.OrganizationIDs[0], codersdk.CreateGroupRequest{
		Name:           "bosses",
		QuotaAllowance: 200,
	})
	require.NoError(t, err)

	exTemplateOne := t.TempDir()
	err = cp.Copy("../../integration/template-test/example-template", exTemplateOne)
	require.NoError(t, err)

	t.Run("BasicUsage", func(t *testing.T) {
		cfg1 := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					// Auto-generated version name
					Directory: &exTemplateOne,
					Active:    new(true),
				},
			}),
			ACL: testAccTemplateACLConfig{
				GroupACL: []testAccTemplateKeyValueConfig{
					{
						Key:   new(firstUser.OrganizationIDs[0].String()),
						Value: new("use"),
					},
					{
						Key:   new(group.ID.String()),
						Value: new("admin"),
					},
				},
				UserACL: []testAccTemplateKeyValueConfig{
					{
						Key:   new(firstUser.ID.String()),
						Value: new("admin"),
					},
				},
			},
		}

		cfg2 := cfg1
		cfg2.ACL.GroupACL = slices.Clone(cfg2.ACL.GroupACL[1:])
		cfg2.MaxPortShareLevel = new("owner")
		cfg2.CORSBehavior = new("passthru")

		cfg3 := cfg2
		cfg3.ACL.null = true
		cfg3.MaxPortShareLevel = new("public")
		cfg3.CORSBehavior = new("simple")

		cfg4 := cfg3
		cfg4.AllowUserAutostart = new(false)
		cfg4.AutostopRequirement = testAccAutostopRequirementConfig{
			DaysOfWeek: new([]string{"monday", "tuesday"}),
			Weeks:      new(int64(2)),
		}

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg1.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "owner"),
						resource.TestCheckResourceAttr("coderd_template.test", "cors_behavior", "simple"),
						resource.TestCheckResourceAttr("coderd_template.test", "acl.groups.#", "2"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "acl.groups.*", map[string]*regexp.Regexp{
							"id":   regexp.MustCompile(firstUser.OrganizationIDs[0].String()),
							"role": regexp.MustCompile("^use$"),
						}),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "acl.groups.*", map[string]*regexp.Regexp{
							"id":   regexp.MustCompile(group.ID.String()),
							"role": regexp.MustCompile("^admin$"),
						}),
						resource.TestCheckResourceAttr("coderd_template.test", "acl.users.#", "1"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "acl.users.*", map[string]*regexp.Regexp{
							"id":   regexp.MustCompile(firstUser.ID.String()),
							"role": regexp.MustCompile("^admin$"),
						}),
					),
				},
				{
					Config: cfg2.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "owner"),
						resource.TestCheckResourceAttr("coderd_template.test", "cors_behavior", "passthru"),
						resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "acl.users.*", map[string]*regexp.Regexp{
							"id":   regexp.MustCompile(firstUser.ID.String()),
							"role": regexp.MustCompile("^admin$"),
						}),
					),
				},
				{
					Config: cfg3.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "public"),
						resource.TestCheckResourceAttr("coderd_template.test", "cors_behavior", "simple"),
						resource.TestCheckNoResourceAttr("coderd_template.test", "acl"),
						func(s *terraform.State) error {
							templates, err := client.Templates(ctx, codersdk.TemplateFilter{})
							if err != nil {
								return err
							}
							if len(templates) != 1 {
								return fmt.Errorf("expected 1 template, got %d", len(templates))
							}
							acl, err := client.TemplateACL(ctx, templates[0].ID)
							if err != nil {
								return err
							}
							if len(acl.Groups) != 1 {
								return fmt.Errorf("expected 1 group ACL, got %d", len(acl.Groups))
							}
							if acl.Groups[0].Role != "admin" && acl.Groups[0].ID != group.ID {
								return fmt.Errorf("expected group ACL to be 'use' for %s, got %s", firstUser.OrganizationIDs[0].String(), acl.Groups[0].Role)
							}
							if len(acl.Users) != 1 {
								return fmt.Errorf("expected 1 user ACL, got %d", len(acl.Users))
							}
							if acl.Users[0].Role != "admin" && acl.Users[0].ID != firstUser.ID {
								return fmt.Errorf("expected user ACL to be 'admin' for %s, got %s", firstUser.ID.String(), acl.Users[0].Role)
							}
							return nil
						},
					),
				},
				{
					Config: cfg4.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_template.test", "allow_user_auto_start", "false"),
						resource.TestCheckResourceAttr("coderd_template.test", "auto_stop_requirement.days_of_week.#", "2"),
						resource.TestCheckResourceAttr("coderd_template.test", "auto_stop_requirement.weeks", "2"),
					),
				},
			},
		})
	})

	// Verifies that all valid max_port_share_level constants are accepted and
	// round-trip correctly through the API, including updates between values.
	t.Run("MaxPortShareLevelConstants", func(t *testing.T) {
		baseCfg := testAccTemplateResourceConfig{
			URL:            client.URL.String(),
			Token:          client.SessionToken(),
			OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
			Name:           new("example-template"),
			Versions: new([]testAccTemplateVersionConfig{
				{
					Directory: &exTemplateOne,
					Active:    new(true),
				},
			}),
		}

		cfgOwner := baseCfg
		cfgOwner.MaxPortShareLevel = new("owner")

		cfgAuthenticated := baseCfg
		cfgAuthenticated.MaxPortShareLevel = new("authenticated")

		cfgOrganization := baseCfg
		cfgOrganization.MaxPortShareLevel = new("organization")

		cfgPublic := baseCfg
		cfgPublic.MaxPortShareLevel = new("public")

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfgOwner.String(t),
					Check:  resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "owner"),
				},
				{
					Config: cfgAuthenticated.String(t),
					Check:  resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "authenticated"),
				},
				{
					Config: cfgOrganization.String(t),
					Check:  resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "organization"),
				},
				{
					Config: cfgPublic.String(t),
					Check:  resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "public"),
				},
			},
		})
	})
}

func TestAccTemplateResourceBackCompat(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	// Coder 2.25 does not support cors_behavior. Verify that not setting it works.
	client := integration.StartCoder(ctx, t, "tmpl_back_compat_acc", integration.CoderVersion("v2.25.0"))

	exTemplateOne := t.TempDir()
	err := cp.Copy("../../integration/template-test/example-template", exTemplateOne)
	require.NoError(t, err)

	cfg1 := testAccTemplateResourceConfig{
		URL:            client.URL.String(),
		Token:          client.SessionToken(),
		OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
		Name:           new("example-template"),
		Versions: new([]testAccTemplateVersionConfig{
			{
				Directory: &exTemplateOne,
				Active:    new(true),
			},
		}),
		ACL: testAccTemplateACLConfig{
			null: true,
		},
	}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg1.String(t),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttrSet("coderd_template.test", "id"),
					resource.TestCheckNoResourceAttr("coderd_template.test", "cors_behavior"),
				),
			},
		},
	})
}

func TestAccTemplateResourceAGPL(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_resource_agpl_acc")
	firstUser, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)
	organizationID := firstUser.OrganizationIDs[0].String()

	exTemplateOne := t.TempDir()
	err = cp.Copy("../../integration/template-test/example-template", exTemplateOne)
	require.NoError(t, err)

	cfg1 := testAccTemplateResourceConfig{
		URL:            client.URL.String(),
		Token:          client.SessionToken(),
		OrganizationID: new(accDefaultOrganizationID(ctx, t, client).String()),
		Name:           new("example-template"),
		Versions: new([]testAccTemplateVersionConfig{
			{
				// Auto-generated version name
				Directory: &exTemplateOne,
				Active:    new(true),
			},
		}),
		AllowUserAutostart: new(false),
	}

	cfg2 := cfg1
	cfg2.AllowUserAutostart = nil
	cfg2.AutostopRequirement.DaysOfWeek = new([]string{"monday", "tuesday"})

	cfg3 := cfg2
	cfg3.AutostopRequirement.null = true
	cfg3.AutostartRequirement = new([]string{})

	cfg4 := cfg3
	cfg4.FailureTTL = new(int64(1))

	cfg5 := cfg4
	cfg5.FailureTTL = nil
	cfg5.AutostartRequirement = nil
	cfg5.RequireActiveVersion = new(true)

	cfg6 := cfg5
	cfg6.RequireActiveVersion = nil
	cfg6.ACL = testAccTemplateACLConfig{
		GroupACL: []testAccTemplateKeyValueConfig{
			{
				Key:   &organizationID,
				Value: new("use"),
			},
		},
	}

	cfg7 := cfg6
	cfg7.ACL.null = true
	cfg7.MaxPortShareLevel = new("owner")

	cfg8 := cfg7
	cfg8.MaxPortShareLevel = new("public")

	for _, cfg := range []testAccTemplateResourceConfig{cfg1, cfg2, cfg3, cfg4} {
		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:      cfg.String(t),
					ExpectError: regexp.MustCompile("Your license is not entitled to use advanced template scheduling"),
				},
			},
		})
	}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      cfg5.String(t),
				ExpectError: regexp.MustCompile("Your license is not entitled to use access control"),
			},
			{
				Config:      cfg6.String(t),
				ExpectError: regexp.MustCompile("Your license is not entitled to use template access control"),
			},
			{
				Config:      cfg7.String(t),
				ExpectError: regexp.MustCompile("Your license is not entitled to use port sharing control"),
			},
			{
				Config: cfg8.String(t),
				Check:  resource.TestCheckResourceAttr("coderd_template.test", "max_port_share_level", "public"),
			},
		},
	})
}

func TestAccTemplateResourceVariables(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	cfg := `
provider coderd {
	url   = %q
	token = %q
}

data "coderd_organization" "default" {
  is_default = true
}

variable "PRIOR_GIT_COMMIT_SHA" {
  default = "abcdef"
}

variable "CURRENT_GIT_COMMIT_SHA" {
  default = "ghijkl"
}

variable "ACTIVE" {
  default = true
}

resource "coderd_template" "sample" {
  name                  = "example-template"
  organization_id       = data.coderd_organization.default.id
  versions = [
    {
      name = "${var.PRIOR_GIT_COMMIT_SHA}"
      directory = %q
      active    = var.ACTIVE
    },
    {
      name = "${var.CURRENT_GIT_COMMIT_SHA}"
      directory = %q
      active    = false
    }
  ]
}`

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_resource_variables_acc")

	exTemplateOne := t.TempDir()
	err := cp.Copy("../../integration/template-test/example-template", exTemplateOne)
	require.NoError(t, err)

	cfg = fmt.Sprintf(cfg, client.URL.String(), client.SessionToken(), exTemplateOne, exTemplateOne)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
			},
		},
	})
}

func TestAccTemplateResourceSensitiveTFVarsDeferredReplan(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	// Changing the sensitive tf_var forces random_uuid to be replaced, which
	// makes the version name unknown during planning and triggers a deferred
	// re-plan during apply. Before PlanModifyList started patching the original
	// attr.Values instead of rebuilding the whole list, this failed with:
	// "Provider produced inconsistent final plan ... inconsistent values for
	// sensitive attribute".
	cfg := `
provider coderd {
	url   = %q
	token = %q
}

variable "secret_one" {
	type      = string
	sensitive = true
	default   = %q
}

locals {
	my_secrets = {
		normal = "hi"
		secret = var.secret_one
	}
}

resource "random_uuid" "uuid" {
	keepers = local.my_secrets
}

data "coderd_organization" "default" {
	is_default = true
}

resource "coderd_template" "test" {
	name            = "sensitive-template"
	organization_id = data.coderd_organization.default.id

	versions = [{
		name      = random_uuid.uuid.result
		directory = %q
		active    = true
		tf_vars = [for k, v in local.my_secrets : {
			name  = k
			value = tostring(v)
		}]
	}]
}
`

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_resource_sensitive_tfvars_acc")

	exTemplateOne := t.TempDir()
	err := cp.Copy("../../integration/template-test/example-template", exTemplateOne)
	require.NoError(t, err)

	cfg1 := fmt.Sprintf(cfg, client.URL.String(), client.SessionToken(), "no", exTemplateOne)
	cfg2 := fmt.Sprintf(cfg, client.URL.String(), client.SessionToken(), "yes", exTemplateOne)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		ExternalProviders: map[string]resource.ExternalProvider{
			"random": {
				Source:            "hashicorp/random",
				VersionConstraint: "~> 3.7",
			},
		},
		Steps: []resource.TestStep{
			{
				Config: cfg1,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "1"),
					resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
						"name":           regexp.MustCompile(".+"),
						"id":             regexp.MustCompile(".+"),
						"directory_hash": regexp.MustCompile(".+"),
					}),
					testAccCheckNumTemplateVersions(ctx, client, 1),
				),
			},
			{
				Config: cfg2,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "1"),
					resource.TestMatchTypeSetElemNestedAttrs("coderd_template.test", "versions.*", map[string]*regexp.Regexp{
						"name":           regexp.MustCompile(".+"),
						"id":             regexp.MustCompile(".+"),
						"directory_hash": regexp.MustCompile(".+"),
					}),
					testAccCheckNumTemplateVersions(ctx, client, 2),
				),
			},
		},
	})
}

// TestAccTemplateResourceTFVarsFromVariable reproduces issue #305: tf_vars and
// provisioner_tags supplied through required input variables (the equivalent
// of `terraform plan -var-file=...`) are unknown while Terraform's validate
// walk runs at the start of plan and apply, because the validate walk
// evaluates input variables without values as unknown. With []Variable struct
// fields this failed with "Value Conversion Error ... Path: [0].tf_vars"
// before the provider was even configured. The variables must not have
// defaults; a default would make them known during the validate walk and skip
// the regression entirely. The two variables deliberately use different type
// constraints, list(object) and list(map(string)), to cover both input shapes
// from the original reports.
func TestAccTemplateResourceTFVarsFromVariable(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	cfg := `
provider coderd {
	url   = %q
	token = %q
}

variable "template_variables" {
	type = list(object({
		name = string,
		value = any
	}))
}

variable "provisioner_tags" {
	type = list(map(string))
}

data "coderd_organization" "default" {
	is_default = true
}

resource "coderd_template" "test" {
	name            = "tf-vars-from-variable"
	organization_id = data.coderd_organization.default.id

	versions = [{
		directory        = %q
		active           = true
		tf_vars          = var.template_variables
		provisioner_tags = var.provisioner_tags
	}]
}
`

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "template_tfvars_from_var_acc")

	exTemplateOne := t.TempDir()
	err := cp.Copy("../../integration/template-test/example-template", exTemplateOne)
	require.NoError(t, err)

	cfg = fmt.Sprintf(cfg, client.URL.String(), client.SessionToken(), exTemplateOne)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigVariables: config.Variables{
					"template_variables": config.ListVariable(
						config.MapVariable(map[string]config.Variable{
							"name":  config.StringVariable("name"),
							"value": config.StringVariable("world"),
						}),
					),
					"provisioner_tags": config.ListVariable(),
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_template.test", "versions.#", "1"),
					resource.TestCheckResourceAttr("coderd_template.test", "versions.0.tf_vars.#", "1"),
					resource.TestCheckTypeSetElemNestedAttrs("coderd_template.test", "versions.0.tf_vars.*", map[string]string{
						"name":  "name",
						"value": "world",
					}),
					testAccCheckNumTemplateVersions(ctx, client, 1),
				),
			},
		},
	})
}

type testAccTemplateResourceConfig struct {
	URL   string
	Token string

	Name                         *string
	DisplayName                  *string
	Description                  *string
	OrganizationID               *string
	Icon                         *string
	DefaultTTL                   *int64
	ActivityBump                 *int64
	AutostopRequirement          testAccAutostopRequirementConfig
	AutostartRequirement         *[]string
	AllowUserCancelWorkspaceJobs *bool
	AllowUserAutostart           *bool
	AllowUserAutostop            *bool
	FailureTTL                   *int64
	TimeTilDormant               *int64
	TimeTilDormantAutodelete     *int64
	RequireActiveVersion         *bool
	DeprecationMessage           *string
	MaxPortShareLevel            *string
	CORSBehavior                 *string
	UseClassicParameterFlow      *bool
	AgentsAllowed                *bool
	AllowWorkspaceRenames        *bool

	// Versions is a pointer so that a nil value renders `versions = null`
	// (matching AutostartRequirement above), letting tests exercise
	// settings-only management of a template (see PLAT-288).
	Versions *[]testAccTemplateVersionConfig
	ACL      testAccTemplateACLConfig
}

type testAccTemplateACLConfig struct {
	null     bool
	GroupACL []testAccTemplateKeyValueConfig
	UserACL  []testAccTemplateKeyValueConfig
}

func (c testAccTemplateACLConfig) String(t *testing.T) string {
	t.Helper()
	if c.null == true {
		return "null"
	}
	tpl := `{
		groups = [
			{{- range .GroupACL}}
			{
				id   = {{orNull .Key}}
				role = {{orNull .Value}}
			},
			{{- end}}
		]
		users = [
			{{- range .UserACL}}
			{
				id   = {{orNull .Key}}
				role = {{orNull .Value}}
			},
			{{- end}}
		]
	}
	`

	funcMap := template.FuncMap{
		"orNull": PrintOrNull,
	}

	buf := strings.Builder{}
	tmpl, err := template.New("test").Funcs(funcMap).Parse(tpl)
	require.NoError(t, err)

	err = tmpl.Execute(&buf, c)
	require.NoError(t, err)

	return buf.String()
}

type testAccAutostopRequirementConfig struct {
	null       bool
	DaysOfWeek *[]string
	Weeks      *int64
}

func (c testAccAutostopRequirementConfig) String(t *testing.T) string {
	t.Helper()
	if c.null == true {
		return "null"
	}
	tpl := `{
		days_of_week = {{orNull .DaysOfWeek}}
		weeks        = {{orNull .Weeks}}
	}
	`
	funcMap := template.FuncMap{
		"orNull": PrintOrNull,
	}

	buf := strings.Builder{}
	tmpl, err := template.New("test").Funcs(funcMap).Parse(tpl)
	require.NoError(t, err)

	err = tmpl.Execute(&buf, c)
	require.NoError(t, err)

	return buf.String()
}

func (c testAccTemplateResourceConfig) versionsString(t *testing.T) string {
	t.Helper()
	if c.Versions == nil {
		return "null"
	}
	tpl := `[
	{{- range . }}
	{
		name      = {{orNull .Name}}
		directory = {{orNull .Directory}}
		active    = {{orNull .Active}}

		tf_vars = [
			{{- range .TerraformVariables }}
			{
				name  = {{orNull .Key}}
				value = {{orNull .Value}}
			},
			{{- end}}
		]
	},
	{{- end}}
	]
	`

	funcMap := template.FuncMap{
		"orNull": PrintOrNull,
	}

	buf := strings.Builder{}
	tmpl, err := template.New("versions").Funcs(funcMap).Parse(tpl)
	require.NoError(t, err)

	err = tmpl.Execute(&buf, *c.Versions)
	require.NoError(t, err)

	return buf.String()
}

func (c testAccTemplateResourceConfig) String(t *testing.T) string {
	t.Helper()
	tpl := `
provider coderd {
	url   = "{{.URL}}"
	token = "{{.Token}}"
}

resource "coderd_template" "test" {
	name                              = {{orNull .Name}}
	display_name                      = {{orNull .DisplayName}}
	description                       = {{orNull .Description}}
	organization_id                   = {{orNull .OrganizationID}}
	icon                              = {{orNull .Icon}}
	default_ttl_ms                    = {{orNull .DefaultTTL}}
	activity_bump_ms                  = {{orNull .ActivityBump}}
	auto_stop_requirement             = ` + c.AutostopRequirement.String(t) + `
	auto_start_permitted_days_of_week = {{orNull .AutostartRequirement}}
	allow_user_cancel_workspace_jobs  = {{orNull .AllowUserCancelWorkspaceJobs}}
	allow_user_auto_start             = {{orNull .AllowUserAutostart}}
	allow_user_auto_stop              = {{orNull .AllowUserAutostop}}
	failure_ttl_ms                    = {{orNull .FailureTTL}}
	time_til_dormant_ms               = {{orNull .TimeTilDormant}}
	time_til_dormant_autodelete_ms    = {{orNull .TimeTilDormantAutodelete}}
	require_active_version            = {{orNull .RequireActiveVersion}}
	deprecation_message               = {{orNull .DeprecationMessage}}
	max_port_share_level              = {{orNull .MaxPortShareLevel}}
	cors_behavior                     = {{orNull .CORSBehavior}}
	use_classic_parameter_flow        = {{orNull .UseClassicParameterFlow}}
	agents_allowed                    = {{orNull .AgentsAllowed}}
	allow_workspace_renames           = {{orNull .AllowWorkspaceRenames}}

	acl = ` + c.ACL.String(t) + `

	versions = ` + c.versionsString(t) + `
}
`

	funcMap := template.FuncMap{
		"orNull": PrintOrNull,
	}

	buf := strings.Builder{}
	tmpl, err := template.New("test").Funcs(funcMap).Parse(tpl)
	require.NoError(t, err)

	err = tmpl.Execute(&buf, c)
	require.NoError(t, err)

	return buf.String()
}

type testAccTemplateVersionConfig struct {
	Name               *string
	Message            *string
	Directory          *string
	Active             *bool
	TerraformVariables []testAccTemplateKeyValueConfig
}

type testAccTemplateKeyValueConfig struct {
	Key   *string
	Value *string
}

func testAccCheckNumTemplateVersions(ctx context.Context, client *codersdk.Client, expected int) resource.TestCheckFunc {
	return func(*terraform.State) error {
		templates, err := client.Templates(ctx, codersdk.TemplateFilter{})
		if err != nil {
			return err
		}
		if len(templates) != 1 {
			return fmt.Errorf("expected 1 template, got %d", len(templates))
		}
		versions, err := client.TemplateVersionsByTemplate(ctx, codersdk.TemplateVersionsByTemplateRequest{
			TemplateID: templates[0].ID,
		})
		if err != nil {
			return err
		}
		if len(versions) != expected {
			return fmt.Errorf("expected %d versions, got %d", expected, len(versions))
		}
		return nil
	}
}

func TestReconcileVersionIDs(t *testing.T) {
	t.Parallel()
	aUUID := uuid.New()
	bUUID := uuid.New()
	cases := []struct {
		Name                string
		planVersions        Versions
		configVersions      Versions
		inputState          LastVersionsByHash
		expectedVersions    Versions
		cfgHasActiveVersion bool
		expectError         bool
	}{
		{
			Name: "IdenticalDontRename",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringValue("bar"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
				{
					Name: types.StringValue("bar"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "bar",
						TFVars: map[string]string{},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringValue("bar"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: emptyVariableSet(),
				},
			},
		},
		{
			Name: "IdenticalRenameFirst",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringValue("bar"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
				{
					Name: types.StringValue("bar"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "baz",
						TFVars: map[string]string{},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringValue("bar"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
			},
		},
		{
			Name: "IdenticalHashesInState",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringValue("bar"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
				{
					Name: types.StringValue("bar"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "qux",
						TFVars: map[string]string{},
					},
					{
						ID:     bUUID,
						Name:   "baz",
						TFVars: map[string]string{},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringValue("bar"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(bUUID),
					TerraformVariables: emptyVariableSet(),
				},
			},
		},
		{
			// Config name is null (auto-generated), plan name is unknown.
			// Should backfill name from state since the user didn't set one.
			Name: "UnknownUsesStateInOrder",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringUnknown(),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
				{
					Name: types.StringNull(),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "qux",
						TFVars: map[string]string{},
					},
					{
						ID:     bUUID,
						Name:   "baz",
						TFVars: map[string]string{},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringValue("baz"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(bUUID),
					TerraformVariables: emptyVariableSet(),
				},
			},
		},
		{
			// Config name is non-null (e.g. random_uuid.result), plan name is unknown
			// because the upstream resource is being recreated.
			// Should NOT backfill name — leave it unknown to resolve after apply.
			Name: "UnknownNonNullConfigNameNotBackfilled",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringUnknown(),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
				{
					Name: types.StringValue("bar"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "qux",
						TFVars: map[string]string{},
					},
					{
						ID:     bUUID,
						Name:   "baz",
						TFVars: map[string]string{},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: emptyVariableSet(),
				},
				{
					Name:               types.StringUnknown(),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(bUUID),
					TerraformVariables: emptyVariableSet(),
				},
			},
		},
		{
			Name: "NewVersionNewRandomName",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("weird_draught12"),
					DirectoryHash:      types.StringValue("bbb"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: emptyVariableSet(),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringNull(),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "weird_draught12",
						TFVars: map[string]string{},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringUnknown(),
					DirectoryHash:      types.StringValue("bbb"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
				},
			},
		},
		{
			Name: "IdenticalNewVars",
			planVersions: []TemplateVersion{
				{
					Name:          types.StringValue("foo"),
					DirectoryHash: types.StringValue("aaa"),
					ID:            UUIDValue(aUUID),
					TerraformVariables: mustVariablesToSet([]Variable{
						{
							Name:  types.StringValue("foo"),
							Value: types.StringValue("bar"),
						},
					}),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:   aUUID,
						Name: "foo",
						TFVars: map[string]string{
							"foo": "foo",
						},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:          types.StringValue("foo"),
					DirectoryHash: types.StringValue("aaa"),
					ID:            NewUUIDUnknown(),
					TerraformVariables: mustVariablesToSet([]Variable{
						{
							Name:  types.StringValue("foo"),
							Value: types.StringValue("bar"),
						},
					}),
				},
			},
		},
		{
			Name: "IdenticalSameVars",
			planVersions: []TemplateVersion{
				{
					Name:          types.StringValue("foo"),
					DirectoryHash: types.StringValue("aaa"),
					ID:            UUIDValue(aUUID),
					TerraformVariables: mustVariablesToSet([]Variable{
						{
							Name:  types.StringValue("foo"),
							Value: types.StringValue("bar"),
						},
					}),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:   aUUID,
						Name: "foo",
						TFVars: map[string]string{
							"foo": "bar",
						},
					},
				},
			},
			expectedVersions: []TemplateVersion{
				{
					Name:          types.StringValue("foo"),
					DirectoryHash: types.StringValue("aaa"),
					ID:            UUIDValue(aUUID),
					TerraformVariables: mustVariablesToSet([]Variable{
						{
							Name:  types.StringValue("foo"),
							Value: types.StringValue("bar"),
						},
					}),
				},
			},
		},
		{
			Name: "NoPossibleActiveVersion",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: emptyVariableSet(),
					Active:             types.BoolValue(false),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "foo",
						TFVars: map[string]string{},
						Active: true,
					},
				},
			},
			cfgHasActiveVersion: false,
			expectError:         true,
		},
		{
			Name: "UnknownTFVarsHandled",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: types.SetUnknown(variableSetElemType),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "foo",
						TFVars: map[string]string{"x": "y"},
					},
				},
			},
			// An unknown tf_vars set cannot be compared against the prior state,
			// so a new version is created (ID becomes unknown).
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 NewUUIDUnknown(),
					TerraformVariables: types.SetUnknown(variableSetElemType),
				},
			},
		},
		{
			Name: "NullTFVarsHandled",
			planVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: types.SetNull(variableSetElemType),
				},
			},
			configVersions: []TemplateVersion{
				{
					Name: types.StringValue("foo"),
				},
			},
			inputState: map[string][]PreviousTemplateVersion{
				"aaa": {
					{
						ID:     aUUID,
						Name:   "foo",
						TFVars: map[string]string{},
					},
				},
			},
			// A null tf_vars set is treated as no variables, so the existing
			// version is reused without error.
			expectedVersions: []TemplateVersion{
				{
					Name:               types.StringValue("foo"),
					DirectoryHash:      types.StringValue("aaa"),
					ID:                 UUIDValue(aUUID),
					TerraformVariables: types.SetNull(variableSetElemType),
				},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()

			diag := c.planVersions.reconcileVersionIDs(c.inputState, c.configVersions, c.cfgHasActiveVersion)
			if c.expectError {
				require.True(t, diag.HasError())
			} else {
				require.Equal(t, c.expectedVersions, c.planVersions)
			}
		})
	}
}

// versionObjectType returns the attr.Type for a single element of the versions
// list attribute, matching the resource schema. It is shared by the regression
// tests for issue #305.
func versionObjectType() types.ObjectType {
	return types.ObjectType{
		AttrTypes: map[string]attr.Type{
			"id":             UUIDType,
			"name":           types.StringType,
			"message":        types.StringType,
			"directory":      types.StringType,
			"directory_hash": types.StringType,
			"active":         types.BoolType,
			"tf_vars": types.SetType{
				ElemType: variableSetElemType,
			},
			"provisioner_tags": types.SetType{
				ElemType: variableSetElemType,
			},
		},
	}
}

// TestValidateListUnknownTFVars reproduces issue #305: when tf_vars or
// provisioner_tags are derived from variables that are unknown at validate
// time, ValidateResourceConfig invokes the list validator with an unknown set
// element. With []Variable fields ElementsAs could not decode an unknown set
// into a native slice and returned a "Value Conversion Error". With types.Set
// fields the validator must succeed without diagnostics.
func TestValidateListUnknownTFVars(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	objType := versionObjectType()

	versionVal, diags := types.ObjectValue(objType.AttrTypes, map[string]attr.Value{
		"id":               NewUUIDUnknown(),
		"name":             types.StringValue("main"),
		"message":          types.StringValue(""),
		"directory":        types.StringValue("./template"),
		"directory_hash":   types.StringUnknown(),
		"active":           types.BoolValue(true),
		"tf_vars":          types.SetUnknown(variableSetElemType),
		"provisioner_tags": types.SetUnknown(variableSetElemType),
	})
	require.False(t, diags.HasError(), "building version object: %v", diags.Errors())

	listVal, diags := types.ListValue(objType, []attr.Value{versionVal})
	require.False(t, diags.HasError(), "building list: %v", diags.Errors())

	resp := &validator.ListResponse{}
	NewVersionsValidator().ValidateList(ctx, validator.ListRequest{
		ConfigValue: listVal,
	}, resp)
	require.False(t, resp.Diagnostics.HasError(),
		"ValidateList must accept unknown tf_vars: %v", resp.Diagnostics.Errors())
}

// TestUnknownTFVarsDeserialization validates that a TemplateVersion can be
// decoded from a types.List even when tf_vars or provisioner_tags contain
// unknown or null values. This is the exact ElementsAs code path that failed
// in issue #305 when tf_vars came from a for-expression over variables with
// sensitive or unknown values.
func TestUnknownTFVarsDeserialization(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	objType := versionObjectType()

	// buildAndDeserialize wraps a single version object (with the given tf_vars
	// and provisioner_tags values) in a list and decodes it into
	// []TemplateVersion, asserting that ElementsAs succeeds.
	buildAndDeserialize := func(t *testing.T, tfVars, provTags attr.Value) []TemplateVersion {
		t.Helper()
		obj, d := types.ObjectValue(objType.AttrTypes, map[string]attr.Value{
			"id":               NewUUIDUnknown(),
			"name":             types.StringValue("stable-1"),
			"message":          types.StringValue(""),
			"directory":        types.StringValue("/tmp/test"),
			"directory_hash":   types.StringUnknown(),
			"active":           types.BoolValue(true),
			"tf_vars":          tfVars,
			"provisioner_tags": provTags,
		})
		require.False(t, d.HasError(), "building version object: %v", d.Errors())
		lv, d := types.ListValue(objType, []attr.Value{obj})
		require.False(t, d.HasError(), "building list: %v", d.Errors())
		var result []TemplateVersion
		d = lv.ElementsAs(ctx, &result, false)
		require.False(t, d.HasError(), "ElementsAs failed: %v", d.Errors())
		require.Len(t, result, 1)
		return result
	}

	knownVarSet := mustVariablesToSet([]Variable{
		{Name: types.StringValue("secret-1"), Value: types.StringValue("s3cret")},
		{Name: types.StringValue("normal-info-1"), Value: types.StringValue("hello")},
	})
	knownTagSet := mustVariablesToSet([]Variable{
		{Name: types.StringValue("scope"), Value: types.StringValue("org")},
	})
	unknownSet := types.SetUnknown(variableSetElemType)
	nullSet := types.SetNull(variableSetElemType)

	t.Run("BothUnknown", func(t *testing.T) {
		t.Parallel()
		result := buildAndDeserialize(t, unknownSet, unknownSet)
		require.True(t, result[0].TerraformVariables.IsUnknown())
		require.True(t, result[0].ProvisionerTags.IsUnknown())
		require.Equal(t, "stable-1", result[0].Name.ValueString())
	})

	t.Run("BothKnown", func(t *testing.T) {
		t.Parallel()
		result := buildAndDeserialize(t, knownVarSet, knownTagSet)
		require.False(t, result[0].TerraformVariables.IsUnknown())
		require.False(t, result[0].ProvisionerTags.IsUnknown())
		vars, d := variablesFromSet(ctx, result[0].TerraformVariables)
		require.False(t, d.HasError())
		require.Len(t, vars, 2)
		tags, d := variablesFromSet(ctx, result[0].ProvisionerTags)
		require.False(t, d.HasError())
		require.Len(t, tags, 1)
	})

	t.Run("TFVarsUnknown_TagsKnown", func(t *testing.T) {
		t.Parallel()
		result := buildAndDeserialize(t, unknownSet, knownTagSet)
		require.True(t, result[0].TerraformVariables.IsUnknown())
		require.False(t, result[0].ProvisionerTags.IsUnknown())
	})

	t.Run("TFVarsNull_TagsUnknown", func(t *testing.T) {
		t.Parallel()
		result := buildAndDeserialize(t, nullSet, unknownSet)
		require.True(t, result[0].TerraformVariables.IsNull())
		require.True(t, result[0].ProvisionerTags.IsUnknown())
	})

	t.Run("BothNull", func(t *testing.T) {
		t.Parallel()
		result := buildAndDeserialize(t, nullSet, nullSet)
		require.True(t, result[0].TerraformVariables.IsNull())
		require.True(t, result[0].ProvisionerTags.IsNull())
	})

	t.Run("BothEmpty", func(t *testing.T) {
		t.Parallel()
		result := buildAndDeserialize(t, emptyVariableSet(), emptyVariableSet())
		require.False(t, result[0].TerraformVariables.IsNull())
		require.False(t, result[0].TerraformVariables.IsUnknown())
		vars, d := variablesFromSet(ctx, result[0].TerraformVariables)
		require.False(t, d.HasError())
		require.Empty(t, vars)
	})
}

func TestTemplateResourceModifyPlanClassicFlowWarning(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	schemaResp := &frameworkresource.SchemaResponse{}
	(&TemplateResource{}).Schema(ctx, frameworkresource.SchemaRequest{}, schemaResp)
	require.False(t, schemaResp.Diagnostics.HasError())
	s := schemaResp.Schema
	objType, ok := s.Type().TerraformType(ctx).(tftypes.Object)
	require.True(t, ok)

	templateObject := func(classic any) tftypes.Value {
		attrs := make(map[string]tftypes.Value, len(objType.AttributeTypes))
		for name, typ := range objType.AttributeTypes {
			attrs[name] = tftypes.NewValue(typ, nil)
		}
		attrs["use_classic_parameter_flow"] = tftypes.NewValue(tftypes.Bool, classic)
		return tftypes.NewValue(objType, attrs)
	}
	nullObject := tftypes.NewValue(objType, nil)

	for _, tc := range []struct {
		name         string
		config       tftypes.Value
		plan         tftypes.Value
		state        tftypes.Value
		wantWarnings int
	}{
		{name: "WarnsWhenTrue", config: templateObject(true), plan: templateObject(true), state: nullObject, wantWarnings: 1},
		{name: "WarnsWhenTrueCarriedFromState", config: templateObject(nil), plan: templateObject(true), state: templateObject(true), wantWarnings: 1},
		{name: "SilentWhenFalse", config: templateObject(false), plan: templateObject(false), state: nullObject},
		{name: "SilentWhenNull", config: templateObject(nil), plan: templateObject(nil), state: nullObject},
		{name: "SilentWhenUnknown", config: templateObject(nil), plan: templateObject(tftypes.UnknownValue), state: nullObject},
		{name: "SilentOnDestroyPlan", config: nullObject, plan: nullObject, state: templateObject(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			resp := &frameworkresource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: s, Raw: tc.plan}}
			(&TemplateResource{}).ModifyPlan(ctx, frameworkresource.ModifyPlanRequest{
				Config: tfsdk.Config{Schema: s, Raw: tc.config},
				Plan:   tfsdk.Plan{Schema: s, Raw: tc.plan},
				State:  tfsdk.State{Schema: s, Raw: tc.state},
			}, resp)

			require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)
			warnings := resp.Diagnostics.Warnings()
			require.Len(t, warnings, tc.wantWarnings)
			for _, w := range warnings {
				withPath, ok := w.(diag.DiagnosticWithPath)
				require.True(t, ok)
				require.True(t, withPath.Path().Equal(pathUseClassicParameterFlow))
			}
		})
	}
}
