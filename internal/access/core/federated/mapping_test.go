package federated

import (
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

func (w world) groups(t *testing.T, name string) []string {
	t.Helper()
	u, ok := w.user(t, name)
	if !ok {
		t.Fatalf("%s is not stored", name)
	}
	return u.Groups
}

func (w world) signIn(t *testing.T, name string, read bool, groups ...string) {
	t.Helper()
	a := assertion(name)
	a.Groups, a.GroupsRead = groups, read
	if _, err := w.pub.Publish(t.Context(), a); err != nil {
		t.Fatal(err)
	}
}

func wantGroups(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: groups %q, want %q", what, got, want)
	}
}

// TestUnitMappingOwnedMemberships: group publication joins only existing,
// exactly matching groups; by default it only adds (decision 19); with
// ReplaceGroups it leaves only the memberships the provider added; an
// administrator's memberships stay, and GroupsRead false changes nothing.
func TestUnitMappingOwnedMemberships(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	p := provider()
	w.src.put(p)
	for _, g := range []string{"Ops", "ops", "dev"} {
		if err := w.db.Groups().Create(ctx, model.Group{Name: g}); err != nil {
			t.Fatal(err)
		}
	}
	w.addUser(t, model.User{Name: "alice", Realm: model.RealmSAML, Groups: []string{"dev"}}, "")

	w.signIn(t, "alice", true, "Ops", "missing")
	wantGroups(t, "first sign-in", w.groups(t, "alice"), "Ops", "dev")
	if _, err := w.db.Groups().Get(ctx, "missing"); err == nil {
		t.Fatal("an unknown group was created")
	}
	owned, _ := w.db.ExternalMemberships().Owned(ctx, "saml:corp", "alice")
	wantGroups(t, "owned", owned, "Ops")

	// Add-only: a group the IdP stops sending stays.
	w.signIn(t, "alice", true)
	wantGroups(t, "add-only, nothing asserted", w.groups(t, "alice"), "Ops", "dev")

	// An administrator-given membership that the IdP also asserts stays the
	// administrator's.
	w.signIn(t, "alice", true, "dev")
	owned, _ = w.db.ExternalMemberships().Owned(ctx, "saml:corp", "alice")
	wantGroups(t, "owned after asserting dev", owned, "Ops")

	// With the replace control the provider leaves what it added, and only
	// that.
	p.set(func(s *Settings) { s.ReplaceGroups = true })
	w.signIn(t, "alice", false)
	wantGroups(t, "GroupsRead false", w.groups(t, "alice"), "Ops", "dev")
	w.signIn(t, "alice", true)
	wantGroups(t, "replace, nothing asserted", w.groups(t, "alice"), "dev")
	owned, _ = w.db.ExternalMemberships().Owned(ctx, "saml:corp", "alice")
	wantGroups(t, "owned after the replace", owned)

	// The auto-join groups a created user starts in are never the
	// provider's to leave.
	w.signIn(t, "carol", true, "Ops")
	wantGroups(t, "created", w.groups(t, "carol"), "Ops", "everyone")
	w.signIn(t, "carol", true)
	wantGroups(t, "created, replaced", w.groups(t, "carol"), "everyone")

	// SyncGroups off treats every assertion as reading none.
	p.set(func(s *Settings) { s.SyncGroups = false })
	w.signIn(t, "alice", true, "Ops")
	wantGroups(t, "SyncGroups off", w.groups(t, "alice"), "dev")
}

// TestUnitMappingRevisionAndRealm: groups asserted under settings changed
// since are not published, and GroupRealm limits the provider to one
// realm's groups, all of which a replace then covers (HTTP SSO's LDAP
// lookup, LDAP-03's rule).
func TestUnitMappingRevisionAndRealm(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	p := provider()
	p.set(func(s *Settings) { s.ReplaceGroups, s.GroupRealm = true, model.RealmLDAP })
	w.src.put(p)
	for _, g := range []model.Group{
		{Name: "ldap-a", Realm: model.RealmLDAP}, {Name: "ldap-b", Realm: model.RealmLDAP}, {Name: "local"},
	} {
		if err := w.db.Groups().Create(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	w.addUser(t, model.User{Name: "alice", Realm: model.RealmHTTPSSO, Groups: []string{"ldap-b", "local"}}, "")

	stale := authn.ExternalGroups{Names: []string{"ldap-a"}, Revision: groupsRevision("r0", []string{"ldap-a"})}
	if err := w.logins.PublishGroups(ctx, corp, "alice", stale); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, "stale revision", w.groups(t, "alice"), "ldap-b", "local")

	w.signIn(t, "alice", true, "ldap-a", "local", "ldap-a")
	wantGroups(t, "realm replace", w.groups(t, "alice"), "ldap-a", "local")

	// A provider gone since publishes nothing, and a user gone since is no
	// error.
	fresh := authn.ExternalGroups{Names: []string{"ldap-b"}, Revision: groupsRevision("r1", []string{"ldap-b"})}
	if err := w.logins.PublishGroups(ctx, corp, "nobody", fresh); err != nil {
		t.Fatal(err)
	}
	w.src.put()
	if err := w.logins.PublishGroups(ctx, corp, "alice", fresh); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, "provider gone", w.groups(t, "alice"), "ldap-a", "local")
}
