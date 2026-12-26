package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runExternalMemberships checks the records external sign-ins keep
// (access/core/federated): the memberships a provider added, which live
// exactly as long as the membership, and the stable subjects, which live as
// long as the user.
func runExternalMemberships(t *testing.T, factory Factory) {
	t.Run("ExternalMemberships", func(t *testing.T) { testExternalMemberships(t, factory(t)) })
	t.Run("ExternalSubjects", func(t *testing.T) { testExternalSubjects(t, factory(t)) })
	t.Run("ExternalMembershipRelease", func(t *testing.T) { testExternalMembershipRelease(t, factory(t)) })
}

const (
	samlCorp  = "saml:corp"
	crowdMain = "crowd:main"
)

func wantOwned(t *testing.T, s port.Store, provider, user string, want ...string) {
	t.Helper()
	got, err := s.ExternalMemberships().Owned(t.Context(), provider, user)
	if err != nil {
		t.Fatalf("Owned(%s, %s): %v", provider, user, err)
	}
	if want == nil {
		want = []string{}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Owned(%s, %s) = %q, want %q", provider, user, got, want)
	}
}

func testExternalMemberships(t *testing.T, s port.Store) {
	ctx := t.Context()
	em := s.ExternalMemberships()
	for _, g := range []string{"ops", "dev", "qa", "Ops"} {
		storekit.Must(t, s.Groups().Create(ctx, model.Group{Name: g}))
	}
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice")))
	storekit.Must(t, s.Users().Create(ctx, user(3, "bob")))
	wantOwned(t, s, samlCorp, "alice")

	// Only a membership can be owned.
	storekit.WantErr(t, em.Own(ctx, samlCorp, "alice", "ops"), kernel.ErrNotFound)
	storekit.Must(t, s.Groups().AddMembers(ctx, "ops", "alice", "bob"))
	storekit.Must(t, s.Groups().AddMembers(ctx, "dev", "alice"))
	storekit.Must(t, s.Groups().AddMembers(ctx, "qa", "alice"))
	storekit.Must(t, s.Groups().AddMembers(ctx, "Ops", "alice"))
	storekit.Must(t, em.Own(ctx, samlCorp, "alice", "ops"))
	storekit.Must(t, em.Own(ctx, samlCorp, "alice", "ops"))
	storekit.Must(t, em.Own(ctx, samlCorp, "alice", "dev"))
	storekit.Must(t, em.Own(ctx, samlCorp, "alice", "qa"))
	storekit.Must(t, em.Own(ctx, crowdMain, "alice", "ops"))
	storekit.Must(t, em.Own(ctx, samlCorp, "bob", "ops"))
	// Group names are exact: owning ops says nothing of Ops.
	wantOwned(t, s, samlCorp, "alice", "dev", "ops", "qa")
	wantOwned(t, s, crowdMain, "alice", "ops")

	// Writes that keep a membership keep its record: an update of the user
	// or of the group with the same memberships.
	u, err := s.Users().Get(ctx, "alice")
	storekit.Must(t, err)
	u.Email = "alice@other.example"
	storekit.Must(t, s.Users().Update(ctx, u))
	g, err := s.Groups().Get(ctx, "ops")
	storekit.Must(t, err)
	g.Description = "operators"
	storekit.Must(t, s.Groups().Update(ctx, g))
	wantOwned(t, s, samlCorp, "alice", "dev", "ops", "qa")

	// Removing the member removes the record, for every provider, and a
	// membership given again is not the provider's.
	storekit.Must(t, s.Groups().RemoveMembers(ctx, "ops", "alice"))
	wantOwned(t, s, samlCorp, "alice", "dev", "qa")
	wantOwned(t, s, crowdMain, "alice")
	wantOwned(t, s, samlCorp, "bob", "ops")
	storekit.Must(t, s.Groups().AddMembers(ctx, "ops", "alice"))
	wantOwned(t, s, samlCorp, "alice", "dev", "qa")

	// A user update that drops the group, and a group update that drops the
	// member, remove it too.
	u, err = s.Users().Get(ctx, "alice")
	storekit.Must(t, err)
	u.Groups = []string{"ops", "qa", "Ops"}
	storekit.Must(t, s.Users().Update(ctx, u))
	wantOwned(t, s, samlCorp, "alice", "qa")
	g, err = s.Groups().Get(ctx, "ops")
	storekit.Must(t, err)
	g.Members = []string{"alice"}
	storekit.Must(t, s.Groups().Update(ctx, g))
	wantOwned(t, s, samlCorp, "bob")

	// Disown forgets, twice without error.
	storekit.Must(t, em.Disown(ctx, samlCorp, "alice", "qa"))
	storekit.Must(t, em.Disown(ctx, samlCorp, "alice", "qa"))
	wantOwned(t, s, samlCorp, "alice")

	// Deleting the group or the user removes its records.
	storekit.Must(t, em.Own(ctx, samlCorp, "alice", "qa"))
	storekit.Must(t, em.Own(ctx, samlCorp, "alice", "ops"))
	storekit.Must(t, s.Groups().Delete(ctx, "qa"))
	wantOwned(t, s, samlCorp, "alice", "ops")
	storekit.Must(t, s.Users().Delete(ctx, "alice"))
	wantOwned(t, s, samlCorp, "alice")
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice", "ops")))
	wantOwned(t, s, samlCorp, "alice")

	// Records roll back with the transaction that wrote them.
	failed := s.Tx(ctx, func(ctx context.Context) error {
		if err := s.ExternalMemberships().Own(ctx, samlCorp, "alice", "ops"); err != nil {
			return fmt.Errorf("own: %w", err)
		}
		return kernel.ErrConflict
	})
	storekit.WantErr(t, failed, kernel.ErrConflict)
	wantOwned(t, s, samlCorp, "alice")
}

// testExternalMembershipRelease checks Release: every provider's record of
// one membership goes, the membership and every other record stay.
func testExternalMembershipRelease(t *testing.T, s port.Store) {
	ctx := t.Context()
	em := s.ExternalMemberships()
	for _, g := range []string{"ops", "dev", "Ops"} {
		storekit.Must(t, s.Groups().Create(ctx, model.Group{Name: g}))
	}
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice", "ops", "dev", "Ops")))
	storekit.Must(t, s.Users().Create(ctx, user(3, "bob", "ops")))
	for _, provider := range []string{samlCorp, crowdMain} {
		storekit.Must(t, em.Own(ctx, provider, "alice", "ops"))
		storekit.Must(t, em.Own(ctx, provider, "alice", "dev"))
		storekit.Must(t, em.Own(ctx, provider, "alice", "Ops"))
		storekit.Must(t, em.Own(ctx, provider, "bob", "ops"))
	}
	members := func(group string, want ...string) {
		t.Helper()
		g, err := s.Groups().Get(ctx, group)
		storekit.Must(t, err)
		got := slices.Clone(g.Members)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("members of %s = %q, want %q", group, got, want)
		}
	}

	storekit.Must(t, em.Release(ctx, "alice", "ops"))
	// Neither provider owns it, and the user is still a member.
	wantOwned(t, s, samlCorp, "alice", "Ops", "dev")
	wantOwned(t, s, crowdMain, "alice", "Ops", "dev")
	members("ops", "alice", "bob")
	// Another member of the group, and the group that differs only in
	// case, keep their records.
	wantOwned(t, s, samlCorp, "bob", "ops")
	wantOwned(t, s, crowdMain, "bob", "ops")

	// A membership nobody owns, one that does not exist, and a second
	// release are no errors and change nothing.
	storekit.Must(t, em.Release(ctx, "alice", "ops"))
	storekit.Must(t, em.Release(ctx, "bob", "dev"))
	storekit.Must(t, em.Release(ctx, "nobody", "nowhere"))
	wantOwned(t, s, samlCorp, "alice", "Ops", "dev")
	members("ops", "alice", "bob")
	members("dev", "alice")

	// A released membership can be owned again, and its removal still
	// drops the record through the cascade.
	storekit.Must(t, em.Own(ctx, crowdMain, "alice", "ops"))
	wantOwned(t, s, crowdMain, "alice", "Ops", "dev", "ops")
	storekit.Must(t, s.Groups().RemoveMembers(ctx, "ops", "alice"))
	wantOwned(t, s, crowdMain, "alice", "Ops", "dev")

	// A release rolls back with its transaction.
	failed := s.Tx(ctx, func(ctx context.Context) error {
		if err := s.ExternalMemberships().Release(ctx, "alice", "dev"); err != nil {
			return fmt.Errorf("release: %w", err)
		}
		return kernel.ErrConflict
	})
	storekit.WantErr(t, failed, kernel.ErrConflict)
	wantOwned(t, s, samlCorp, "alice", "Ops", "dev")
}

func testExternalSubjects(t *testing.T, s port.Store) {
	ctx := t.Context()
	es := s.ExternalSubjects()
	_, err := es.Subject(ctx, samlCorp, "alice")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = es.Bind(ctx, samlCorp, "alice", "s-1")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice")))

	bound := func(provider, subject, want string) {
		t.Helper()
		got, err := es.Bind(ctx, provider, "alice", subject)
		if err != nil || got != want {
			t.Fatalf("Bind(%s, %s) = %q, %v; want %q", provider, subject, got, err, want)
		}
	}
	bound(samlCorp, "s-1", "s-1")
	// The first subject stays: a later one is answered with it.
	bound(samlCorp, "s-2", "s-1")
	bound(samlCorp, "S-1", "s-1")
	bound(crowdMain, "c-9", "c-9")
	if got, err := es.Subject(ctx, samlCorp, "alice"); err != nil || got != "s-1" {
		t.Fatalf("Subject = %q, %v", got, err)
	}
	// An update keeps it; deleting the user drops it.
	u, err := s.Users().Get(ctx, "alice")
	storekit.Must(t, err)
	u.Email = "alice@other.example"
	storekit.Must(t, s.Users().Update(ctx, u))
	bound(samlCorp, "s-3", "s-1")
	storekit.Must(t, s.Users().Delete(ctx, "alice"))
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice")))
	_, err = es.Subject(ctx, samlCorp, "alice")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	bound(samlCorp, "s-4", "s-4")
}
