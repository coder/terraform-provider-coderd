package provider

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Agents models and organization skills have access lists of the same shape:
// the users and groups that hold the one role Coder offers.
var agentsACLAttrTypes = map[string]attr.Type{
	"users":  types.SetType{ElemType: UUIDType},
	"groups": types.SetType{ElemType: UUIDType},
}

type agentsACL struct {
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

// agentsACLRoles returns the sparse role update that turns the current members
// of an access list into the wanted ones, or nil if they already match.
func agentsACLRoles[R ~string](current []uuid.UUID, want []UUID, read, deleted R) map[string]R {
	add, remove := memberDiff(current, want)
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}
	roles := make(map[string]R, len(add)+len(remove))
	for _, id := range add {
		roles[id] = read
	}
	for _, id := range remove {
		roles[id] = deleted
	}
	return roles
}
