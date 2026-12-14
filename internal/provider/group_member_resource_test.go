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

func TestAccGroupMemberResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "group_member_acc", integration.UseLicense)
	me, err := client.User(ctx, codersdk.Me)
	require.NoError(t, err)
	orgID := me.OrganizationIDs[0]

	createUser := func(username string) codersdk.User {
		user, err := client.CreateUser(ctx, codersdk.CreateUserRequest{
			Email:           username + "@coder.com",
			Username:        username,
			Password:        "SomeSecurePassword!",
			UserLoginType:   codersdk.LoginTypePassword,
			OrganizationIDs: []uuid.UUID{orgID},
		})
		require.NoError(t, err)
		return user
	}
	user := createUser("tf-acc-gm")
	existing := createUser("tf-acc-gm-existing")
	unmanaged := createUser("tf-acc-gm-unmanaged")
	outsider := createUser("tf-acc-gm-outsider")
	require.NoError(t, client.DeleteOrganizationMember(ctx, orgID, outsider.ID.String()))

	group, err := client.CreateGroup(ctx, orgID, codersdk.CreateGroupRequest{Name: "tf-acc-gm"})
	require.NoError(t, err)
	_, err = client.PatchGroup(ctx, group.ID, codersdk.PatchGroupRequest{
		AddUsers: []string{existing.ID.String(), unmanaged.ID.String()},
	})
	require.NoError(t, err)

	providerCfg := fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}
`, client.URL.String(), client.SessionToken())
	outsiderCfg := providerCfg + fmt.Sprintf(`
resource "coderd_group_member" "outsider" {
  group_id = %q
  user_id  = %q
}
`, group.ID, outsider.ID)
	// On destroy, Terraform removes `user` from the organization first, which
	// also removes the user from the group.
	cfg := providerCfg + fmt.Sprintf(`
resource "coderd_group_member" "test" {
  group_id = %q
  user_id  = %q
}

resource "coderd_organization_member" "test" {
  organization_id = %q
  user_id         = %q
  depends_on      = [coderd_group_member.test]
}

resource "coderd_group_member" "existing" {
  group_id = %q
  user_id  = %q
}
`, group.ID, user.ID, orgID, user.ID, group.ID, existing.ID)

	checkMembers := func(want ...string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			group, err := client.Group(ctx, group.ID, codersdk.GroupRequest{})
			if err != nil {
				return err
			}
			got := make([]string, 0, len(group.Members))
			for _, member := range group.Members {
				got = append(got, member.Username)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				return fmt.Errorf("expected group members %v, got %v", want, got)
			}
			return nil
		}
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkMembers("tf-acc-gm-unmanaged"),
		Steps: []resource.TestStep{
			{
				Config:      outsiderCfg,
				ExpectError: regexp.MustCompile("Unable to add user"),
			},
			{
				Config: cfg,
				Check:  checkMembers("tf-acc-gm", "tf-acc-gm-existing", "tf-acc-gm-unmanaged"),
			},
			{
				ResourceName:                         "coderd_group_member.test",
				ImportState:                          true,
				ImportStateId:                        group.ID.String() + "/" + user.ID.String(),
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "user_id",
			},
			{
				ResourceName:  "coderd_group_member.test",
				ImportState:   true,
				ImportStateId: group.ID.String(),
				ExpectError:   regexp.MustCompile("Invalid import ID format"),
			},
			{
				// Terraform adds back a member that was removed outside of Terraform.
				PreConfig: func() {
					_, err := client.PatchGroup(ctx, group.ID, codersdk.PatchGroupRequest{
						RemoveUsers: []string{user.ID.String()},
					})
					require.NoError(t, err)
				},
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_group_member.test", plancheck.ResourceActionCreate),
					},
				},
				Check: checkMembers("tf-acc-gm", "tf-acc-gm-existing", "tf-acc-gm-unmanaged"),
			},
		},
	})
}
