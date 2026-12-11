package provider

import (
	"fmt"
	"os"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/require"
)

func TestAccOrganizationMemberResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "organization_member_acc", integration.UseLicense)
	defaultOrgID := accDefaultOrganizationID(ctx, t, client)

	org, err := client.CreateOrganization(ctx, codersdk.CreateOrganizationRequest{Name: "member-test-org"})
	require.NoError(t, err)
	user, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           "org-member@coder.com",
		Username:        "org-member",
		Password:        "SomeSecurePassword!",
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{defaultOrgID},
	})
	require.NoError(t, err)

	cfg := fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_organization_member" "test" {
  organization_id = %q
  user_id         = %q
}
`, client.URL.String(), client.SessionToken(), org.ID, user.ID)

	isMember := func(want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			_, err := client.OrganizationMember(ctx, org.ID.String(), user.ID.String())
			switch {
			case want && err != nil:
				return fmt.Errorf("expected user to be a member: %w", err)
			case !want && err == nil:
				return fmt.Errorf("expected user not to be a member")
			case !want && !isNotFound(err):
				return fmt.Errorf("unexpected error: %w", err)
			}
			return nil
		}
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             isMember(false),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					isMember(true),
					resource.TestCheckResourceAttr("coderd_organization_member.test", "id", org.ID.String()+"/"+user.ID.String()),
				),
			},
			{
				ResourceName:      "coderd_organization_member.test",
				ImportState:       true,
				ImportStateId:     org.ID.String() + "/" + user.ID.String(),
				ImportStateVerify: true,
			},
			// Removing the member outside Terraform plans a re-add.
			{
				PreConfig: func() {
					require.NoError(t, client.DeleteOrganizationMember(ctx, org.ID, user.ID.String()))
				},
				Config: cfg,
				Check:  isMember(true),
			},
		},
	})
}
