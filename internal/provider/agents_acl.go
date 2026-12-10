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

// Agents models and organization skills have access lists of the same shape:
// the users and groups that hold the one role Coder offers. This file owns the
// acl attribute of both. A resource supplies only its two API calls, as an
// agentsACL.
var agentsACLAttrTypes = map[string]attr.Type{
	"users":  types.SetType{ElemType: UUIDType},
	"groups": types.SetType{ElemType: UUIDType},
}

type agentsACLModel struct {
	Users  []UUID `tfsdk:"users"`
	Groups []UUID `tfsdk:"groups"`
}

// agentsACLAttribute returns the acl attribute of a resource. noun names what
// the list gives access to, such as "model".
func agentsACLAttribute(noun, description string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: description,
		Optional:            true,
		Computed:            true,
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

// agentsACL is the access list of one object, reached through the two API
// calls that its resource supplies. Role is the SDK's role type for that kind
// of object.
type agentsACL[Role ~string] struct {
	// noun names the object in errors, such as "Agents model".
	noun string
	// roleRead is the role of every entry. roleDeleted removes an entry.
	roleRead, roleDeleted Role

	get func(ctx context.Context) (users, groups []uuid.UUID, err error)
	// patch changes only the IDs in the two maps.
	patch func(ctx context.Context, userRoles, groupRoles map[string]Role) error
}

// read returns the list that Coder stores. If the request fails, read reports
// the error and returns null.
func (a agentsACL[Role]) read(ctx context.Context, diags *diag.Diagnostics) types.Object {
	users, groups, ok := a.members(ctx, diags)
	if !ok {
		return types.ObjectNull(agentsACLAttrTypes)
	}
	return agentsACLValue(users, groups)
}

// sync makes the list that Coder stores equal to planned and returns the
// value for state. An omitted acl plans as unknown: sync then changes nothing
// and returns the stored list. sync diffs against a fresh read, not state, so
// that it also removes entries that state does not know about. If a request
// fails, sync reports the error and returns null.
func (a agentsACL[Role]) sync(ctx context.Context, planned types.Object, diags *diag.Diagnostics) types.Object {
	users, groups, ok := a.members(ctx, diags)
	if !ok {
		return types.ObjectNull(agentsACLAttrTypes)
	}
	if planned.IsNull() || planned.IsUnknown() {
		return agentsACLValue(users, groups)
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

func (a agentsACL[Role]) members(ctx context.Context, diags *diag.Diagnostics) (users, groups []uuid.UUID, ok bool) {
	users, groups, err := a.get(ctx)
	if err == nil {
		return users, groups, true
	}
	detail := fmt.Sprintf("Unable to read %s access list, got error: %s", a.noun, err)
	if isHTTPNotFound(err) {
		detail += fmt.Sprintf("\n\nCoder returns 404 when the token cannot share the %s. Use a token for a user with the Owner or Organization Admin role.", a.noun)
	}
	diags.AddError("Client Error", detail)
	return nil, nil, false
}

// roles returns the sparse update that turns the current entries into the
// wanted ones, or nil if they already match.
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

// agentsACLIDs returns the ID of each entry of a list from the SDK.
func agentsACLIDs[Entry any](entries []Entry, id func(Entry) uuid.UUID) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, id(entry))
	}
	return ids
}
