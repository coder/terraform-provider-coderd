package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const organizationRoleResourceAddr = "coderd_organization_role.test"

func testOrganizationRoleConfig(url, token, organizationID, name, permissions, extra string) string {
	return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_organization_role" "test" {
  organization_id          = %q
  name                     = %q
  organization_permissions = %s
  %s
}
`, url, token, organizationID, name, permissions, extra)
}

func TestAccOrganizationRoleResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "organization_role_acc", integration.UseLicense)
	org := accDefaultOrganization(ctx, t, client)
	member, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           "member@coder.com",
		Username:        "member",
		Password:        "SomeSecurePassword!",
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{org.ID},
	})
	require.NoError(t, err, "create an organization member")

	const (
		readUpdate = `{ template = ["read", "update"], file = ["create"] }`
		reordered  = `{ file = ["create"], template = ["update", "read"] }`
		readOnly   = `{ template = ["read"] }`
		authorName = `display_name = "Template author"`
		editorName = `display_name = "Template editor"`
	)
	config := func(name, permissions, extra string) string {
		return testOrganizationRoleConfig(client.URL.String(), client.SessionToken(), org.ID.String(), name, permissions, extra)
	}
	// customRoles returns each custom role as "name|display name|permissions".
	customRoles := func() ([]string, error) {
		roles, err := client.ListOrganizationRoles(ctx, org.ID)
		var custom []string
		for _, role := range roles {
			if role.BuiltIn {
				continue
			}
			var permissions []string
			for _, p := range role.OrganizationPermissions {
				permissions = append(permissions, fmt.Sprintf("%s:%s", p.ResourceType, p.Action))
			}
			slices.Sort(permissions)
			custom = append(custom, strings.Join([]string{role.Name, role.DisplayName, strings.Join(permissions, " ")}, "|"))
		}
		slices.Sort(custom)
		return custom, err
	}
	checkRoles := func(want ...string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			got, err := customRoles()
			if err == nil && !slices.Equal(got, want) {
				err = fmt.Errorf("custom roles in Coder are %q, want %q", got, want)
			}
			return err
		}
	}
	assign := func(name string) {
		_, err := client.UpdateOrganizationMemberRoles(ctx, org.ID, member.ID.String(), codersdk.UpdateRoles{Roles: []string{name}})
		require.NoError(t, err, "give the member the role")
	}
	checkMember := func(want ...string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			members, err := client.OrganizationMembers(ctx, org.ID)
			if err != nil {
				return err
			}
			for _, m := range members {
				if m.UserID != member.ID {
					continue
				}
				var got []string
				for _, role := range m.Roles {
					got = append(got, role.Name)
				}
				if !slices.Equal(got, want) {
					return fmt.Errorf("the member has the roles %q, want %q", got, want)
				}
				return nil
			}
			return fmt.Errorf("user %s is not a member of the organization", member.ID)
		}
	}
	expect := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{
			PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(organizationRoleResourceAddr, action)},
		}
	}
	importFails := func(id, want string) resource.TestStep {
		return resource.TestStep{
			ResourceName:  organizationRoleResourceAddr,
			ImportState:   true,
			ImportStateId: id,
			ExpectError:   regexp.MustCompile(want),
		}
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkRoles("taken||"),
		Steps: []resource.TestStep{
			{
				Config: config("template-author", readUpdate, authorName),
				Check:  checkRoles("template-author|Template author|file:create template:read template:update"),
			},
			{
				Config:   config("template-author", reordered, authorName),
				PlanOnly: true,
			},
			{
				ResourceName:                         organizationRoleResourceAddr,
				ImportState:                          true,
				ImportStateId:                        org.Name + "/template-author",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "name",
			},
			importFails(org.Name+"/"+codersdk.RoleOrganizationAdmin, "Cannot import non-existent remote object"),
			importFails("template-author", "Invalid Import ID"),
			importFails(org.Name+"/template-author/", "Invalid Import ID"),
			importFails(org.Name+"/", "Invalid Import ID"),
			{
				PreConfig:        func() { assign("template-author") },
				Config:           config("template-author", readOnly, editorName),
				ConfigPlanChecks: expect(plancheck.ResourceActionUpdate),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkRoles("template-author|Template editor|template:read"),
					checkMember("template-author"),
				),
			},
			{
				Config:           config("template-author", readUpdate, ""),
				ConfigPlanChecks: expect(plancheck.ResourceActionUpdate),
				Check:            checkRoles("template-author||file:create template:read template:update"),
			},
			{
				PreConfig: func() {
					// Coder stores the duplicate too.
					read := codersdk.Permission{ResourceType: codersdk.ResourceTemplate, Action: codersdk.ActionRead}
					_, err := client.UpdateOrganizationRole(ctx, codersdk.Role{
						Name:                    "template-author",
						OrganizationID:          org.ID.String(),
						OrganizationPermissions: []codersdk.Permission{read, read},
					})
					require.NoError(t, err, "remove permissions outside Terraform")
				},
				Config:           config("template-author", readUpdate, ""),
				ConfigPlanChecks: expect(plancheck.ResourceActionUpdate),
				Check:            checkRoles("template-author||file:create template:read template:update"),
			},
			{
				PreConfig: func() {
					require.NoError(t, client.DeleteOrganizationRole(ctx, org.ID, "template-author"), "delete the role outside Terraform")
				},
				Config:           config("template-author", readUpdate, ""),
				ConfigPlanChecks: expect(plancheck.ResourceActionCreate),
				Check:            checkRoles("template-author||file:create template:read template:update"),
			},
			{
				PreConfig: func() {
					_, err := client.CreateOrganizationRole(ctx, codersdk.Role{Name: "taken", OrganizationID: org.ID.String()})
					require.NoError(t, err, "create a role outside Terraform")
				},
				Config:      config("taken", readUpdate, ""),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("Organization Role Already Exists"),
			},
			{
				Config:      config(codersdk.RoleOrganizationAdmin, readUpdate, ""),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("Built-in Role"),
			},
			{
				PreConfig:        func() { assign("template-author") },
				Config:           config("template-editor", `{}`, ""),
				ConfigPlanChecks: expect(plancheck.ResourceActionReplace),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkRoles("taken||", "template-editor||"),
					checkMember(),
				),
			},
		},
	})
}

// TestAccOrganizationRoleResourceRules checks that a plan fails exactly when
// Coder refuses the role, or stores it under another name.
func TestAccOrganizationRoleResourceRules(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "organization_role_rules_acc", integration.UseLicense)
	org := accDefaultOrganization(ctx, t, client)

	type permissions = map[codersdk.RBACResource][]codersdk.RBACAction
	valid := permissions{codersdk.ResourceTemplate: {codersdk.ActionRead}}
	for label, tc := range map[string]struct {
		name        string
		permissions permissions
		wantError   string
	}{
		"valid":            {name: "rules-1", permissions: valid},
		"no permissions":   {name: "rules", permissions: permissions{}},
		"32 characters":    {name: strings.Repeat("a", 32), permissions: valid},
		"33 characters":    {name: strings.Repeat("a", 33), permissions: valid, wantError: "must be <= 32 characters"},
		"space":            {name: "two words", permissions: valid, wantError: "must be alphanumeric with hyphens"},
		"underscore":       {name: "snake_case", permissions: valid, wantError: "must be alphanumeric with hyphens"},
		"new":              {name: "new", permissions: valid, wantError: `cannot use "new" as a name`},
		"deployment role":  {name: codersdk.RoleAuditor, permissions: valid, wantError: "must be none of"},
		"system role":      {name: codersdk.RoleOrganizationMember, permissions: valid, wantError: "must be none of"},
		"service accounts": {name: "organization-service-account", permissions: valid, wantError: "must be none of"},
		"uppercase letter": {name: "UpperCase", permissions: valid, wantError: "must be lowercase"}, // Coder accepts it, and stores "uppercase".

		"unknown resource type":  {name: "rules", permissions: permissions{"spaceship": {codersdk.ActionRead}}, wantError: "Unknown Resource Type"},
		"unknown action":         {name: "rules", permissions: permissions{codersdk.ResourceTemplate: {"launch"}}, wantError: "Unknown Action"},
		"action of another type": {name: "rules", permissions: permissions{codersdk.ResourceTemplate: {codersdk.ActionSSH}}, wantError: "Unknown Action"},
		"wildcard resource type": {name: "rules", permissions: permissions{codersdk.ResourceWildcard: {codersdk.ActionRead}}, wantError: "Unknown Resource Type"},
		"wildcard action":        {name: "rules", permissions: permissions{codersdk.ResourceTemplate: {"*"}}, wantError: "Unknown Action"},
	} {
		t.Run(label, func(t *testing.T) {
			role, err := client.CreateOrganizationRole(ctx, codersdk.Role{
				Name:                    tc.name,
				OrganizationID:          org.ID.String(),
				OrganizationPermissions: codersdk.CreatePermissions(tc.permissions),
			})
			if err == nil {
				require.NoError(t, client.DeleteOrganizationRole(ctx, org.ID, role.Name), "delete the role")
			} else {
				var apiErr *codersdk.Error
				require.ErrorAs(t, err, &apiErr)
				require.Equal(t, http.StatusBadRequest, apiErr.StatusCode(), "Coder must refuse the role, got: %s", err)
				t.Logf("Coder refuses this role: %s %s", apiErr.Message, apiErr.Detail)
			}
			require.Equal(t, tc.wantError == "", err == nil && role.Name == tc.name, "Coder must keep a valid role as it is, and no other")

			encoded, err := json.Marshal(tc.permissions)
			require.NoError(t, err)
			step := resource.TestStep{
				Config:             testOrganizationRoleConfig(client.URL.String(), client.SessionToken(), org.ID.String(), tc.name, string(encoded), ""),
				PlanOnly:           true,
				ExpectNonEmptyPlan: tc.wantError == "",
			}
			if tc.wantError != "" {
				step.ExpectError = regexp.MustCompile(tc.wantError)
			}
			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

// TestAccOrganizationRoleResourceFakeServer covers a Coder that does not know
// the resource type `workspace`, and a token that loses access.
func TestAccOrganizationRoleResourceFakeServer(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	var mu sync.Mutex
	var hidden bool
	var stored codersdk.Role
	setHidden := func(v bool) func() {
		return func() {
			mu.Lock()
			defer mu.Unlock()
			hidden = v
		}
	}
	mock := newMockServer(nil)
	defer mock.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/v2/entitlements":
			writeJSON(w, http.StatusOK, codersdk.Entitlements{
				Features: map[codersdk.FeatureName]codersdk.Feature{codersdk.FeatureCustomRoles: {Enabled: true}},
			})
		case !strings.Contains(r.URL.Path, "/members/roles"):
			mock.Config.Handler.ServeHTTP(w, r)
		case hidden:
			writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
		case r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, []codersdk.AssignableRoles{{Role: stored}})
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			var role codersdk.Role
			if err := json.NewDecoder(r.Body).Decode(&role); err != nil {
				t.Errorf("decode the role: %s", err)
			}
			role.OrganizationPermissions = slices.DeleteFunc(role.OrganizationPermissions, func(p codersdk.Permission) bool {
				return p.ResourceType == codersdk.ResourceWorkspace
			})
			stored = role
			writeJSON(w, http.StatusOK, stored)
		}
	}))
	defer srv.Close()

	config := func(permissions string) string {
		return testOrganizationRoleConfig(srv.URL, "test-token", fakeOtherOrgID.String(), "template-author", permissions, "")
	}
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config(`{ template = ["read"] }`),
			},
			{
				PreConfig:   setHidden(true),
				Config:      config(`{ template = ["read"] }`),
				ExpectError: regexp.MustCompile("Organization Not Found or Insufficient Permissions"),
			},
			{
				PreConfig: setHidden(false),
				Config:    config(`{ template = ["read"] }`),
				PlanOnly:  true,
			},
			{
				Config:      config(`{ template = ["read"], workspace = ["read"] }`),
				ExpectError: regexp.MustCompile("without these permissions:\\s+`workspace:\\s+read`"),
			},
		},
	})
}

func TestOrganizationRoleModifyPlan(t *testing.T) {
	t.Parallel()

	permissionsType := tftypes.Map{ElementType: tftypes.Set{ElementType: tftypes.String}}
	objType := tftypes.Object{
		AttributeTypes: map[string]tftypes.Type{
			"organization_id":          tftypes.String,
			"name":                     tftypes.String,
			"display_name":             tftypes.String,
			"organization_permissions": permissionsType,
		},
	}
	role := func(orgID, name any, resourceTypes ...string) tftypes.Value {
		permissions := map[string]tftypes.Value{}
		for _, resourceType := range resourceTypes {
			permissions[resourceType] = tftypes.NewValue(permissionsType.ElementType, []tftypes.Value{tftypes.NewValue(tftypes.String, "read")})
		}
		return tftypes.NewValue(objType, map[string]tftypes.Value{
			"organization_id":          tftypes.NewValue(tftypes.String, orgID),
			"name":                     tftypes.NewValue(tftypes.String, name),
			"display_name":             tftypes.NewValue(tftypes.String, nil),
			"organization_permissions": tftypes.NewValue(permissionsType, permissions),
		})
	}
	null := tftypes.NewValue(objType, nil)
	org, otherOrg := fakeOtherOrgID.String(), fakeDefaultOrgID.String()

	const (
		membersLoseRole = "Members lose the role"
		alreadyExists   = "Organization Role Already Exists"
	)
	for name, tc := range map[string]struct {
		lookupFails bool
		state       tftypes.Value
		plan        tftypes.Value
		wantWarning string
		wantError   string
	}{
		"create with a free name":           {state: null, plan: role(org, "free")},
		"create with a taken name":          {state: null, plan: role(org, "taken"), wantError: alreadyExists},
		"create with a built-in name":       {state: null, plan: role(org, "built-in"), wantError: "Built-in Role"},
		"create, but the lookup fails":      {lookupFails: true, state: null, plan: role(org, "taken")},
		"rename to a free name":             {state: role(org, "old"), plan: role(org, "free"), wantWarning: membersLoseRole},
		"rename to a taken name":            {state: role(org, "old"), plan: role(org, "taken"), wantWarning: membersLoseRole, wantError: alreadyExists},
		"move to another organization":      {state: role(otherOrg, "taken"), plan: role(org, "taken"), wantWarning: membersLoseRole, wantError: alreadyExists},
		"move to an unknown organization":   {state: role(org, "taken"), plan: role(tftypes.UnknownValue, "taken"), wantWarning: membersLoseRole},
		"change of the permissions":         {state: role(org, "taken"), plan: role(org, "taken", "template")},
		"destroy":                           {state: role(org, "taken"), plan: null},
		"create in an unknown organization": {state: null, plan: role(tftypes.UnknownValue, "taken")},
		"create with an unknown name":       {state: null, plan: role(org, tftypes.UnknownValue)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Coder resolves the nil UUID, which an unknown ID reads as, to
			// the default organization, so this answers for every ID. An
			// unknown name reads as "", so the list has that name too.
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.lookupFails {
					writeJSON(w, http.StatusNotFound, codersdk.Response{Message: "Not Found."})
					return
				}
				writeJSON(w, http.StatusOK, []codersdk.AssignableRoles{
					{Role: codersdk.Role{Name: ""}},
					{Role: codersdk.Role{Name: "old"}},
					{Role: codersdk.Role{Name: "taken"}},
					{Role: codersdk.Role{Name: "built-in"}, BuiltIn: true},
				})
			}))
			defer srv.Close()
			serverURL, err := url.Parse(srv.URL)
			require.NoError(t, err)

			ctx := t.Context()
			r := &OrganizationRoleResource{CoderdProviderData: &CoderdProviderData{Client: codersdk.New(serverURL)}}
			schemaResp := &fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)

			resp := &fwresource.ModifyPlanResponse{}
			r.ModifyPlan(ctx, fwresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: schemaResp.Schema, Raw: tc.plan},
				State: tfsdk.State{Schema: schemaResp.Schema, Raw: tc.state},
			}, resp)

			var warning, summary string
			for _, d := range resp.Diagnostics.Warnings() {
				warning += d.Summary()
			}
			for _, d := range resp.Diagnostics.Errors() {
				summary += d.Summary()
			}
			assert.Equal(t, tc.wantWarning, warning)
			assert.Equal(t, tc.wantError, summary)
		})
	}
}

func TestOrganizationRolePermissionsValidatorUnknown(t *testing.T) {
	t.Parallel()

	setType := types.SetType{ElemType: types.StringType}
	for name, tc := range map[string]struct {
		permissions types.Map
		want        []string
	}{
		"unknown map": {permissions: types.MapUnknown(setType)},
		"unknown sets": {
			permissions: types.MapValueMust(setType, map[string]attr.Value{
				"template":  types.SetUnknown(types.StringType),
				"spaceship": types.SetUnknown(types.StringType),
			}),
			want: []string{`"spaceship" is not a valid resource type`},
		},
		"unknown element": {
			permissions: types.MapValueMust(setType, map[string]attr.Value{
				"template": types.SetValueMust(types.StringType, []attr.Value{types.StringUnknown(), types.StringValue("launch")}),
			}),
			want: []string{`"launch" is not a valid action`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resp := &validator.MapResponse{}
			organizationPermissionsValidator{}.ValidateMap(t.Context(), validator.MapRequest{
				Path:        path.Root("organization_permissions"),
				ConfigValue: tc.permissions,
			}, resp)
			require.Len(t, resp.Diagnostics, len(tc.want))
			for i, want := range tc.want {
				assert.Contains(t, resp.Diagnostics[i].Detail(), want)
			}
		})
	}
}
