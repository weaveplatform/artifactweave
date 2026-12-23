package session

import (
	"context"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

type pageFixture struct {
	*fixture
	pages              *MFAPages
	begun, confirmed   []string
	confirmErr, begErr error
}

func pageSetup(t *testing.T) *pageFixture {
	t.Helper()
	f := &pageFixture{fixture: setup(t)}
	f.mfa.set("alice", MFAEnrol, "")
	f.pages = NewMFAPages(MFAPagesDeps{
		Authenticate: f.auth.Basic, Store: f.store, Guard: f.deps.Guard, Auth: f.auth, Eligible: f.deps.Eligible,
		Required: f.mfa.required, Now: f.deps.Now,
		Begin: func(ctx context.Context, user string) (string, string, error) {
			if ctx.Value(transactionKey{}) == true {
				t.Error("Begin inside the page's transaction")
			}
			f.begun = append(f.begun, user)
			return "otpauth://totp/artifactweave:" + user + "?secret=S", "S", f.begErr
		},
		Confirm: func(_ context.Context, user, code string) error {
			if f.confirmErr != nil {
				return f.confirmErr
			}
			if code != "123456" {
				return accessapi.ErrMFACode
			}
			f.confirmed = append(f.confirmed, user)
			return nil
		},
	})
	return f
}

// TestUnitMFAPages: the enrolment page signs in with the password alone,
// shows a secret once to a user who must enrol, and nothing to one already
// enrolled; its sessions are bounded, short-lived and bound to their CSRF
// value (research 44, XR-19).
func TestUnitMFAPages(t *testing.T) {
	ctx := context.Background()
	t.Run("rotates_on_login_and_code", func(t *testing.T) {
		f := pageSetup(t)
		first, err := f.pages.Login(ctx, "alice", "password")
		if err != nil {
			t.Fatal(err)
		}
		v, err := f.pages.Login(ctx, "alice", "password")
		if err != nil || v.Secret != "S" || v.URI == "" || v.Session == "" || v.CSRF == "" || v.Enrolled {
			t.Fatalf("Login = %+v, %v", v, err)
		}
		// Each sign-in gets new capabilities, and neither works with the
		// other's CSRF value.
		if v.Session == first.Session || v.CSRF == first.CSRF {
			t.Fatal("a second sign-in reused the page session")
		}
		if _, err := f.pages.Confirm(ctx, first.Session, v.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("crossed CSRF: %v", err)
		}
		if _, err := f.pages.Confirm(ctx, v.Session, "foreign", "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("foreign CSRF: %v", err)
		}
		if _, err := f.pages.Confirm(ctx, "foreign", v.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("foreign cookie: %v", err)
		}
		done, err := f.pages.Confirm(ctx, v.Session, v.CSRF, "123456")
		if err != nil || !done.Enrolled || done.Secret != "" || done.URI != "" || len(f.confirmed) != 1 {
			t.Fatalf("Confirm = %+v, %v", done, err)
		}
		// The code ends the session: its capabilities no longer work.
		if _, err := f.pages.Confirm(ctx, v.Session, v.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("second Confirm: %v", err)
		}
		if err := f.pages.Logout(v.Session, v.CSRF); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("Logout after the code: %v", err)
		}
	})
	t.Run("enrolled_gets_no_secret", func(t *testing.T) {
		f := pageSetup(t)
		f.mfa.set("alice", MFACode, "123456")
		v, err := f.pages.Login(ctx, "alice", "password")
		if err != nil || !v.Enrolled || v.Secret != "" || v.URI != "" || v.Session != "" || len(f.begun) != 0 {
			t.Fatalf("enrolled Login = %+v, %v", v, err)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		f := pageSetup(t)
		if _, err := f.pages.Login(ctx, "alice", "wrong"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("wrong password: %v", err)
		}
		f.mfa.set("alice", MFAOff, "")
		if _, err := f.pages.Login(ctx, "alice", "password"); !errors.Is(err, accessapi.ErrMFAOff) {
			t.Fatalf("MFA off: %v", err)
		}
		f.mfa.set("alice", MFAState(99), "")
		if _, err := f.pages.Login(ctx, "alice", "password"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("unknown state: %v", err)
		}
		f.mfa.set("alice", MFAEnrol, "")
		f.begErr = accessapi.ErrMFARealm
		if _, err := f.pages.Login(ctx, "alice", "password"); !errors.Is(err, accessapi.ErrMFARealm) {
			t.Fatalf("Begin refusal: %v", err)
		}
		f.begErr = nil
		f.guardErr = errTest
		if _, err := f.pages.Login(ctx, "alice", "password"); !errors.Is(err, errTest) {
			t.Fatalf("guard: %v", err)
		}
		f.guardErr = nil
		f.auth.currentErr = kernel.ErrBadCredentials
		if _, err := f.pages.Login(ctx, "alice", "password"); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("current identity: %v", err)
		}
		f.auth.currentErr = nil
		v, _ := f.pages.Login(ctx, "alice", "password")
		f.confirmErr = errTest
		if _, err := f.pages.Confirm(ctx, v.Session, v.CSRF, "123456"); !errors.Is(err, errTest) {
			t.Fatalf("store failure: %v", err)
		}
		if err := f.pages.Logout(v.Session, "foreign"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("logout with a foreign CSRF: %v", err)
		}
		if err := f.pages.Logout(v.Session, v.CSRF); err != nil {
			t.Fatal(err)
		}
		if err := f.pages.Logout(v.Session, v.CSRF); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("second logout: %v", err)
		}
	})
	t.Run("disable_ui_access_refused", func(t *testing.T) {
		f := pageSetup(t)
		f.eligibleErr = accessapi.ErrNativeLogin
		if _, err := f.pages.Login(ctx, "alice", "password"); !errors.Is(err, accessapi.ErrNativeLogin) || len(f.begun) != 0 {
			t.Fatalf("ineligible: %v, begun %v", err, f.begun)
		}
	})
	t.Run("transient_refused", func(t *testing.T) {
		f := pageSetup(t)
		f.auth.currentHook = nil
		p := NewMFAPages(MFAPagesDeps{
			Authenticate: func(context.Context, string, string) (kernel.Principal, error) {
				return kernel.Principal{Name: "t", Password: true, Identity: kernel.IdentityTransient}, nil
			},
			Store: f.store, Guard: f.deps.Guard, Auth: f.auth, Eligible: f.deps.Eligible, Required: f.mfa.required,
		})
		if _, err := p.Login(ctx, "t", "password"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("transient: %v", err)
		}
	})
	t.Run("fifth_wrong_ends_session", func(t *testing.T) {
		f := pageSetup(t)
		v, _ := f.pages.Login(ctx, "alice", "password")
		for i := range maxWrongCodes {
			if _, err := f.pages.Confirm(ctx, v.Session, v.CSRF, "000000"); !errors.Is(err, accessapi.ErrMFACode) {
				t.Fatalf("wrong code %d: %v", i+1, err)
			}
		}
		if _, err := f.pages.Confirm(ctx, v.Session, v.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("the session survived the fifth wrong code: %v", err)
		}
	})
	t.Run("lifetime", func(t *testing.T) {
		f := pageSetup(t)
		v, _ := f.pages.Login(ctx, "alice", "password")
		f.now = f.now.Add(enrolmentLifetime)
		if _, err := f.pages.Confirm(ctx, v.Session, v.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("expired session: %v", err)
		}
	})
	t.Run("bound", func(t *testing.T) {
		f := pageSetup(t)
		for range maxEnrolments {
			if _, err := f.pages.Login(ctx, "alice", "password"); err != nil {
				t.Fatal(err)
			}
		}
		begun := len(f.begun)
		if _, err := f.pages.Login(ctx, "alice", "password"); !errors.Is(err, accessapi.ErrNativeCapacity) || len(f.begun) != begun {
			t.Fatalf("over the bound: %v (begun %d, was %d)", err, len(f.begun), begun)
		}
		// Expired sessions free their slots.
		f.now = f.now.Add(enrolmentLifetime + time.Second)
		if _, err := f.pages.Login(ctx, "alice", "password"); err != nil {
			t.Fatalf("after expiry: %v", err)
		}
	})
	t.Run("unbound_policy_fails_closed", func(t *testing.T) {
		f := pageSetup(t)
		p := NewMFAPages(MFAPagesDeps{
			Authenticate: f.auth.Basic, Store: f.store, Guard: f.deps.Guard, Auth: f.auth, Eligible: f.deps.Eligible,
		})
		if _, err := p.Login(ctx, "alice", "password"); !errors.Is(err, errMFAPageUnbound) {
			t.Fatalf("unbound Required: %v", err)
		}
		q := NewMFAPages(MFAPagesDeps{
			Authenticate: f.auth.Basic, Store: f.store, Guard: f.deps.Guard, Auth: f.auth, Eligible: f.deps.Eligible,
			Required: f.mfa.required,
		})
		if _, err := q.Login(ctx, "alice", "password"); !errors.Is(err, errMFAPageUnbound) {
			t.Fatalf("unbound Begin: %v", err)
		}
		if err := q.d.Confirm(ctx, "alice", "1"); !errors.Is(err, errMFAPageUnbound) {
			t.Fatalf("unbound Confirm: %v", err)
		}
	})
}
