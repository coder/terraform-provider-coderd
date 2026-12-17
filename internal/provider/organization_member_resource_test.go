package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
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
			// Terraform added the user to one organization only.
			if !slices.Equal(user.OrganizationIDs, []uuid.UUID{defaultOrgID}) {
				return fmt.Errorf("expected the user to be a member of organization %s only, got %v", defaultOrgID, user.OrganizationIDs)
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
			},
			{
				ResourceName:                         "coderd_organization_member.test",
				ImportState:                          true,
				ImportStateId:                        org.Name + "/" + user.Username,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "organization_id",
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

// fakeOrganizationMembers stands in for the organization member endpoints of a
// Coder deployment and records each request that changes a membership. A real
// deployment cannot report the requests that the provider did not send.
type fakeOrganizationMembers struct {
	*httptest.Server

	mu sync.Mutex
	// roles holds the roles of each member, by "<organization>/members/<user>".
	roles       map[string][]string
	rejectRoles bool
	// leavesBeforeWrite removes the membership just before each PUT and DELETE
	// arrives, as when the user leaves the organization after Terraform's refresh.
	leavesBeforeWrite bool
	writes            []string
}

func newFakeOrganizationMembers(t *testing.T) *fakeOrganizationMembers {
	t.Helper()
	f := &fakeOrganizationMembers{roles: map[string][]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOrganizationMembers) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v2/entitlements" {
		writeJSON(w, http.StatusOK, codersdk.Entitlements{})
		return
	}
	key, isRoles := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/organizations/"), "/roles")
	org, user, _ := strings.Cut(key, "/members/")

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leavesBeforeWrite && (r.Method == http.MethodPut || r.Method == http.MethodDelete) {
		delete(f.roles, key)
	}
	roles, isMember := f.roles[key]
	notFound := func() {
		writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
	}
	switch {
	case r.Method == http.MethodGet && !isRoles:
		if !isMember {
			notFound()
			return
		}
	case r.Method == http.MethodPost && !isRoles:
		f.writes = append(f.writes, "POST "+org)
		if isMember {
			writeJSON(w, http.StatusBadRequest, codersdk.Response{Message: "User is already an organization member"})
			return
		}
		roles = nil
	case r.Method == http.MethodPut && isRoles:
		var req codersdk.UpdateRoles
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.writes = append(f.writes, fmt.Sprintf("PUT %s %v", org, req.Roles))
		if !isMember {
			notFound()
			return
		}
		if f.rejectRoles {
			writeJSON(w, http.StatusBadRequest, codersdk.Response{Message: "roles rejected"})
			return
		}
		roles = req.Roles
	case r.Method == http.MethodDelete && !isRoles:
		f.writes = append(f.writes, "DELETE "+org)
		if !isMember {
			notFound()
			return
		}
		delete(f.roles, key)
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		notFound()
		return
	}
	f.roles[key] = roles

	member := codersdk.OrganizationMember{
		OrganizationID: uuid.MustParse(org),
		UserID:         uuid.MustParse(user),
		Roles:          []codersdk.SlimRole{},
	}
	for _, role := range roles {
		member.Roles = append(member.Roles, codersdk.SlimRole{Name: role})
	}
	writeJSON(w, http.StatusOK, member)
}

func (f *fakeOrganizationMembers) set(org, user uuid.UUID, roles ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roles[org.String()+"/members/"+user.String()] = roles
}

// expect checks every membership change sent so far, and the organizations
// that the user is a member of now.
func (f *fakeOrganizationMembers) expect(writes []string, memberOf ...uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.writes, writes) {
		return fmt.Errorf("expected the requests %q, got %q", writes, f.writes)
	}
	members := make([]string, 0, len(f.roles))
	for key := range f.roles {
		org, _, _ := strings.Cut(key, "/")
		members = append(members, org)
	}
	want := make([]string, 0, len(memberOf))
	for _, org := range memberOf {
		want = append(want, org.String())
	}
	slices.Sort(members)
	slices.Sort(want)
	if !slices.Equal(members, want) {
		return fmt.Errorf("expected the user to be a member of %v, got %v", want, members)
	}
	return nil
}

// TestAccOrganizationMemberResourceRequests checks which requests the resource
// sends. Terraform removes only a membership that it added or imported.
func TestAccOrganizationMemberResourceRequests(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	orgA, user := uuid.New(), uuid.New()
	const addr = "coderd_organization_member.test"
	cfg := func(f *fakeOrganizationMembers, org uuid.UUID, roles string) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = "fake"
}

resource "coderd_organization_member" "test" {
  organization_id = %q
  user_id         = %q
  %s
}
`, f.URL, org, user, roles)
	}
	check := func(f *fakeOrganizationMembers, writes []string, memberOf ...uuid.UUID) resource.TestCheckFunc {
		return func(*terraform.State) error { return f.expect(writes, memberOf...) }
	}
	test := func(t *testing.T, afterDestroy resource.TestCheckFunc, steps ...resource.TestStep) {
		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			CheckDestroy:             afterDestroy,
			Steps:                    steps,
		})
	}

	t.Run("ExistingMember", func(t *testing.T) {
		f := newFakeOrganizationMembers(t)
		f.set(orgA, user, "organization-auditor")
		test(t,
			// Terraform removes the roles that it managed, and keeps the member.
			check(f, []string{"PUT " + orgA.String() + " [organization-admin]", "PUT " + orgA.String() + " []"}, orgA),
			resource.TestStep{
				Config: cfg(f, orgA, `roles = ["organization-auditor"]`),
				Check:  check(f, nil, orgA),
			},
			resource.TestStep{
				Config: cfg(f, orgA, `roles = ["organization-admin"]`),
				Check:  check(f, []string{"PUT " + orgA.String() + " [organization-admin]"}, orgA),
			},
		)
	})

	t.Run("ExistingMemberUnmanagedRoles", func(t *testing.T) {
		f := newFakeOrganizationMembers(t)
		f.set(orgA, user, "organization-auditor")
		test(t,
			check(f, nil, orgA),
			resource.TestStep{
				Config: cfg(f, orgA, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("roles"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("organization-auditor"),
					})),
				},
			},
		)
	})

	t.Run("NewMember", func(t *testing.T) {
		f := newFakeOrganizationMembers(t)
		test(t,
			check(f, []string{"POST " + orgA.String(), "DELETE " + orgA.String()}),
			resource.TestStep{
				Config: cfg(f, orgA, ""),
				Check:  check(f, []string{"POST " + orgA.String()}, orgA),
			},
		)
	})

	t.Run("ImportedMember", func(t *testing.T) {
		f := newFakeOrganizationMembers(t)
		f.set(orgA, user, "organization-auditor")
		test(t,
			check(f, []string{"DELETE " + orgA.String()}),
			resource.TestStep{
				Config:             cfg(f, orgA, `roles = ["organization-auditor"]`),
				ResourceName:       addr,
				ImportState:        true,
				ImportStateId:      orgA.String() + "/" + user.String(),
				ImportStatePersist: true,
			},
			resource.TestStep{
				Config: cfg(f, orgA, `roles = ["organization-auditor"]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: check(f, nil, orgA),
			},
		)
	})

	t.Run("NewMemberLeftBeforeDestroy", func(t *testing.T) {
		f := newFakeOrganizationMembers(t)
		f.leavesBeforeWrite = true
		test(t,
			check(f, []string{"POST " + orgA.String(), "DELETE " + orgA.String()}),
			resource.TestStep{
				Config: cfg(f, orgA, ""),
				Check:  check(f, []string{"POST " + orgA.String()}, orgA),
			},
		)
	})

	t.Run("ExistingMemberLeftBeforeDestroy", func(t *testing.T) {
		f := newFakeOrganizationMembers(t)
		f.set(orgA, user, "organization-auditor")
		f.leavesBeforeWrite = true
		test(t,
			check(f, []string{"PUT " + orgA.String() + " []"}),
			resource.TestStep{
				Config: cfg(f, orgA, `roles = ["organization-auditor"]`),
				Check:  check(f, nil, orgA),
			},
		)
	})

	t.Run("RolesRejectedAfterAdd", func(t *testing.T) {
		f := newFakeOrganizationMembers(t)
		f.rejectRoles = true
		put := "PUT " + orgA.String() + " [organization-admin]"
		writes := []string{"POST " + orgA.String(), put, "DELETE " + orgA.String(), "POST " + orgA.String(), put}
		test(t,
			check(f, append(slices.Clone(writes), "DELETE "+orgA.String())),
			resource.TestStep{
				Config:      cfg(f, orgA, `roles = ["organization-admin"]`),
				ExpectError: regexp.MustCompile("roles rejected"),
			},
			resource.TestStep{
				// Terraform still knows that it added the member, so it starts again.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.rejectRoles = false
				},
				Config: cfg(f, orgA, `roles = ["organization-admin"]`),
				Check:  check(f, writes, orgA),
			},
		)
	})
}
