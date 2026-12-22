package session

import (
	"context"
	"errors"
	"sync"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// testMFA is the fake MFA policy: the state of each user, the one code that
// verifies for each, used once, and the calls it saw.
type testMFA struct {
	mu       sync.Mutex
	state    map[string]MFAState
	codes    map[string]string
	used     map[string]bool
	err      error
	verifies int
	// onVerify runs inside verify, after the code is checked.
	onVerify func()
}

func (m *testMFA) required(ctx context.Context, p kernel.Principal) (MFAState, error) {
	if ctx.Value(transactionKey{}) != true {
		panic("MFA policy outside transaction")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return MFAOff, m.err
	}
	return m.state[p.Name], nil
}

func (m *testMFA) verify(ctx context.Context, user, code string) (bool, error) {
	if ctx.Value(transactionKey{}) == true {
		panic("code verified inside a transaction")
	}
	m.mu.Lock()
	m.verifies++
	ok := code != "" && m.codes[user] == code && !m.used[user+code]
	if ok {
		m.used[user+code] = true
	}
	hook := m.onVerify
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	return ok, nil
}

func (m *testMFA) set(user string, state MFAState, code string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		m.state, m.codes, m.used = map[string]MFAState{}, map[string]string{}, map[string]bool{}
	}
	m.state[user], m.codes[user] = state, code
}

func (m *testMFA) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.verifies
}

// signIn opens the page and submits name's password, returning the page.
func signIn(t *testing.T, f *fixture, browser, name string) accessapi.NativePage {
	t.Helper()
	p, err := f.s.Open(t.Context(), browser, "", "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.s.Login(t.Context(), browser, p.Session, p.CSRF, name, "password")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestUnitNativeLoginMFAChallenge: a password sign-in by a VERIFY user signs
// nobody in until a code verifies once for that same user; every other path
// issues nothing (research 44, XR-23).
func TestUnitNativeLoginMFAChallenge(t *testing.T) {
	enrolled := func(t *testing.T) (*fixture, string, accessapi.NativePage) {
		t.Helper()
		f := setup(t)
		f.mfa.set("alice", MFACode, "123456")
		st := start(t, f, npmRequest())
		return f, st.Browser, signIn(t, f, st.Browser, "alice")
	}
	t.Run("code_required", func(t *testing.T) {
		f, b, p := enrolled(t)
		if !p.MFARequired || p.User != "" {
			t.Fatalf("page after the password = %+v", p)
		}
		v, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456")
		if err != nil || v.MFARequired || v.User != "alice" || v.Session == p.Session || v.CSRF == p.CSRF {
			t.Fatalf("after the code = %+v, %v", v, err)
		}
		if _, err := f.s.Consent(t.Context(), b, v.Session, v.CSRF, true); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("wrong_code", func(t *testing.T) {
		f, b, p := enrolled(t)
		if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "000000"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("wrong code: %v", err)
		}
		if _, err := f.s.Consent(t.Context(), b, p.Session, p.CSRF, true); err == nil {
			t.Fatal("consent after a wrong code")
		}
		// The approval survives a wrong code: the right one still passes.
		if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456"); err != nil {
			t.Fatalf("right code after a wrong one: %v", err)
		}
	})
	t.Run("replayed_code", func(t *testing.T) {
		f, b, p := enrolled(t)
		if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456"); err != nil {
			t.Fatal(err)
		}
		st := start(t, f, npmRequest())
		q := signIn(t, f, st.Browser, "alice")
		if _, err := f.s.VerifyMFA(t.Context(), st.Browser, q.Session, q.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("replayed code: %v", err)
		}
		if f.tokens.count.Load() != 0 {
			t.Fatal("a token was issued")
		}
	})
	t.Run("fifth_wrong_cancels", func(t *testing.T) {
		f, b, p := enrolled(t)
		for i := range maxWrongCodes {
			if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "000000"); !errors.Is(err, accessapi.ErrNativeLogin) {
				t.Fatalf("wrong code %d: %v", i+1, err)
			}
		}
		if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("the approval survived the fifth wrong code: %v", err)
		}
		if _, err := f.s.Open(t.Context(), b, p.Session, ""); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("Open after cancellation: %v", err)
		}
	})
	t.Run("skipped_step", func(t *testing.T) {
		f, b, p := enrolled(t)
		if _, err := f.s.Consent(t.Context(), b, p.Session, p.CSRF, true); err == nil {
			t.Fatal("consent without the code step")
		}
		if f.tokens.count.Load() != 0 {
			t.Fatal("a token was issued")
		}
		// VerifyMFA with nobody pending is refused too.
		g := setup(t)
		st := start(t, g, npmRequest())
		q := login(t, g, st.Browser)
		if _, err := g.s.VerifyMFA(t.Context(), st.Browser, q.Session, q.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("code with nothing pending: %v", err)
		}
	})
	t.Run("enabled_after_sign_in", func(t *testing.T) {
		// MFA turned on (or a reset) between sign-in and consent: the
		// consent recheck sees it, and redemption would too.
		f := setup(t)
		st := start(t, f, npmRequest())
		p := login(t, f, st.Browser)
		f.mfa.set("alice", MFACode, "123456")
		if _, err := f.s.Consent(t.Context(), st.Browser, p.Session, p.CSRF, true); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("consent after MFA was turned on: %v", err)
		}
		g := setup(t)
		st = start(t, g, npmRequest())
		approve(t, g, st.Browser)
		g.mfa.set("alice", MFACode, "123456")
		if _, err := g.s.Poll(t.Context(), st.Poll, "npm"); err == nil || g.tokens.count.Load() != 0 {
			t.Fatalf("redemption after MFA was turned on: %v", err)
		}
	})
	t.Run("enrol_required", func(t *testing.T) {
		f := setup(t)
		f.mfa.set("alice", MFAEnrol, "")
		st := start(t, f, npmRequest())
		p, _ := f.s.Open(t.Context(), st.Browser, "", "")
		_, err := f.s.Login(t.Context(), st.Browser, p.Session, p.CSRF, "alice", "password")
		if !errors.Is(err, accessapi.ErrNativeMFAEnroll) || !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("ENROLL user: %v", err)
		}
		f.mfa.set("alice", MFAState(99), "")
		if _, err := f.s.Login(t.Context(), st.Browser, p.Session, p.CSRF, "alice", "password"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("an unknown state must refuse: %v", err)
		}
	})
	t.Run("check_before_code", func(t *testing.T) {
		f, b, p := enrolled(t)
		f.eligibleErr = accessapi.ErrNativeLogin
		if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("disabled after sign-in: %v", err)
		}
		if n := f.mfa.calls(); n != 0 {
			t.Fatalf("the code was verified %d times before the recheck refused", n)
		}
		// Nothing was used or counted: once eligible again, the code passes.
		f.eligibleErr = nil
		if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("recheck_refusal_not_counted", func(t *testing.T) {
		f, b, p := enrolled(t)
		f.mfa.onVerify = func() { f.eligibleErr = accessapi.ErrNativeLogin }
		if _, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456"); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("second check: %v", err)
		}
		f.s.mu.Lock()
		a := f.s.entries[digest(b)]
		f.s.mu.Unlock()
		if a != nil {
			t.Fatalf("the approval survived the second check's refusal (wrong codes %d)", a.wrongCodes)
		}
	})
	t.Run("relogin_clears_mfa_pass", func(t *testing.T) {
		f, b, p := enrolled(t)
		v, err := f.s.VerifyMFA(t.Context(), b, p.Session, p.CSRF, "123456")
		if err != nil {
			t.Fatal(err)
		}
		// bob is not enrolled yet, so his password signs him in at once.
		w, err := f.s.Login(t.Context(), b, v.Session, v.CSRF, "bob", "password")
		if err != nil || w.User != "bob" || w.MFARequired {
			t.Fatalf("second sign-in = %+v, %v", w, err)
		}
		// An administrator enables MFA for bob: alice's code must not
		// stand for his.
		f.mfa.set("bob", MFACode, "654321")
		if _, err := f.s.Consent(t.Context(), b, w.Session, w.CSRF, true); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("consent on another user's code: %v", err)
		}
		// A failed sign-in clears the pass as well.
		g, gb, gp := enrolled(t)
		gv, err := g.s.VerifyMFA(t.Context(), gb, gp.Session, gp.CSRF, "123456")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.s.Login(t.Context(), gb, gv.Session, gv.CSRF, "alice", "wrong"); err == nil {
			t.Fatal("a wrong password signed in")
		}
		if _, err := g.s.Consent(t.Context(), gb, gv.Session, gv.CSRF, true); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("consent after a failed sign-in kept the pass: %v", err)
		}
	})
	t.Run("required_error_fails_closed", func(t *testing.T) {
		f := setup(t)
		st := start(t, f, npmRequest())
		p, _ := f.s.Open(t.Context(), st.Browser, "", "")
		f.mfa.err = errTest
		if _, err := f.s.Login(t.Context(), st.Browser, p.Session, p.CSRF, "alice", "password"); !errors.Is(err, errTest) {
			t.Fatalf("Login with a failing policy: %v", err)
		}
		f.mfa.err = nil
		q := login(t, f, st.Browser)
		f.mfa.err = errTest
		if _, err := f.s.Consent(t.Context(), st.Browser, q.Session, q.CSRF, true); !errors.Is(err, errTest) {
			t.Fatalf("Consent with a failing policy: %v", err)
		}
		if f.tokens.count.Load() != 0 {
			t.Fatal("a token was issued")
		}
		// A service built without the policy refuses every password sign-in.
		d := f.deps
		d.MFARequired, d.VerifyMFA = nil, nil
		s := New(d)
		st2, err := s.Start(t.Context(), npmRequest())
		if err != nil {
			t.Fatal(err)
		}
		o, _ := s.Open(t.Context(), st2.Browser, "", "")
		if _, err := s.Login(t.Context(), st2.Browser, o.Session, o.CSRF, "alice", "password"); !errors.Is(err, errMFAUnbound) {
			t.Fatalf("unbound policy: %v", err)
		}
		if ok, err := s.d.VerifyMFA(t.Context(), "alice", "123456"); ok || err != nil {
			t.Fatalf("unbound verifier = %v, %v", ok, err)
		}
	})
	t.Run("pending_is_held", func(t *testing.T) {
		// While a code is pending, a foreign cookie cannot take the page
		// over and no SSO sign-in can replace the pending one.
		f, b, p := enrolled(t)
		if _, err := f.s.Open(t.Context(), b, "foreign", ""); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("foreign cookie: %v", err)
		}
		if _, _, err := f.s.BeginSSO(b, p.Session, p.CSRF, accessapi.ExternalProvider{Kind: "saml", Name: "corp"}); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatalf("SSO over a pending sign-in: %v", err)
		}
		if v, err := f.s.Open(t.Context(), b, p.Session, ""); err != nil || !v.MFARequired {
			t.Fatalf("own cookie = %+v, %v", v, err)
		}
	})
}

// TestUnitNativeLoginMFASSOExempt: a SAML or OAuth sign-in relies on its
// IdP's MFA, so it asks for no code and never consults the policy, even for
// a user the password form would challenge (research 44, XR-23; decisions 2
// and 21). The same user's password sign-in is still challenged.
func TestUnitNativeLoginMFASSOExempt(t *testing.T) {
	f := ssoSetup(t)
	f.mfa.set("alice", MFACode, "123456")
	f.mfa.err = errTest
	st, p := f.signIn(t)
	if p.MFARequired {
		t.Fatal("an SSO sign-in asked for a code")
	}
	if _, err := f.s.Consent(t.Context(), st.Browser, p.Session, p.CSRF, true); err != nil {
		t.Fatalf("SSO consent: %v", err)
	}
	if tok, err := f.s.Poll(t.Context(), st.Poll, "npm"); err != nil || tok.AccessToken == "" {
		t.Fatalf("SSO redemption = %+v, %v", tok, err)
	}
	// A second approval adopts the session, again with no code.
	st2, q, err := f.adopt(t, p.SSOCookie)
	if err != nil || q.User != "alice" || q.MFARequired {
		t.Fatalf("adopted page = %+v, %v", q, err)
	}
	if _, err := f.s.Consent(t.Context(), st2.Browser, q.Session, q.CSRF, true); err != nil {
		t.Fatalf("adopted consent: %v", err)
	}
	f.mfa.err = nil
	st3 := start(t, f.fixture, npmRequest())
	if v := signIn(t, f.fixture, st3.Browser, "alice"); !v.MFARequired {
		t.Fatal("the password form did not ask the same user for a code")
	}
}
