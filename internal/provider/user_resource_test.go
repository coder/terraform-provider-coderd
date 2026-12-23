package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"text/template"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

func TestAccUserResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "user_acc")
	emailUpdateUnsupported := func() (bool, error) {
		buildInfo, err := client.BuildInfo(ctx)
		return semver.Compare(buildInfo.CanonicalVersion(), "v"+userEmailUpdateMinVersion) < 0, err
	}

	cfg1 := testAccUserResourceConfig{
		URL:       client.URL.String(),
		Token:     client.SessionToken(),
		Username:  new("example"),
		Name:      new("Example User"),
		Email:     new("example@coder.com"),
		Roles:     new([]string{"owner", "auditor"}),
		LoginType: new("password"),
		Password:  new("SomeSecurePassword!"),
	}

	cfg2 := cfg1
	cfg2.Username = new("exampleNew")

	cfg3 := cfg2
	cfg3.Name = new("Example New")

	cfgEmailCaseDefault := cfg3
	cfgEmailCaseDefault.Email = new("Example@coder.com")

	cfgEmailChangedDefault := cfg3
	cfgEmailChangedDefault.Email = new("example-new@coder.com")

	cfgEmailChanged := cfgEmailChangedDefault
	cfgEmailChanged.UpdateEmailInPlace = true

	cfgEmailCase := cfgEmailChanged
	cfgEmailCase.Email = new("Example-New@coder.com")

	cfgStalePlan := cfgEmailCase
	cfgStalePlan.Name = new("Example Newer")

	cfg4 := cfgEmailChanged
	cfg4.LoginType = new("github")
	cfg4.Password = nil

	cfg5 := cfg4
	cfg5.Roles = nil

	cfg6 := cfg5
	cfg6.Name = new("Example Unmanaged")

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// Create and Read testing
			{
				Config: cfg1.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "username", "example"),
					resource.TestCheckResourceAttr("coderd_user.test", "name", "Example User"),
					resource.TestCheckResourceAttr("coderd_user.test", "email", "example@coder.com"),
					resource.TestCheckResourceAttr("coderd_user.test", "roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("coderd_user.test", "roles.*", "auditor"),
					resource.TestCheckTypeSetElemAttr("coderd_user.test", "roles.*", "owner"),
					resource.TestCheckResourceAttr("coderd_user.test", "login_type", "password"),
					resource.TestCheckResourceAttr("coderd_user.test", "password", "SomeSecurePassword!"),
					resource.TestCheckResourceAttr("coderd_user.test", "suspended", "false"),
				),
			},
			// Import by ID
			{
				ResourceName:      "coderd_user.test",
				ImportState:       true,
				ImportStateVerify: true,
				// We can't pull the password from the API.
				ImportStateVerifyIgnore: []string{"password"},
			},
			// ImportState by username
			{
				ResourceName:      "coderd_user.test",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateId:     "example",
				// We can't pull the password from the API.
				ImportStateVerifyIgnore: []string{"password"},
			},
			// Update and Read testing
			{
				Config: cfg2.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "username", "exampleNew"),
					resource.TestCheckResourceAttr("coderd_user.test", "name", "Example User"),
				),
			},
			{
				Config: cfg3.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "username", "exampleNew"),
					resource.TestCheckResourceAttr("coderd_user.test", "name", "Example New"),
				),
			},
			// Without the provider setting, a changed email replaces the user
			{
				Config:             cfgEmailChangedDefault.String(t),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_user.test", plancheck.ResourceActionReplace),
					},
				},
			},
			{
				Config:             cfgEmailCaseDefault.String(t),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_user.test", plancheck.ResourceActionUpdate),
					},
				},
			},
			// With it, a replacement would delete the account
			{
				SkipFunc: emailUpdateUnsupported,
				Config:   cfgEmailChanged.String(t),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_user.test", plancheck.ResourceActionUpdate),
					},
				},
				Check: func(*terraform.State) error {
					user, err := client.User(ctx, "exampleNew")
					if err != nil {
						return err
					}
					assert.Equal(t, "example-new@coder.com", user.Email)
					return nil
				},
			},
			// Coder refuses a change in letter case only, so it must not be sent
			{
				SkipFunc: emailUpdateUnsupported,
				Config:   cfgEmailCase.String(t),
				Check: func(*terraform.State) error {
					user, err := client.User(ctx, "exampleNew")
					if err != nil {
						return err
					}
					assert.Equal(t, "example-new@coder.com", user.Email)
					return nil
				},
			},
			// An apply must not revert an email that changed after the plan
			{
				SkipFunc: emailUpdateUnsupported,
				Config:   cfgStalePlan.String(t),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						planCheckFunc(func(ctx context.Context) error {
							return client.UpdateUserEmail(ctx, codersdk.UpdateUserEmailRequest{
								OldEmail: *cfgStalePlan.Email,
								NewEmail: "example-moved@coder.com",
							})
						}),
					},
				},
				Check: func(*terraform.State) error {
					user, err := client.User(ctx, "exampleNew")
					if err != nil {
						return err
					}
					assert.Equal(t, "Example Newer", user.Name)
					assert.Equal(t, "example-moved@coder.com", user.Email)
					return nil
				},
				ExpectNonEmptyPlan: true,
			},
			// Replace triggered
			{
				Config: cfg4.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "login_type", "github"),
				),
			},
			// Roles left out of the config stay as they are through an update
			{
				Config: cfg6.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "name", "Example Unmanaged"),
					resource.TestCheckResourceAttr("coderd_user.test", "roles.#", "2"),
				),
			},
			// Verify config drift via deletion is handled
			{
				Config: cfg4.String(t),
				Check: func(*terraform.State) error {
					user, err := client.User(ctx, "exampleNew")
					if err != nil {
						return err
					}
					return client.DeleteUser(ctx, user.ID)
				},
				// The Plan should be to create the entire resource
				ExpectNonEmptyPlan: true,
			},
			// Unmanaged roles
			{
				Config: cfg5.String(t),
			},
		},
	})

	t.Run("CreateUnmanagedRolesOk", func(t *testing.T) {
		cfg := testAccUserResourceConfig{
			URL:       client.URL.String(),
			Token:     client.SessionToken(),
			Username:  new("unmanaged"),
			Name:      new("Unmanaged User"),
			Email:     new("unmanaged@coder.com"),
			Roles:     nil, // Start with unmanaged roles
			LoginType: new("password"),
			Password:  new("SomeSecurePassword!"),
		}

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg.String(t),
					ConfigStateChecks: []statecheck.StateCheck{
						statecheck.ExpectKnownValue("coderd_user.test", tfjsonpath.New("roles"), knownvalue.SetSizeExact(0)),
					},
				},
			},
		})
	})

	t.Run("EmailChangeNeedsOwner", func(t *testing.T) {
		unsupported, err := emailUpdateUnsupported()
		require.NoError(t, err)
		if unsupported {
			t.Skip("Changing the email of a user requires Coder v" + userEmailUpdateMinVersion + " or later.")
		}
		const password = "SomeSecurePassword!"
		organizationIDs := []uuid.UUID{accDefaultOrganizationID(ctx, t, client)}
		admin, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
			Email:           "user-admin@coder.com",
			Username:        "user-admin",
			Password:        password,
			UserLoginType:   codersdk.LoginTypePassword,
			OrganizationIDs: organizationIDs,
		})
		require.NoError(t, err)
		_, err = client.UpdateUserRoles(ctx, admin.Username, codersdk.UpdateRoles{Roles: []string{"user-admin"}})
		require.NoError(t, err)
		login, err := codersdk.New(client.URL).LoginWithPassword(ctx, codersdk.LoginWithPasswordRequest{
			Email:    admin.Email,
			Password: password,
		})
		require.NoError(t, err)

		cfg := testAccUserResourceConfig{
			URL:       client.URL.String(),
			Token:     login.SessionToken,
			Username:  new("managed"),
			Name:      new("Managed User"),
			Email:     new("managed@coder.com"),
			LoginType: new("password"),
			Password:  new(password),
		}
		cfgEmailChanged := cfg
		cfgEmailChanged.Name = new("Renamed User")
		cfgEmailChanged.Email = new("managed-new@coder.com")
		cfgEmailChanged.Suspended = new(true)
		cfgEmailChanged.UpdateEmailInPlace = true
		cfgEmailRefused := cfgEmailChanged
		cfgEmailRefused.Email = cfg.Email

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: cfg.String(t),
				},
				{
					Config:      cfgEmailChanged.String(t),
					ExpectError: regexp.MustCompile(`Insufficient Permissions or Unsupported Coder Version`),
				},
				// A refused email must not keep the user from being suspended
				{
					PreConfig: func() {
						user, err := client.User(ctx, "managed")
						require.NoError(t, err)
						assert.Equal(t, codersdk.UserStatusSuspended, user.Status)
						assert.Equal(t, "managed@coder.com", user.Email)
					},
					Config: cfgEmailRefused.String(t),
				},
			},
		})
	})

	// Coder rejects every role write aimed at the account that sends it, even
	// one that changes nothing.
	t.Run("OwnAccountOk", func(t *testing.T) {
		const password = "SomeSecurePassword!"
		applier, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
			Email:           "applier@coder.com",
			Username:        "applier",
			Password:        password,
			UserLoginType:   codersdk.LoginTypePassword,
			OrganizationIDs: []uuid.UUID{accDefaultOrganizationID(ctx, t, client)},
		})
		require.NoError(t, err)
		_, err = client.UpdateUserRoles(ctx, applier.Username, codersdk.UpdateRoles{Roles: []string{"owner"}})
		require.NoError(t, err)
		login, err := codersdk.New(client.URL).LoginWithPassword(ctx, codersdk.LoginWithPasswordRequest{
			Email:    applier.Email,
			Password: password,
		})
		require.NoError(t, err)

		cfg := testAccUserResourceConfig{
			URL:       client.URL.String(),
			Token:     login.SessionToken,
			Username:  new(applier.Username),
			Email:     new(applier.Email),
			Roles:     new([]string{"owner"}),
			LoginType: new("password"),
		}
		cfgRenamed := cfg
		cfgRenamed.Name = new("Applier")
		cfgOwnEmail := cfgRenamed
		cfgOwnEmail.Email = new("applier-new@coder.com")
		cfgOwnEmail.UpdateEmailInPlace = true
		cfgFirstUser := cfgRenamed
		cfgFirstUser.Token = client.SessionToken()

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:             cfg.String(t),
					ResourceName:       "coderd_user.test",
					ImportState:        true,
					ImportStatePersist: true,
					ImportStateId:      applier.Username,
				},
				{
					Config: cfgRenamed.String(t),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("coderd_user.test", "name", "Applier"),
					),
				},
				{
					SkipFunc:    emailUpdateUnsupported,
					Config:      cfgOwnEmail.String(t),
					ExpectError: regexp.MustCompile(`You cannot update your own email address`),
				},
				// An account cannot delete itself, so the first user destroys it.
				{
					Config: cfgFirstUser.String(t),
				},
			},
		})
	})
}

// A replacement deletes the account first, so a user that cannot be created
// must fail the plan. Coder v2.36.0 changed existing users from login_type
// "none" to "password" and stopped creating new ones.
func TestAccUserResourceUncreatable(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}

	t.Run("NewUser", func(t *testing.T) {
		t.Parallel()
		for version, expectError := range map[string]*regexp.Regexp{
			"v2.35.4": nil,
			"v2.36.0": regexp.MustCompile(`Login Type Requires a Service Account`),
		} {
			t.Run(version, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/api/v2/buildinfo" {
						_ = json.NewEncoder(w).Encode(codersdk.BuildInfoResponse{Version: version})
						return
					}
					_ = json.NewEncoder(w).Encode(codersdk.User{OrganizationIDs: []uuid.UUID{uuid.New()}})
				}))
				defer srv.Close()

				resource.Test(t, resource.TestCase{
					IsUnitTest:               true,
					ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
					Steps: []resource.TestStep{{
						Config: testAccUserResourceConfig{
							URL:      srv.URL,
							Token:    "token",
							Username: new("example"),
							Email:    new("example@coder.com"),
						}.String(t),
						PlanOnly:           true,
						ExpectNonEmptyPlan: expectError == nil,
						ExpectError:        expectError,
					}},
				})
			})
		}
	})

	t.Run("ExistingUser", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		client := integration.StartCoder(ctx, t, "user_uncreatable_acc")
		user, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
			Email:           "example@coder.com",
			Username:        "example",
			Password:        "SomeSecurePassword!",
			UserLoginType:   codersdk.LoginTypePassword,
			OrganizationIDs: []uuid.UUID{accDefaultOrganizationID(ctx, t, client)},
		})
		require.NoError(t, err)

		omitted := testAccUserResourceConfig{
			URL:      client.URL.String(),
			Token:    client.SessionToken(),
			Username: new(user.Username),
			Email:    new(user.Email),
		}
		renamed := omitted
		renamed.Name = new("Example User")
		explicit := renamed
		explicit.LoginType = new("none")
		replaced := renamed
		replaced.LoginType = new("password")

		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:             omitted.String(t),
					ResourceName:       "coderd_user.test",
					ImportState:        true,
					ImportStatePersist: true,
					ImportStateId:      user.Username,
				},
				{
					Config:   omitted.String(t),
					PlanOnly: true,
				},
				{
					Config: renamed.String(t),
					ConfigStateChecks: []statecheck.StateCheck{
						statecheck.ExpectKnownValue("coderd_user.test", tfjsonpath.New("login_type"), knownvalue.StringExact("password")),
					},
				},
				{
					Config:      explicit.String(t),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(`Login Type Requires a Service Account`),
				},
				{
					Taint:       []string{"coderd_user.test"},
					Config:      replaced.String(t),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(`Password is required`),
				},
			},
		})
	})
}

func TestAccUserResourceServiceAccount(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	// Service accounts are a Premium feature, so a licensed deployment is required.
	client := integration.StartCoder(ctx, t, "user_service_account_acc", integration.UseLicense)

	cfg := testAccUserResourceConfig{
		URL:              client.URL.String(),
		Token:            client.SessionToken(),
		Username:         new("service-account"),
		Name:             new("Service Account"),
		Roles:            new([]string{"template-admin"}),
		IsServiceAccount: new(true),
	}

	// Changing an unrelated attribute (name) on a service account exercises the
	// UseStateForUnknown plan modifier on `email`: without it the planned value
	// for `email` would be "(known after apply)" on every update, producing
	// spurious plan churn for SAs (which have no email).
	cfgRenamed := cfg
	cfgRenamed.Name = new("Service Account v2")

	// Flipping `is_service_account` explicitly from true to false is the
	// supported way to "convert" an SA into a regular user; it is immutable
	// server-side, so the change triggers a replacement.
	cfgRegular := cfgRenamed
	cfgRegular.IsServiceAccount = new(false)
	cfgRegular.Email = new("service-account@coder.com")
	cfgRegular.LoginType = new("password")
	cfgRegular.Password = new("SomeSecurePassword!")

	cfgRemoved := cfgRenamed
	cfgRemoved.IsServiceAccount = nil
	cfgRemoved.Email = cfgRegular.Email

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// Create and Read testing
			{
				Config: cfg.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "username", "service-account"),
					resource.TestCheckResourceAttr("coderd_user.test", "name", "Service Account"),
					resource.TestCheckResourceAttr("coderd_user.test", "is_service_account", "true"),
					resource.TestCheckResourceAttr("coderd_user.test", "login_type", "none"),
					// Service accounts have no email.
					resource.TestCheckResourceAttr("coderd_user.test", "email", ""),
					resource.TestCheckResourceAttr("coderd_user.test", "roles.#", "1"),
					resource.TestCheckTypeSetElemAttr("coderd_user.test", "roles.*", "template-admin"),
				),
			},
			// Import by ID
			{
				ResourceName:      "coderd_user.test",
				ImportState:       true,
				ImportStateVerify: true,
			},
			// No-op after import: Coder returns an empty email for service accounts,
			// while config omits email. Optional+Computed plus UseStateForUnknown
			// must make that clean instead of producing a null-vs-empty-string diff.
			{
				Config: cfg.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "username", "service-account"),
					resource.TestCheckResourceAttr("coderd_user.test", "is_service_account", "true"),
					resource.TestCheckResourceAttr("coderd_user.test", "email", ""),
				),
			},
			// Update-only step: changing `name` must not mark `email` as
			// "(known after apply)" — the email attribute's UseStateForUnknown
			// modifier preserves the prior state value across unrelated updates.
			{
				Config: cfgRenamed.String(t),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_user.test", plancheck.ResourceActionUpdate),
						// Without UseStateForUnknown on `email`, this would be
						// unknown and ExpectKnownValue would fail.
						plancheck.ExpectKnownValue("coderd_user.test", tfjsonpath.New("email"), knownvalue.StringExact("")),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "name", "Service Account v2"),
					resource.TestCheckResourceAttr("coderd_user.test", "is_service_account", "true"),
					resource.TestCheckResourceAttr("coderd_user.test", "email", ""),
				),
			},
			// Removing is_service_account must plan a replacement too, which
			// fails here because a regular user cannot keep login_type "none".
			{
				Config:      cfgRemoved.String(t),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Login Type Requires a Service Account`),
			},
			// Explicitly flipping is_service_account from true to false is the
			// supported conversion path and must force replacement.
			{
				Config: cfgRegular.String(t),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_user.test", plancheck.ResourceActionReplace),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_user.test", "is_service_account", "false"),
					resource.TestCheckResourceAttr("coderd_user.test", "email", "service-account@coder.com"),
					resource.TestCheckResourceAttr("coderd_user.test", "login_type", "password"),
				),
			},
		},
	})
}

// TestAccUserResourceValidateConfig exercises the plan-time validation around
// the now-optional email and the service-account constraints. These are config
// errors caught before any API call, so an unlicensed deployment is sufficient.
func TestAccUserResourceValidateConfig(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "user_validate_acc")

	base := testAccUserResourceConfig{
		URL:   client.URL.String(),
		Token: client.SessionToken(),
	}

	// Regular user (not a service account) must still provide an email, even
	// though the attribute is now Optional in the schema.
	noEmail := base
	noEmail.Username = new("no-email")

	// Service accounts must not carry an email, password, or non-none login_type.
	saWithEmail := base
	saWithEmail.Username = new("sa-email")
	saWithEmail.IsServiceAccount = new(true)
	saWithEmail.Email = new("sa@coder.com")

	saWithPassword := base
	saWithPassword.Username = new("sa-password")
	saWithPassword.IsServiceAccount = new(true)
	saWithPassword.Password = new("SomeSecurePassword!")

	saWithEmptyPassword := base
	saWithEmptyPassword.Username = new("sa-empty-password")
	saWithEmptyPassword.IsServiceAccount = new(true)
	saWithEmptyPassword.Password = new("")

	saWithLoginType := base
	saWithLoginType.Username = new("sa-login")
	saWithLoginType.IsServiceAccount = new(true)
	saWithLoginType.LoginType = new("password")

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      noEmail.String(t),
				ExpectError: regexp.MustCompile(`email.+is required`),
			},
			{
				Config:      saWithEmail.String(t),
				ExpectError: regexp.MustCompile(`email.+must not be set`),
			},
			{
				Config:      saWithPassword.String(t),
				ExpectError: regexp.MustCompile(`password.+must not be set`),
			},
			{
				Config:      saWithEmptyPassword.String(t),
				ExpectError: regexp.MustCompile(`password.+must not be set`),
			},
			{
				Config:      saWithLoginType.String(t),
				ExpectError: regexp.MustCompile(`login_type.+must be`),
			},
		},
	})
}

func TestUserResourceEmailChangeWarning(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	schemaResp := &fwresource.SchemaResponse{}
	(&UserResource{}).Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
	s := schemaResp.Schema
	objType, ok := s.Type().TerraformType(ctx).(tftypes.Object)
	require.True(t, ok)
	userWithEmail := func(email any) tftypes.Value {
		values := map[string]tftypes.Value{}
		for name, attrType := range objType.AttributeTypes {
			values[name] = tftypes.NewValue(attrType, nil)
		}
		values["email"] = tftypes.NewValue(tftypes.String, email)
		return tftypes.NewValue(objType, values)
	}

	for _, tc := range []struct {
		name        string
		email       any
		inPlace     bool
		wantWarning bool
		wantReplace bool
	}{
		{name: "Changed", email: "new@coder.com", wantReplace: true},
		{name: "Unchanged", email: "old@coder.com"},
		{name: "LetterCase", email: "Old@coder.com"},
		{name: "Unknown", email: tftypes.UnknownValue, wantReplace: true},
		{name: "Omitted", email: nil},
		{name: "Changed", email: "new@coder.com", inPlace: true, wantWarning: true},
		{name: "Unchanged", email: "old@coder.com", inPlace: true},
		{name: "LetterCase", email: "Old@coder.com", inPlace: true},
		{name: "Unknown", email: tftypes.UnknownValue, inPlace: true},
	} {
		t.Run(fmt.Sprintf("%s/InPlace=%t", tc.name, tc.inPlace), func(t *testing.T) {
			t.Parallel()

			r := &UserResource{data: &CoderdProviderData{UpdateUserEmailInPlace: tc.inPlace}}
			plan := userWithEmail(tc.email)
			resp := &fwresource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: s, Raw: plan}}
			r.ModifyPlan(ctx, fwresource.ModifyPlanRequest{
				Config: tfsdk.Config{Schema: s, Raw: plan},
				Plan:   tfsdk.Plan{Schema: s, Raw: plan},
				State:  tfsdk.State{Schema: s, Raw: userWithEmail("old@coder.com")},
			}, resp)

			assert.Empty(t, resp.Diagnostics.Errors())
			assert.Equal(t, tc.wantWarning, resp.Diagnostics.WarningsCount() > 0)
			assert.Equal(t, tc.wantReplace, resp.RequiresReplace.Contains(path.Root("email")))
		})
	}
}

// planCheckFunc runs between the plan and the apply of a test step.
type planCheckFunc func(ctx context.Context) error

func (f planCheckFunc) CheckPlan(ctx context.Context, _ plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	resp.Error = f(ctx)
}

type testAccUserResourceConfig struct {
	URL   string
	Token string

	Username         *string
	Name             *string
	Email            *string
	Roles            *[]string
	LoginType        *string
	Password         *string
	Suspended        *bool
	IsServiceAccount *bool

	UpdateEmailInPlace bool
}

func (c testAccUserResourceConfig) String(t *testing.T) string {
	t.Helper()
	tpl := `
provider coderd {
	url = "{{.URL}}"
	token = "{{.Token}}"
{{- if .UpdateEmailInPlace}}
	features {
		user {
			update_email_in_place = true
		}
	}
{{- end}}
}

resource "coderd_user" "test" {
	username   = {{orNull .Username}}
	name       = {{orNull .Name}}
	email      = {{orNull .Email}}
	roles      = {{orNull .Roles}}
	login_type = {{orNull .LoginType}}
	password   = {{orNull .Password}}
	suspended  = {{orNull .Suspended}}
	is_service_account = {{orNull .IsServiceAccount}}
}
`
	// Define template functions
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
