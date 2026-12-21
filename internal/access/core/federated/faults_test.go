package federated

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
)

var errStore = errors.New("store failed")

// faulty fails the one store call fail names, so each error path of the
// mapping and the subject binding surfaces as an error, never a refusal.
type faulty struct {
	port.Store
	fail string
}

type faultyUsers struct {
	port.UserStore
	f *faulty
}

func (u faultyUsers) Get(ctx context.Context, name string) (model.User, error) {
	if u.f.fail == "users.Get" {
		return model.User{}, errStore
	}
	return u.UserStore.Get(ctx, name) //nolint:wrapcheck // passed through
}

type faultyGroups struct {
	port.GroupStore
	f *faulty
}

func (g faultyGroups) Get(ctx context.Context, name string) (model.Group, error) {
	if g.f.fail == "groups.Get" || (g.f.fail == "groups.Get local" && name == "local") {
		return model.Group{}, errStore
	}
	return g.GroupStore.Get(ctx, name) //nolint:wrapcheck // passed through
}

func (g faultyGroups) AddMembers(ctx context.Context, group string, users ...string) error {
	if g.f.fail == "groups.AddMembers" {
		return errStore
	}
	return g.GroupStore.AddMembers(ctx, group, users...) //nolint:wrapcheck // passed through
}

func (g faultyGroups) RemoveMembers(ctx context.Context, group string, users ...string) error {
	if g.f.fail == "groups.RemoveMembers" {
		return errStore
	}
	return g.GroupStore.RemoveMembers(ctx, group, users...) //nolint:wrapcheck // passed through
}

type faultyMemberships struct {
	port.ExternalMembershipStore
	f *faulty
}

func (m faultyMemberships) Owned(ctx context.Context, provider, user string) ([]string, error) {
	if m.f.fail == "Owned" {
		return nil, errStore
	}
	return m.ExternalMembershipStore.Owned(ctx, provider, user) //nolint:wrapcheck // passed through
}

func (m faultyMemberships) Own(ctx context.Context, provider, user, group string) error {
	if m.f.fail == "Own" {
		return errStore
	}
	return m.ExternalMembershipStore.Own(ctx, provider, user, group) //nolint:wrapcheck // passed through
}

func (m faultyMemberships) Disown(ctx context.Context, provider, user, group string) error {
	if m.f.fail == "Disown" {
		return errStore
	}
	return m.ExternalMembershipStore.Disown(ctx, provider, user, group) //nolint:wrapcheck // passed through
}

type faultySubjects struct {
	port.ExternalSubjectStore
	f *faulty
}

func (s faultySubjects) Subject(ctx context.Context, provider, user string) (string, error) {
	if s.f.fail == "Subject" {
		return "", errStore
	}
	return s.ExternalSubjectStore.Subject(ctx, provider, user) //nolint:wrapcheck // passed through
}

func (s faultySubjects) Bind(ctx context.Context, provider, user, subject string) (string, error) {
	if s.f.fail == "Bind" {
		return "", errStore
	}
	return s.ExternalSubjectStore.Bind(ctx, provider, user, subject) //nolint:wrapcheck // passed through
}

func (f *faulty) Users() port.UserStore   { return faultyUsers{f.Store.Users(), f} }
func (f *faulty) Groups() port.GroupStore { return faultyGroups{f.Store.Groups(), f} }
func (f *faulty) ExternalMemberships() port.ExternalMembershipStore {
	return faultyMemberships{f.Store.ExternalMemberships(), f}
}

func (f *faulty) ExternalSubjects() port.ExternalSubjectStore {
	return faultySubjects{f.Store.ExternalSubjects(), f}
}

// TestUnitMappingStoreFailures: every store failure of the mapping and the
// subject binding is returned as an error.
func TestUnitMappingStoreFailures(t *testing.T) {
	for _, c := range []struct {
		fail    string
		replace bool
		groups  []string
	}{
		{"users.Get", false, []string{"ops"}},
		{"groups.Get", false, []string{"ops"}},
		{"Owned", false, []string{"ops"}},
		{"groups.AddMembers", false, []string{"ops"}},
		{"Own", false, []string{"ops"}},
		{"groups.Get local", true, nil},
		{"groups.RemoveMembers", true, nil},
		{"Disown", true, nil},
	} {
		t.Run(c.fail, func(t *testing.T) {
			w := newWorld(t)
			ctx := t.Context()
			p := provider()
			p.set(func(s *Settings) { s.ReplaceGroups = c.replace })
			if c.fail == "groups.Get local" {
				p.set(func(s *Settings) { s.GroupRealm = model.RealmLDAP })
			}
			w.src.put(p)
			for _, g := range []string{"ops", "local"} {
				if err := w.db.Groups().Create(ctx, model.Group{Name: g}); err != nil {
					t.Fatal(err)
				}
			}
			w.addUser(t, model.User{Name: "alice", Realm: model.RealmSAML, Groups: []string{"ops", "local"}}, "")
			if c.fail == "groups.RemoveMembers" || c.fail == "Disown" {
				if err := w.db.ExternalMemberships().Own(ctx, "saml:corp", "alice", "ops"); err != nil {
					t.Fatal(err)
				}
			}
			if c.fail == "groups.AddMembers" || c.fail == "Own" {
				if err := w.db.Groups().RemoveMembers(ctx, "ops", "alice"); err != nil {
					t.Fatal(err)
				}
			}
			w.logins.Store = &faulty{Store: w.db, fail: c.fail}
			g := authn.ExternalGroups{Names: c.groups, Revision: groupsRevision("r1", c.groups)}
			if err := w.logins.PublishGroups(ctx, corp, "alice", g); !errors.Is(err, errStore) {
				t.Fatalf("PublishGroups = %v", err)
			}
		})
	}
	t.Run("subjects", func(t *testing.T) {
		w := newWorld(t)
		ctx := t.Context()
		w.src.put(provider())
		for _, c := range []struct{ fail, subject string }{{"Subject", ""}, {"Bind", "s"}} {
			w.logins.Store = &faulty{Store: w.db, fail: c.fail}
			if err := w.logins.BindSubject(ctx, corp, "alice", c.subject); !errors.Is(err, errStore) {
				t.Errorf("%s: %v", c.fail, err)
			}
		}
		w.logins.Store = &faulty{Store: w.db, fail: "users.Get"}
		if _, _, err := w.logins.Login(ctx, assertion("alice")); !errors.Is(err, errStore) {
			t.Errorf("Login over a failing user read: %v", err)
		}
		// A provider whose settings fail answers PublishGroups with the error.
		p := provider()
		p.err = errRead
		w.src.put(p)
		w.logins.Store = w.db
		if err := w.logins.PublishGroups(ctx, corp, "alice", authn.ExternalGroups{}); !errors.Is(err, errRead) {
			t.Errorf("PublishGroups over unreadable settings: %v", err)
		}
		w.src.fail(errRead)
		if err := w.logins.PublishGroups(ctx, corp, "alice", authn.ExternalGroups{}); !errors.Is(err, errRead) {
			t.Errorf("PublishGroups over a failing source: %v", err)
		}
	})
}
