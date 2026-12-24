package federated

import (
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitLoginsRevisionChange: a revision changed between Login's check
// and the guarded transaction publishes nothing, and one changed after a
// sign-in ends its principal.
func TestUnitLoginsRevisionChange(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	p := provider()
	w.src.put(p)
	// Login reads the settings once, outside the transaction; the change
	// lands before the transaction reads them again.
	p.onRead = func(i int) {
		if i == 0 {
			p.set(func(s *Settings) { s.Revision = "r2" })
		}
	}
	if _, err := w.pub.Publish(ctx, assertion("alice")); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("Publish across a revision change = %v", err)
	}
	if _, ok := w.user(t, "alice"); ok {
		t.Fatal("a user was stored across a revision change")
	}
	// Under the new revision a transient sign-in succeeds; the next change
	// ends it.
	p.onRead = nil
	p.set(func(s *Settings) { s.AutoCreate = false })
	a := assertion("alice")
	a.Revision = "r2"
	principal, err := w.pub.Publish(ctx, a)
	if err != nil || principal.Identity != kernel.IdentityTransient {
		t.Fatalf("Publish = %+v, %v", principal, err)
	}
	if _, err := w.auth.Current(ctx, principal, w.db.Tokens()); err != nil {
		t.Fatalf("Current before the change: %v", err)
	}
	p.set(func(s *Settings) { s.Revision = "r3" })
	if _, err := w.auth.Current(ctx, principal, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("Current after the change = %v", err)
	}
	// Disabling it ends it too, whatever the revision.
	p.set(func(s *Settings) { s.Revision, s.Enabled = "r2", false })
	if _, err := w.auth.Current(ctx, principal, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("Current after a disable = %v", err)
	}
	if _, ok := w.user(t, "alice"); ok {
		t.Fatal("a transient user was stored")
	}
}

// TestUnitLoginsDesignated: Current marks exactly the provider
// Logins.Designated names, which the authenticator's first-sign-in gate
// reads (P22 owner decision 47). The zero value designates none.
func TestUnitLoginsDesignated(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.src.put(provider())
	proof := Proof(corp, "r1", "alice")
	for _, tc := range []struct {
		name       string
		designated accessapi.ExternalProvider
		want       bool
	}{
		{"unset", accessapi.ExternalProvider{}, false},
		{"this provider", corp, true},
		{"another name", accessapi.ExternalProvider{Kind: corp.Kind, Name: "other"}, false},
		{"another kind", accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: corp.Name}, false},
	} {
		w.logins.Designated = tc.designated
		got, err := w.logins.Current(ctx, "alice", proof)
		if err != nil || got.Designated != tc.want {
			t.Fatalf("%s: Current = %+v, %v; want Designated %v", tc.name, got, err, tc.want)
		}
	}
	// Through the real authenticator: a pending user is linked only once
	// the provider is the designated one.
	if err := w.db.Users().Create(ctx, model.User{
		Name: "alice", Status: model.UserEnabled, Realm: model.RealmInternal, InternalPasswordDisabled: true, SignInPending: true,
	}); err != nil {
		t.Fatal(err)
	}
	w.logins.Designated = accessapi.ExternalProvider{}
	if _, err := w.pub.Publish(ctx, assertion("alice")); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("Publish with no designated provider = %v", err)
	}
	if u, _ := w.user(t, "alice"); !u.SignInPending {
		t.Fatal("a refused sign-in cleared the mark")
	}
	if _, err := w.db.ExternalSubjects().Subject(ctx, corp.String(), "alice"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a refused sign-in bound a subject: %v", err)
	}
	w.logins.Designated = corp
	p, err := w.pub.Publish(ctx, assertion("alice"))
	if err != nil || p.Name != "alice" {
		t.Fatalf("Publish through the designated provider = %+v, %v", p, err)
	}
	if u, _ := w.user(t, "alice"); u.SignInPending {
		t.Fatal("the designated provider's sign-in left the user pending")
	}
	if got, err := w.db.ExternalSubjects().Subject(ctx, corp.String(), "alice"); err != nil || got != "subject-alice" {
		t.Fatalf("subject after the first sign-in = %q, %v", got, err)
	}
}

// TestUnitLoginsRefusals: Login refuses what no provider vouches for, now.
func TestUnitLoginsRefusals(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	p := provider()
	w.src.put(p)
	for name, a := range map[string]func() (string, error){
		"unknown provider": func() (string, error) {
			a := assertion("alice")
			a.Provider.Name = "other"
			n, _, err := w.logins.Login(ctx, a)
			return n, err
		},
		"stale revision": func() (string, error) {
			a := assertion("alice")
			a.Revision = "r0"
			n, _, err := w.logins.Login(ctx, a)
			return n, err
		},
		"empty name":   func() (string, error) { n, _, err := w.logins.Login(ctx, assertion("")); return n, err },
		"path in name": func() (string, error) { n, _, err := w.logins.Login(ctx, assertion("a/b")); return n, err },
		"padded name":  func() (string, error) { n, _, err := w.logins.Login(ctx, assertion(" alice")); return n, err },
		"control":      func() (string, error) { n, _, err := w.logins.Login(ctx, assertion("al\x01ice")); return n, err },
		"unstable name": func() (string, error) {
			a := assertion("alice")
			a.UnstableName = true
			n, _, err := w.logins.Login(ctx, a)
			return n, err
		},
	} {
		if n, err := a(); !errors.Is(err, kernel.ErrBadCredentials) || n != "" {
			t.Errorf("%s: %q, %v", name, n, err)
		}
	}
	p.set(func(s *Settings) { s.Enabled = false })
	if _, _, err := w.logins.Login(ctx, assertion("alice")); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Errorf("a disabled provider: %v", err)
	}
	p.set(func(s *Settings) { s.Enabled = true })
	// Names fold; groups are kept as asserted only while the provider
	// syncs them.
	a := assertion("ALICE")
	a.Groups, a.GroupsRead = []string{"Ops"}, true
	name, login, err := w.logins.Login(ctx, a)
	if err != nil || name != "alice" || login.Groups == nil || login.Groups.Names[0] != "Ops" ||
		login.Proof != Proof(corp, "r1", "alice") || login.Known || login.Email != "ALICE@idp.example" {
		t.Fatalf("Login = %q, %+v, %v", name, login, err)
	}
	p.set(func(s *Settings) { s.SyncGroups = false })
	if _, login, err := w.logins.Login(ctx, a); err != nil || login.Groups != nil {
		t.Fatalf("Login without SyncGroups = %+v, %v", login, err)
	}
	a.GroupsRead = false
	p.set(func(s *Settings) { s.SyncGroups = true })
	if _, login, err := w.logins.Login(ctx, a); err != nil || login.Groups != nil {
		t.Fatalf("Login without GroupsRead = %+v, %v", login, err)
	}
	// Store failures are errors, not refusals.
	p.set(func(s *Settings) {})
	p.err = errRead
	if _, _, err := w.logins.Login(ctx, assertion("alice")); !errors.Is(err, errRead) {
		t.Errorf("unreadable settings: %v", err)
	}
	if _, err := w.logins.Current(ctx, "alice", Proof(corp, "r1", "alice")); !errors.Is(err, errRead) {
		t.Errorf("Current over unreadable settings: %v", err)
	}
	if _, err := w.logins.Enabled(ctx); !errors.Is(err, errRead) {
		t.Errorf("Enabled over unreadable settings: %v", err)
	}
	p.err = nil
	w.src.fail(errRead)
	if _, _, err := w.logins.Login(ctx, assertion("alice")); !errors.Is(err, errRead) {
		t.Errorf("a failing source: %v", err)
	}
	if _, err := w.logins.Current(ctx, "alice", Proof(corp, "r1", "alice")); !errors.Is(err, errRead) {
		t.Errorf("Current over a failing source: %v", err)
	}
	w.src.fail(nil)
	w.src.put(p, p)
	if _, err := w.logins.Current(ctx, "alice", Proof(corp, "r1", "alice")); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Errorf("Current under two same-named providers: %v", err)
	}
	// A publisher without an authenticator only counts providers.
	if _, err := (Publisher{Logins: w.logins}).Publish(ctx, assertion("alice")); !errors.Is(err, errNoAuthenticator) {
		t.Errorf("Publish without an authenticator: %v", err)
	}
}

// TestUnitLoginsSubjects: the first sign-in that stores or links a user
// records the provider's subject; another subject, or none, is refused
// afterwards, and a provider with no subjects records nothing (XR-03).
func TestUnitLoginsSubjects(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.src.put(provider())
	a := assertion("alice")
	if _, err := w.pub.Publish(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got, err := w.db.ExternalSubjects().Subject(ctx, "saml:corp", "alice"); err != nil || got != "subject-alice" {
		t.Fatalf("recorded %q, %v", got, err)
	}
	if _, err := w.pub.Publish(ctx, a); err != nil {
		t.Fatalf("the same subject: %v", err)
	}
	for _, subject := range []string{"subject-mallory", ""} {
		a.Subject = subject
		if _, err := w.pub.Publish(ctx, a); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Errorf("subject %q: %v", subject, err)
		}
	}
	// A linked internal user is bound too.
	w.addUser(t, model.User{Name: "bob", Realm: model.RealmInternal}, "pw")
	b := assertion("bob")
	b.Subject = ""
	if _, err := w.pub.Publish(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.ExternalSubjects().Subject(ctx, "saml:corp", "bob"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("no subject recorded something: %v", err)
	}
	b.Subject = "subject-bob"
	if _, err := w.pub.Publish(ctx, b); err != nil {
		t.Fatal(err)
	}
	b.Subject = "subject-other"
	if _, err := w.pub.Publish(ctx, b); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("a changed subject for a linked user: %v", err)
	}
}

// TestUnitPublishNoTransactionAroundProvider: the provider's settings are
// read for Login's check outside any transaction, and publication is
// exactly one transaction after it; nothing nests.
func TestUnitPublishNoTransactionAroundProvider(t *testing.T) {
	w := newWorld(t)
	p := provider()
	w.src.put(p)
	a := assertion("alice")
	a.Groups, a.GroupsRead = []string{"everyone"}, true
	if _, err := w.pub.Publish(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if len(p.reads) < 2 || p.reads[0] {
		t.Fatalf("settings reads in a transaction: %v", p.reads)
	}
	for i, in := range p.reads[1:] {
		if !in {
			t.Errorf("read %d after the check ran outside the transaction", i+1)
		}
	}
	if w.tx.runs != 1 || w.tx.nested != 0 {
		t.Fatalf("transactions %d, nested %d; want 1 and 0", w.tx.runs, w.tx.nested)
	}
}
