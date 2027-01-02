package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	identitycore "github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.SCIM = scimBinding{}

// scimBinding binds the SCIM contract to access/core/scim. Every method is a
// conversion and one call: the rules are the core's (owner decision 39).
type scimBinding struct {
	st   Store
	auth accessapi.Authenticator
	az   accessapi.Authorizer
	// identity is the one identity service of the SCIM operations, over st,
	// with the session-ending function SCIMOf was given.
	identity *identitycore.Service
}

func (b scimBinding) users() scim.Users {
	return scim.Users{Identity: b.identity, Store: b.identity.Store, Authority: b.authority()}
}

func (b scimBinding) groups() scim.Groups {
	return scim.Groups{Identity: b.identity, Store: b.identity.Store, Authority: b.authority()}
}

func (b scimBinding) authority() scim.Authority {
	return scim.Authority{Auth: b.auth, Authorizer: b.az}
}

func (b scimBinding) Authorize(ctx context.Context, want kernel.ScopeActions) error {
	return b.authority().Check(ctx, want) //nolint:wrapcheck // the core's errors are the contract's
}

func (scimBinding) ServiceProviderConfig() accessapi.SCIMServiceProviderConfig {
	c := scim.ServiceProviderConfig()
	out := accessapi.SCIMServiceProviderConfig{
		Patch: c.Patch, Bulk: c.Bulk, Filter: c.Filter, ChangePassword: c.ChangePassword, Sort: c.Sort, ETag: c.ETag,
		MaxResults: c.MaxResults, BulkMaxOperations: c.BulkMaxOperations, BulkMaxPayloadSize: c.BulkMaxPayloadSize,
	}
	for _, s := range c.Schemes {
		out.Schemes = append(out.Schemes, accessapi.SCIMAuthenticationScheme(s))
	}
	return out
}

func (scimBinding) ResourceTypes() []accessapi.SCIMResourceType {
	types := scim.ResourceTypes()
	out := make([]accessapi.SCIMResourceType, 0, len(types))
	for _, t := range types {
		out = append(out, accessapi.SCIMResourceType(t))
	}
	return out
}

func (scimBinding) Schemas() []accessapi.SCIMSchema {
	schemas := scim.Schemas()
	out := make([]accessapi.SCIMSchema, 0, len(schemas))
	for _, s := range schemas {
		out = append(out, scimSchema(s))
	}
	return out
}

func (scimBinding) Schema(id string) (accessapi.SCIMSchema, bool) {
	s, ok := scim.SchemaByID(id)
	return scimSchema(s), ok
}

func scimSchema(s scim.Schema) accessapi.SCIMSchema {
	return accessapi.SCIMSchema{ID: s.ID, Name: s.Name, Description: s.Description, Attributes: scimAttributes(s.Attributes)}
}

func scimAttributes(in []scim.Attribute) []accessapi.SCIMAttribute {
	out := make([]accessapi.SCIMAttribute, 0, len(in))
	for _, a := range in {
		out = append(out, accessapi.SCIMAttribute{
			Name: a.Name, Type: a.Type, Description: a.Description,
			MultiValued: a.MultiValued, Required: a.Required, CaseExact: a.CaseExact,
			Mutability: a.Mutability, Returned: a.Returned, Uniqueness: a.Uniqueness,
			Sub: scimAttributes(a.Sub),
		})
	}
	return out
}

// scimListRequest is the contract's list query as the core reads it.
func scimListRequest(q accessapi.SCIMListRequest) scim.ListRequest {
	return scim.ListRequest{Filter: q.Filter, StartIndex: q.StartIndex, Count: q.Count, Excluded: q.Excluded}
}

// scimOperations are the contract's PATCH operations as the core reads them.
func scimOperations(ops []accessapi.SCIMPatchOp) []scim.Operation {
	out := make([]scim.Operation, 0, len(ops))
	for _, op := range ops {
		out = append(out, scim.Operation(op))
	}
	return out
}

func (b scimBinding) CreateUser(ctx context.Context, u accessapi.SCIMUser) (accessapi.SCIMUser, error) {
	r, err := b.users().Create(ctx, scimUserResource(u))
	return scimUser(r), err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) User(ctx context.Context, name string, excluded []string) (accessapi.SCIMUser, error) {
	r, err := b.users().Get(ctx, name, excluded)
	return scimUser(r), err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) Users(ctx context.Context, q accessapi.SCIMListRequest) (accessapi.SCIMUserList, error) {
	res, err := b.users().List(ctx, scimListRequest(q))
	if err != nil {
		return accessapi.SCIMUserList{}, err //nolint:wrapcheck // the core's errors are the contract's
	}
	out := accessapi.SCIMUserList{
		Users:        make([]accessapi.SCIMUser, 0, len(res.Resources)),
		TotalResults: res.TotalResults, StartIndex: res.StartIndex, ItemsPerPage: res.ItemsPerPage,
	}
	for _, r := range res.Resources {
		out.Users = append(out.Users, scimUser(r))
	}
	return out, nil
}

func (b scimBinding) ReplaceUser(ctx context.Context, name string, u accessapi.SCIMUser) (accessapi.SCIMUser, error) {
	r, err := b.users().Replace(ctx, name, scimUserResource(u))
	return scimUser(r), err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) PatchUser(ctx context.Context, name string, ops []accessapi.SCIMPatchOp) (accessapi.SCIMUser, error) {
	r, err := b.users().Patch(ctx, name, scimOperations(ops))
	return scimUser(r), err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) DeleteUser(ctx context.Context, name string) error {
	return b.users().Delete(ctx, name) //nolint:wrapcheck // the core's errors are the contract's
}

// scimUserResource is a contract user as the resource the core reads: the
// members that were sent, under their SCIM names.
func scimUserResource(u accessapi.SCIMUser) scim.Resource {
	r := scim.Resource{}
	if u.ID != nil {
		r["id"] = *u.ID
	}
	if u.UserName != nil {
		r["userName"] = *u.UserName
	}
	if u.Active != nil {
		r["active"] = *u.Active
	}
	if u.ExternalID != nil {
		r["externalId"] = *u.ExternalID
	}
	if u.Emails != nil {
		emails := make([]any, 0, len(*u.Emails))
		for _, e := range *u.Emails {
			email := map[string]any{"value": e.Value, "primary": e.Primary}
			if e.Type != "" {
				email["type"] = e.Type
			}
			emails = append(emails, email)
		}
		r["emails"] = emails
	}
	return r
}

// scimUser is a resource the core returned as the contract's user. A member
// the resource lacks stays nil.
func scimUser(r scim.Resource) accessapi.SCIMUser {
	var u accessapi.SCIMUser
	if id, ok := r["id"].(string); ok {
		u.ID = &id
	}
	if name, ok := r["userName"].(string); ok {
		u.UserName = &name
	}
	if active, ok := r["active"].(bool); ok {
		u.Active = &active
	}
	if external, ok := r["externalId"].(string); ok {
		u.ExternalID = &external
	}
	if list, ok := r["emails"].([]any); ok {
		emails := make([]accessapi.SCIMEmail, 0, len(list))
		for _, e := range list {
			m, _ := e.(map[string]any)
			value, _ := m["value"].(string)
			primary, _ := m["primary"].(bool)
			emails = append(emails, accessapi.SCIMEmail{Value: value, Primary: primary})
		}
		u.Emails = &emails
	}
	if list, ok := r["groups"].([]any); ok {
		u.Groups = make([]string, 0, len(list))
		for _, g := range list {
			m, _ := g.(map[string]any)
			value, _ := m["value"].(string)
			u.Groups = append(u.Groups, value)
		}
	}
	return u
}

// newSCIMBinding builds the binding and the one identity service its user
// and group operations share.
func newSCIMBinding(st Store, auth accessapi.Authenticator, az accessapi.Authorizer, end func(user string)) scimBinding {
	return scimBinding{st: st, auth: auth, az: az, identity: &identitycore.Service{Store: st, EndSessions: end}}
}

func (b scimBinding) CreateGroup(ctx context.Context, g accessapi.SCIMGroup) (accessapi.SCIMGroup, error) {
	r, err := b.groups().Create(ctx, scimGroupResource(g))
	return scimGroup(r), err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) Group(ctx context.Context, name string, excluded []string) (accessapi.SCIMGroup, error) {
	r, err := b.groups().Get(ctx, name, excluded)
	return scimGroup(r), err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) Groups(ctx context.Context, q accessapi.SCIMListRequest) (accessapi.SCIMGroupList, error) {
	res, err := b.groups().List(ctx, scimListRequest(q))
	if err != nil {
		return accessapi.SCIMGroupList{}, err //nolint:wrapcheck // the core's errors are the contract's
	}
	out := accessapi.SCIMGroupList{
		Groups:       make([]accessapi.SCIMGroup, 0, len(res.Resources)),
		TotalResults: res.TotalResults, StartIndex: res.StartIndex, ItemsPerPage: res.ItemsPerPage,
	}
	for _, r := range res.Resources {
		out.Groups = append(out.Groups, scimGroup(r))
	}
	return out, nil
}

func (b scimBinding) ReplaceGroup(ctx context.Context, name string, g accessapi.SCIMGroup) (accessapi.SCIMGroup, error) {
	r, err := b.groups().Replace(ctx, name, scimGroupResource(g))
	return scimGroup(r), err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) PatchGroup(ctx context.Context, name string, ops []accessapi.SCIMPatchOp) error {
	_, _, err := b.groups().Patch(ctx, name, scimOperations(ops))
	return err //nolint:wrapcheck // the core's errors are the contract's
}

func (b scimBinding) DeleteGroup(ctx context.Context, name string) error {
	return b.groups().Delete(ctx, name) //nolint:wrapcheck // the core's errors are the contract's
}

// scimGroupResource is a contract group as the resource the core reads: the
// members that were sent, under their SCIM names.
func scimGroupResource(g accessapi.SCIMGroup) scim.Resource {
	r := scim.Resource{}
	for name, value := range map[string]*string{
		"id": g.ID, "displayName": g.DisplayName, "description": g.Description, "externalId": g.ExternalID,
	} {
		if value != nil {
			r[name] = *value
		}
	}
	if g.Members != nil {
		members := make([]any, 0, len(*g.Members))
		for _, m := range *g.Members {
			members = append(members, map[string]any{"value": m.Value})
		}
		r["members"] = members
	}
	return r
}

// scimGroup is a resource the core returned as the contract's group. A
// member the resource lacks stays nil.
func scimGroup(r scim.Resource) accessapi.SCIMGroup {
	var g accessapi.SCIMGroup
	for name, to := range map[string]**string{
		"id": &g.ID, "displayName": &g.DisplayName, "description": &g.Description, "externalId": &g.ExternalID,
	} {
		if value, ok := r[name].(string); ok {
			*to = &value
		}
	}
	if list, ok := r["members"].([]any); ok {
		members := make([]accessapi.SCIMMember, 0, len(list))
		for _, e := range list {
			m, _ := e.(map[string]any)
			value, _ := m["value"].(string)
			display, _ := m["display"].(string)
			members = append(members, accessapi.SCIMMember{Value: value, Display: display})
		}
		g.Members = &members
	}
	return g
}
