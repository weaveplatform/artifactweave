package authn

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

var samlCorp = accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: "corp"}

// fakeExternal answers as one provider whose current settings a test sets.
type fakeExternal struct {
	proof [32]byte
	// current is what Current answers for proof.
	current    ExternalLogin
	currentErr error
	disabled   bool
	enabledErr error
	enabled    int
	// subjects are the recorded subjects, by user name.
	subjects  map[string]string
	published []ExternalGroups
	// onPublish runs in PublishGroups, in the publication's transaction.
	onPublish func(ctx context.Context, name string) error
}

func (f *fakeExternal) Current(_ context.Context, _ string, proof [32]byte) (ExternalLogin, error) {
	if f.currentErr != nil {
		return ExternalLogin{}, f.currentErr
	}
	if proof != f.proof {
		return ExternalLogin{}, kernel.ErrBadCredentials
	}
	return f.current, nil
}

func (f *fakeExternal) Enabled(context.Context) (bool, error) {
	f.enabled++
	return !f.disabled, f.enabledErr
}

func (f *fakeExternal) PublishGroups(ctx context.Context, _ accessapi.ExternalProvider, name string, g ExternalGroups) error {
	f.published = append(f.published, g)
	if f.onPublish != nil {
		return f.onPublish(ctx, name)
	}
	return nil
}

func (f *fakeExternal) BindSubject(_ context.Context, _ accessapi.ExternalProvider, name, subject string) error {
	if f.subjects == nil {
		f.subjects = map[string]string{}
	}
	got, ok := f.subjects[name]
	switch {
	case !ok && subject != "":
		f.subjects[name] = subject
	case ok && got != subject:
		return kernel.ErrBadCredentials
	}
	return nil
}

type externalWorld struct {
	db    *inmem.Store
	ext   *fakeExternal
	a     *Authenticator
	clock *clock
	login ExternalLogin
}

func newExternalWorld(t *testing.T, o Options) externalWorld {
	t.Helper()
	db := inmem.New()
	ctx := t.Context()
	for _, g := range []model.Group{
		{Name: "everyone", AutoJoin: true}, {Name: "admins", AdminPrivileges: true}, {Name: "dev"},
	} {
		if err := db.Groups().Create(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	ext := &fakeExternal{proof: [32]byte{7}, current: ExternalLogin{
		Proof: [32]byte{7}, Provider: samlCorp, AutoCreate: true, ProfileUpdatable: true, Realm: model.RealmSAML,
	}}
	o.External, o.Tx, o.Guard, o.Groups = ext, db, db.Projects().Guard, db.Groups()
	a, c := newAuth(t, db, o)
	return externalWorld{db: db, ext: ext, a: a, clock: c, login: ExternalLogin{
		Proof: [32]byte{7}, Provider: samlCorp, Subject: "subject-1", Email: "alice@idp.example",
	}}
}

func (w externalWorld) user(t *testing.T, name string) (model.User, bool) {
	t.Helper()
	u, err := w.db.Users().Get(t.Context(), name)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.User{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return u, true
}

func TestUnitExternalNeedsPublication(t *testing.T) {
	db := inmem.New()
	for name, o := range map[string]Options{
		"no transaction": {External: &fakeExternal{}, Groups: db.Groups()},
		"no groups":      {External: &fakeExternal{}, Tx: db, Guard: db.Projects().Guard},
		"hook alone": {
			ExternalPasswords: &fakePasswords{}, Tx: db, Guard: db.Projects().Guard, Groups: db.Groups(),
		},
	} {
		if _, err := NewAuthenticator(db.Users(), db.Settings(), o); !errors.Is(err, errNoExternalPublication) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An authenticator without External publishes nothing.
	a, _ := newAuth(t, db, Options{})
	if _, err := a.PublishExternal(t.Context(), "alice", ExternalLogin{}); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Errorf("PublishExternal without External: %v", err)
	}
}

// TestUnitExternalAutoCreate: a first sign-in through an auto-create
// provider stores the user in the provider's realm, and the principal
// passes Current again.
func TestUnitExternalAutoCreate(t *testing.T) {
	w := newExternalWorld(t, Options{})
	ctx := t.Context()
	w.login.Groups = &ExternalGroups{Names: []string{"dev"}, Revision: [32]byte{9}}
	p, err := w.a.PublishExternal(ctx, "Alice", w.login)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "alice" || !p.Password || p.PasswordRevision != w.login.Proof || p.Identity != "" ||
		p.Realm != model.RealmSAML || !slices.Equal(p.Groups, []string{"everyone"}) {
		t.Fatalf("principal %+v", p)
	}
	u, ok := w.user(t, "alice")
	if !ok || u.Realm != model.RealmSAML || u.Email != "alice@idp.example" || !u.ProfileUpdatable ||
		u.Status != model.UserEnabled || u.MFA != model.MFANone || len(u.PasswordHash) != 0 || u.Admin ||
		!slices.Equal(u.Groups, []string{"everyone"}) || !u.Created.Equal(w.clock.t) ||
		!u.LastLoggedIn.Equal(w.clock.t) {
		t.Fatalf("stored user %+v", u)
	}
	if len(w.ext.published) != 1 || w.ext.subjects["alice"] != "subject-1" {
		t.Fatalf("groups %v, subjects %v", w.ext.published, w.ext.subjects)
	}
	again, err := w.a.Current(ctx, p, w.db.Tokens())
	if err != nil || again.Name != "alice" || again.PasswordRevision != p.PasswordRevision || again.Identity != "" {
		t.Fatalf("Current = %+v, %v", again, err)
	}
	// A later sign-in records the login and keeps the user as stored.
	w.clock.t = w.clock.t.Add(time.Hour)
	if _, err := w.a.PublishExternal(ctx, "alice", w.login); err != nil {
		t.Fatal(err)
	}
	if u, _ := w.user(t, "alice"); !u.LastLoggedIn.Equal(w.clock.t) || !u.Created.Equal(w.clock.t.Add(-time.Hour)) {
		t.Fatalf("after a second sign-in %+v", u)
	}
}

// TestUnitExternalTransient: with auto-create off, a sign-in acts in the
// auto-join groups only, stores nothing and publishes no groups.
func TestUnitExternalTransient(t *testing.T) {
	w := newExternalWorld(t, Options{})
	ctx := t.Context()
	w.ext.current.AutoCreate = false
	w.login.Groups = &ExternalGroups{Names: []string{"dev"}}
	p, err := w.a.PublishExternal(ctx, "bob", w.login)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "bob" || p.Identity != kernel.IdentityTransient || !slices.Equal(p.Groups, []string{"everyone"}) {
		t.Fatalf("principal %+v", p)
	}
	if _, ok := w.user(t, "bob"); ok {
		t.Fatal("a transient user was stored")
	}
	if len(w.ext.published) != 0 || len(w.ext.subjects) != 0 {
		t.Fatalf("a transient sign-in published %v, %v", w.ext.published, w.ext.subjects)
	}
	again, err := w.a.Current(ctx, p, w.db.Tokens())
	if err != nil || again.Identity != kernel.IdentityTransient || !slices.Equal(again.Groups, []string{"everyone"}) {
		t.Fatalf("Current = %+v, %v", again, err)
	}
	// Auto-creation turned on changes the provider's revision in
	// production; here the same proof with auto-create now on means the
	// user should have been stored, so the transient principal ends.
	w.ext.current.AutoCreate = true
	if _, err := w.a.Current(ctx, p, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("Current under auto-create: %v", err)
	}
}

// TestUnitExternalRefusals: an unusable account is refused after the
// provider answered, nothing is published, and the failed-login count does
// not move.
func TestUnitExternalRefusals(t *testing.T) {
	for _, c := range []struct {
		name   string
		status model.UserStatus
		want   error
	}{
		{"locked", model.UserLocked, kernel.ErrAccountLocked},
		{"disabled", model.UserDisabled, kernel.ErrBadCredentials},
		{"invited", model.UserInvited, kernel.ErrBadCredentials},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newExternalWorld(t, Options{})
			ctx := t.Context()
			addUser(t, w.db, model.User{
				Name: "alice", Realm: model.RealmSAML, Status: c.status, Email: "old@example.org", FailedLogins: 2,
			}, "")
			if _, err := w.a.PublishExternal(ctx, "alice", w.login); !errors.Is(err, c.want) {
				t.Fatalf("PublishExternal = %v, want %v", err, c.want)
			}
			u, _ := w.user(t, "alice")
			if u.FailedLogins != 2 || u.Email != "old@example.org" || !u.LastLoggedIn.IsZero() || u.Status != c.status {
				t.Fatalf("after the refusal %+v", u)
			}
			if len(w.ext.subjects) != 0 {
				t.Fatalf("subjects %v", w.ext.subjects)
			}
		})
	}
	t.Run("deleted_after_create", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		ctx := t.Context()
		p, err := w.a.PublishExternal(ctx, "alice", w.login)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.db.Users().Delete(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
		// The provider stores its users, so its principal ends with the user.
		if _, err := w.a.Current(ctx, p, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Current after the delete: %v", err)
		}
		// A sign-in checked while the user was stored is not undone by a
		// delete that raced it (XR-07).
		w.login.Known = true
		if _, err := w.a.PublishExternal(ctx, "alice", w.login); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("a sign-in raced by a delete: %v", err)
		}
		if _, ok := w.user(t, "alice"); ok {
			t.Fatal("the deleted user was created again")
		}
	})
	t.Run("provider_changed", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		ctx := t.Context()
		p, err := w.a.PublishExternal(ctx, "alice", w.login)
		if err != nil {
			t.Fatal(err)
		}
		// A changed revision gives another proof: the old one names nothing.
		w.ext.proof = [32]byte{8}
		if _, err := w.a.PublishExternal(ctx, "bob", w.login); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("a sign-in under a changed provider: %v", err)
		}
		if _, ok := w.user(t, "bob"); ok {
			t.Fatal("a changed provider stored a user")
		}
		if _, err := w.a.Current(ctx, p, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Current under a changed provider: %v", err)
		}
		// The provider's store failing is an error, not a refusal.
		w.ext.currentErr = errPublish
		if _, err := w.a.PublishExternal(ctx, "bob", w.login); !errors.Is(err, errPublish) {
			t.Fatalf("a failing provider read: %v", err)
		}
	})
	t.Run("publication_fails", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		w.login.Groups = &ExternalGroups{}
		w.ext.onPublish = func(context.Context, string) error { return errPublish }
		if _, err := w.a.PublishExternal(t.Context(), "alice", w.login); !errors.Is(err, errPublish) {
			t.Fatalf("PublishExternal = %v", err)
		}
		// The transaction rolled back: the user is not stored.
		if _, ok := w.user(t, "alice"); ok {
			t.Fatal("a failed publication stored its user")
		}
	})
}

// TestUnitExternalLinking: a sign-in links by folded name alone, keeps the
// stored user's realm, takes its email only as XR-05 says, and never signs
// in a stored administrator of another realm or a user by email.
func TestUnitExternalLinking(t *testing.T) {
	t.Run("internal_user_links", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		ctx := t.Context()
		addUser(t, w.db, model.User{Name: "alice", Realm: model.RealmInternal, Email: "alice@local", Groups: []string{"dev"}}, "pw")
		p, err := w.a.PublishExternal(ctx, "ALICE", w.login)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := w.user(t, "alice")
		if p.Name != "alice" || p.Realm != model.RealmInternal || u.Realm != model.RealmInternal ||
			u.Email != "alice@local" || len(u.PasswordHash) == 0 || !u.LastLoggedIn.Equal(w.clock.t) {
			t.Fatalf("principal %+v, user %+v", p, u)
		}
		if _, err := w.a.Current(ctx, p, w.db.Tokens()); err != nil {
			t.Fatalf("Current: %v", err)
		}
		// SAML's email attribute also refreshes an internal user.
		w.ext.current.InternalEmail = true
		if _, err := w.a.PublishExternal(ctx, "alice", w.login); err != nil {
			t.Fatal(err)
		}
		if u, _ := w.user(t, "alice"); u.Email != "alice@idp.example" {
			t.Fatalf("internal email under InternalEmail: %q", u.Email)
		}
		// An administrator who makes the linked user one ends its sign-in.
		u, _ = w.user(t, "alice")
		u.Admin = true
		if err := w.db.Users().Update(ctx, u); err != nil {
			t.Fatal(err)
		}
		if _, err := w.a.Current(ctx, p, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Current of a user made administrator: %v", err)
		}
	})
	t.Run("email_by_realm", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		ctx := t.Context()
		w.ext.current.InternalEmail = true
		addUser(t, w.db, model.User{Name: "sam", Realm: model.RealmSAML, Email: "old@idp"}, "")
		addUser(t, w.db, model.User{Name: "lee", Realm: model.RealmLDAP, Email: "lee@ldap"}, "")
		for _, name := range []string{"sam", "lee"} {
			if _, err := w.a.PublishExternal(ctx, name, w.login); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if u, _ := w.user(t, "sam"); u.Email != "alice@idp.example" {
			t.Errorf("own realm email %q", u.Email)
		}
		if u, _ := w.user(t, "lee"); u.Email != "lee@ldap" || u.Realm != model.RealmLDAP {
			t.Errorf("another realm's user %+v", u)
		}
		// An assertion with no email clears nothing.
		w.login.Email = ""
		if _, err := w.a.PublishExternal(ctx, "sam", w.login); err != nil {
			t.Fatal(err)
		}
		if u, _ := w.user(t, "sam"); u.Email != "alice@idp.example" {
			t.Errorf("no email cleared %q", u.Email)
		}
	})
	t.Run("administrators_of_other_realms", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		ctx := t.Context()
		addUser(t, w.db, model.User{Name: "root", Admin: true, Realm: model.RealmInternal, FailedLogins: 1}, "pw")
		addUser(t, w.db, model.User{Name: "legacy", Admin: true}, "pw")
		addUser(t, w.db, model.User{Name: "ldapadmin", Admin: true, Realm: model.RealmLDAP}, "")
		addUser(t, w.db, model.User{Name: "grouped", Realm: model.RealmInternal, Groups: []string{"admins"}}, "pw")
		for _, name := range []string{"root", "legacy", "ldapadmin", "grouped"} {
			before, _ := w.user(t, name)
			if _, err := w.a.PublishExternal(ctx, name, w.login); !errors.Is(err, kernel.ErrBadCredentials) {
				t.Errorf("%s: %v", name, err)
			}
			if after, _ := w.user(t, name); after.FailedLogins != before.FailedLogins || !after.LastLoggedIn.IsZero() {
				t.Errorf("%s changed: %+v", name, after)
			}
		}
		if len(w.ext.subjects) != 0 {
			t.Errorf("a refused link recorded subjects %v", w.ext.subjects)
		}
		// The provider's own administrators sign in.
		addUser(t, w.db, model.User{Name: "samladmin", Admin: true, Realm: model.RealmSAML}, "")
		if p, err := w.a.PublishExternal(ctx, "samladmin", w.login); err != nil || !p.Admin {
			t.Errorf("an administrator of the provider's realm: %+v, %v", p, err)
		}
	})
	t.Run("email_only_match", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		ctx := t.Context()
		addUser(t, w.db, model.User{Name: "alice", Email: "alice@idp.example", Realm: model.RealmInternal}, "pw")
		p, err := w.a.PublishExternal(ctx, "newname", w.login)
		if err != nil {
			t.Fatal(err)
		}
		if p.Name != "newname" {
			t.Fatalf("an email match signed in %q", p.Name)
		}
		u, _ := w.user(t, "newname")
		if u.Realm != model.RealmSAML || u.Email != "alice@idp.example" {
			t.Fatalf("created %+v", u)
		}
		if a, _ := w.user(t, "alice"); !a.LastLoggedIn.IsZero() || a.Realm != model.RealmInternal {
			t.Fatalf("alice was touched: %+v", a)
		}
		// Transient as well: the email names no one.
		w.ext.current.AutoCreate = false
		p, err = w.a.PublishExternal(ctx, "other", w.login)
		if err != nil || p.Name != "other" || p.Identity != kernel.IdentityTransient {
			t.Fatalf("transient %+v, %v", p, err)
		}
	})
	t.Run("changed_subject", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		ctx := t.Context()
		if _, err := w.a.PublishExternal(ctx, "alice", w.login); err != nil {
			t.Fatal(err)
		}
		w.login.Subject = "subject-2"
		if _, err := w.a.PublishExternal(ctx, "alice", w.login); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("a changed subject: %v", err)
		}
	})
}

// fakePasswords is a password-checking provider (Crowd), recording the
// order it was asked in.
type fakePasswords struct {
	login ExternalLogin
	err   error
	asked *[]string
}

func (f *fakePasswords) Login(context.Context, string, string) (ExternalLogin, error) {
	if f.asked != nil {
		*f.asked = append(*f.asked, "hook")
	}
	return f.login, f.err
}

// TestUnitExternalPasswordsHook: the hook is asked after LDAP, what it
// accepts is published, its refusal counts as a wrong password and its
// failure as an unreachable directory.
func TestUnitExternalPasswordsHook(t *testing.T) {
	setup := func(t *testing.T, dirErr, hookErr error) (externalWorld, *fakeDirectory, *[]string) {
		t.Helper()
		var asked []string
		dir := &fakeDirectory{loginErr: dirErr, beforePublish: func() { asked = append(asked, "ldap") }}
		hook := &fakePasswords{err: hookErr, asked: &asked}
		w := newExternalWorld(t, Options{Directory: dir, ExternalPasswords: hook})
		hook.login = w.login
		w.ext.current.Realm = model.RealmCrowd
		if err := w.db.Settings().Put(t.Context(), settings.SettingUserLockPolicy, model.UserLockPolicy{
			Enabled: true, LoginAttempts: 5,
		}); err != nil {
			t.Fatal(err)
		}
		addUser(t, w.db, model.User{Name: "carol", Realm: model.RealmInternal}, "internal-pw")
		return w, dir, &asked
	}
	failed := func(t *testing.T, w externalWorld) int {
		t.Helper()
		u, _ := w.user(t, "carol")
		return u.FailedLogins
	}
	t.Run("ldap_refuses_hook_accepts", func(t *testing.T) {
		w, _, asked := setup(t, kernel.ErrBadCredentials, nil)
		p, err := w.a.Basic(t.Context(), "carol", "crowd-pw")
		if err != nil || p.Name != "carol" || p.PasswordRevision != w.login.Proof {
			t.Fatalf("Basic = %+v, %v", p, err)
		}
		if !slices.Equal(*asked, []string{"ldap", "hook"}) {
			t.Fatalf("asked %v", *asked)
		}
		// A new name is created in the hook's realm.
		if _, err := w.a.Basic(t.Context(), "dave", "crowd-pw"); err != nil {
			t.Fatal(err)
		}
		if u, ok := w.user(t, "dave"); !ok || u.Realm != model.RealmCrowd {
			t.Fatalf("dave %+v", u)
		}
		if failed(t, w) != 0 {
			t.Fatal("an accepted password counted")
		}
	})
	t.Run("hook_refuses", func(t *testing.T) {
		w, _, _ := setup(t, kernel.ErrBadCredentials, kernel.ErrBadCredentials)
		if _, err := w.a.Basic(t.Context(), "carol", "wrong"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatal(err)
		}
		if got := failed(t, w); got != 1 {
			t.Fatalf("FailedLogins = %d, want 1", got)
		}
	})
	t.Run("hook_unreachable", func(t *testing.T) {
		w, _, _ := setup(t, ErrNoDirectory, errPublish)
		if _, err := w.a.Basic(t.Context(), "carol", "wrong"); !errors.Is(err, kernel.ErrBadCredentials) ||
			kernel.ErrBadCredentials.Status != 401 {
			t.Fatal(err)
		}
		if got := failed(t, w); got != 0 {
			t.Fatalf("FailedLogins = %d, want 0", got)
		}
		// LDAP's refusal outweighs the hook's failure, as connections do.
		w2, _, _ := setup(t, kernel.ErrBadCredentials, errPublish)
		if _, err := w2.a.Basic(t.Context(), "carol", "wrong"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatal(err)
		}
		if got := failed(t, w2); got != 1 {
			t.Fatalf("FailedLogins with LDAP refusing = %d, want 1", got)
		}
	})
	t.Run("neither_enabled", func(t *testing.T) {
		w, _, asked := setup(t, ErrNoDirectory, ErrNoDirectory)
		if p, err := w.a.Basic(t.Context(), "carol", "internal-pw"); err != nil || p.Name != "carol" {
			t.Fatalf("the internal password: %+v, %v", p, err)
		}
		if len(*asked) != 0 {
			t.Fatalf("a right internal password asked %v", *asked)
		}
		if _, err := w.a.Basic(t.Context(), "carol", "wrong"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatal(err)
		}
		if got := failed(t, w); got != 1 {
			t.Fatalf("FailedLogins = %d, want 1", got)
		}
		if !slices.Equal(*asked, []string{"ldap", "hook"}) {
			t.Fatalf("asked %v", *asked)
		}
	})
	t.Run("raced_delete", func(t *testing.T) {
		// carol is read before the hook is asked; deleted while it answers,
		// she is not created again.
		w, dir, _ := setup(t, kernel.ErrBadCredentials, nil)
		dir.beforePublish = func() {
			if err := w.db.Users().Delete(context.Background(), "carol"); err != nil {
				t.Error(err)
			}
		}
		if _, err := w.a.Basic(t.Context(), "carol", "crowd-pw"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Basic = %v", err)
		}
		if _, ok := w.user(t, "carol"); ok {
			t.Fatal("the deleted user was created again")
		}
	})
}

// TestUnitExternalInternalPasswordSwitch: the first force-on site
// (forceInternalPasswords, Basic's switch-off branch, internalPasswordsOn)
// counts registered external providers.
func TestUnitExternalInternalPasswordSwitch(t *testing.T) {
	off := func(t *testing.T, w externalWorld) {
		t.Helper()
		if err := w.db.Settings().Put(t.Context(), settings.SettingBasicAuthEnabled, false); err != nil {
			t.Fatal(err)
		}
		w.a.ForgetPolicies()
	}
	switchIs := func(t *testing.T, w externalWorld, want bool) {
		t.Helper()
		if on, err := BasicAuthEnabled(t.Context(), w.db.Settings()); err != nil || on != want {
			t.Fatalf("switch = %v, %v; want %v", on, err, want)
		}
	}
	t.Run("external_enabled", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		addUser(t, w.db, model.User{Name: "admin", Admin: true}, "pw")
		local, err := w.a.Basic(t.Context(), "admin", "pw")
		if err != nil {
			t.Fatal(err)
		}
		off(t, w)
		if _, err := w.a.Basic(t.Context(), "admin", "pw"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("an internal password with only a provider enabled: %v", err)
		}
		switchIs(t, w, false)
		if _, err := w.a.Current(t.Context(), local, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("Current of an internal password: %v", err)
		}
		switchIs(t, w, false)
		if on, err := w.a.forceInternalPasswords(t.Context()); err != nil || on {
			t.Fatalf("forceInternalPasswords = %v, %v", on, err)
		}
		switchIs(t, w, false)
	})
	t.Run("none_enabled", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		w.ext.disabled = true
		addUser(t, w.db, model.User{Name: "admin", Admin: true}, "pw")
		off(t, w)
		if p, err := w.a.Basic(t.Context(), "admin", "pw"); err != nil || p.Name != "admin" {
			t.Fatalf("Basic = %+v, %v", p, err)
		}
		switchIs(t, w, true)
	})
	t.Run("unreadable", func(t *testing.T) {
		w := newExternalWorld(t, Options{})
		w.ext.enabledErr = errPublish
		addUser(t, w.db, model.User{Name: "admin", Admin: true}, "pw")
		off(t, w)
		if _, err := w.a.Basic(t.Context(), "admin", "pw"); !errors.Is(err, ErrBasicAuthDisabled) {
			t.Fatalf("Basic = %v", err)
		}
		switchIs(t, w, false)
		if _, err := w.a.forceInternalPasswords(t.Context()); !errors.Is(err, errPublish) {
			t.Fatalf("forceInternalPasswords = %v", err)
		}
		switchIs(t, w, false)
	})
}
