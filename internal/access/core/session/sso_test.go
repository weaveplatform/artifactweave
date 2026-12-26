package session

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var (
	testProvider  = accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: "corp"}
	otherProvider = accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: "corp"}
)

// testSSO records the provider-side calls the service makes.
type testSSO struct {
	mu           sync.Mutex
	revalidated  []accessapi.SSOSession
	signedOut    []accessapi.SSOSession
	revalidate   func(accessapi.SSOSession) (accessapi.SSOSession, error)
	signOutErr   error
	logout       string
	onSignOut    func()
	revalidateTx atomic.Int64
}

func (p *testSSO) LogoutURL(context.Context, accessapi.SSOSession) string { return p.logout }

func (p *testSSO) Revalidate(ctx context.Context, s accessapi.SSOSession) (accessapi.SSOSession, error) {
	if ctx.Value(transactionKey{}) == true {
		p.revalidateTx.Add(1)
	}
	p.mu.Lock()
	p.revalidated = append(p.revalidated, s)
	fn := p.revalidate
	p.mu.Unlock()
	if fn != nil {
		return fn(s)
	}
	return s, nil
}

func (p *testSSO) SignOut(_ context.Context, s accessapi.SSOSession) error {
	if p.onSignOut != nil {
		p.onSignOut()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.signedOut = append(p.signedOut, s)
	return p.signOutErr
}

func (p *testSSO) calls() []accessapi.SSOSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]accessapi.SSOSession(nil), p.revalidated...)
}

// ssoFixture is a session fixture with external sign-in wired.
type ssoFixture struct {
	*fixture
	sso       *testSSO
	published atomic.Int64
	publish   func(accessapi.ExternalAssertion) (kernel.Principal, error)
}

func ssoSetup(t *testing.T, mutate ...func(*Deps)) *ssoFixture {
	t.Helper()
	f := &ssoFixture{fixture: setup(t), sso: &testSSO{logout: "https://idp.example/logout"}}
	f.deps.SSO = f.sso
	f.deps.SessionIdle, f.deps.SessionLifetime = 30*time.Minute, 8*time.Hour
	f.deps.PublishExternal = func(ctx context.Context, a accessapi.ExternalAssertion) (kernel.Principal, error) {
		if ctx.Value(transactionKey{}) == true {
			t.Error("publication inside a caller transaction")
		}
		f.published.Add(1)
		if f.publish != nil {
			return f.publish(a)
		}
		return kernel.Principal{Name: a.Username, Password: true, PasswordRevision: [32]byte{1}, Realm: "saml"}, nil
	}
	for _, m := range mutate {
		m(&f.deps)
	}
	f.s = New(f.deps)
	return f
}

func assertion(user string) accessapi.ExternalAssertion {
	return accessapi.ExternalAssertion{Provider: testProvider, Username: user}
}

// begin opens a new npm approval and starts an external sign-in on it.
func (f *ssoFixture) begin(t *testing.T) (accessapi.NativeStart, accessapi.NativePage, string, string) {
	t.Helper()
	st := start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
	p, err := f.s.Open(t.Context(), st.Browser, "", "")
	if err != nil {
		t.Fatal(err)
	}
	state, stateCookie, err := f.s.BeginSSO(st.Browser, p.Session, p.CSRF, testProvider)
	if err != nil {
		t.Fatal(err)
	}
	return st, p, state, stateCookie
}

// signIn runs a whole external sign-in on a new approval.
func (f *ssoFixture) signIn(t *testing.T) (accessapi.NativeStart, accessapi.NativePage) {
	t.Helper()
	st, _, state, stateCookie := f.begin(t)
	c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "provider-state")
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.s.FinishSSO(t.Context(), c, stateCookie)
	if err != nil {
		t.Fatal(err)
	}
	if p.User != "alice" || p.SSOCookie == "" || p.Browser != st.Browser || p.Provider != testProvider {
		t.Fatal("finished page", p)
	}
	return st, p
}

// adopt opens a new approval in the browser holding ssoCookie.
func (f *ssoFixture) adopt(t *testing.T, ssoCookie string) (accessapi.NativeStart, accessapi.NativePage, error) {
	t.Helper()
	st := start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
	p, err := f.s.Open(t.Context(), st.Browser, "", ssoCookie)
	return st, p, err
}

func (f *ssoFixture) sessions() int {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	return len(f.s.sessions)
}

func TestUnitNativeLoginSSOCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name     string
		run      func(t *testing.T, f *ssoFixture) error
		publish  int64
		wrapping error
	}{
		{"state_used_twice", func(t *testing.T, f *ssoFixture) error {
			_, _, state, _ := f.begin(t)
			if _, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), ""); err != nil {
				t.Fatal(err)
			}
			_, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			return err
		}, 1, nil},
		{"completion_used_twice", func(t *testing.T, f *ssoFixture) error {
			_, _, state, stateCookie := f.begin(t)
			c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.FinishSSO(t.Context(), c, stateCookie); err != nil {
				t.Fatal(err)
			}
			_, err = f.s.FinishSSO(t.Context(), c, stateCookie)
			return err
		}, 1, nil},
		{"pending_expired", func(t *testing.T, f *ssoFixture) error {
			_, _, state, _ := f.begin(t)
			f.now = f.now.Add(pendingLifetime)
			_, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			return err
		}, 0, nil},
		{"completion_expired", func(t *testing.T, f *ssoFixture) error {
			_, _, state, stateCookie := f.begin(t)
			c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			if err != nil {
				t.Fatal(err)
			}
			f.now = f.now.Add(completionLifetime)
			_, err = f.s.FinishSSO(t.Context(), c, stateCookie)
			return err
		}, 1, nil},
		{"other_provider", func(t *testing.T, f *ssoFixture) error {
			_, _, state, _ := f.begin(t)
			a := assertion("alice")
			a.Provider = otherProvider
			_, err := f.s.CompleteSSO(t.Context(), state, a, "")
			return err
		}, 0, nil},
		{"missing_state_cookie", func(t *testing.T, f *ssoFixture) error {
			_, _, state, _ := f.begin(t)
			c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.s.FinishSSO(t.Context(), c, "")
			return err
		}, 1, nil},
		{"other_state_cookie", func(t *testing.T, f *ssoFixture) error {
			_, _, state, _ := f.begin(t)
			_, _, _, attacker := f.begin(t)
			c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.s.FinishSSO(t.Context(), c, attacker)
			return err
		}, 1, nil},
		{"unknown_state", func(t *testing.T, f *ssoFixture) error {
			_, err := f.s.CompleteSSO(t.Context(), "forged", assertion("alice"), "")
			return err
		}, 0, nil},
		{"cancelled_state", func(t *testing.T, f *ssoFixture) error {
			_, _, state, _ := f.begin(t)
			f.s.CancelSSO(state)
			_, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			return err
		}, 0, nil},
		{"publication_refused", func(t *testing.T, f *ssoFixture) error {
			f.publish = func(accessapi.ExternalAssertion) (kernel.Principal, error) {
				return kernel.Principal{}, kernel.ErrBadCredentials
			}
			_, _, state, _ := f.begin(t)
			_, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			return err
		}, 1, kernel.ErrBadCredentials},
		{"signed_in_approval", func(t *testing.T, f *ssoFixture) error {
			st, p := f.signIn(t)
			_, _, err := f.s.BeginSSO(st.Browser, p.Session, p.CSRF, testProvider)
			return err
		}, 1, nil},
		{"foreign_csrf", func(t *testing.T, f *ssoFixture) error {
			st := start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
			p, err := f.s.Open(t.Context(), st.Browser, "", "")
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = f.s.BeginSSO(st.Browser, p.Session, "forged", testProvider)
			return err
		}, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ssoSetup(t)
			err := tc.run(t, f)
			if !errors.Is(err, accessapi.ErrNativeLogin) {
				t.Fatal("capability accepted", err)
			}
			if tc.wrapping != nil && !errors.Is(err, tc.wrapping) {
				t.Fatal("cause lost", err)
			}
			if got := f.published.Load(); got != tc.publish {
				t.Fatal("publications", got, tc.publish)
			}
			if f.tokens.count.Load() != 0 {
				t.Fatal("token issued")
			}
		})
	}
	t.Run("no_publication_bound", func(t *testing.T) {
		f := ssoSetup(t, func(d *Deps) { d.PublishExternal = nil })
		_, _, state, _ := f.begin(t)
		if _, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), ""); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatal(err)
		}
	})
}

func TestUnitNativeLoginSSOSessionLifetimes(t *testing.T) {
	for _, tc := range []struct {
		after   time.Duration
		adopted bool
	}{{30*time.Minute - time.Second, true}, {30 * time.Minute, false}} {
		f := ssoSetup(t)
		_, p := f.signIn(t)
		f.now = f.now.Add(tc.after)
		_, got, err := f.adopt(t, p.SSOCookie)
		if err != nil {
			t.Fatal(err)
		}
		if (got.User == "alice") != tc.adopted {
			t.Fatal("idle boundary", tc.after, got.User)
		}
		if !tc.adopted && f.sessions() != 0 {
			t.Fatal("expired session kept")
		}
	}
	f := ssoSetup(t)
	_, p := f.signIn(t)
	began := f.now
	for f.now.Sub(began) < 8*time.Hour-20*time.Minute {
		f.now = f.now.Add(20 * time.Minute)
		if _, got, err := f.adopt(t, p.SSOCookie); err != nil || got.User != "alice" {
			t.Fatal("used session refused", f.now.Sub(began), got.User, err)
		}
	}
	f.now = began.Add(8 * time.Hour)
	if _, got, err := f.adopt(t, p.SSOCookie); err != nil || got.User != "" {
		t.Fatal("absolute lifetime exceeded", got.User, err)
	}
}

func TestUnitNativeLoginSSORecheck(t *testing.T) {
	t.Run("refusal_unbinds", func(t *testing.T) {
		f := ssoSetup(t)
		a, pa := f.signIn(t)
		b, pb, err := f.adopt(t, pa.SSOCookie)
		if err != nil || pb.User != "alice" {
			t.Fatal("adoption", pb, err)
		}
		c, pc, err := f.adopt(t, pa.SSOCookie)
		if err != nil || pc.User != "alice" {
			t.Fatal("adoption", pc, err)
		}
		if _, err := f.s.Consent(t.Context(), c.Browser, pc.Session, pc.CSRF, true); err != nil {
			t.Fatal(err)
		}
		f.eligibleErr = accessapi.ErrNativeLogin
		if _, err := f.s.Consent(t.Context(), a.Browser, pa.Session, pa.CSRF, true); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatal("policy refusal admitted", err)
		}
		f.eligibleErr = nil
		if f.sessions() != 0 {
			t.Fatal("refused session kept")
		}
		for _, x := range []struct {
			st accessapi.NativeStart
			p  accessapi.NativePage
		}{{a, pa}, {b, pb}} {
			got, err := f.s.Open(t.Context(), x.st.Browser, x.p.Session, pa.SSOCookie)
			if err != nil || got.User != "" || got.Session != x.p.Session {
				t.Fatal("approval still bound", got, err)
			}
		}
		if tok, err := f.s.Poll(t.Context(), c.Poll, "npm"); err != nil || tok.AccessToken == "" {
			t.Fatal("approved approval lost", err)
		}
	})
	t.Run("store_error_keeps", func(t *testing.T) {
		f := ssoSetup(t)
		a, pa := f.signIn(t)
		b, pb, err := f.adopt(t, pa.SSOCookie)
		if err != nil || pb.User != "alice" {
			t.Fatal(pb, err)
		}
		f.guardErr = errTest
		if _, err := f.s.Consent(t.Context(), a.Browser, pa.Session, pa.CSRF, true); !errors.Is(err, errTest) || errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatal(err)
		}
		if _, err := f.s.Open(t.Context(), b.Browser, pb.Session, ""); !errors.Is(err, errTest) {
			t.Fatal("guard failure hidden", err)
		}
		f.guardErr = nil
		if f.sessions() != 1 {
			t.Fatal("outage ended the session")
		}
		if got, err := f.s.Open(t.Context(), b.Browser, pb.Session, ""); err != nil || got.User != "alice" {
			t.Fatal("binding lost", got, err)
		}
		if _, err := f.s.Consent(t.Context(), a.Browser, pa.Session, pa.CSRF, true); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("bound_open_rechecks", func(t *testing.T) {
		f := ssoSetup(t)
		a, pa := f.signIn(t)
		before := f.auth.currents.Load()
		for range 2 {
			if got, err := f.s.Open(t.Context(), a.Browser, pa.Session, ""); err != nil || got.User != "alice" {
				t.Fatal(got, err)
			}
		}
		if f.auth.currents.Load() != before+2 {
			t.Fatal("bound Open skipped the recheck", f.auth.currents.Load()-before)
		}
		f.auth.currentErr = kernel.ErrBadCredentials
		got, err := f.s.Open(t.Context(), a.Browser, pa.Session, pa.SSOCookie)
		if err != nil || got.User != "" || f.sessions() != 0 {
			t.Fatal("refused principal shown", got, err)
		}
	})
	t.Run("sso_principal_passes_check", func(t *testing.T) {
		f := ssoSetup(t)
		f.publish = func(a accessapi.ExternalAssertion) (kernel.Principal, error) {
			return kernel.Principal{Name: a.Username, Password: true, PasswordRevision: [32]byte{9}, Realm: "oauth"}, nil
		}
		a, pa := f.signIn(t)
		if _, err := f.s.Consent(t.Context(), a.Browser, pa.Session, pa.CSRF, true); err != nil {
			t.Fatal(err)
		}
		if tok, err := f.s.Poll(t.Context(), a.Poll, "npm"); err != nil || tok.AccessToken == "" {
			t.Fatal(err)
		}
	})
	t.Run("non_password_refused", func(t *testing.T) {
		for _, p := range []kernel.Principal{{Name: "alice"}, {Name: "alice", Password: true, Identity: kernel.IdentityTransient}} {
			f := ssoSetup(t)
			f.publish = func(accessapi.ExternalAssertion) (kernel.Principal, error) { return p, nil }
			_, _, state, stateCookie := f.begin(t)
			c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.s.FinishSSO(t.Context(), c, stateCookie)
			if !errors.Is(err, accessapi.ErrNativeLogin) || errors.Is(err, accessapi.ErrNativeTransient) != (p.Identity == kernel.IdentityTransient) {
				t.Fatal("non-password or transient principal admitted", p, err)
			}
			if f.sessions() != 0 {
				t.Fatal("session started")
			}
		}
	})
}

func TestUnitNativeLoginSSOFinishReserves(t *testing.T) {
	f := ssoSetup(t)
	st, p, state, stateCookie := f.begin(t)
	c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	f.auth.currentHook = func() { close(entered); <-release }
	done := make(chan error, 1)
	go func() { _, err := f.s.FinishSSO(context.Background(), c, stateCookie); done <- err }()
	<-entered
	if _, err := f.s.Consent(t.Context(), st.Browser, p.Session, p.CSRF, true); !errors.Is(err, accessapi.ErrNativeLogin) {
		t.Fatal("consent during reservation", err)
	}
	if _, err := f.s.Login(t.Context(), st.Browser, p.Session, p.CSRF, "mallory", "password"); !errors.Is(err, accessapi.ErrNativeLogin) {
		t.Fatal("login during reservation", err)
	}
	if _, _, err := f.s.BeginSSO(st.Browser, p.Session, p.CSRF, testProvider); !errors.Is(err, accessapi.ErrNativeLogin) {
		t.Fatal("second sign-in during reservation", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.auth.currentHook = nil

	// An approval that expires while its check runs is not bound.
	f = ssoSetup(t)
	_, _, state, stateCookie = f.begin(t)
	if c, err = f.s.CompleteSSO(t.Context(), state, assertion("alice"), ""); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	f.deps.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return f.now }
	f.s.d.Now = f.deps.Now
	f.auth.currentHook = func() { mu.Lock(); f.now = f.now.Add(approvalLifetime); mu.Unlock() }
	if _, err := f.s.FinishSSO(t.Context(), c, stateCookie); !errors.Is(err, accessapi.ErrNativeLogin) {
		t.Fatal("expired approval bound", err)
	}
	if f.sessions() != 0 {
		t.Fatal("session started for an expired approval")
	}
}

func TestUnitNativeLoginSSOBounds(t *testing.T) {
	f := ssoSetup(t)
	_, p := f.signIn(t)
	for i := 1; i < maxSessionApprovals; i++ {
		if _, got, err := f.adopt(t, p.SSOCookie); err != nil || got.User != "alice" {
			t.Fatal(i, got, err)
		}
	}
	if _, _, err := f.adopt(t, p.SSOCookie); !errors.Is(err, accessapi.ErrNativeCapacity) {
		t.Fatal("65th approval bound", err)
	}
	f.now = f.now.Add(approvalLifetime)
	if _, got, err := f.adopt(t, p.SSOCookie); err != nil || got.User != "alice" {
		t.Fatal("expired approvals not pruned", got, err)
	}
	f.s.mu.Lock()
	for _, bs := range f.s.sessions {
		if len(bs.approvals) != 1 {
			t.Error("bound set not pruned", len(bs.approvals))
		}
	}
	f.s.mu.Unlock()

	// Approvals, pending sign-ins and completions share one bound.
	f = ssoSetup(t)
	for range maxApprovals - 4 {
		start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
	}
	f.begin(t)
	_, _, state, _ := f.begin(t)
	if _, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), ""); err != nil {
		t.Fatal(err)
	}
	f.s.mu.Lock()
	counts := [3]int{len(f.s.entries), len(f.s.pending), len(f.s.completions)}
	f.s.mu.Unlock()
	if counts != [3]int{maxApprovals - 2, 1, 1} {
		t.Fatal("unexpected fill", counts)
	}
	if _, err := f.s.Start(t.Context(), accessapi.NativeRequest{Kind: "npm", Repository: "npm"}); !errors.Is(err, accessapi.ErrNativeCapacity) {
		t.Fatal("Start past the shared bound", err)
	}
	f.s.mu.Lock()
	var free accessapi.NativeStart
	for _, a := range f.s.entries {
		if a.principal.Name == "" && a.cookie == "" {
			free = accessapi.NativeStart{Browser: a.browser}
			break
		}
	}
	f.s.mu.Unlock()
	p, err := f.s.Open(t.Context(), free.Browser, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.BeginSSO(free.Browser, p.Session, p.CSRF, testProvider); !errors.Is(err, accessapi.ErrNativeCapacity) {
		t.Fatal("BeginSSO past the shared bound", err)
	}

	// Sessions have their own bound.
	f = ssoSetup(t)
	for range maxSessions {
		st, p := f.signIn(t)
		if _, err := f.s.Consent(t.Context(), st.Browser, p.Session, p.CSRF, false); err != nil {
			t.Fatal(err)
		}
	}
	if f.sessions() != maxSessions {
		t.Fatal("sessions", f.sessions())
	}
	_, _, state, stateCookie := f.begin(t)
	c, err := f.s.CompleteSSO(t.Context(), state, assertion("alice"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.FinishSSO(t.Context(), c, stateCookie); !errors.Is(err, accessapi.ErrNativeCapacity) {
		t.Fatal("session past its bound", err)
	}
}

func TestUnitNativeLoginSSOEndSession(t *testing.T) {
	f := ssoSetup(t)
	a, pa := f.signIn(t)
	b, pb, err := f.adopt(t, pa.SSOCookie)
	if err != nil || pb.User != "alice" {
		t.Fatal(pb, err)
	}
	c, pc, err := f.adopt(t, pa.SSOCookie)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Consent(t.Context(), c.Browser, pc.Session, pc.CSRF, true); err != nil {
		t.Fatal(err)
	}
	logout, ended, err := f.s.EndSession(t.Context(), a.Browser, pa.Session, pa.CSRF, pa.SSOCookie)
	if err != nil || !ended || logout != "https://idp.example/logout" {
		t.Fatal(logout, ended, err)
	}
	for _, x := range []struct {
		st accessapi.NativeStart
		p  accessapi.NativePage
	}{{a, pa}, {b, pb}} {
		if _, err := f.s.Open(t.Context(), x.st.Browser, x.p.Session, ""); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatal("bound approval survived sign-out", err)
		}
	}
	if f.sessions() != 0 {
		t.Fatal("session survived sign-out")
	}
	if tok, err := f.s.Poll(t.Context(), c.Poll, "npm"); err != nil || tok.AccessToken == "" {
		t.Fatal("approved approval cancelled by sign-out", err)
	}

	// Without the bound session's cookie, sign-out is Logout.
	_, pd := f.signIn(t)
	for _, cookie := range []string{"", "unrelated", pd.SSOCookie} {
		st := start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
		p := login(t, f.fixture, st.Browser)
		logout, ended, err := f.s.EndSession(t.Context(), st.Browser, p.Session, p.CSRF, cookie)
		if err != nil || ended || logout != "" {
			t.Fatal("password sign-out ended a session", cookie, logout, ended, err)
		}
		if _, err := f.s.Open(t.Context(), st.Browser, p.Session, ""); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatal("approval not cancelled", err)
		}
		if f.sessions() != 1 {
			t.Fatal("unrelated session ended")
		}
	}
	if _, _, err := f.s.EndSession(t.Context(), "unknown", "", "", pd.SSOCookie); !errors.Is(err, accessapi.ErrNativeLogin) {
		t.Fatal(err)
	}
}

// TestUnitNativeLoginSSOEndProviderSessions is a provider-reported end
// (OIDC back-channel logout, XR-12): the matching sessions of that provider
// end as EndSession ends one, without asking the provider to sign out, and
// match sees no other provider's sessions.
func TestUnitNativeLoginSSOEndProviderSessions(t *testing.T) {
	f := ssoSetup(t)
	a, pa := f.signIn(t)
	b, pb := f.signIn(t)
	c, pc, err := f.adopt(t, pb.SSOCookie)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Consent(t.Context(), c.Browser, pc.Session, pc.CSRF, true); err != nil {
		t.Fatal(err)
	}
	var seen []accessapi.SSOSession
	if n := f.s.EndProviderSessions(otherProvider, func(s accessapi.SSOSession) bool { seen = append(seen, s); return true }); n != 0 || len(seen) != 0 {
		t.Fatal("other provider", n, seen)
	}
	// Mark one of the two sessions as the one the provider names.
	f.s.mu.Lock()
	marked := false
	for _, bs := range f.s.sessions {
		bs.sso.ProviderState = "a"
		if !marked {
			bs.sso.ProviderState, marked = "b", true
		}
	}
	f.s.mu.Unlock()
	n := f.s.EndProviderSessions(testProvider, func(s accessapi.SSOSession) bool { return s.ProviderState == "b" })
	if n != 1 || f.sessions() != 1 {
		t.Fatal("ended", n, f.sessions())
	}
	if len(f.sso.signedOut) != 0 {
		t.Fatal("provider asked to sign out", f.sso.signedOut)
	}
	// Exactly one of the two signed-in browsers lost its session; the
	// approved approval stays redeemable.
	_, errA := f.s.Open(t.Context(), a.Browser, pa.Session, "")
	_, errB := f.s.Open(t.Context(), b.Browser, pb.Session, "")
	if (errA == nil) == (errB == nil) {
		t.Fatal("one approval should be cancelled", errA, errB)
	}
	if tok, err := f.s.Poll(t.Context(), c.Poll, "npm"); err != nil || tok.AccessToken == "" {
		t.Fatal("approved approval cancelled", err)
	}
	if n := f.s.EndProviderSessions(testProvider, func(accessapi.SSOSession) bool { return true }); n != 1 || f.sessions() != 0 {
		t.Fatal("all", n)
	}
}

func TestUnitNativeLoginSSORevalidator(t *testing.T) {
	f := ssoSetup(t)
	signed := f.now
	a, pa := f.signIn(t)
	f.s.mu.Lock()
	for _, bs := range f.s.sessions {
		if !bs.sso.LastValidated.Equal(signed) || !bs.sso.Created.Equal(signed) || bs.sso.ProviderState != "provider-state" {
			t.Error("new session", bs.sso)
		}
	}
	f.s.mu.Unlock()
	if len(f.sso.calls()) != 0 {
		t.Fatal("sign-in revalidated")
	}
	validated := signed.Add(time.Minute)
	f.sso.revalidate = func(s accessapi.SSOSession) (accessapi.SSOSession, error) {
		s.ProviderState, s.LastValidated = "rotated", validated
		s.User, s.Provider, s.Created = "mallory", otherProvider, signed.Add(time.Hour)
		return s, nil
	}
	f.now = f.now.Add(time.Minute)
	if got, err := f.s.Open(t.Context(), a.Browser, pa.Session, ""); err != nil || got.User != "alice" || got.Provider != testProvider {
		t.Fatal(got, err)
	}
	if _, err := f.s.Consent(t.Context(), a.Browser, pa.Session, pa.CSRF, true); err != nil {
		t.Fatal(err)
	}
	calls := f.sso.calls()
	if len(calls) != 2 || f.sso.revalidateTx.Load() != 0 {
		t.Fatal("revalidation per recheck, outside transactions", len(calls), f.sso.revalidateTx.Load())
	}
	if second := calls[1]; second.ProviderState != "rotated" || !second.LastValidated.Equal(validated) ||
		second.User != "alice" || second.Provider != testProvider || !second.Created.Equal(signed) {
		t.Fatal("provider changed core fields", second)
	}

	// An error ends the session and unbinds its approvals.
	f.sso.revalidate = func(accessapi.SSOSession) (accessapi.SSOSession, error) { return accessapi.SSOSession{}, errTest }
	b, pb, err := f.adopt(t, pa.SSOCookie)
	if err != nil || pb.User != "" || f.sessions() != 0 {
		t.Fatal("revalidation failure adopted", pb, err)
	}
	if got, err := f.s.Open(t.Context(), b.Browser, pb.Session, pa.SSOCookie); err != nil || got.User != "" {
		t.Fatal(got, err)
	}

	// Without providers, sessions pass through unchanged.
	n := ssoSetup(t, func(d *Deps) { d.SSO = nil })
	x, px := n.signIn(t)
	if got, err := n.s.Open(t.Context(), x.Browser, px.Session, ""); err != nil || got.User != "alice" {
		t.Fatal(got, err)
	}
	if logout, ended, err := n.s.EndSession(t.Context(), x.Browser, px.Session, px.CSRF, px.SSOCookie); err != nil || !ended || logout != "" {
		t.Fatal(logout, ended, err)
	}
}

func TestUnitNativeLoginSSOSignOuter(t *testing.T) {
	for _, signOutErr := range []error{nil, errTest} {
		f := ssoSetup(t)
		a, pa := f.signIn(t)
		f.sso.signOutErr = signOutErr
		f.sso.onSignOut = func() {
			if f.sessions() != 0 {
				t.Error("provider asked before the session ended")
			}
		}
		if _, ended, err := f.s.EndSession(t.Context(), a.Browser, pa.Session, pa.CSRF, pa.SSOCookie); err != nil || !ended {
			t.Fatal(ended, err)
		}
		f.sso.mu.Lock()
		got := len(f.sso.signedOut)
		f.sso.mu.Unlock()
		if got != 1 || f.sessions() != 0 {
			t.Fatal("sign-out", got, f.sessions())
		}
	}
}

// A signed-in approval whose session has expired, or been refused by its
// provider, asks for sign-in again; a password sign-in replaces an SSO one.
func TestUnitNativeLoginSSOBoundTransitions(t *testing.T) {
	t.Run("open_after_expiry", func(t *testing.T) {
		f := ssoSetup(t, func(d *Deps) { d.SessionIdle = time.Minute })
		a, pa := f.signIn(t)
		f.now = f.now.Add(time.Minute)
		got, err := f.s.Open(t.Context(), a.Browser, pa.Session, "")
		if err != nil || got.User != "" || f.sessions() != 0 {
			t.Fatal("expired session shown", got, err)
		}
	})
	t.Run("consent_after_expiry", func(t *testing.T) {
		f := ssoSetup(t, func(d *Deps) { d.SessionIdle = time.Minute })
		a, pa := f.signIn(t)
		f.now = f.now.Add(time.Minute)
		if _, err := f.s.Consent(t.Context(), a.Browser, pa.Session, pa.CSRF, true); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Fatal("consent through an expired session", err)
		}
		if got, err := f.s.Open(t.Context(), a.Browser, pa.Session, ""); err != nil || got.User != "" {
			t.Fatal("approval still signed in", got, err)
		}
	})
	t.Run("consent_revalidation_refused", func(t *testing.T) {
		f := ssoSetup(t)
		a, pa := f.signIn(t)
		f.sso.revalidate = func(accessapi.SSOSession) (accessapi.SSOSession, error) { return accessapi.SSOSession{}, errTest }
		_, err := f.s.Consent(t.Context(), a.Browser, pa.Session, pa.CSRF, true)
		if !errors.Is(err, errTest) || !strings.Contains(err.Error(), "revalidation") || f.sessions() != 0 {
			t.Fatal("refused revalidation", err)
		}
	})
	t.Run("password_replaces_sso", func(t *testing.T) {
		f := ssoSetup(t)
		a, pa := f.signIn(t)
		p, err := f.s.Login(t.Context(), a.Browser, pa.Session, pa.CSRF, "bob", "password")
		if err != nil || p.User != "bob" || p.Provider != (accessapi.ExternalProvider{}) {
			t.Fatal(p, err)
		}
		// Ending the session no longer touches the approval.
		f.s.mu.Lock()
		for k := range f.s.sessions {
			f.s.end(k, false)
		}
		f.s.mu.Unlock()
		if got, err := f.s.Open(t.Context(), a.Browser, p.Session, ""); err != nil || got.User != "bob" {
			t.Fatal(got, err)
		}
	})
	t.Run("start_purges_sessions", func(t *testing.T) {
		f := ssoSetup(t)
		f.signIn(t)
		f.now = f.now.Add(8 * time.Hour)
		start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
		if f.sessions() != 0 {
			t.Fatal("expired session kept")
		}
	})
}

// signInAs runs a whole external sign-in as user on a new approval.
func (f *ssoFixture) signInAs(t *testing.T, user string) (accessapi.NativeStart, accessapi.NativePage) {
	t.Helper()
	st, _, state, stateCookie := f.begin(t)
	c, err := f.s.CompleteSSO(t.Context(), state, assertion(user), "provider-state")
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.s.FinishSSO(t.Context(), c, stateCookie)
	if err != nil || p.User != user {
		t.Fatal("finished page", p, err)
	}
	return st, p
}

// held is one user's sessions and approvals in every state EndUserSessions
// must end: an SSO session with the approval that opened it, one more
// pending and one approved approval bound to it, a password approval, an
// approval waiting for its MFA code, and a published sign-in not yet
// finished in the browser.
type held struct {
	sso, bound, approved, password, code accessapi.NativeStart
	ssoPage, boundPage, passwordPage     accessapi.NativePage
	completion, stateCookie              string
}

func (f *ssoFixture) hold(t *testing.T, user string) held {
	t.Helper()
	var h held
	var err error
	h.sso, h.ssoPage = f.signInAs(t, user)
	if h.bound, h.boundPage, err = f.adopt(t, h.ssoPage.SSOCookie); err != nil || h.boundPage.User != user {
		t.Fatal("adoption", h.boundPage, err)
	}
	var page accessapi.NativePage
	if h.approved, page, err = f.adopt(t, h.ssoPage.SSOCookie); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Consent(t.Context(), h.approved.Browser, page.Session, page.CSRF, true); err != nil {
		t.Fatal(err)
	}
	h.password = start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
	h.passwordPage = signIn(t, f.fixture, h.password.Browser, user)
	if h.passwordPage.User != user {
		t.Fatal("password sign-in", h.passwordPage)
	}
	// The MFA policy asks this one approval for a code, so its principal
	// stays pending.
	f.mfa.set(user, MFACode, "123456")
	h.code = start(t, f.fixture, accessapi.NativeRequest{Kind: "npm", Repository: "npm"})
	if p := signIn(t, f.fixture, h.code.Browser, user); p.User != "" {
		t.Fatal("the code step signed in", p)
	}
	f.mfa.set(user, MFAOff, "")
	_, _, state, stateCookie := f.begin(t)
	if h.completion, err = f.s.CompleteSSO(t.Context(), state, assertion(user), "provider-state"); err != nil {
		t.Fatal(err)
	}
	h.stateCookie = stateCookie
	return h
}

// TestUnitEndUserSessions: EndUserSessions ends exactly the named user's
// sessions and approvals, in every state and in any letter case of the
// name, asks no provider to sign out, and counts what it ended (research 45,
// SR-42).
func TestUnitEndUserSessions(t *testing.T) {
	f := ssoSetup(t)
	alice, bob := f.hold(t, "alice"), f.hold(t, "bob")
	// One of alice's approvals is in the middle of a transition.
	f.s.mu.Lock()
	f.s.entries[digest(alice.bound.Browser)].busy = true
	f.s.mu.Unlock()
	issued := f.tokens.count.Load()

	if n := f.s.EndUserSessions(""); n != 0 {
		t.Fatal("the empty name ended", n)
	}
	if n := f.s.EndUserSessions("carol"); n != 0 || f.sessions() != 2 {
		t.Fatal("an unknown user ended", n, f.sessions())
	}
	// One session and five approvals: the one that opened the session, the
	// bound pending one, the approved one, the password one and the one
	// waiting for a code.
	if n := f.s.EndUserSessions("ALICE"); n != 6 {
		t.Fatal("ended", n)
	}
	if f.sessions() != 1 || len(f.sso.signedOut) != 0 {
		t.Fatal("sessions left", f.sessions(), "provider asked to sign out", f.sso.signedOut)
	}
	for name, x := range map[string]struct {
		st      accessapi.NativeStart
		session string
	}{
		"the approval that opened the session": {alice.sso, alice.ssoPage.Session},
		"the bound approval in a transition":   {alice.bound, alice.boundPage.Session},
		"the password approval":                {alice.password, alice.passwordPage.Session},
	} {
		if _, err := f.s.Open(t.Context(), x.st.Browser, x.session, alice.ssoPage.SSOCookie); !errors.Is(err, accessapi.ErrNativeLogin) {
			t.Errorf("%s survived: %v", name, err)
		}
	}
	for name, st := range map[string]accessapi.NativeStart{"the approved approval": alice.approved, "the approval waiting for a code": alice.code} {
		if tok, err := f.s.Poll(t.Context(), st.Poll, "npm"); !errors.Is(err, accessapi.ErrNativeLogin) || tok.AccessToken != "" {
			t.Errorf("%s still polls: %v", name, err)
		}
	}
	if f.tokens.count.Load() != issued {
		t.Fatal("a token was issued for the ended user")
	}
	if _, err := f.s.FinishSSO(t.Context(), alice.completion, alice.stateCookie); !errors.Is(err, accessapi.ErrNativeLogin) {
		t.Fatal("the unfinished sign-in finished", err)
	}
	// The old session cookie signs nobody in on a new approval.
	if _, p, err := f.adopt(t, alice.ssoPage.SSOCookie); err != nil || p.User != "" {
		t.Fatal("the ended session adopted an approval", p, err)
	}

	// Bob keeps everything.
	if got, err := f.s.Open(t.Context(), bob.sso.Browser, bob.ssoPage.Session, bob.ssoPage.SSOCookie); err != nil || got.User != "bob" {
		t.Fatal("another user's session approval", got, err)
	}
	if got, err := f.s.Open(t.Context(), bob.bound.Browser, bob.boundPage.Session, bob.ssoPage.SSOCookie); err != nil || got.User != "bob" {
		t.Fatal("another user's bound approval", got, err)
	}
	if got, err := f.s.Open(t.Context(), bob.password.Browser, bob.passwordPage.Session, ""); err != nil || got.User != "bob" {
		t.Fatal("another user's password approval", got, err)
	}
	if tok, err := f.s.Poll(t.Context(), bob.approved.Poll, "npm"); err != nil || tok.AccessToken == "" {
		t.Fatal("another user's approved approval", err)
	}
	if p, err := f.s.FinishSSO(t.Context(), bob.completion, bob.stateCookie); err != nil || p.User != "bob" {
		t.Fatal("another user's unfinished sign-in", p, err)
	}
	// A second call finds nothing of alice's, and bob's go with his name.
	if n := f.s.EndUserSessions("alice"); n != 0 {
		t.Fatal("a second call ended", n)
	}
	if n := f.s.EndUserSessions("Bob"); n == 0 || f.sessions() != 0 {
		t.Fatal("bob", n, f.sessions())
	}
}

// TestUnitSessionRefusesDisabledUserWithoutEnding: with EndUserSessions
// never called, as after a crash between a deactivation's commit and the
// call, Open, Consent and Poll each refuse once the authenticator refuses
// the user, nothing is issued, and the session is gone afterwards. The
// security property rests on this recheck, not on EndUserSessions.
func TestUnitSessionRefusesDisabledUserWithoutEnding(t *testing.T) {
	for name, use := range map[string]func(f *ssoFixture, h held) error{
		"Open": func(f *ssoFixture, h held) error {
			p, err := f.s.Open(t.Context(), h.bound.Browser, h.boundPage.Session, h.ssoPage.SSOCookie)
			if err == nil && p.User != "" {
				return nil
			}
			return accessapi.ErrNativeLogin
		},
		"Consent": func(f *ssoFixture, h held) error {
			_, err := f.s.Consent(t.Context(), h.bound.Browser, h.boundPage.Session, h.boundPage.CSRF, true)
			return err
		},
		"Poll": func(f *ssoFixture, h held) error {
			tok, err := f.s.Poll(t.Context(), h.approved.Poll, "npm")
			if err == nil && tok.AccessToken == "" {
				t.Error("Poll answered no token and no error")
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := ssoSetup(t)
			h := f.hold(t, "alice")
			issued := f.tokens.count.Load()
			// What authn.Current answers for a disabled or deleted user.
			f.auth.currentErr = kernel.ErrBadCredentials
			// A refusal, as opposed to an outage, which would keep the
			// session: the answer the HTTP adapter turns into a sign-in page.
			if err := use(f, h); err == nil || !refused(err) {
				t.Fatalf("%s for a refused user: %v", name, err)
			}
			if f.tokens.count.Load() != issued {
				t.Fatal("a token was issued")
			}
			// The session's next use, of any kind, ends it.
			if p, err := f.s.Open(t.Context(), h.sso.Browser, h.ssoPage.Session, h.ssoPage.SSOCookie); err == nil && p.User != "" {
				t.Fatal("the session still signs an approval in", p)
			}
			if f.sessions() != 0 {
				t.Fatal("the refused user's session is kept")
			}
			if tok, err := f.s.Poll(t.Context(), h.approved.Poll, "npm"); err == nil || tok.AccessToken != "" {
				t.Fatal("the approved approval redeemed", err)
			}
			if _, p, err := f.adopt(t, h.ssoPage.SSOCookie); err == nil && p.User != "" {
				t.Fatal("the old cookie adopted an approval", p)
			}
		})
	}
}
