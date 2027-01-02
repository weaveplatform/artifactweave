package scim

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

const (
	schemaUser = "urn:ietf:params:scim:schemas:core:2.0:User"
	usersPath  = "/access/api/v1/scim/v2/Users"
	// startIndex is the position parameter of the SCIM lists.
	startIndex = "startIndex"
)

// KeepsSearchQuery reports whether r is a SCIM list, of users or of groups,
// whose raw query the router keeps (httpkit.RawSearchQuery) so the next
// link repeats every parameter the client sent, the filter among them.
func KeepsSearchQuery(r *http.Request) bool {
	return r.Method == http.MethodGet && (r.URL.Path == usersPath || r.URL.Path == groupsPath)
}

// admitted admits the caller for want and returns the contract. It comes
// before everything else in a handler, so a caller without the scope learns
// nothing, not even whether a user exists.
func (a *ProvisioningAPI) admitted(ctx context.Context, op string, want kernel.ScopeActions) (accessapi.SCIM, error) {
	s := a.deps.API.SCIM
	if s == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := s.Authorize(ctx, want); err != nil {
		return nil, a.fail(ctx, op, "", err)
	}
	return s, nil
}

// excluded splits the excludedAttributes parameter, a comma-separated list
// (RFC 7644 section 3.9).
func excluded(param *string) []string {
	if param == nil || *param == "" {
		return nil
	}
	return strings.Split(*param, ",")
}

func userNotFound(name string) string {
	// The name is the caller's own path segment; quoting it keeps a
	// control character out of the body.
	return "no user is named " + strconv.Quote(name)
}

// GetScimUsers lists users (GET /access/api/v1/scim/v2/Users).
func (a *ProvisioningAPI) GetScimUsers(
	ctx context.Context,
	req accessgen.GetScimUsersRequestObject,
) (accessgen.GetScimUsersResponseObject, error) {
	const op = "list SCIM users"
	s, err := a.admitted(ctx, op, kernel.ScopeRead)
	if err != nil {
		return nil, err
	}
	q := accessapi.SCIMListRequest{
		StartIndex: req.Params.StartIndex, Count: req.Params.Count, Excluded: excluded(req.Params.ExcludedAttributes),
	}
	if req.Params.Filter != nil {
		q.Filter = *req.Params.Filter
	}
	list, err := s.Users(ctx, q)
	if err != nil {
		return nil, a.fail(ctx, op, "", err)
	}
	var out accessgen.GetScimUsers200ApplicationScimPlusJSONResponse
	out.Body.Schemas = &[]string{schemaListResponse}
	out.Body.TotalResults, out.Body.StartIndex, out.Body.ItemsPerPage = &list.TotalResults, &list.StartIndex, &list.ItemsPerPage
	users := allocList(&out.Body.Resources, len(list.Users))
	for i := range list.Users {
		users[i] = userWire(list.Users[i])
	}
	out.Headers.Link = nextLink(ctx, usersPath, list.StartIndex, list.ItemsPerPage, list.TotalResults)
	return out, nil
}

// nextLink names the window after one of n resources from the 1-based
// start, keeping the query the client sent; nil when nothing follows it. A
// SCIM client pages by startIndex and totalResults; the header is what
// every offset list of this server sends as well (decision 0043).
func nextLink(ctx context.Context, path string, start, n, total int) *string {
	next := start + n
	if n == 0 || next > total {
		return nil
	}
	return ptr(httpkit.NextLink(path, httpkit.RawSearchQuery(ctx), startIndex, strconv.Itoa(next)))
}

// CreateScimUser creates a user (POST /access/api/v1/scim/v2/Users).
func (a *ProvisioningAPI) CreateScimUser(
	ctx context.Context,
	req accessgen.CreateScimUserRequestObject,
) (accessgen.CreateScimUserResponseObject, error) {
	const op = "create a SCIM user"
	s, err := a.admitted(ctx, op, kernel.ScopeWrite)
	if err != nil {
		return nil, err
	}
	u, err := s.CreateUser(ctx, userContract(req.Body))
	if err != nil {
		return nil, a.fail(ctx, op, "", err)
	}
	return accessgen.CreateScimUser201ApplicationScimPlusJSONResponse(userWire(u)), nil
}

// GetScimUserByUsername reads one user (GET
// /access/api/v1/scim/v2/Users/{username}).
func (a *ProvisioningAPI) GetScimUserByUsername(
	ctx context.Context,
	req accessgen.GetScimUserByUsernameRequestObject,
) (accessgen.GetScimUserByUsernameResponseObject, error) {
	const op = "read a SCIM user"
	s, err := a.admitted(ctx, op, kernel.ScopeRead)
	if err != nil {
		return nil, err
	}
	u, err := s.User(ctx, req.Username, excluded(req.Params.ExcludedAttributes))
	if err != nil {
		return nil, a.fail(ctx, op, userNotFound(req.Username), err)
	}
	return accessgen.GetScimUserByUsername200ApplicationScimPlusJSONResponse(userWire(u)), nil
}

// UpdateScimUser replaces a user (PUT
// /access/api/v1/scim/v2/Users/{username}).
func (a *ProvisioningAPI) UpdateScimUser(
	ctx context.Context,
	req accessgen.UpdateScimUserRequestObject,
) (accessgen.UpdateScimUserResponseObject, error) {
	const op = "replace a SCIM user"
	s, err := a.admitted(ctx, op, kernel.ScopeWrite)
	if err != nil {
		return nil, err
	}
	u, err := s.ReplaceUser(ctx, req.Username, userContract(req.Body))
	if err != nil {
		return nil, a.fail(ctx, op, userNotFound(req.Username), err)
	}
	return accessgen.UpdateScimUser200ApplicationScimPlusJSONResponse(userWire(u)), nil
}

// PatchScimUser patches a user (PATCH
// /access/api/v1/scim/v2/Users/{username}).
func (a *ProvisioningAPI) PatchScimUser(
	ctx context.Context,
	req accessgen.PatchScimUserRequestObject,
) (accessgen.PatchScimUserResponseObject, error) {
	const op = "patch a SCIM user"
	s, err := a.admitted(ctx, op, kernel.ScopeWrite)
	if err != nil {
		return nil, err
	}
	u, err := s.PatchUser(ctx, req.Username, patchOps(req.Body))
	if err != nil {
		return nil, a.fail(ctx, op, userNotFound(req.Username), err)
	}
	return accessgen.PatchScimUser200ApplicationScimPlusJSONResponse(userWire(u)), nil
}

// DeleteScimUser deletes a user (DELETE
// /access/api/v1/scim/v2/Users/{username}).
func (a *ProvisioningAPI) DeleteScimUser(
	ctx context.Context,
	req accessgen.DeleteScimUserRequestObject,
) (accessgen.DeleteScimUserResponseObject, error) {
	const op = "delete a SCIM user"
	s, err := a.admitted(ctx, op, kernel.ScopeDelete)
	if err != nil {
		return nil, err
	}
	if err := s.DeleteUser(ctx, req.Username); err != nil {
		return nil, a.fail(ctx, op, userNotFound(req.Username), err)
	}
	return accessgen.DeleteScimUser204Response{}, nil
}

// patchOps are a PATCH body's operations as the contract reads them. A
// missing op or path is the empty string, which the core refuses or reads
// as no path.
func patchOps(body *accessgen.ScimPatchRequest) []accessapi.SCIMPatchOp {
	if body == nil || body.Operations == nil {
		return nil
	}
	ops := make([]accessapi.SCIMPatchOp, 0, len(*body.Operations))
	for _, o := range *body.Operations {
		op := accessapi.SCIMPatchOp{Value: o.Value}
		if o.Op != nil {
			op.Op = *o.Op
		}
		if o.Path != nil {
			op.Path = *o.Path
		}
		ops = append(ops, op)
	}
	return ops
}

// userContract is a request body as the contract's user. Only the members
// SCIM stores are copied: the body's other properties, a password among
// them, stop here and reach no log and no error (owner decision 40).
func userContract(body *accessgen.ScimUser) accessapi.SCIMUser {
	if body == nil {
		return accessapi.SCIMUser{}
	}
	u := accessapi.SCIMUser{ID: body.Id, UserName: body.UserName, Active: body.Active, ExternalID: body.ExternalId}
	if body.Emails != nil {
		emails := make([]accessapi.SCIMEmail, 0, len(*body.Emails))
		for _, e := range *body.Emails {
			var email accessapi.SCIMEmail
			if e.Value != nil {
				email.Value = *e.Value
			}
			if e.Type != nil {
				email.Type = *e.Type
			}
			email.Primary = e.Primary != nil && *e.Primary
			emails = append(emails, email)
		}
		u.Emails = &emails
	}
	return u
}

// userWire is a user as the response carries it.
func userWire(u accessapi.SCIMUser) accessgen.ScimUser {
	out := accessgen.ScimUser{
		Schemas: &[]string{schemaUser}, Id: u.ID, UserName: u.UserName, Active: u.Active, ExternalId: u.ExternalID,
	}
	alloc(&out.Meta).ResourceType = ptr("User")
	if u.Emails != nil {
		emails := allocList(&out.Emails, len(*u.Emails))
		for i, e := range *u.Emails {
			emails[i].Value, emails[i].Primary = ptr(e.Value), ptr(e.Primary)
		}
	}
	if u.Groups != nil {
		groups := allocList(&out.Groups, len(u.Groups))
		for i, g := range u.Groups {
			groups[i].Value = ptr(g)
		}
	}
	return out
}
