package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/require"
)

func TestAgentsACLSync(t *testing.T) {
	t.Parallel()

	type role string
	type roles = map[string]role
	type patch struct{ users, groups roles }
	const read, deleted role = "read", "deleted"

	everyone, group, userA, userB := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ids := func(ids ...uuid.UUID) []uuid.UUID { return ids }

	tests := []struct {
		name             string
		users, groups    []uuid.UUID // The list that Coder stores.
		getErr, patchErr error
		planned          types.Object
		wantPatches      []patch
		want             types.Object
		wantError        string
	}{
		{
			name:    "OmittedKeepsStoredList",
			groups:  ids(everyone),
			planned: types.ObjectUnknown(agentsACLAttrTypes),
			want:    agentsACLValue(nil, ids(everyone)),
		},
		{
			name:        "ReplacesEveryoneWithGroup",
			groups:      ids(everyone),
			planned:     agentsACLValue(nil, ids(group)),
			wantPatches: []patch{{groups: roles{everyone.String(): deleted, group.String(): read}}},
			want:        agentsACLValue(nil, ids(group)),
		},
		{
			name:        "SwapsUsers",
			users:       ids(userA),
			planned:     agentsACLValue(ids(userB), nil),
			wantPatches: []patch{{users: roles{userA.String(): deleted, userB.String(): read}}},
			want:        agentsACLValue(ids(userB), nil),
		},
		{
			name:    "Unchanged",
			users:   ids(userA),
			groups:  ids(group),
			planned: agentsACLValue(ids(userA), ids(group)),
			want:    agentsACLValue(ids(userA), ids(group)),
		},
		{
			name:      "ReadNotFound",
			getErr:    codersdk.NewError(http.StatusNotFound, codersdk.Response{Message: "Resource not found."}),
			planned:   agentsACLValue(ids(userA), nil),
			want:      types.ObjectNull(agentsACLAttrTypes),
			wantError: "Organization Admin",
		},
		{
			name:      "OmittedAndReadFails",
			getErr:    codersdk.NewError(http.StatusInternalServerError, codersdk.Response{Message: "Internal error."}),
			planned:   types.ObjectUnknown(agentsACLAttrTypes),
			want:      types.ObjectNull(agentsACLAttrTypes),
			wantError: "Internal error.",
		},
		{
			name:        "UpdateFails",
			planned:     agentsACLValue(ids(userA), nil),
			patchErr:    errors.New("user is not a member"),
			wantPatches: []patch{{users: roles{userA.String(): read}}},
			want:        types.ObjectNull(agentsACLAttrTypes),
			wantError:   "user is not a member",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var patches []patch
			acl := agentsACL[role]{
				noun:        "widget",
				roleRead:    read,
				roleDeleted: deleted,
				get: func(context.Context) ([]uuid.UUID, []uuid.UUID, error) {
					return tt.users, tt.groups, tt.getErr
				},
				patch: func(_ context.Context, users, groups roles) error {
					patches = append(patches, patch{users, groups})
					return tt.patchErr
				},
			}
			var diags diag.Diagnostics
			got := acl.sync(t.Context(), tt.planned, &diags)

			require.True(t, tt.want.Equal(got), "sync returned %s, want %s", got, tt.want)
			require.Equal(t, tt.wantPatches, patches)
			if tt.wantError == "" {
				require.False(t, diags.HasError(), diags.Errors())
				return
			}
			require.Len(t, diags.Errors(), 1)
			require.Contains(t, diags.Errors()[0].Detail(), tt.wantError)
		})
	}
}

// An omitted acl plans as the value in state. When Coder's list has changed
// since the refresh, update must not write the value in state back.
func TestAgentsACLUpdateKeepsUnmanagedList(t *testing.T) {
	t.Parallel()

	everyone, group := uuid.New(), uuid.New()
	prior := agentsACLValue(nil, []uuid.UUID{everyone})
	acl := agentsACL[string]{
		roleRead:    "read",
		roleDeleted: "deleted",
		get: func(context.Context) ([]uuid.UUID, []uuid.UUID, error) {
			return nil, []uuid.UUID{everyone, group}, nil
		},
		patch: func(_ context.Context, users, groups map[string]string) error {
			t.Errorf("update changed users %v and groups %v", users, groups)
			return nil
		},
	}
	var diags diag.Diagnostics
	got := acl.update(t.Context(), prior, prior, &diags)

	require.True(t, prior.Equal(got), "update returned %s, want %s", got, prior)
	require.False(t, diags.HasError(), diags.Errors())
}

func checkAgentsACL(addr string, users, groups []uuid.UUID, stored func() (users, groups []uuid.UUID, err error)) resource.TestCheckFunc {
	checks := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr(addr, "acl.users.#", strconv.Itoa(len(users))),
		resource.TestCheckResourceAttr(addr, "acl.groups.#", strconv.Itoa(len(groups))),
	}
	for _, id := range users {
		checks = append(checks, resource.TestCheckTypeSetElemAttr(addr, "acl.users.*", id.String()))
	}
	for _, id := range groups {
		checks = append(checks, resource.TestCheckTypeSetElemAttr(addr, "acl.groups.*", id.String()))
	}
	checks = append(checks, func(*terraform.State) error {
		gotUsers, gotGroups, err := stored()
		if err != nil {
			return err
		}
		anyOrder := cmpopts.SortSlices(func(a, b uuid.UUID) bool { return a.String() < b.String() })
		if diff := cmp.Diff([][]uuid.UUID{users, groups}, [][]uuid.UUID{gotUsers, gotGroups}, anyOrder, cmpopts.EquateEmpty()); diff != "" {
			return fmt.Errorf("users and groups in the access list of %s on the server (-want +got):\n%s", addr, diff)
		}
		return nil
	})
	return resource.ComposeAggregateTestCheckFunc(checks...)
}

// accUserPassword is the password of the users that log in with accSessionToken.
const accUserPassword = "SomeSecurePassword!"

func accSessionToken(ctx context.Context, t *testing.T, client *codersdk.Client, email string) string {
	t.Helper()
	resp, err := codersdk.New(client.URL).LoginWithPassword(ctx, codersdk.LoginWithPasswordRequest{Email: email, Password: accUserPassword})
	require.NoError(t, err, "log in as %s", email)
	return resp.SessionToken
}
