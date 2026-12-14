package provider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
)

// testAccProtoV6ProviderFactories are used to instantiate a provider during
// acceptance testing. The factory function will be invoked for every Terraform
// CLI command executed to create a provider server to which the CLI can
// reattach.
var testAccProtoV6ProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"coderd": providerserver.NewProtocol6WithError(New("test")()),
}

func testAccPreCheck(t *testing.T) {
	t.Helper()
	// You can add code here to run prior to any test case execution, for example assertions
	// about the appropriate environment variables being set are common to see in a pre-check
	// function.
}

func TestProviderDefaultOrganization(t *testing.T) {
	t.Parallel()

	const (
		orgA       = "00000000-0000-0000-0000-00000000000a"
		orgB       = "00000000-0000-0000-0000-00000000000b"
		defaultOrg = "00000000-0000-0000-0000-00000000000d"
	)
	for name, tc := range map[string]struct {
		// userOrgs are the organizations of the token's user, in the order
		// that Coder returns them.
		userOrgs       []string
		canReadDefault bool
		want           string
		wantError      string
	}{
		"only organization": {
			userOrgs:       []string{orgA},
			canReadDefault: true,
			want:           orgA,
		},
		"several organizations": {
			userOrgs:       []string{orgA, defaultOrg},
			canReadDefault: true,
			want:           defaultOrg,
		},
		"no organization": {
			userOrgs:       []string{},
			canReadDefault: true,
			want:           defaultOrg,
		},
		"several organizations, cannot read the default organization": {
			userOrgs:  []string{orgA, orgB},
			wantError: "set `default_organization_id`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body := map[string]any{}
				switch r.URL.Path {
				case "/api/v2/users/me":
					body["organization_ids"] = tc.userOrgs
				case "/api/v2/organizations/default":
					if !tc.canReadDefault {
						w.WriteHeader(http.StatusNotFound)
						break
					}
					body["id"] = defaultOrg
				}
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer srv.Close()

			resp := configureProvider(t, tftypes.NewValue(newTestConfigType(), map[string]tftypes.Value{
				"url":                     tftypes.NewValue(tftypes.String, srv.URL),
				"token":                   tftypes.NewValue(tftypes.String, "test-token"),
				"default_organization_id": tftypes.NewValue(tftypes.String, nil),
				"headers":                 tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil),
			}))
			if tc.wantError != "" {
				require.Len(t, resp.Diagnostics.Errors(), 1)
				require.Contains(t, resp.Diagnostics.Errors()[0].Detail(), tc.wantError)
				return
			}
			require.Empty(t, resp.Diagnostics)
			data, ok := resp.ResourceData.(*CoderdProviderData)
			require.True(t, ok)
			require.Equal(t, tc.want, data.DefaultOrganizationID.String())
		})
	}
}
