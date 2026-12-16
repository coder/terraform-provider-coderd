package provider

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var agentsACLAttrTypes = map[string]attr.Type{
	"users":  types.SetType{ElemType: UUIDType},
	"groups": types.SetType{ElemType: UUIDType},
}

type agentsACLModel struct {
	Users  []UUID `tfsdk:"users"`
	Groups []UUID `tfsdk:"groups"`
}

func agentsACLAttribute(noun, alwaysAllowed string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: fmt.Sprintf("Users and groups that can use this %[1]s. %[2]s can use every %[1]s. "+
			"Coder gives the organization's `Everyone` group access to new %[1]ss. "+
			"Terraform removes the users and groups that `acl` does not list. Omit `acl` to leave the access list as it is. "+
			"Reading and changing the list needs permission to share the %[1]s, which owners and organization admins have. "+
			"With a token that lacks it, Terraform keeps `acl` in state as it is and does not detect changes to the list.", noun, alwaysAllowed),
		Optional: true,
		Computed: true,
		PlanModifiers: []planmodifier.Object{
			objectplanmodifier.UseStateForUnknown(),
		},
		Attributes: map[string]schema.Attribute{
			// Computed with IsRequired, not Required: if a child is not
			// computed, Terraform core plans an omitted acl as null, so every
			// plan shows a change. No Default either: the framework applies
			// nested defaults when acl is omitted, which would clear the
			// list.
			"users": schema.SetAttribute{
				MarkdownDescription: fmt.Sprintf("IDs of users that can use the %[1]s. Required if `acl` is set. Each user must be a member of the %[1]s's organization.", noun),
				ElementType:         UUIDType,
				Optional:            true,
				Computed:            true,
				Validators:          []validator.Set{setvalidator.IsRequired()},
			},
			"groups": schema.SetAttribute{
				MarkdownDescription: fmt.Sprintf("IDs of groups that can use the %[1]s. Required if `acl` is set. Each group must belong to the %[1]s's organization. ", noun) +
					"To keep access for the `Everyone` group, include the organization ID.",
				ElementType: UUIDType,
				Optional:    true,
				Computed:    true,
				Validators:  []validator.Set{setvalidator.IsRequired()},
			},
		},
	}
}

func agentsACLValue(users, groups []uuid.UUID) types.Object {
	return types.ObjectValueMust(agentsACLAttrTypes, map[string]attr.Value{
		"users":  agentsACLIDSet(users),
		"groups": agentsACLIDSet(groups),
	})
}

func agentsACLIDSet(ids []uuid.UUID) types.Set {
	values := make([]attr.Value, 0, len(ids))
	for _, id := range ids {
		values = append(values, UUIDValue(id))
	}
	return types.SetValueMust(UUIDType, values)
}

type agentsACL[Role ~string] struct {
	noun                  string
	roleRead, roleDeleted Role

	get func(ctx context.Context) (users, groups []uuid.UUID, err error)
	// patch changes only the IDs in the two maps.
	patch func(ctx context.Context, userRoles, groupRoles map[string]Role) error
}

// read returns the list that Coder stores. Coder answers 404 for the list
// when the token can read the resource but cannot share it: read then
// returns prior, the list that state already holds.
func (a agentsACL[Role]) read(ctx context.Context, prior types.Object, diags *diag.Diagnostics) types.Object {
	users, groups, err := a.get(ctx)
	if isHTTPNotFound(err) {
		return prior
	}
	if err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to read %s access list, got error: %s", a.noun, err))
		return types.ObjectNull(agentsACLAttrTypes)
	}
	return agentsACLValue(users, groups)
}

// sync makes the list that Coder stores equal to planned and returns the
// value for state. On create, an omitted acl plans as unknown: sync then
// changes nothing and returns what read returns. sync diffs against a fresh
// read, not state, so that it also removes entries that state does not know
// about. If a request fails, sync reports the error and returns null.
func (a agentsACL[Role]) sync(ctx context.Context, planned types.Object, diags *diag.Diagnostics) types.Object {
	if planned.IsUnknown() {
		return a.read(ctx, types.ObjectNull(agentsACLAttrTypes), diags)
	}
	users, groups, err := a.get(ctx)
	if err != nil {
		detail := fmt.Sprintf("Unable to read %s access list, got error: %s", a.noun, err)
		if isHTTPNotFound(err) {
			detail += fmt.Sprintf("\n\nCoder returns 404 when the token cannot share the %s. Use a token for a user with the Owner or Organization Admin role.", a.noun)
		}
		diags.AddError("Client Error", detail)
		return types.ObjectNull(agentsACLAttrTypes)
	}
	var want agentsACLModel
	decodeDiags := planned.As(ctx, &want, basetypes.ObjectAsOptions{})
	diags.Append(decodeDiags...)
	if decodeDiags.HasError() {
		return types.ObjectNull(agentsACLAttrTypes)
	}
	userRoles, groupRoles := a.roles(users, want.Users), a.roles(groups, want.Groups)
	if userRoles == nil && groupRoles == nil {
		return planned
	}
	if err := a.patch(ctx, userRoles, groupRoles); err != nil {
		diags.AddError("Client Error", fmt.Sprintf("Unable to update %s access list, got error: %s", a.noun, err))
		return types.ObjectNull(agentsACLAttrTypes)
	}
	return planned
}

// update is sync for a resource that has state. An omitted acl plans as the
// prior value, which Terraform does not manage, so a plan equal to prior
// sends no request.
func (a agentsACL[Role]) update(ctx context.Context, planned, prior types.Object, diags *diag.Diagnostics) types.Object {
	if planned.Equal(prior) {
		return prior
	}
	return a.sync(ctx, planned, diags)
}

func (a agentsACL[Role]) roles(current []uuid.UUID, want []UUID) map[string]Role {
	add, remove := memberDiff(current, want)
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}
	roles := make(map[string]Role, len(add)+len(remove))
	for _, id := range add {
		roles[id] = a.roleRead
	}
	for _, id := range remove {
		roles[id] = a.roleDeleted
	}
	return roles
}

func agentsACLIDs[Entry any](entries []Entry, id func(Entry) uuid.UUID) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, id(entry))
	}
	return ids
}
