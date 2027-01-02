package scim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	resourceTypeUser = "User"
	// enterpriseUser is the extension schema Microsoft Entra ID sends with
	// every user (research 45 SR-23).
	enterpriseUser = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	// emailTypeWork is the type of the address both verified providers
	// write (research 45 SR-06).
	emailTypeWork = "work"
)

// userIgnored are the names a client may send for a user that are accepted
// and never stored (research 45 SR-06): the password, which is dropped
// before anything is stored or logged (owner decision 40), the RFC 7643
// section 4.1 attributes the model does not hold, the enterprise extension,
// and the common attributes meta and schemas.
var userIgnored = []string{
	"password", "name", "displayName", "nickName", "profileUrl", "title", "userType",
	"preferredLanguage", "locale", "timezone", "phoneNumbers", "ims", "photos", "addresses", "entitlements",
	"roles", "x509Certificates", "meta", "schemas", enterpriseUser,
}

// userDefinitions are the User attributes the engine reads, built once. The
// schema document lists what is stored; id is a common attribute it does not
// list (RFC 7643 section 3.1), but clients filter on it and send it back, so
// it is defined here: a string compared like the user name it equals.
var userDefinitions = sync.OnceValue(func() Definitions {
	schema, _ := SchemaByID(SchemaUser)
	defs := DefinitionsOf(schema, userIgnored)
	defs.Attributes = append(defs.Attributes, Definition{Name: attrID, Type: KindString})
	return defs
})

// The attribute names the user and group rules read.
const (
	attrID       = "id"
	attrSchemas  = "schemas"
	attrMeta     = "meta"
	attrUserName = "userName"
	attrActive   = "active"
	attrEmails   = "emails"
	attrGroups   = "groups"
	subValue     = "value"
	subPrimary   = "primary"
	subType      = "type"
)

// Users holds the rules of the six SCIM user operations (research 45 SR-05
// to SR-13). The caller has admitted the request with Authority.Check; each
// write admits it again inside its transaction.
//
// The seams the lifecycle tickets build on, which this file keeps to:
//
//   - Create holds the only call of the identity service's ProvisionUser in
//     this package, and Replace and Patch never create or put a user, so
//     the sign-in marker (model.User.SignInPending, SR-31) is set in one
//     place and no update clears it.
//   - A status changes only through Identity.SetUserActive, any other field
//     through Identity.PatchUser, and a user goes only through
//     Identity.DeleteUser. Nothing here writes the user store's update,
//     delete or create itself, so LIFE-02 sees every deactivation and
//     deletion inside the identity service and LIFE-03a at the user store.
//     Nothing here stages an event.
//   - Every write opens one transaction and takes the administration guard
//     before its first read; the identity service's calls join it. A PATCH
//     is applied to the resource in memory and stored once.
type Users struct {
	Identity  *identity.Service
	Store     identity.Store
	Authority Authority
}

// write runs fn in one transaction, after the administration guard and a
// second admission of the caller, so a token revoked since the handler
// admitted it writes nothing, and whatever fn reads cannot change under it.
func write(
	ctx context.Context, store identity.Store, authority Authority, want kernel.ScopeActions,
	fn func(ctx context.Context) error,
) error {
	//nolint:wrapcheck // fn's refusals are the answer; a store error is wrapped where it is made
	return store.Tx(ctx, func(ctx context.Context) error {
		if err := store.Projects().Guard(ctx); err != nil {
			return fmt.Errorf("scim: guard current identity authority: %w", err)
		}
		if err := authority.Recheck(ctx, want); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// userInput is what a request says of a user, after the ignored and the
// unknown attributes are dropped. A nil member was not sent.
type userInput struct {
	id, userName *string
	active       *bool
	// email is the address SR-06 chooses from emails: nil without the
	// attribute or with an empty list, "" when the chosen element has no
	// address.
	email *string
	// noEmail is an emails attribute with an empty list: no address on a
	// create, and a refused clearing on an update of a user who has one.
	noEmail bool
	// externalID is the provisioning client's own key for the user. Only a
	// list filter finds a user by it.
	externalID *string
}

// readUser reads the attributes a POST or PUT body, or a patched resource,
// carries. Every other attribute is ignored (research 45 SR-06): the body of
// a create holds a password and a dozen attributes the model has no place
// for, and none of them is looked at.
func readUser(r Resource) (userInput, error) {
	var in userInput
	var err error
	if in.id, err = text(r, attrID); err != nil {
		return in, err
	}
	if in.userName, err = text(r, attrUserName); err != nil {
		return in, err
	}
	if in.externalID, err = text(r, attrExternalID); err != nil {
		return in, err
	}
	if _, v, ok := field(r, attrActive); ok {
		b, isBool := v.(bool)
		if !isBool {
			return in, wrongType(attrActive)
		}
		in.active = &b
	}
	if _, v, ok := field(r, attrEmails); ok {
		email, err := chosenEmail(v)
		if err != nil {
			return in, err
		}
		in.email, in.noEmail = email, email == nil
	}
	return in, nil
}

func wrongType(attr string) error {
	return Refuse(http.StatusBadRequest, TypeInvalidValue, "the value of "+attr+" has the wrong type")
}

// text reads a string attribute; nil when r does not carry it. A NUL is
// refused here: PostgreSQL stores none in a text column, so it would fail the
// write as a server error there and be stored on SQLite.
func text(r Resource, attr string) (*string, error) {
	_, v, ok := field(r, attr)
	if !ok {
		return nil, nil //nolint:nilnil // absent is not an error
	}
	s, isText := v.(string)
	if !isText {
		return nil, wrongType(attr)
	}
	if strings.ContainsRune(s, 0) {
		return nil, Refuse(http.StatusBadRequest, TypeInvalidValue, "the value of "+attr+" holds a NUL character")
	}
	return &s, nil
}

// chosenEmail picks the one address that is stored: the element whose type
// is work, else the one marked primary, else the first (research 45 SR-06).
// Both verified providers write the work address, and Entra patches
// emails[type eq "work"].value. It returns nil for an empty list and "" for a
// chosen element without a value or with a blank one: the first names no
// address, the second is an address that is not valid.
func chosenEmail(v any) (*string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, wrongType(attrEmails)
	}
	if len(list) == 0 {
		return nil, nil //nolint:nilnil // no address is not an error
	}
	var work, primary, first map[string]any
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, wrongType(attrEmails)
		}
		if first == nil {
			first = m
		}
		if _, kind, _ := field(m, subType); work == nil && sameFold(kind, emailTypeWork) {
			work = m
		}
		if _, flag, _ := field(m, subPrimary); primary == nil && flag == true {
			primary = m
		}
	}
	chosen := first
	switch {
	case work != nil:
		chosen = work
	case primary != nil:
		chosen = primary
	}
	_, value, _ := field(chosen, subValue)
	if value == nil {
		return new(string), nil
	}
	address, ok := value.(string)
	if !ok {
		return nil, wrongType(attrEmails)
	}
	address = strings.TrimSpace(address)
	return &address, nil
}

func sameFold(v any, want string) bool {
	s, ok := v.(string)
	return ok && strings.EqualFold(s, want)
}

// errEmail answers an emails element without an address, on a create and on
// an update, and an update that would clear a stored address (research 45
// SR-06). A create that names no address at all is accepted.
func errEmail() error {
	return Refuse(http.StatusBadRequest, TypeInvalidValue, "emails must hold one address with a value")
}

// errProtected answers every write to a protected user. It carries no
// scimType and does not say which rule refused (research 45 SR-12).
func errProtected() error {
	return Refuse(http.StatusForbidden, "", "this user cannot be changed through SCIM")
}

// refusal maps the identity service's refusals to SCIM's. Anything else is
// the caller's to log and answer as a server error.
func refusal(err error, what string) error {
	switch {
	case errors.Is(err, identity.ErrExists):
		return Refuse(http.StatusConflict, TypeUniqueness, what+" already exists")
	case errors.Is(err, identity.ErrProtected):
		return errProtected()
	case errors.Is(err, identity.ErrInvalid):
		// The service words its refusal with the value it refused; the
		// detail here does not repeat it.
		return Refuse(http.StatusBadRequest, TypeInvalidValue, what+" is not valid")
	}
	return err
}

// protected refuses a write to a user SCIM never changes (owner decision 41,
// research 45 SR-12): a built-in user, an administrator, and an effective
// administrator through a group with administrator privileges. It runs
// inside the write's transaction, after the guard, so a user promoted since
// the request was admitted is still refused.
func (s Users) protected(ctx context.Context, u model.User) error {
	if accessapi.BuiltinUser(u.Name) || u.Admin {
		return errProtected()
	}
	groups := make([]model.Group, 0, len(u.Groups))
	for _, name := range u.Groups {
		g, err := s.Store.Groups().Get(ctx, name)
		if errors.Is(err, kernel.ErrNotFound) {
			// A membership of a group that is gone grants nothing, as in
			// the Access user view.
			continue
		}
		if err != nil {
			return fmt.Errorf("scim: group of the user: %w", err)
		}
		groups = append(groups, g)
	}
	if model.EffectiveAdmin(u, groups) {
		return errProtected()
	}
	return nil
}

// Create stores a new user (research 45 SR-08): in the internal realm, with
// no password and the internal password disabled (owner decision 40), not
// an administrator, and in the auto-join groups only. A body that names no
// address stores a user without one (SR-06). A body's password,
// groups and every other attribute SR-06 does not store are never read.
func (s Users) Create(ctx context.Context, r Resource) (Resource, error) {
	in, err := readUser(r)
	if err != nil {
		return nil, err
	}
	if in.userName == nil || *in.userName == "" {
		return nil, Refuse(http.StatusBadRequest, TypeInvalidValue, "userName is required")
	}
	var email string
	if in.email != nil {
		if email = *in.email; email == "" {
			return nil, errEmail()
		}
	}
	var out Resource
	err = write(ctx, s.Store, s.Authority, kernel.ScopeWrite, func(ctx context.Context) error {
		// The user as SCIM creates it, built here and nowhere else. It has
		// never proven who it is, so it is stored pending: until its first
		// sign-in only the provider scim.sign_in_provider names may link it
		// (P22 owner decision 47, SR-31). Without the mark any enabled
		// provider that asserts the name would take the account.
		u := model.User{Name: *in.userName, Email: email, SignInPending: true}
		if in.externalID != nil {
			u.ExternalID = *in.externalID
		}
		if err := s.Identity.ProvisionUser(ctx, u); err != nil {
			return refusal(err, "a user named "+echo(*in.userName))
		}
		// Enabled is what a create stores; only active false writes again.
		if in.active != nil && !*in.active {
			if _, err := s.Identity.SetUserActive(ctx, u.Name, false); err != nil {
				return refusal(err, "the user")
			}
		}
		stored, err := s.Identity.User(ctx, u.Name)
		if err != nil {
			return fmt.Errorf("scim: read the created user: %w", err)
		}
		out = toResource(stored, nil)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Get returns one user, in any realm and with any role: SCIM reads every
// user, the ones it does not write included (research 45 SR-12).
func (s Users) Get(ctx context.Context, name string, excluded []string) (Resource, error) {
	u, err := s.Identity.User(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // ErrNotFound is the handler's 404
	}
	return toResource(u, excluded), nil
}

// List returns the window of q over the users its filter matches, in name
// order, and the count of every match (research 45 SR-13). The lookup every
// client sends, userName eq, is one read. Any other filter reads every
// user, a page at a time: the store has no count, and totalResults is owed.
func (s Users) List(ctx context.Context, q ListRequest) (ListResult, error) {
	f, err := ParseFilter(q.Filter, userDefinitions())
	if err != nil {
		return ListResult{}, err
	}
	c := newCollector(q)
	visit := func(u model.User) {
		// The filter sees the whole resource; excludedAttributes only
		// shapes what is returned.
		if f.Match(toResource(u, nil)) {
			c.add(func() Resource { return toResource(u, q.Excluded) })
		}
	}
	name, lookup := f.Equality(attrUserName)
	if !lookup {
		name, lookup = f.Equality(attrID)
	}
	if lookup {
		u, err := s.Identity.User(ctx, name)
		switch {
		case err == nil:
			visit(u)
		case !errors.Is(err, kernel.ErrNotFound):
			return ListResult{}, fmt.Errorf("scim: look a user up: %w", err)
		}
		return c.result(), nil
	}
	pages := s.Identity.UserPages()
	for {
		users, more, err := pages.Next(ctx)
		if err != nil {
			return ListResult{}, fmt.Errorf("scim: list users: %w", err)
		}
		for _, u := range users {
			visit(u)
		}
		if !more {
			return c.result(), nil
		}
	}
}

// Replace is a PUT (research 45 SR-09): it changes the email, the status
// and the externalId, each only when the body carries it, and nothing else
// of the user. It never creates: an unknown name is not found.
func (s Users) Replace(ctx context.Context, name string, r Resource) (Resource, error) {
	return s.update(ctx, name, func(model.User) (userInput, error) { return readUser(r) })
}

// Patch applies ops to the user as a resource and stores the difference as
// a PUT of the result would (research 45 SR-10). The operations are applied
// in memory first, so a request changes everything or nothing.
func (s Users) Patch(ctx context.Context, name string, ops []Operation) (Resource, error) {
	return s.update(ctx, name, func(u model.User) (userInput, error) {
		p, err := ParsePatch(ops, userDefinitions())
		if err != nil {
			return userInput{}, err
		}
		before := toResource(u, nil)
		after, err := p.Apply(before)
		if err != nil {
			return userInput{}, err
		}
		// What the user resource has of these cannot be removed. The engine
		// can take any attribute away; these three are the stored user, whose
		// address may be missing but is never cleared.
		for _, attr := range []string{attrUserName, attrActive, attrEmails} {
			_, had := before[attr]
			if _, has := after[attr]; had && !has {
				return userInput{}, Refuse(http.StatusBadRequest, TypeMutability, "attribute "+attr+" cannot be removed")
			}
		}
		in, err := readUser(after)
		if err != nil {
			return userInput{}, err
		}
		// The patched resource is the whole user, so an externalId it lacks
		// was removed or was never there: both store none.
		if in.externalID == nil {
			in.externalID = new(string)
		}
		return in, nil
	})
}

// update is the one way a PUT and a PATCH change a user. wanted reads what
// the request asks for, given the stored user.
func (s Users) update(ctx context.Context, name string, wanted func(model.User) (userInput, error)) (Resource, error) {
	var out Resource
	err := write(ctx, s.Store, s.Authority, kernel.ScopeWrite, func(ctx context.Context) error {
		u, err := s.Identity.User(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		in, err := wanted(u)
		if err != nil {
			return err
		}
		// A user cannot be renamed (research 45 SR-05): its name is its
		// id. The same name, in any letter case, is what clients send back.
		for _, sent := range []*string{in.userName, in.id} {
			if sent != nil && !accessapi.SameUsername(*sent, u.Name) {
				return Refuse(http.StatusBadRequest, TypeMutability, "a user cannot be renamed")
			}
		}
		if err := s.protected(ctx, u); err != nil {
			return err
		}
		if in.email != nil && *in.email == "" || in.noEmail && u.Email != "" {
			return errEmail()
		}
		var p identity.UserPatch
		if in.email != nil && *in.email != u.Email {
			p.Email = in.email
		}
		if in.externalID != nil && *in.externalID != u.ExternalID {
			p.ExternalID = in.externalID
		}
		if p.Email != nil || p.ExternalID != nil {
			if err := s.Identity.PatchUser(ctx, u.Name, p); err != nil {
				return refusal(err, "the user")
			}
		}
		// A locked and an invited user read active, so true changes
		// neither: it never unlocks (research 45 SR-07).
		if in.active != nil && *in.active != active(u) {
			if _, err := s.Identity.SetUserActive(ctx, u.Name, *in.active); err != nil {
				return refusal(err, "the user")
			}
		}
		stored, err := s.Identity.User(ctx, u.Name)
		if err != nil {
			return fmt.Errorf("scim: read the updated user: %w", err)
		}
		out = toResource(stored, nil)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Delete removes the user, its memberships and its tokens, as the identity
// service does for every caller (research 45 SR-11).
func (s Users) Delete(ctx context.Context, name string) error {
	return write(ctx, s.Store, s.Authority, kernel.ScopeDelete, func(ctx context.Context) error {
		u, err := s.Identity.User(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		if err := s.protected(ctx, u); err != nil {
			return err
		}
		if err := s.Identity.DeleteUser(ctx, u.Name); err != nil {
			return refusal(err, "the user")
		}
		return nil
	})
}

// active is what the active attribute reads: false only for a disabled user
// (owner decision 50, research 45 SR-07).
func active(u model.User) bool { return u.Status != model.UserDisabled }

// toResource is the user as SCIM returns it (research 45 SR-06): the folded
// name as id and userName, active, the externalId and the one stored address
// when there are any, the group names, and meta. It holds no password, hash,
// MFA secret or token. excluded is the request's excludedAttributes, of which
// groups is honoured.
func toResource(u model.User, excluded []string) Resource {
	r := Resource{
		attrSchemas:  []any{SchemaUser},
		attrID:       u.Name,
		attrUserName: u.Name,
		attrActive:   active(u),
		attrMeta:     map[string]any{"resourceType": resourceTypeUser},
	}
	if u.ExternalID != "" {
		r[attrExternalID] = u.ExternalID
	}
	if u.Email != "" {
		r[attrEmails] = []any{map[string]any{subValue: u.Email, subPrimary: true}}
	}
	if len(u.Groups) > 0 && !excludes(excluded, attrGroups) {
		groups := make([]any, 0, len(u.Groups))
		for _, g := range u.Groups {
			groups = append(groups, map[string]any{subValue: g})
		}
		r[attrGroups] = groups
	}
	return r
}
