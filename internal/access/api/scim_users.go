package api

import "context"

// SCIMUsers is the user half of the SCIM contract (research 45 SR-05 to
// SR-13). The caller has passed SCIM.Authorize for the operation's action;
// each write admits the caller again inside its transaction. A refusal is an
// *apierror.Error with its status and scimType, and an unknown user is
// kernel.ErrNotFound.
type SCIMUsers interface {
	// CreateUser stores a new user without a password and returns it. A user
	// without an address is stored without one. A
	// name that exists, in any letter case, is a 409 uniqueness.
	CreateUser(ctx context.Context, u SCIMUser) (SCIMUser, error)
	// User returns the user called name, in any letter case. excluded is
	// the request's excludedAttributes.
	User(ctx context.Context, name string, excluded []string) (SCIMUser, error)
	// Users returns one window of the users the request's filter matches
	// and the count of every match.
	Users(ctx context.Context, q SCIMListRequest) (SCIMUserList, error)
	// ReplaceUser changes the email, the status and the externalId u
	// carries, and nothing else. It never creates a user.
	ReplaceUser(ctx context.Context, name string, u SCIMUser) (SCIMUser, error)
	// PatchUser applies ops, all or none, and returns the user.
	PatchUser(ctx context.Context, name string, ops []SCIMPatchOp) (SCIMUser, error)
	// DeleteUser removes the user, its memberships and its tokens.
	DeleteUser(ctx context.Context, name string) error
}

// SCIMEmail is one element of a user's emails.
type SCIMEmail struct {
	Value string
	// Type is the kind of address a client names, such as work. It chooses
	// the stored address in a request and is not returned.
	Type    string
	Primary bool
}

// SCIMUser is a SCIM user resource. In a request a nil member was not sent,
// and Groups is not read; a response carries every member the user has. It
// has no password member: a password a client sends goes no further than the
// handler that decoded it.
type SCIMUser struct {
	ID, UserName *string
	Active       *bool
	Emails       *[]SCIMEmail
	// ExternalID is the provisioning client's own identifier of the user.
	ExternalID *string
	// Groups are the names of the user's groups, nil when the request
	// excluded them or the user has none.
	Groups []string
}

// SCIMUserList is one window of a user list.
type SCIMUserList struct {
	Users []SCIMUser
	// TotalResults counts every match, StartIndex is the 1-based index of
	// the first user returned and ItemsPerPage the number returned.
	TotalResults, StartIndex, ItemsPerPage int
}
