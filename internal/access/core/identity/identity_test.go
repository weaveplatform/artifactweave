package identity_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var cheap = authn.HashParams{MemoryKiB: 64, Time: 1, Threads: 1}

var clock = time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)

func newService(t *testing.T) (*identity.Service, *inmem.Store) {
	t.Helper()
	db := inmem.New()
	hash, err := authn.HashPasswordWith(cheap, "pw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authn.SeedHashed(
		context.Background(), db, repositories{db: db}, hash, clock,
	); err != nil {
		t.Fatal(err)
	}
	return &identity.Service{Store: db, Hash: cheap, Now: func() time.Time { return clock }}, db
}

func wantInvalid(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, identity.ErrInvalid) {
		t.Fatalf("%s: %v, want ErrInvalid", what, err)
	}
}

func newUser(name string, groups ...string) model.User {
	return model.User{
		Name:             name,
		Email:            name + "@example.com",
		ProfileUpdatable: true,
		Groups:           groups,
	}
}

func TestUnitPutUser(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.PutGroup(ctx, model.Group{Name: "joiners", AutoJoin: true}, nil)
	must(err)

	created, err := s.PutUser(ctx, newUser("ann", authn.ReadersGroup), "Ann-pass1")
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	ann, err := s.User(ctx, "ann")
	must(err)
	if !slices.Equal(ann.Groups, []string{"joiners", authn.ReadersGroup}) ||
		ann.Status != model.UserEnabled || ann.Realm != model.RealmInternal ||
		!ann.PasswordChanged.Equal(clock) || len(ann.PasswordHash) == 0 {
		t.Fatalf("created user: %+v", ann)
	}
	if ok, err := authn.CheckPassword(ann.PasswordHash, "Ann-pass1"); err != nil || !ok {
		t.Fatalf("the stored hash does not verify: %v %v", ok, err)
	}

	// A replacement keeps server-owned state and the old hash when the
	// user's password is disabled.
	_, err = db.Users().RecordFailedLogin(ctx, "ann", 0)
	must(err)
	repl := newUser("ann")
	repl.Email, repl.InternalPasswordDisabled = "new@example.com", true
	created, err = s.PutUser(ctx, repl, "")
	if err != nil || created {
		t.Fatalf("replace: %v %v", created, err)
	}
	got, err := s.User(ctx, "ann")
	must(err)
	if got.Email != "new@example.com" || len(got.Groups) != 0 || got.FailedLogins != 1 ||
		!got.Created.Equal(ann.Created) || !slices.Equal(got.PasswordHash, ann.PasswordHash) {
		t.Fatalf("replaced user: %+v", got)
	}

	for what, put := range map[string]func() error{
		"no email":      func() error { _, err := s.PutUser(ctx, model.User{Name: "x"}, "pw"); return err },
		"no password":   func() error { _, err := s.PutUser(ctx, newUser("x"), ""); return err },
		"bad name":      func() error { _, err := s.PutUser(ctx, newUser("a/b"), "pw"); return err },
		"unknown group": func() error { _, err := s.PutUser(ctx, newUser("x", "nope"), "pw"); return err },
	} {
		wantInvalid(t, what, put())
	}
}

// TestUnitPutUserKeepsMFA: a legacy replace (a Terraform artifactory_user
// apply) keeps the recorded MFA status and the enrolment; a written status is
// never taken, and a new user starts at NONE.
func TestUnitPutUserKeepsMFA(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	in := newUser("ann")
	in.MFA = model.MFAVerify
	if _, err := s.PutUser(ctx, in, "Ann-pass1"); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.User(ctx, "ann"); u.MFA != model.MFANone {
		t.Fatalf("created with %q, want NONE", u.MFA)
	}
	u, _ := db.Users().Get(ctx, "ann")
	u.MFA = model.MFAVerify
	if err := db.Users().Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	if err := db.MFA().Put(ctx, model.MFAEnrolment{User: "ann", Secret: []byte("k"), Confirmed: true, LastStep: 3}); err != nil {
		t.Fatal(err)
	}
	repl := newUser("ann")
	repl.MFA = model.MFANone
	if _, err := s.PutUser(ctx, repl, "Ann-pass2"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.User(ctx, "ann"); got.MFA != model.MFAVerify {
		t.Fatalf("replaced user MFA = %q, want VERIFY", got.MFA)
	}
	if e, err := db.MFA().Get(ctx, "ann"); err != nil || !e.Confirmed || e.LastStep != 3 {
		t.Fatalf("enrolment after replace = %+v, %v", e, err)
	}
}

// TestUnitUserWritesKeepSignInPending: the sign-in mark is stored as
// CreateUser is given it and no later write through the service sets or
// clears it (P22 owner decisions 47, 50 and 54). A replacement that cleared
// it would release a provisioned user to every provider; one that set it
// would lock a working user out.
func TestUnitUserWritesKeepSignInPending(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	marked := newUser("pending")
	marked.InternalPasswordDisabled, marked.SignInPending = true, true
	if err := s.CreateUser(ctx, marked, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUser(ctx, newUser("plain"), "Plain-pass1"); err != nil {
		t.Fatal(err)
	}
	// A legacy PUT that creates never marks, whatever the caller built.
	if created, err := s.PutUser(ctx, newUser("put"), "Put-pass1"); err != nil || !created {
		t.Fatal(created, err)
	}
	want := map[string]bool{"pending": true, "plain": false, "put": false}
	check := func(after string) {
		t.Helper()
		for name, pending := range want {
			u, err := db.Users().Get(ctx, name)
			if err != nil || u.SignInPending != pending {
				t.Fatalf("after %s: %s SignInPending = %v, %v; want %v", after, name, u.SignInPending, err, pending)
			}
		}
	}
	check("create")
	email, group := "new@example.com", []string{}
	for name := range want {
		// Each replacement asks for the opposite of what is stored.
		repl := newUser(name)
		repl.InternalPasswordDisabled, repl.SignInPending = true, !want[name]
		if created, err := s.PutUser(ctx, repl, ""); err != nil || created {
			t.Fatal(name, created, err)
		}
		check("PutUser")
		if err := s.PatchUser(ctx, name, identity.UserPatch{Email: &email, Groups: &group}); err != nil {
			t.Fatal(name, err)
		}
		check("PatchUser")
		if _, err := s.UpdateUserGroups(ctx, name, nil, []string{"nothing"}); err != nil {
			t.Fatal(name, err)
		}
		check("UpdateUserGroups")
		for _, active := range []bool{false, true} {
			if changed, err := s.SetUserActive(ctx, name, active); err != nil || !changed {
				t.Fatal(name, active, changed, err)
			}
		}
		check("SetUserActive")
		if _, err := s.ExpirePasswords(ctx, []string{name}); err != nil {
			t.Fatal(name, err)
		}
		if err := s.UnexpirePassword(ctx, name); err != nil {
			t.Fatal(name, err)
		}
		check("ExpirePasswords and UnexpirePassword")
	}
}

// TestUnitUserWritesKeepExternalID: the identifier a SCIM client gave a user
// survives every write that does not name it, a legacy replacement included,
// whose document has no such field.
func TestUnitUserWritesKeepExternalID(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	if err := s.ProvisionUser(ctx, model.User{Name: "ann", Email: "ann@example.com", ExternalID: "ext-1"}); err != nil {
		t.Fatal(err)
	}
	check := func(after, want string) {
		t.Helper()
		if u, err := db.Users().Get(ctx, "ann"); err != nil || u.ExternalID != want {
			t.Fatalf("after %s: %q, %v; want %q", after, u.ExternalID, err, want)
		}
	}
	check("ProvisionUser", "ext-1")
	repl := newUser("ann")
	repl.InternalPasswordDisabled, repl.ExternalID = true, "another"
	if created, err := s.PutUser(ctx, repl, ""); err != nil || created {
		t.Fatal(created, err)
	}
	check("PutUser", "ext-1")
	email, external := "new@example.com", "ext-2"
	if err := s.PatchUser(ctx, "ann", identity.UserPatch{Email: &email}); err != nil {
		t.Fatal(err)
	}
	check("PatchUser of the email", "ext-1")
	if err := s.PatchUser(ctx, "ann", identity.UserPatch{ExternalID: &external}); err != nil {
		t.Fatal(err)
	}
	check("PatchUser", "ext-2")
}

func TestUnitPatchUser(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	if _, err := s.PutUser(ctx, newUser("ben"), "Ben-pass1"); err != nil {
		t.Fatal(err)
	}
	// A new password also clears an administrator's expiry.
	if _, err := s.ExpirePasswords(ctx, []string{"ben"}); err != nil {
		t.Fatal(err)
	}
	email, pw, admin := "b@example.org", "Ben-pass2", true
	groups := []string{authn.ReadersGroup}
	if err := s.PatchUser(ctx, "ben", identity.UserPatch{
		Email: &email, Password: &pw, Admin: &admin, Groups: &groups,
	}); err != nil {
		t.Fatal(err)
	}
	ben, err := s.User(ctx, "ben")
	if err != nil || ben.Email != email || !ben.Admin || ben.PasswordExpired ||
		!slices.Equal(ben.Groups, groups) {
		t.Fatalf("patched: %+v %v", ben, err)
	}
	empty := ""
	wantInvalid(t, "empty email", s.PatchUser(ctx, "ben", identity.UserPatch{Email: &empty}))
	wantInvalid(t, "empty password", s.PatchUser(ctx, "ben", identity.UserPatch{Password: &empty}))
	nope := []string{"nope"}
	wantInvalid(t, "unknown group", s.PatchUser(ctx, "ben", identity.UserPatch{Groups: &nope}))
	if err := s.PatchUser(
		ctx,
		"nobody",
		identity.UserPatch{},
	); !errors.Is(
		err,
		kernel.ErrNotFound,
	) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestUnitLastAdminAndDeletion(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	no := false
	wantInvalid(
		t,
		"demote the last admin",
		s.PatchUser(ctx, authn.AdminUser, identity.UserPatch{Admin: &no}),
	)
	wantInvalid(t, "delete admin", s.DeleteUser(ctx, authn.AdminUser))
	wantInvalid(t, "delete anonymous", s.DeleteUser(ctx, kernel.AnonymousUser))

	boss := newUser("boss")
	boss.Admin = true
	if _, err := s.PutUser(ctx, boss, "Boss-pass1"); err != nil {
		t.Fatal(err)
	}
	// With two admins, either may be demoted, but not both.
	boss.Admin = false
	if _, err := s.PutUser(ctx, boss, "Boss-pass1"); err != nil {
		t.Fatalf("demoting one of two admins: %v", err)
	}
	boss.Admin = true
	if _, err := s.PutUser(ctx, boss, "Boss-pass1"); err != nil {
		t.Fatal(err)
	}

	// Deleting a user revokes its tokens and nobody else's.
	for _, tok := range []model.Token{
		{ID: "t1", Subject: "jfac@svc/users/boss"},
		{ID: "t2", Subject: "jfac@svc/users/admin"},
	} {
		if err := db.Tokens().Create(ctx, tok); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteUser(ctx, "boss"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Tokens().Get(ctx, "t1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("boss's token survived: %v", err)
	}
	if _, err := db.Tokens().Get(ctx, "t2"); err != nil {
		t.Fatalf("admin's token was revoked: %v", err)
	}
	if err := s.DeleteUser(ctx, "boss"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("deleting twice: %v", err)
	}
	users, err := s.Users(ctx)
	if err != nil || len(users) != 2 {
		t.Fatalf("users: %v %v", users, err)
	}
}

func TestUnitGroups(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	if _, err := s.PutUser(ctx, newUser("cat"), "Cat-pass1"); err != nil {
		t.Fatal(err)
	}
	members := []string{"cat", "cat"}
	created, err := s.PutGroup(ctx, model.Group{Name: "devs", Description: "d"}, &members)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	// A replacement without members keeps them.
	created, err = s.PutGroup(
		ctx,
		model.Group{Name: "devs", Description: "e", AdminPrivileges: true},
		nil,
	)
	if err != nil || created {
		t.Fatalf("replace: %v %v", created, err)
	}
	g, err := s.Group(ctx, "devs")
	if err != nil || g.Description != "e" || !g.AdminPrivileges ||
		!slices.Equal(g.Members, []string{"cat"}) {
		t.Fatalf("replaced: %+v %v", g, err)
	}
	desc, none := "f", []string{}
	if err := s.PatchGroup(
		ctx,
		"devs",
		identity.GroupPatch{Description: &desc, Members: &none},
	); err != nil {
		t.Fatal(err)
	}
	if g, err := s.Group(ctx, "devs"); err != nil || g.Description != "f" || len(g.Members) != 0 {
		t.Fatalf("patched: %+v %v", g, err)
	}
	ghost := []string{"ghost"}
	wantInvalid(
		t,
		"unknown member",
		s.PatchGroup(ctx, "devs", identity.GroupPatch{Members: &ghost}),
	)
	_, err = s.PutGroup(ctx, model.Group{Name: "devs"}, &ghost)
	wantInvalid(t, "unknown member on put", err)
	_, err = s.PutGroup(ctx, model.Group{Name: ""}, nil)
	wantInvalid(t, "no name", err)
	if err := s.PatchGroup(
		ctx,
		"nobody",
		identity.GroupPatch{},
	); !errors.Is(
		err,
		kernel.ErrNotFound,
	) {
		t.Fatalf("unknown group: %v", err)
	}
	if err := s.DeleteGroup(ctx, "devs"); err != nil {
		t.Fatal(err)
	}
	// The seeded readers group goes like any other, and its grant with it.
	if err := s.DeleteGroup(ctx, authn.ReadersGroup); err != nil {
		t.Fatalf("delete readers: %v", err)
	}
	groups, err := s.Groups(ctx)
	if err != nil || len(groups) != 0 {
		t.Fatalf("groups: %v %v", groups, err)
	}
	anything, err := db.Permissions().Get(ctx, authn.AnythingPermission)
	if err != nil || len(anything.Resources[api.ResourceArtifact].Actions.Groups) != 0 {
		t.Fatalf("Anything after deleting readers: %+v %v", anything, err)
	}
	if err := s.DeleteGroup(ctx, "devs"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("delete an unknown group: %v", err)
	}
}

func TestUnitLocksAndExpiry(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	if _, err := s.PutUser(ctx, newUser("dan"), "Dan-pass1"); err != nil {
		t.Fatal(err)
	}
	unknown, err := s.ExpirePasswords(ctx, []string{"dan", "ghost", "dan"})
	if err != nil || !slices.Equal(unknown, []string{"ghost"}) {
		t.Fatalf("expire: %v %v", unknown, err)
	}
	if dan, _ := s.User(ctx, "dan"); !dan.PasswordExpired {
		t.Fatal("dan's password was not expired")
	}
	if err := s.UnexpirePassword(ctx, "dan"); err != nil {
		t.Fatal(err)
	}
	if dan, _ := s.User(ctx, "dan"); dan.PasswordExpired || !dan.PasswordChanged.Equal(clock) {
		t.Fatalf("unexpired: %+v", dan)
	}
	if err := s.UnexpirePassword(ctx, "ghost"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unexpire an unknown user: %v", err)
	}

	if _, err := db.Users().RecordFailedLogin(ctx, "dan", 1); err != nil {
		t.Fatal(err)
	}
	if locked, err := s.Locked(ctx); err != nil || !slices.Equal(locked, []string{"dan"}) {
		t.Fatalf("locked: %v %v", locked, err)
	}
	wantInvalid(t, "unlock nobody", s.Unlock(ctx, nil))
	if err := s.Unlock(ctx, []string{"dan"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Users().RecordFailedLogin(ctx, "dan", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlockAll(ctx); err != nil {
		t.Fatal(err)
	}
	if locked, _ := s.Locked(ctx); len(locked) != 0 {
		t.Fatalf("still locked: %v", locked)
	}
}

func TestUnitPolicies(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	lock, err := s.LockPolicy(ctx)
	if err != nil || lock.Enabled || lock.LoginAttempts != authn.DefaultLoginAttempts {
		t.Fatalf("default lock policy: %+v %v", lock, err)
	}
	if err := s.SetLockPolicy(ctx, model.UserLockPolicy{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if lock, _ := s.LockPolicy(
		ctx,
	); !lock.Enabled ||
		lock.LoginAttempts != authn.DefaultLoginAttempts {
		t.Fatalf("a zero limit takes the default: %+v", lock)
	}
	wantInvalid(
		t,
		"a negative limit",
		s.SetLockPolicy(ctx, model.UserLockPolicy{LoginAttempts: -1}),
	)
	// Disabling the policy unlocks everyone.
	if _, err := db.Users().RecordFailedLogin(ctx, authn.AdminUser, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLockPolicy(ctx, model.UserLockPolicy{}); err != nil {
		t.Fatal(err)
	}
	if locked, _ := s.Locked(ctx); len(locked) != 0 {
		t.Fatalf("disabling the policy kept locks: %v", locked)
	}

	exp, err := s.ExpirationPolicy(ctx)
	if err != nil || exp.Enabled || exp.MaxAgeDays != authn.DefaultPasswordMaxAgeDays ||
		!exp.NotifyByEmail {
		t.Fatalf("default expiration policy: %+v %v", exp, err)
	}
	stored, err := s.SetExpirationPolicy(
		ctx,
		model.PasswordExpirationPolicy{Enabled: true, MaxAgeDays: 30},
	)
	if err != nil || stored.MaxAgeDays != 30 {
		t.Fatalf("set: %+v %v", stored, err)
	}
	_, err = s.SetExpirationPolicy(ctx, model.PasswordExpirationPolicy{})
	wantInvalid(t, "a zero age", err)
}

// TestUnitAccessLockPolicy: the Access policy reads and writes the lock and
// expiration policies, keeps their limits while it turns them off, and
// stores the rest beside them.
func TestUnitAccessLockPolicy(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	got, err := s.AccessLockPolicy(ctx)
	if err != nil ||
		got != (identity.AccessLockPolicy{AccessLockSettings: model.DefaultAccessLockSettings()}) {
		t.Fatalf("defaults: %+v %v", got, err)
	}
	want := identity.AccessLockPolicy{
		Attempts:           3,
		PasswordExpiryDays: 30,
		AccessLockSettings: model.AccessLockSettings{
			SecondsToUnlock:        60,
			AdminPasswordExpirable: true,
		},
	}
	if stored, err := s.SetAccessLockPolicy(ctx, want); err != nil || stored != want {
		t.Fatalf("set: %+v %v", stored, err)
	}
	if got, _ := s.AccessLockPolicy(ctx); got != want {
		t.Fatalf("read back: %+v", got)
	}
	lock, _ := s.LockPolicy(ctx)
	expiry, _ := s.ExpirationPolicy(ctx)
	if !lock.Enabled || lock.LoginAttempts != 3 || !expiry.Enabled || expiry.MaxAgeDays != 30 {
		t.Fatalf("the Artifactory policies: %+v %+v", lock, expiry)
	}
	// 0 turns both off, keeps their limits, and unlocks everyone.
	if _, err := db.Users().RecordFailedLogin(ctx, authn.AdminUser, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAccessLockPolicy(ctx, identity.AccessLockPolicy{}); err != nil {
		t.Fatal(err)
	}
	lock, _ = s.LockPolicy(ctx)
	expiry, _ = s.ExpirationPolicy(ctx)
	if lock.Enabled || lock.LoginAttempts != 3 || expiry.Enabled || expiry.MaxAgeDays != 30 {
		t.Fatalf("turned off: %+v %+v", lock, expiry)
	}
	if locked, _ := s.Locked(ctx); len(locked) != 0 {
		t.Fatalf("turning locking off kept locks: %v", locked)
	}
	for name, p := range map[string]identity.AccessLockPolicy{
		"negative attempts": {Attempts: -1},
		"too many attempts": {Attempts: 101},
		"negative unlock":   {AccessLockSettings: model.AccessLockSettings{SecondsToUnlock: -1}},
		"negative expiry":   {PasswordExpiryDays: -1},
	} {
		_, err := s.SetAccessLockPolicy(ctx, p)
		wantInvalid(t, name, err)
	}
}

// TestUnitEncryptedPasswordFollowsThePassword: setting or expiring a password
// revokes that user's encrypted password and nothing else.
func TestUnitEncryptedPasswordFollowsThePassword(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)
	for _, n := range []string{"dan", "erin"} {
		if _, err := s.PutUser(ctx, newUser(n), "Pass-"+n+"1"); err != nil {
			t.Fatal(err)
		}
	}
	encrypted := func(id, sub string) {
		t.Helper()
		if err := db.Tokens().Create(ctx, model.Token{
			ID: id, Subject: sub, Purpose: model.TokenPurposeEncryptedPassword, Secret: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// More than a page of other users' encrypted passwords, so the
	// revocation reads every page.
	for i := range kernel.DefaultLimit {
		encrypted(fmt.Sprintf("ep-other-%03d", i), fmt.Sprintf("jfac@svc/users/other%03d", i))
	}
	encrypted("ep-bad", "nonsense")
	encrypted("ep-erin", "jfac@svc/users/erin")
	if err := db.Tokens().
		Create(ctx, model.Token{ID: "t-dan", Subject: "jfac@svc/users/dan"}); err != nil {
		t.Fatal(err)
	}
	exists := func(id string) bool {
		_, err := db.Tokens().Get(ctx, id)
		return err == nil
	}
	email := "dan@example.org"
	pw := "Pass-dan2"
	for what, change := range map[string]func() error{
		"patch": func() error { return s.PatchUser(ctx, "dan", identity.UserPatch{Password: &pw}) },
		"put":   func() error { _, err := s.PutUser(ctx, newUser("dan"), "Pass-dan3"); return err },
		"expire": func() error {
			_, err := s.ExpirePasswords(ctx, []string{"dan"})
			return err
		},
	} {
		encrypted("ep-dan", "jfac@svc/users/dan")
		// A change that leaves the password alone keeps it.
		if err := s.PatchUser(
			ctx,
			"dan",
			identity.UserPatch{Email: &email},
		); err != nil ||
			!exists("ep-dan") {
			t.Fatalf("%s: an email change revoked the encrypted password (%v)", what, err)
		}
		if err := change(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if exists("ep-dan") {
			t.Errorf("%s: dan's encrypted password survived", what)
		}
		for _, id := range []string{"ep-erin", "ep-bad", "t-dan", "ep-other-000", "ep-other-099"} {
			if !exists(id) {
				t.Errorf("%s: %s was revoked", what, id)
			}
		}
		if _, err := db.Tokens().Get(ctx, "ep-dan"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if _, err := s.ExpirePasswords(ctx, []string{"ghost"}); err != nil || !exists("ep-erin") {
		t.Fatalf("expiring nobody: %v", err)
	}
}

// TestUnitChangePassword covers the legacy change: the old password must
// verify, even expired; a wrong one counts towards the lock; the new one
// is typed twice and meets the policy.
func TestUnitChangePassword(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	if _, err := s.PutUser(ctx, newUser("dan"), "Dan-pass1"); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, "ghost", "x", "Ghost-1", "Ghost-1"); !errors.Is(
		err, kernel.ErrNotFound,
	) {
		t.Fatalf("an unknown user: %v", err)
	}
	wantInvalid(t, "a wrong old password", s.ChangePassword(ctx, "dan", "nope", "Dan-2", "Dan-2"))
	if dan, _ := s.User(ctx, "dan"); dan.FailedLogins != 0 {
		t.Fatalf("a failure counted with the lock policy off: %+v", dan)
	}
	wantInvalid(t, "a mismatch", s.ChangePassword(ctx, "dan", "Dan-pass1", "Dan-2", "Dan-3"))
	wantInvalid(t, "an empty password", s.ChangePassword(ctx, "dan", "Dan-pass1", "", ""))
	wantInvalid(t, "the policy", s.ChangePassword(ctx, "dan", "Dan-pass1", "dan", "dan"))
	wantInvalid(t, "the old password again",
		s.ChangePassword(ctx, "dan", "Dan-pass1", "Dan-pass1", "Dan-pass1"))

	// An expired password still proves the change, which clears the expiry.
	if _, err := s.ExpirePasswords(ctx, []string{"dan"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, "dan", "Dan-pass1", "Dan-pass2", "Dan-pass2"); err != nil {
		t.Fatalf("change an expired password: %v", err)
	}
	dan, err := s.User(ctx, "dan")
	if err != nil || dan.PasswordExpired || !dan.PasswordChanged.Equal(clock) {
		t.Fatalf("after the change: %+v %v", dan, err)
	}
	if ok, err := authn.CheckPassword(dan.PasswordHash, "Dan-pass2"); err != nil || !ok {
		t.Fatalf("the new password does not verify: %v", err)
	}

	// With the lock policy on, wrong old passwords lock the user, and a
	// locked user changes nothing.
	if err := s.SetLockPolicy(
		ctx, model.UserLockPolicy{Enabled: true, LoginAttempts: 2},
	); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		wantInvalid(t, "a guess", s.ChangePassword(ctx, "dan", "guess", "Dan-3", "Dan-3"))
	}
	if locked, _ := s.Locked(ctx); !slices.Equal(locked, []string{"dan"}) {
		t.Fatalf("locked: %v", locked)
	}
	wantInvalid(t, "a locked user", s.ChangePassword(ctx, "dan", "Dan-pass2", "Dan-3", "Dan-3"))

	// A user without an internal password has no old password to prove.
	sso := newUser("sso")
	sso.InternalPasswordDisabled = true
	if _, err := s.PutUser(ctx, sso, ""); err != nil {
		t.Fatal(err)
	}
	wantInvalid(t, "no internal password", s.ChangePassword(ctx, "sso", "", "Sso-1", "Sso-1"))
}

// TestUnitChangePasswordRaces covers what changes between the check of the old
// password and the write: a new password, or the user's removal.
func TestUnitChangePasswordRaces(t *testing.T) {
	ctx := context.Background()
	_, db := newService(t)
	r := &racing{Store: db}
	s := &identity.Service{Store: r, Hash: cheap, Now: func() time.Time { return clock }}
	if _, err := s.PutUser(ctx, newUser("dan"), "Dan-pass1"); err != nil {
		t.Fatal(err)
	}
	r.after = func() {
		if err := (&identity.Service{Store: db, Hash: cheap}).SetPassword(
			ctx, "dan", "Elsewhere-1",
		); err != nil {
			t.Fatal(err)
		}
	}
	wantInvalid(t, "a password changed meanwhile",
		s.ChangePassword(ctx, "dan", "Dan-pass1", "Dan-pass2", "Dan-pass2"))
	r.after = func() {
		if err := db.Users().Delete(ctx, "dan"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ChangePassword(
		ctx, "dan", "Elsewhere-1", "Dan-pass2", "Dan-pass2",
	); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a user deleted meanwhile: %v", err)
	}
}

// racing runs after once, straight after the next user read.
type racing struct {
	*inmem.Store
	after func()
}

func (r *racing) Users() port.UserStore { return racingUsers{r.Store.Users(), r} }

type racingUsers struct {
	port.UserStore
	r *racing
}

func (u racingUsers) Get(ctx context.Context, name string) (model.User, error) {
	got, err := u.UserStore.Get(ctx, name)
	if f := u.r.after; f != nil {
		u.r.after = nil
		f()
	}
	return got, err //nolint:wrapcheck // test double
}

func TestUnitCheckPasswordEncryption(t *testing.T) {
	for _, p := range []api.PasswordEncryption{
		api.EncryptionSupported, api.EncryptionRequired, api.EncryptionUnsupported,
	} {
		if err := identity.CheckPasswordEncryption(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []api.PasswordEncryption{"", "SUPPORTED", "sometimes"} {
		if err := identity.CheckPasswordEncryption(p); !errors.Is(err, identity.ErrInvalid) {
			t.Errorf("%q: %v", p, err)
		}
	}
}
