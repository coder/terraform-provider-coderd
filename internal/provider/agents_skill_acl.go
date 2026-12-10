package provider

import (
	"context"
	"fmt"

	"github.com/coder/coder/v2/codersdk"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

func agentsSkillACLIDs(acl codersdk.OrganizationSkillACL) (users, groups []uuid.UUID) {
	users = make([]uuid.UUID, 0, len(acl.Users))
	for _, user := range acl.Users {
		users = append(users, user.ID)
	}
	groups = make([]uuid.UUID, 0, len(acl.Groups))
	for _, group := range acl.Groups {
		groups = append(groups, group.ID)
	}
	return users, groups
}

func (r *AgentsSkillResource) readACL(ctx context.Context, organizationID uuid.UUID, name string, diags *diag.Diagnostics) (users, groups []uuid.UUID, ok bool) {
	acl, err := r.experimentalClient().OrganizationSkillACL(ctx, organizationID, name)
	if err == nil {
		users, groups = agentsSkillACLIDs(acl)
		return users, groups, true
	}
	detail := fmt.Sprintf("Unable to read skill access list, got error: %s", err)
	if isHTTPNotFound(err) {
		detail += "\n\nCoder returns 404 when the token cannot share organization skills. Use a token for a user with the Owner or Organization Admin role."
	}
	diags.AddError("Client Error", detail)
	return nil, nil, false
}

// syncACL diffs against a fresh read, not state, so that it also removes
// entries that state does not know about.
func (r *AgentsSkillResource) syncACL(ctx context.Context, organizationID uuid.UUID, name string, planned types.Object, diags *diag.Diagnostics) types.Object {
	users, groups, ok := r.readACL(ctx, organizationID, name, diags)
	if !ok {
		return types.ObjectNull(agentsACLAttrTypes)
	}
	if planned.IsNull() || planned.IsUnknown() {
		return agentsACLValue(users, groups)
	}
	var want agentsACL
	diags.Append(planned.As(ctx, &want, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return types.ObjectNull(agentsACLAttrTypes)
	}
	req := codersdk.UpdateOrganizationSkillACLRequest{
		UserRoles:  agentsACLRoles(users, want.Users, codersdk.OrganizationSkillRoleRead, codersdk.OrganizationSkillRoleDeleted),
		GroupRoles: agentsACLRoles(groups, want.Groups, codersdk.OrganizationSkillRoleRead, codersdk.OrganizationSkillRoleDeleted),
	}
	if req.UserRoles == nil && req.GroupRoles == nil {
		return planned
	}
	if err := r.experimentalClient().UpdateOrganizationSkillACL(ctx, organizationID, name, req); err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to update skill access list, got error: %s", err))
		return types.ObjectNull(agentsACLAttrTypes)
	}
	return planned
}
