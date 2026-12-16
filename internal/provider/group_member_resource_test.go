package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sync"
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
	everyoneCfg := providerCfg + fmt.Sprintf(`
resource "coderd_group_member" "everyone" {
  group_id = %q
  user_id  = %q
}
`, orgID, user.ID)
	// On destroy, Terraform removes `user` from the organization first, which
	// also removes the user from the group. Terraform removes an organization
	// membership only if it added or imported it, so the test imports it.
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
				// The Everyone group has the ID of its organization.
				Config:      everyoneCfg,
				ExpectError: regexp.MustCompile("Unsupported Group"),
			},
			{
				Config:             cfg,
				ResourceName:       "coderd_organization_member.test",
				ImportState:        true,
				ImportStateId:      orgID.String() + "/" + user.ID.String(),
				ImportStatePersist: true,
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
				ResourceName:  "coderd_group_member.test",
				ImportState:   true,
				ImportStateId: orgID.String() + "/" + user.ID.String(),
				ExpectError:   regexp.MustCompile("Unsupported Group"),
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

// TestAccGroupMemberResourceRequests checks the requests that the resource
// sends for a user who is already in the group. A real deployment cannot
// report a request that the provider did not send.
func TestAccGroupMemberResourceRequests(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	group := codersdk.Group{ID: uuid.New(), OrganizationID: uuid.New()}
	user := uuid.New()

	var mu sync.Mutex
	member := true
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/v2/entitlements":
			writeJSON(w, http.StatusOK, codersdk.Entitlements{Features: map[codersdk.FeatureName]codersdk.Feature{
				codersdk.FeatureTemplateRBAC: {Enabled: true},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/groups":
			groups := []codersdk.Group{}
			q := r.URL.Query()
			if member && q.Get("has_member") == user.String() && q.Get("group_ids") == group.ID.String() {
				groups = append(groups, group)
			}
			writeJSON(w, http.StatusOK, groups)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v2/groups/"+group.ID.String():
			var req codersdk.PatchGroupRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			add := len(req.AddUsers) > 0
			if add {
				writes = append(writes, "add")
			} else {
				writes = append(writes, "remove")
			}
			if add && member {
				writeJSON(w, http.StatusBadRequest, codersdk.Response{Message: "Cannot add the same user to a group twice!"})
				return
			}
			member = add
			writeJSON(w, http.StatusOK, group)
		default:
			writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
		}
	}))
	t.Cleanup(srv.Close)

	check := func(wantMember bool, want ...string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(writes, want) || member != wantMember {
				return fmt.Errorf("expected the requests %q and member = %t, got %q and member = %t", want, wantMember, writes, member)
			}
			return nil
		}
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             check(false, "remove"),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = "fake"
}

resource "coderd_group_member" "test" {
  group_id = %q
  user_id  = %q
}
`, srv.URL, group.ID, user),
				Check: check(true),
			},
		},
	})
}
