package scim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	resourceTypeGroup = "Group"

	attrDisplayName = "displayName"
	attrDescription = "description"
	attrExternalID  = "externalId"
	attrMembers     = "members"
	subDisplay      = "display"
)

// groupIgnored are the names a client may send for a group that are
// accepted and never stored (research 45 SR-14): the common attributes meta
// and schemas, the second of which Microsoft Entra ID fills with URNs of
// its own. A member's $ref and type need no entry: a sub-attribute the
// schema does not define is kept by the engine and never read here.
var groupIgnored = []string{attrMeta, attrSchemas}

// groupDefinitions are the Group attributes the engine reads, built once.
// id is a common attribute the schema document does not list (RFC 7643
// section 3.1); it equals the group name and compares exactly, as the name
// does.
var groupDefinitions = sync.OnceValue(func() Definitions {
	schema, _ := SchemaByID(SchemaGroup)
	defs := DefinitionsOf(schema, groupIgnored)
	defs.Attributes = append(defs.Attributes, Definition{Name: attrID, Type: KindString, CaseExact: true})
	return defs
})

// Groups holds the rules of the six SCIM group operations (research 45
// SR-05 and SR-12 to SR-15). The caller has admitted the request with
// Authority.Check; each write admits it again inside its transaction.
//
// The seams the lifecycle tickets build on, which this file keeps to:
//
//   - setMembers is the only caller of the identity service's
//     UpdateGroupMembers in this package, and Create the only caller of its
//     CreateGroup. LIFE-01b adds to setMembers, before its early return,
//     the release of a sign-in provider's ownership of each member the
//     request lists; it adds nothing to Create, because a group that did
//     not exist has no provider-owned membership.
//   - Every group write goes through the identity service. Nothing here
//     calls a writing method of the group store, and neither the legacy put
//     of a group nor the Access replace of one, both of which reset the
//     fields a SCIM body cannot carry.
//   - Nothing here stages an event: LIFE-03b stages group.changed from what
//     the group and user stores report, for every source of a write.
//   - setMembers deletes no token and ends no session (owner decision 45).
//   - Every write opens one transaction and takes the administration guard
//     before its first read; the identity service's calls join it. A PATCH
//     is applied to the resource in memory and stored once.
type Groups struct {
	Identity  *identity.Service
	Store     identity.Store
	Authority Authority

	// members, when set, is told each memberWrite that reaches setMembers,
	// before anything is stored. The package's tests set it to see what a
	// request lists; nothing else does.
	members func(memberWrite)
}

// memberWrite is what one request asks of a group's members. Next is the
// list the group must end with. Listed is every member the request names,
// in a body or in an add or replace operation, whether or not that user was
// a member already: the members the provisioning client claims as its own,
// which setMembers releases from a sign-in provider's ownership (P22 ruling
// R11). Both hold folded, sorted, unique names.
type memberWrite struct {
	Next, Listed []string
}

// groupInput is what a request says of a group. A nil pointer was not
// sent; members is empty when the attribute is absent or holds nobody.
type groupInput struct {
	id, displayName, description, externalID *string
	members                                  []string
}

// readGroup reads the attributes a POST or PUT body, or a patched resource,
// carries. A member is a user name, folded as every user name is; its
// display, $ref and type are not read (research 45 SR-14).
func readGroup(r Resource) (groupInput, error) {
	var in groupInput
	var err error
	if in.id, err = text(r, attrID); err != nil {
		return in, err
	}
	if in.displayName, err = text(r, attrDisplayName); err != nil {
		return in, err
	}
	if in.description, err = text(r, attrDescription); err != nil {
		return in, err
	}
	if in.externalID, err = text(r, attrExternalID); err != nil {
		return in, err
	}
	_, v, ok := field(r, attrMembers)
	if !ok || v == nil {
		return in, nil
	}
	list, isList := v.([]any)
	if !isList {
		return in, wrongType(attrMembers)
	}
	// The bound comes before the names are read, so a request cannot make
	// the server fold and sort more than it would store.
	if len(list) > MaxMembers {
		return in, tooManyElements()
	}
	names, malformed := memberNames(list)
	if malformed {
		return in, Refuse(http.StatusBadRequest, TypeInvalidValue, "a member needs a user name as its value")
	}
	in.members = names
	return in, nil
}

// memberNames returns the user names a members list holds, folded, sorted
// and unique, and whether an element had none.
func memberNames(list []any) (names []string, malformed bool) {
	names = make([]string, 0, len(list))
	for _, e := range list {
		m, _ := e.(map[string]any)
		_, value, _ := field(m, subValue)
		name, _ := value.(string)
		if name = strings.TrimSpace(name); name == "" {
			malformed = true
			continue
		}
		names = append(names, model.FoldUsername(name))
	}
	slices.Sort(names)
	return slices.Compact(names), malformed
}

// errGroupProtected answers every write to a group with administrator
// privileges. It carries no scimType (research 45 SR-12).
func errGroupProtected() error {
	return Refuse(http.StatusForbidden, "", "this group cannot be changed through SCIM")
}

// errUnknownMember answers a member that names no stored user (research 45
// SR-14). The whole request is refused and nothing is stored.
func errUnknownMember() error {
	return Refuse(http.StatusBadRequest, TypeInvalidValue, "a member names no user")
}

// writable refuses a write to a group with administrator privileges (owner
// decision 46, P22 ruling R27): its members are administrators, and SCIM
// makes nobody one. It runs inside the write's transaction, after the
// guard, so a group given the privilege since the request was admitted is
// still refused. It does not look at who the members are: an administrator
// may be a member of an ordinary group (owner decision 49).
func writable(g model.Group) error {
	if g.AdminPrivileges {
		return errGroupProtected()
	}
	return nil
}

// renamed refuses a displayName or an id that is not the group's own name
// (research 45 SR-05). A group name is compared exactly.
func renamed(g model.Group, in groupInput) error {
	for _, sent := range []*string{in.displayName, in.id} {
		if sent != nil && *sent != g.Name {
			return Refuse(http.StatusBadRequest, TypeMutability, "a group cannot be renamed")
		}
	}
	return nil
}

// setMembers is the single function through which SCIM changes the members
// of an existing group. g was read under the guard, in this transaction. It
// stores the difference between g's members and w.Next and returns it;
// added and removed are disjoint, so the service's add-then-remove order
// cannot undo either.
//
// Each name of w.Listed is released from every sign-in provider's
// ownership first (P22 ruling R11; research 45, "Linking provisioned
// users"), before the return for an unchanged list: a member the client
// lists again is claimed even when nothing else is stored. Without it a
// provider's replace-on-sign-in setting would remove, at that user's next
// sign-in, a member SCIM is authoritative for (owner decision 42). A
// listed name that is no member has no record, so its release is a no-op,
// and a member this write removes loses its record with the membership.
//
// This function deletes no token and ends no session (P22 owner decision
// 45; research 45, "Deactivation, deletion and membership change"). It
// needs neither: a principal's groups are read from the store at each
// request's authorization, so a removal holds from the removed user's next
// request. Deleting the tokens of every member on each group push would
// end every CI credential an identity provider's sync touches.
// TestAccSCIMMembershipRemovalIsImmediate is the proof of that bound.
func (s Groups) setMembers(ctx context.Context, g model.Group, w memberWrite) (added, removed []string, err error) {
	if len(w.Next) > MaxMembers {
		return nil, nil, tooManyElements()
	}
	if s.members != nil {
		s.members(w)
	}
	for _, name := range w.Listed {
		if err := s.Store.ExternalMemberships().Release(ctx, name, g.Name); err != nil {
			return nil, nil, fmt.Errorf("scim: release the membership of %s in %s: %w", name, g.Name, err)
		}
	}
	current := slices.Clone(g.Members)
	slices.Sort(current)
	for _, name := range w.Next {
		if _, found := slices.BinarySearch(current, name); !found {
			added = append(added, name)
		}
	}
	for _, name := range current {
		if _, found := slices.BinarySearch(w.Next, name); !found {
			removed = append(removed, name)
		}
	}
	if len(added) == 0 && len(removed) == 0 {
		return nil, nil, nil
	}
	if _, err := s.Identity.UpdateGroupMembers(ctx, g.Name, added, removed); err != nil {
		// The group exists: it was read under the guard. What is not found
		// is a member.
		if errors.Is(err, kernel.ErrNotFound) {
			return nil, nil, errUnknownMember()
		}
		return nil, nil, fmt.Errorf("scim: store the members: %w", err)
	}
	return added, removed, nil
}

// groupRefusal maps the identity service's refusals of a group to SCIM's.
func groupRefusal(err error, what string) error {
	switch {
	case errors.Is(err, identity.ErrExists):
		return Refuse(http.StatusConflict, TypeUniqueness, what+" already exists")
	case errors.Is(err, identity.ErrInvalid):
		return Refuse(http.StatusBadRequest, TypeInvalidValue, what+" is not valid")
	}
	return err
}

// Create stores a new group with the body's members (research 45 SR-15):
// in the internal realm, without auto-join and without administrator
// privileges. No body can set that privilege: the schema has no such
// attribute, and an attribute it does not define is never read.
func (s Groups) Create(ctx context.Context, r Resource) (Resource, error) {
	in, err := readGroup(r)
	if err != nil {
		return nil, err
	}
	if in.displayName == nil || *in.displayName == "" {
		return nil, Refuse(http.StatusBadRequest, TypeInvalidValue, "displayName is required")
	}
	var out Resource
	err = write(ctx, s.Store, s.Authority, kernel.ScopeWrite, func(ctx context.Context) error {
		g := model.Group{Name: *in.displayName}
		if in.description != nil {
			g.Description = *in.description
		}
		if in.externalID != nil {
			g.ExternalID = *in.externalID
		}
		err := s.Identity.CreateGroup(ctx, g, in.members)
		if errors.Is(err, kernel.ErrNotFound) {
			// Nothing but a member is looked up by a create.
			return errUnknownMember()
		}
		if err != nil {
			return groupRefusal(err, "a group named "+echo(*in.displayName))
		}
		stored, err := s.Identity.Group(ctx, g.Name)
		if err != nil {
			return fmt.Errorf("scim: read the created group: %w", err)
		}
		out = groupResource(stored, nil)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Get returns one group by its exact name, a group with administrator
// privileges included: SCIM reads every group (research 45 SR-12).
func (s Groups) Get(ctx context.Context, name string, excluded []string) (Resource, error) {
	g, err := s.Identity.Group(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // ErrNotFound is the handler's 404
	}
	return groupResource(g, excluded), nil
}

// List returns the window of q over the groups its filter matches, in name
// order, and the count of every match (research 45 SR-13). The lookup every
// client sends, displayName eq, is one read by the exact name. Any other
// filter reads every group, a page at a time: the store has no count, and
// totalResults is owed.
func (s Groups) List(ctx context.Context, q ListRequest) (ListResult, error) {
	f, err := ParseFilter(q.Filter, groupDefinitions())
	if err != nil {
		return ListResult{}, err
	}
	c := newCollector(q)
	visit := func(g model.Group) {
		if f.Match(groupResource(g, nil)) {
			c.add(func() Resource { return groupResource(g, q.Excluded) })
		}
	}
	name, lookup := f.Equality(attrDisplayName)
	if !lookup {
		name, lookup = f.Equality(attrID)
	}
	if lookup {
		g, err := s.Identity.Group(ctx, name)
		switch {
		case err == nil:
			visit(g)
		case !errors.Is(err, kernel.ErrNotFound):
			return ListResult{}, fmt.Errorf("scim: look a group up: %w", err)
		}
		return c.result(), nil
	}
	pages := s.Identity.GroupPages()
	for {
		groups, more, err := pages.Next(ctx)
		if err != nil {
			return ListResult{}, fmt.Errorf("scim: list groups: %w", err)
		}
		for _, g := range groups {
			visit(g)
		}
		if !more {
			return c.result(), nil
		}
	}
}

// describe stores a changed description and externalId, the two fields
// besides the members a SCIM write may change (research 45 SR-15), and
// reports whether it stored anything. A nil pointer leaves its field as it
// is. It goes before the members so that a write failing there is seen to
// roll this one back.
func (s Groups) describe(ctx context.Context, g model.Group, description, externalID *string) (bool, error) {
	var p identity.GroupPatch
	if description != nil && *description != g.Description {
		p.Description = description
	}
	if externalID != nil && *externalID != g.ExternalID {
		p.ExternalID = externalID
	}
	if p.Description == nil && p.ExternalID == nil {
		return false, nil
	}
	if err := s.Identity.PatchGroup(ctx, g.Name, p); err != nil {
		return false, fmt.Errorf("scim: store the group: %w", err)
	}
	return true, nil
}

// Replace is a PUT (research 45 SR-15): the members become exactly the
// body's, whoever added the others, and a body without members empties the
// group (owner decision 42). The description and the externalId change only
// when the body carries them. Auto-join, the administrator privilege, the
// role flags and the realm never change.
func (s Groups) Replace(ctx context.Context, name string, r Resource) (Resource, error) {
	in, err := readGroup(r)
	if err != nil {
		return nil, err
	}
	var out Resource
	err = write(ctx, s.Store, s.Authority, kernel.ScopeWrite, func(ctx context.Context) error {
		g, err := s.Identity.Group(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		// Before the rename check: a protected group answers 403 whatever
		// the body says.
		if err := writable(g); err != nil {
			return err
		}
		if err := renamed(g, in); err != nil {
			return err
		}
		if _, err := s.describe(ctx, g, in.description, in.externalID); err != nil {
			return err
		}
		if _, _, err := s.setMembers(ctx, g, memberWrite{Next: in.members, Listed: in.members}); err != nil {
			return err
		}
		out, err = s.stored(ctx, g.Name)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s Groups) stored(ctx context.Context, name string) (Resource, error) {
	g, err := s.Identity.Group(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("scim: read the written group: %w", err)
	}
	return groupResource(g, nil), nil
}

// Patch applies ops to the group as a resource and stores the result as a
// PUT of it would (research 45 SR-15): an add unions, a replace of members
// sets them exactly, a remove takes the named member away, and a remove of
// somebody who is no member changes nothing (SR-19). The operations are
// applied in memory first, so a request changes everything or nothing. It
// reports whether anything was stored, and returns the group as it is then.
func (s Groups) Patch(ctx context.Context, name string, ops []Operation) (changed bool, out Resource, err error) {
	err = write(ctx, s.Store, s.Authority, kernel.ScopeWrite, func(ctx context.Context) error {
		g, err := s.Identity.Group(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		if err := writable(g); err != nil {
			return err
		}
		in, w, err := patched(g, ops)
		if err != nil {
			return err
		}
		described, err := s.describe(ctx, g, in.description, in.externalID)
		if err != nil {
			return err
		}
		added, removed, err := s.setMembers(ctx, g, w)
		if err != nil {
			return err
		}
		changed = described || len(added)+len(removed) > 0
		out, err = s.stored(ctx, g.Name)
		return err
	})
	if err != nil {
		return false, nil, err
	}
	return changed, out, nil
}

// patched applies ops to g in memory and returns what the result asks of
// the group. The description and the externalId come back set even when the
// result has none, so a remove of either clears it.
//
// Listed, the members the request names, cannot be read from the result: a
// member an add names again is in it either way. It is found by applying
// each add and replace operation to the group without its members, which
// leaves the members those operations name. An operation that changes
// elements it selects by a filter finds none there and is skipped; a member
// it put in the result that was not one before is listed all the same.
func patched(g model.Group, ops []Operation) (groupInput, memberWrite, error) {
	p, err := ParsePatch(ops, groupDefinitions())
	if err != nil {
		return groupInput{}, memberWrite{}, err
	}
	before := groupResource(g, nil)
	after, err := p.Apply(before)
	if err != nil {
		return groupInput{}, memberWrite{}, err
	}
	// The engine can take any attribute away; the name is the group.
	if _, has := after[attrDisplayName]; !has {
		return groupInput{}, memberWrite{}, Refuse(http.StatusBadRequest, TypeMutability, "attribute displayName cannot be removed")
	}
	in, err := readGroup(after)
	if err != nil {
		return groupInput{}, memberWrite{}, err
	}
	if err := renamed(g, in); err != nil {
		return groupInput{}, memberWrite{}, err
	}
	var empty string
	if in.description == nil {
		in.description = &empty
	}
	if in.externalID == nil {
		in.externalID = &empty
	}

	bare := groupResource(g, nil)
	delete(bare, attrMembers)
	for _, op := range ops {
		if strings.EqualFold(op.Op, "remove") {
			continue
		}
		// The operation parsed a moment ago, as one of ops.
		one, _ := ParsePatch([]Operation{op}, groupDefinitions())
		if next, err := one.Apply(bare); err == nil {
			bare = next
		}
	}
	var listed []string
	if _, v, ok := field(bare, attrMembers); ok {
		list, _ := v.([]any)
		listed, _ = memberNames(list)
	}
	for _, name := range in.members {
		if !slices.Contains(g.Members, name) {
			listed = append(listed, name)
		}
	}
	slices.Sort(listed)
	return in, memberWrite{Next: in.members, Listed: slices.Compact(listed)}, nil
}

// Delete removes the group as the identity service does for every caller
// (P22 ruling R3): with its project memberships and its grants in every
// permission.
func (s Groups) Delete(ctx context.Context, name string) error {
	return write(ctx, s.Store, s.Authority, kernel.ScopeDelete, func(ctx context.Context) error {
		g, err := s.Identity.Group(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		if err := writable(g); err != nil {
			return err
		}
		if err := s.Identity.DeleteGroup(ctx, g.Name); err != nil {
			return fmt.Errorf("scim: delete the group: %w", err)
		}
		return nil
	})
}

// groupResource is the group as SCIM returns it (research 45 SR-14): the
// exact name as id and displayName, each member's folded user name as value
// and display, the description and the externalId when they are set, and
// meta. excluded is the request's excludedAttributes, of which members is
// honoured.
func groupResource(g model.Group, excluded []string) Resource {
	r := Resource{
		attrSchemas:     []any{SchemaGroup},
		attrID:          g.Name,
		attrDisplayName: g.Name,
		attrMeta:        map[string]any{"resourceType": resourceTypeGroup},
	}
	if g.Description != "" {
		r[attrDescription] = g.Description
	}
	if g.ExternalID != "" {
		r[attrExternalID] = g.ExternalID
	}
	if len(g.Members) > 0 && !excludes(excluded, attrMembers) {
		members := make([]any, 0, len(g.Members))
		for _, m := range g.Members {
			members = append(members, map[string]any{subValue: m, subDisplay: m})
		}
		r[attrMembers] = members
	}
	return r
}
