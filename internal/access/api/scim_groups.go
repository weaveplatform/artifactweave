package api

import "context"

// SCIMGroups is the group half of the SCIM contract (research 45 SR-12 to
// SR-15). The caller has passed SCIM.Authorize for the operation's action;
// each write admits the caller again inside its transaction. A refusal is an
// *apierror.Error with its status and scimType, and an unknown group is
// kernel.ErrNotFound. A group is named exactly; a member is a user name in
// any letter case.
type SCIMGroups interface {
	// CreateGroup stores a new group with g's members and returns it. A
	// name that exists is a 409 uniqueness.
	CreateGroup(ctx context.Context, g SCIMGroup) (SCIMGroup, error)
	// Group returns the group called name. excluded is the request's
	// excludedAttributes.
	Group(ctx context.Context, name string, excluded []string) (SCIMGroup, error)
	// Groups returns one window of the groups the request's filter matches
	// and the count of every match.
	Groups(ctx context.Context, q SCIMListRequest) (SCIMGroupList, error)
	// ReplaceGroup sets the members to exactly g's, and the description and
	// the externalId g carries. It never creates a group.
	ReplaceGroup(ctx context.Context, name string, g SCIMGroup) (SCIMGroup, error)
	// PatchGroup applies ops, all or none. It returns no group: a group
	// PATCH is answered without a body (research 45 SR-15).
	PatchGroup(ctx context.Context, name string, ops []SCIMPatchOp) error
	// DeleteGroup removes the group, its project memberships and its
	// grants in every permission.
	DeleteGroup(ctx context.Context, name string) error
}

// SCIMMember is one member of a group: a user name. Display equals Value in
// a response and is not read in a request.
type SCIMMember struct {
	Value, Display string
}

// SCIMGroup is a SCIM group resource. In a request a nil member was not
// sent; a response carries every member the group has.
type SCIMGroup struct {
	ID, DisplayName, Description, ExternalID *string
	// Members is nil when a request carried no members, and in a response
	// when the request excluded them or the group has none.
	Members *[]SCIMMember
}

// SCIMGroupList is one window of a group list.
type SCIMGroupList struct {
	Groups []SCIMGroup
	// TotalResults counts every match, StartIndex is the 1-based index of
	// the first group returned and ItemsPerPage the number returned.
	TotalResults, StartIndex, ItemsPerPage int
}
