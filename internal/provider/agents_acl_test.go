package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/require"
)

func TestAgentsACLUpdate(t *testing.T) {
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
		planned, prior   types.Object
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
			name:    "PlanEqualToStateSendsNothing",
			groups:  ids(everyone, group),
			planned: agentsACLValue(nil, ids(everyone)),
			prior:   agentsACLValue(nil, ids(everyone)),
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
			got := acl.update(t.Context(), tt.planned, tt.prior, &diags)

			require.True(t, tt.want.Equal(got), "update returned %s, want %s", got, tt.want)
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
		got, want := agentsACLValue(gotUsers, gotGroups), agentsACLValue(users, groups)
		if !got.Equal(want) {
			return fmt.Errorf("access list of %s on the server is %s, want %s", addr, got, want)
		}
		return nil
	})
	return resource.ComposeAggregateTestCheckFunc(checks...)
}
