package oidcidp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// oidcSession signs sub in through the issuer with sid and keeps the
// browser session the completion would create.
func (w *world) oidcSession(t *testing.T, is *accesstest.OIDCProvider, name, sub, sid string) accessapi.SSOSession {
	t.Helper()
	claims := map[string]any{}
	if sid != "" {
		claims["sid"] = sid
	}
	is.Queue(accesstest.Identity{Subject: sub, Claims: claims})
	got := w.signIn(name, is.SignIn)
	if got.err != nil || got.c.ProviderState == "" {
		t.Fatalf("sign-in: %v %q", got.err, got.c.ProviderState)
	}
	s := accessapi.SSOSession{Provider: got.c.Assertion.Provider, User: got.c.Assertion.Username, ProviderState: got.c.ProviderState}
	w.mu.Lock()
	w.sessions = append(w.sessions, s)
	w.mu.Unlock()
	return s
}

// postLogout POSTs a back-channel logout request for provider name.
func (w *world) postLogout(name string, form url.Values) *httptest.ResponseRecorder {
	w.t.Helper()
	req := httptest.NewRequestWithContext(w.t.Context(), http.MethodPost,
		strings.Replace(BackchannelPath, "{provider}", name, 1), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	w.r.ServeHTTP(rec, req)
	return rec
}

func (w *world) live() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.sessions)
}

// TestUnitOAuthLoginEndSessionRedirect is RP-initiated logout (XR-12): the
// session's end-session URL names its ID token, the client and the
// approval page, and a provider whose discovery names no endpoint, or a
// type without discovery, logs only the local session out.
func TestUnitOAuthLoginEndSessionRedirect(t *testing.T) {
	is := accesstest.StartIssuer(t)
	w := newWorld(t, is.Primary.CAPEM())
	w.src.put(openIDProvider("corp", is.Primary))
	s := w.oidcSession(t, is.Primary, "corp", "u-1", "sid-1")
	st, ok := parseState(s.ProviderState)
	if !ok || st.Issuer != is.Primary.URL() || st.Subject != "u-1" || st.SessionID != "sid-1" || st.IDToken == "" {
		t.Fatalf("state %+v", st)
	}
	p, ok := w.provider("corp").(login.SessionLogout)
	if !ok {
		t.Fatal("openId provider has no session logout")
	}
	got, err := url.Parse(p.SessionLogoutURL(t.Context(), s))
	if err != nil {
		t.Fatal(err)
	}
	q := got.Query()
	if got.Scheme+"://"+got.Host+got.Path != is.Primary.URL()+"/logout" || q.Get("id_token_hint") != st.IDToken ||
		q.Get("client_id") != testClientID || q.Get("post_logout_redirect_uri") != testOrigin+PostLogoutPath {
		t.Fatalf("end-session URL %s", got)
	}
	reg := login.Registered{Source: func(ctx context.Context) []login.Provider { return w.si.Providers(ctx) }}
	if u := reg.LogoutURL(t.Context(), s); u != got.String() {
		t.Fatalf("registered %q", u)
	}
	t.Run("no-end-session", func(t *testing.T) {
		for _, raw := range []string{"", "{}", `{"iss":"x","end":""}`, `{"iss":"x","end":"/relative"}`, `{"iss":"x","end":"%"}`} {
			if u := p.SessionLogoutURL(t.Context(), accessapi.SSOSession{ProviderState: raw}); u != "" {
				t.Fatalf("%q: %s", raw, u)
			}
		}
	})
	t.Run("oauth-types-local-only", func(t *testing.T) {
		m := accesstest.StartGitHub(t)
		w := newWorld(t, m.CAPEM())
		w.src.put(modelProvider("gh", m, ""))
		m.Queue(accesstest.OAuthUser{Login: "octo", ID: 1, Email: "o@example.com"})
		got := w.signIn("gh", m.SignIn)
		if got.err != nil || got.c.ProviderState != "" {
			t.Fatalf("%v %q", got.err, got.c.ProviderState)
		}
		if u := w.provider("gh").(login.SessionLogout).SessionLogoutURL(t.Context(), accessapi.SSOSession{}); u != "" {
			t.Fatal(u)
		}
	})
	t.Run("google-has-no-end-session", func(t *testing.T) {
		// Google's discovery names no end_session_endpoint.
		m := accesstest.StartGoogle(t)
		w := newWorld(t, m.CAPEM())
		w.src.put(modelProvider("google", m, ""))
		m.Queue(accesstest.OAuthUser{Login: "o", ID: 5, Email: "o@example.com"})
		got := w.signIn("google", m.SignIn)
		if got.err != nil {
			t.Fatal(got.err)
		}
		st, ok := parseState(got.c.ProviderState)
		if !ok || st.EndSession != "" || st.Subject != "5" {
			t.Fatalf("%+v", st)
		}
		s := accessapi.SSOSession{ProviderState: got.c.ProviderState}
		if u := w.provider("google").(login.SessionLogout).SessionLogoutURL(t.Context(), s); u != "" {
			t.Fatal(u)
		}
	})
}

// TestUnitOAuthLoginBackchannelLogout is back-channel logout (XR-12): a
// verified logout token ends the provider's sessions with its sid, or its
// sub without one, once; a reused jti and every malformed or foreign token
// answer 400 and end nothing; no front-channel route exists.
func TestUnitOAuthLoginBackchannelLogout(t *testing.T) {
	setup := func(t *testing.T) (*world, *accesstest.OIDCProvider) {
		t.Helper()
		is := accesstest.StartIssuer(t)
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		w.oidcSession(t, is.Primary, "corp", "alice", "sid-a")
		w.oidcSession(t, is.Primary, "corp", "alice", "sid-b")
		w.oidcSession(t, is.Primary, "corp", "bob", "")
		return w, is.Primary
	}
	token := func(t *testing.T, is *accesstest.OIDCProvider, claims map[string]any) url.Values {
		t.Helper()
		raw, err := is.LogoutToken(testClientID, claims)
		if err != nil {
			t.Fatal(err)
		}
		return url.Values{"logout_token": {raw}}
	}
	t.Run("sid-ends-that-session", func(t *testing.T) {
		w, is := setup(t)
		rec := w.postLogout("corp", token(t, is, map[string]any{"sub": "alice", "sid": "sid-a"}))
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || w.live() != 2 {
			t.Fatalf("%d %q live %d", rec.Code, rec.Header().Get("Cache-Control"), w.live())
		}
		for _, s := range w.sessions {
			if st, _ := parseState(s.ProviderState); st.SessionID == "sid-a" {
				t.Fatal("sid-a still live")
			}
		}
	})
	t.Run("sub-ends-every-session-of-the-subject", func(t *testing.T) {
		w, is := setup(t)
		if rec := w.postLogout("corp", token(t, is, map[string]any{"sub": "alice"})); rec.Code != http.StatusOK || w.live() != 1 {
			t.Fatalf("%d live %d", rec.Code, w.live())
		}
	})
	t.Run("sid-only", func(t *testing.T) {
		w, is := setup(t)
		if rec := w.postLogout("corp", token(t, is, map[string]any{"sid": "sid-b"})); rec.Code != http.StatusOK || w.live() != 2 {
			t.Fatalf("%d live %d", rec.Code, w.live())
		}
	})
	t.Run("no-live-session-is-still-accepted", func(t *testing.T) {
		w, is := setup(t)
		if rec := w.postLogout("corp", token(t, is, map[string]any{"sub": "carol"})); rec.Code != http.StatusOK || w.live() != 3 {
			t.Fatalf("%d live %d", rec.Code, w.live())
		}
	})
	t.Run("reused-jti-refused", func(t *testing.T) {
		w, is := setup(t)
		form := token(t, is, map[string]any{"sub": "alice", "sid": "sid-a", "jti": "once"})
		if rec := w.postLogout("corp", form); rec.Code != http.StatusOK {
			t.Fatal(rec.Code)
		}
		w.oidcSession(t, is, "corp", "alice", "sid-a")
		rec := w.postLogout("corp", form)
		if rec.Code != http.StatusBadRequest || w.live() != 3 || !strings.Contains(rec.Body.String(), "invalid_request") ||
			!strings.Contains(w.logged(), errLogoutReplay.Error()) {
			t.Fatalf("replay: %d live %d %s", rec.Code, w.live(), rec.Body)
		}
		// The same jti in a fresh token is the same token ID.
		if rec := w.postLogout("corp", token(t, is, map[string]any{"sub": "alice", "jti": "once"})); rec.Code != http.StatusBadRequest {
			t.Fatal(rec.Code)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		other := accesstest.StartIssuer(t).Primary
		for _, c := range []struct {
			name, provider string
			form           func(t *testing.T, is *accesstest.OIDCProvider) url.Values
			want           error
		}{
			{"no-token", "corp", func(*testing.T, *accesstest.OIDCProvider) url.Values { return url.Values{} }, errLogoutRequest},
			{"unknown-provider", "gone", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				return token(t, is, map[string]any{"sub": "alice"})
			}, errLogoutProv},
			{"not-a-jwt", "corp", func(*testing.T, *accesstest.OIDCProvider) url.Values {
				return url.Values{"logout_token": {"a.b"}}
			}, errLogoutToken},
			{"foreign-issuer", "corp", func(t *testing.T, _ *accesstest.OIDCProvider) url.Values {
				return token(t, other, map[string]any{"sub": "alice"})
			}, errForeignIssuer},
			{"wrong-audience", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				raw, _ := is.LogoutToken("someone-else", map[string]any{"sub": "alice"})
				return url.Values{"logout_token": {raw}}
			}, errLogoutToken},
			{"no-event", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				return token(t, is, map[string]any{"sub": "alice", "events": nil})
			}, errLogoutToken},
			{"no-jti", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				return token(t, is, map[string]any{"sub": "alice", "jti": nil})
			}, errLogoutToken},
			{"nonce-present", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				return token(t, is, map[string]any{"sub": "alice", "nonce": "n"})
			}, errLogoutToken},
			{"no-sub-or-sid", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				return token(t, is, map[string]any{})
			}, errLogoutToken},
			{"expired", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				now := time.Now()
				return token(t, is, map[string]any{"sub": "alice", "iat": now.Add(-time.Hour).Unix(), "exp": now.Add(-2 * time.Minute).Unix()})
			}, errExpired},
			{"issued-in-the-future", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				return token(t, is, map[string]any{"sub": "alice", "iat": time.Now().Add(time.Hour).Unix(), "exp": time.Now().Add(2 * time.Hour).Unix()})
			}, errExpired},
			{"id-token-is-not-a-logout-token", "corp", func(t *testing.T, is *accesstest.OIDCProvider) url.Values {
				raw, _ := is.LogoutToken(testClientID, map[string]any{"sub": "alice", "events": nil, "jti": nil, "nonce": "n"})
				return url.Values{"logout_token": {raw}}
			}, errLogoutToken},
		} {
			t.Run(c.name, func(t *testing.T) {
				w, is := setup(t)
				rec := w.postLogout(c.provider, c.form(t, is))
				if rec.Code != http.StatusBadRequest || w.live() != 3 || rec.Header().Get("Content-Type") != "application/json" ||
					!strings.Contains(w.logged(), c.want.Error()) {
					t.Fatalf("%d live %d, log %s", rec.Code, w.live(), w.logged())
				}
			})
		}
	})
	t.Run("type-and-switch", func(t *testing.T) {
		w, is := setup(t)
		p := modelProvider("gh", accesstest.StartGitHub(t), "")
		w.src.put(p)
		if rec := w.postLogout("gh", token(t, is, map[string]any{"sub": "alice"})); rec.Code != http.StatusBadRequest {
			t.Fatal("github", rec.Code)
		}
		corp := openIDProvider("corp", is)
		corp.Enabled = false
		w.src.put(corp)
		if rec := w.postLogout("corp", token(t, is, map[string]any{"sub": "alice"})); rec.Code != http.StatusBadRequest || w.live() != 3 {
			t.Fatal("disabled", rec.Code)
		}
	})
	t.Run("body-bounded", func(t *testing.T) {
		w, _ := setup(t)
		big := url.Values{"logout_token": {strings.Repeat("a", maxLogoutBody)}}
		if rec := w.postLogout("corp", big); rec.Code != http.StatusBadRequest || !strings.Contains(w.logged(), errLogoutRequest.Error()) {
			t.Fatal(rec.Code)
		}
	})
	t.Run("settings-unreadable", func(t *testing.T) {
		w, is := setup(t)
		w.src.fail(errors.New("down"))
		if rec := w.postLogout("corp", token(t, is, map[string]any{"sub": "alice"})); rec.Code != http.StatusBadRequest {
			t.Fatal(rec.Code)
		}
	})
	t.Run("no-front-channel", func(t *testing.T) {
		w, _ := setup(t)
		for _, path := range []string{"/ui/native-login/oauth/corp/frontchannel-logout", "/ui/native-login/oauth/corp/logout"} {
			rec := httptest.NewRecorder()
			w.r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: %d", path, rec.Code)
			}
		}
		for _, r := range w.si.Callbacks() {
			if strings.Contains(r.Path, "front") {
				t.Fatal(r)
			}
		}
	})
	t.Run("mount-without-end-serves-no-backchannel", func(t *testing.T) {
		si := New(Config{Settings: &settingsSource{}, SignIn: true, Origin: testOrigin})
		r := chi.NewRouter()
		si.Mount(r, func(http.ResponseWriter, *http.Request, login.Completion, error) {})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/ui/native-login/oauth/corp/backchannel-logout", nil))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatal(rec.Code)
		}
	})
}

// TestUnitOAuthLoginJTISet bounds the replay set: expired entries are
// dropped when it is full, and a full set of live entries refuses.
func TestUnitOAuthLoginJTISet(t *testing.T) {
	j := &jtis{seen: map[string]time.Time{}}
	now := time.Now()
	for i := range maxJTIs {
		if ok, err := j.first(now, string(rune(i))+"k", now.Add(time.Minute)); !ok || err != nil {
			t.Fatal(i, ok, err)
		}
	}
	if _, err := j.first(now, "more", now.Add(time.Minute)); !errors.Is(err, errJTIFull) {
		t.Fatal(err)
	}
	if ok, err := j.first(now.Add(2*time.Minute), "more", now.Add(3*time.Minute)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := j.first(now, "more", now); ok {
		t.Fatal("reused")
	}
}
