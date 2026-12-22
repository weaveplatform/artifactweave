package authn

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// wantMFARefusal asserts 7.161.26's 403 for a password while MFA is on
// (research 44, XR-22).
func wantMFARefusal(t *testing.T, p kernel.Principal, err error) {
	t.Helper()
	var e *apierror.Error
	if !errors.Is(err, ErrMFARequired) || !errors.As(err, &e) || e.Status != http.StatusForbidden ||
		e.Message != "When multi-factor authentication is enabled only bearer token is accepted" || p.Name != "" {
		t.Fatalf("got %+v, %v; want the MFA refusal", p, err)
	}
}

// TestUnitMFABlocksPasswordCredentials: while MFA is on, every password that
// verifies is refused with the 403, whichever source verified it, unless the
// approval page's own marker is set; a wrong password still answers 401 and
// a token still works (research 44, XR-22).
func TestUnitMFABlocksPasswordCredentials(t *testing.T) {
	internal := func(t *testing.T) (*Authenticator, *inmem.Store) {
		t.Helper()
		db := inmem.New()
		a, _ := newAuth(t, db, Options{MFA: true})
		addUser(t, db, model.User{Name: "alice", Realm: model.RealmInternal}, "pw")
		return a, db
	}
	t.Run("internal", func(t *testing.T) {
		a, db := internal(t)
		if err := db.Settings().Put(t.Context(), settings.SettingUserLockPolicy, model.UserLockPolicy{Enabled: true, LoginAttempts: 1}); err != nil {
			t.Fatal(err)
		}
		p, err := a.Basic(t.Context(), "ALICE", "pw")
		wantMFARefusal(t, p, err)
		// The password was right: nothing counts toward the lock.
		if u, _ := db.Users().Get(t.Context(), "alice"); u.FailedLogins != 0 || u.Status == model.UserLocked {
			t.Fatalf("the refusal counted: %+v", u)
		}
		if _, err := a.Basic(t.Context(), "alice", "wrong"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("a wrong password: %v, want 401", err)
		}
		if !a.MFAEnabled() {
			t.Fatal("MFAEnabled must report Options.MFA")
		}
	})
	t.Run("cached", func(t *testing.T) {
		a, _ := internal(t)
		// The approval page's sign-in fills the cache; a later request with
		// the cached password is still refused.
		if _, err := a.Basic(WithApprovalLogin(t.Context()), "alice", "pw"); err != nil {
			t.Fatal(err)
		}
		p, err := a.Basic(t.Context(), "alice", "pw")
		wantMFARefusal(t, p, err)
	})
	t.Run("expired", func(t *testing.T) {
		db := inmem.New()
		a, _ := newAuth(t, db, Options{MFA: true})
		addUser(t, db, model.User{Name: "alice", PasswordExpired: true}, "pw")
		p, err := a.Basic(t.Context(), "alice", "pw")
		wantMFARefusal(t, p, err)
	})
	t.Run("directory", func(t *testing.T) {
		w := newDirectoryWorld(t)
		a, _ := newAuth(t, w.db, Options{
			Directory: w.dir, Tx: w.db, Guard: w.db.Projects().Guard, Groups: w.db.Groups(), MFA: true,
		})
		// A stored internal user whose password the directory verifies, and
		// a user the directory creates, are refused alike.
		addUser(t, w.db, model.User{Name: "bob", Realm: model.RealmInternal}, "")
		for _, name := range []string{"bob", "alice"} {
			p, err := a.Basic(t.Context(), name, "ldap-pw")
			wantMFARefusal(t, p, err)
		}
		if _, ok := w.user(t, "alice"); !ok {
			t.Fatal("the directory login was not published before the refusal")
		}
	})
	t.Run("external_passwords", func(t *testing.T) {
		hook := &fakePasswords{}
		w := newExternalWorld(t, Options{ExternalPasswords: hook, MFA: true})
		hook.login = w.login
		w.ext.current.Realm = model.RealmCrowd
		p, err := w.a.Basic(t.Context(), "carol", "crowd-pw")
		wantMFARefusal(t, p, err)
		// The Crowd sign-in through the approval marker still publishes.
		p, err = w.a.Basic(WithApprovalLogin(t.Context()), "carol", "crowd-pw")
		if err != nil || p.Name != "carol" || p.Realm != model.RealmCrowd {
			t.Fatalf("marked Crowd sign-in = %+v, %v", p, err)
		}
	})
	t.Run("encrypted", func(t *testing.T) {
		a, db := internal(t)
		v := fakeVerifier{"enc": {
			ID: "enc", Subject: "jfac@x/users/alice", Scope: kernel.UserScope(), Purpose: model.TokenPurposeEncryptedPassword,
		}, "tok": {ID: "tok", Subject: "jfac@x/users/alice", Scope: kernel.UserScope()}}
		a.tokens = v
		p, err := a.Token(t.Context(), "enc", "alice")
		wantMFARefusal(t, p, err)
		// An access token for the same user is unaffected.
		if p, err := a.Token(t.Context(), "tok", "alice"); err != nil || p.Name != "alice" {
			t.Fatalf("access token = %+v, %v", p, err)
		}
		// Current rechecks an encrypted password the same way.
		if err := db.Tokens().Create(t.Context(), v["enc"]); err != nil {
			t.Fatal(err)
		}
		p, err = a.Current(t.Context(), kernel.Principal{Name: "alice", TokenID: "enc"}, db.Tokens())
		wantMFARefusal(t, p, err)
	})
	t.Run("ui_request_without_marker", func(t *testing.T) {
		// WithUIRequest is client-controlled (a header or a path), so it
		// must never stand in for the approval marker.
		a, _ := internal(t)
		p, err := a.Basic(WithUIRequest(t.Context()), "alice", "pw")
		wantMFARefusal(t, p, err)
	})
	t.Run("approval_marker", func(t *testing.T) {
		a, _ := internal(t)
		p, err := a.Basic(WithApprovalLogin(WithUIRequest(t.Context())), "alice", "pw")
		if err != nil || p.Name != "alice" || !p.Password {
			t.Fatalf("Basic = %+v, %v", p, err)
		}
		// Without MFA the marker changes nothing either way.
		db := inmem.New()
		off, _ := newAuth(t, db, Options{})
		addUser(t, db, model.User{Name: "alice"}, "pw")
		if _, err := off.Basic(context.Background(), "alice", "pw"); err != nil {
			t.Fatalf("MFA off: %v", err)
		}
	})
}

// TestUnitRecordFailedCode: a wrong code counts toward the lock policy and
// the suspension as a wrong password does (research 44, XR-20).
func TestUnitRecordFailedCode(t *testing.T) {
	db := inmem.New()
	a, _ := newAuth(t, db, Options{MFA: true})
	addUser(t, db, model.User{Name: "alice"}, "pw")
	ctx := t.Context()
	if err := db.Settings().Put(ctx, settings.SettingUserLockPolicy, model.UserLockPolicy{Enabled: true, LoginAttempts: 2}); err != nil {
		t.Fatal(err)
	}
	a.RecordFailedCode(ctx, "ALICE")
	if u, _ := db.Users().Get(ctx, "alice"); u.FailedLogins != 1 {
		t.Fatalf("FailedLogins = %d", u.FailedLogins)
	}
	a.RecordFailedCode(ctx, "alice")
	if u, _ := db.Users().Get(ctx, "alice"); u.Status != model.UserLocked {
		t.Fatalf("status = %s, want locked", u.Status)
	}
}
