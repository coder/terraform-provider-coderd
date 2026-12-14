package provider

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/require"
)

func TestAccOrganizationMemberResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	// Organizations other than the default one are a Premium feature.
	client := integration.StartCoder(ctx, t, "organization_member_acc", integration.UseLicense)
	me, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)
	defaultOrgID := me.OrganizationIDs[0]

	org, err := client.CreateOrganization(ctx, codersdk.CreateOrganizationRequest{Name: "tf-acc-member-org"})
	require.NoError(t, err)
	_, err = client.CreateOrganizationRole(ctx, codersdk.Role{
		Name:           "tf-acc-custom",
		OrganizationID: org.ID.String(),
		OrganizationPermissions: []codersdk.Permission{
			{ResourceType: codersdk.ResourceTemplate, Action: codersdk.ActionRead},
		},
	})
	require.NoError(t, err)
	user, err := client.CreateUser(ctx, codersdk.CreateUserRequest{
		Email:           "tf-acc-member@coder.com",
		Username:        "tf-acc-member",
		Password:        "SomeSecurePassword!",
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{defaultOrgID},
	})
	require.NoError(t, err)

	// The user is already a member of the default organization, and is not a
	// member of the other one.
	cfg := func(roles, defaultOrgRoles string) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_organization_member" "test" {
  organization_id = %q
  user_id         = %q
  roles           = %s
}

resource "coderd_organization_member" "default" {
  organization_id = %q
  user_id         = %q
  roles           = %s
}
`, client.URL.String(), client.SessionToken(), org.ID, user.ID, roles, defaultOrgID, user.ID, defaultOrgRoles)
	}
	setRoles := func(roles ...string) {
		_, err := client.UpdateOrganizationMemberRoles(ctx, org.ID, user.ID.String(), codersdk.UpdateRoles{Roles: roles})
		require.NoError(t, err)
	}
	checkRoles := func(orgID uuid.UUID, want ...string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			member, err := client.OrganizationMember(ctx, orgID.String(), user.ID.String())
			if err != nil {
				return err
			}
			got := make([]string, 0, len(member.Roles))
			for _, role := range member.Roles {
				got = append(got, role.Name)
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				return fmt.Errorf("expected roles %v in organization %s, got %v", want, orgID, got)
			}
			return nil
		}
	}
	expectAction := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{
			PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("coderd_organization_member.test", action),
			},
		}
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			user, err := client.User(ctx, user.ID.String())
			if err != nil {
				return err
			}
			if len(user.OrganizationIDs) != 0 {
				return fmt.Errorf("expected the user to be removed from every organization, got %v", user.OrganizationIDs)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: cfg(`["organization-auditor"]`, `["organization-user-admin"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkRoles(org.ID, "organization-auditor"),
					checkRoles(defaultOrgID, "organization-user-admin"),
				),
			},
			{
				ResourceName:                         "coderd_organization_member.test",
				ImportState:                          true,
				ImportStateId:                        org.ID.String() + "/" + user.ID.String(),
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "organization_id",
				ImportStateVerifyIgnore:              []string{"roles"},
			},
			{
				ResourceName:                         "coderd_organization_member.test",
				ImportState:                          true,
				ImportStateId:                        org.Name + "/" + user.Username,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "organization_id",
				ImportStateVerifyIgnore:              []string{"roles"},
			},
			{
				ResourceName:  "coderd_organization_member.test",
				ImportState:   true,
				ImportStateId: org.Name,
				ExpectError:   regexp.MustCompile("Invalid import ID format"),
			},
			{
				Config:           cfg(`["organization-template-admin", "tf-acc-custom"]`, `[]`),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkRoles(org.ID, "organization-template-admin", "tf-acc-custom"),
					checkRoles(defaultOrgID),
				),
			},
			{
				// Terraform reverts a role change made outside of Terraform.
				PreConfig:        func() { setRoles("organization-admin") },
				Config:           cfg(`["organization-template-admin", "tf-acc-custom"]`, `[]`),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            checkRoles(org.ID, "organization-template-admin", "tf-acc-custom"),
			},
			{
				// Terraform stops managing the roles, and leaves them as they are.
				Config: cfg(`null`, `[]`),
				Check:  checkRoles(org.ID, "organization-template-admin", "tf-acc-custom"),
			},
			{
				PreConfig: func() { setRoles("organization-admin") },
				Config:    cfg(`null`, `[]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: checkRoles(org.ID, "organization-admin"),
			},
			{
				// Terraform adds back a member that was removed outside of Terraform.
				PreConfig: func() {
					require.NoError(t, client.DeleteOrganizationMember(ctx, org.ID, user.ID.String()))
				},
				Config:           cfg(`null`, `[]`),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionCreate),
				Check:            checkRoles(org.ID),
			},
		},
	})
}
