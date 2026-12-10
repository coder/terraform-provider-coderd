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

func agentsModelACLIDs(acl codersdk.ChatModelACL) (users, groups []uuid.UUID) {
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

func agentsModelACLValue(acl codersdk.ChatModelACL) types.Object {
	return agentsACLValue(agentsModelACLIDs(acl))
}

func agentsModelACLUpdate(current codersdk.ChatModelACL, want agentsACL) codersdk.UpdateChatModelACLRequest {
	users, groups := agentsModelACLIDs(current)
	return codersdk.UpdateChatModelACLRequest{
		UserRoles:  agentsACLRoles(users, want.Users, codersdk.ChatRoleRead, codersdk.ChatRoleDeleted),
		GroupRoles: agentsACLRoles(groups, want.Groups, codersdk.ChatRoleRead, codersdk.ChatRoleDeleted),
	}
}

func (r *AgentsModelResource) readACL(ctx context.Context, organizationID, modelID uuid.UUID, diags *diag.Diagnostics) (codersdk.ChatModelACL, bool) {
	acl, err := r.data.Client.ChatModelACL(ctx, organizationID, modelID)
	if err == nil {
		return acl, true
	}
	detail := fmt.Sprintf("Unable to read Agents model access list, got error: %s", err)
	if isHTTPNotFound(err) {
		detail += "\n\nCoder returns 404 when the token cannot share chat models. Use a token for a user with the Owner or Organization Admin role."
	}
	diags.AddError("Client Error", detail)
	return codersdk.ChatModelACL{}, false
}

// syncACL diffs against a fresh read, not state, so that it also removes
// entries that state does not know about.
func (r *AgentsModelResource) syncACL(ctx context.Context, organizationID, modelID uuid.UUID, planned types.Object, diags *diag.Diagnostics) types.Object {
	current, ok := r.readACL(ctx, organizationID, modelID, diags)
	if !ok {
		return types.ObjectNull(agentsACLAttrTypes)
	}
	if planned.IsNull() || planned.IsUnknown() {
		return agentsModelACLValue(current)
	}
	var want agentsACL
	diags.Append(planned.As(ctx, &want, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return types.ObjectNull(agentsACLAttrTypes)
	}
	req := agentsModelACLUpdate(current, want)
	if req.UserRoles == nil && req.GroupRoles == nil {
		return planned
	}
	if err := r.data.Client.UpdateChatModelACL(ctx, organizationID, modelID, req); err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to update Agents model access list, got error: %s", err))
		return types.ObjectNull(agentsACLAttrTypes)
	}
	return planned
}
