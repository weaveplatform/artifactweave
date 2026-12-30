package oidcidp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

// TestUnitOAuthLoginTypes signs in through each provider type against
// QUA-01's in-process issuer and labelled models, and checks the assertion
// each builds and the redirect_uri each sent.
func TestUnitOAuthLoginTypes(t *testing.T) {
	t.Run("openid-issuer", func(t *testing.T) {
		is := accesstest.StartIssuer(t)
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		is.Primary.Queue(accesstest.Identity{Subject: "u-1", Claims: map[string]any{
			"preferred_username": "Alice", "email": "alice@example.com", "email_verified": true,
		}})
		got := w.signIn("corp", is.Primary.SignIn)
		if got.err != nil {
			t.Fatal(got.err)
		}
		a := got.c.Assertion
		if a.Provider != (accessapi.ExternalProvider{Kind: "oauth", Name: "corp"}) || a.Username != "Alice" ||
			a.Email != "alice@example.com" || a.Subject != is.Primary.URL()+" u-1" || a.Groups != nil || a.GroupsRead {
			t.Fatalf("assertion %+v", a)
		}
		snap, _ := w.src.Snapshot(t.Context())
		if a.Revision != revisionOf(snap.General, snap.Providers[0]) {
			t.Fatalf("revision %q", a.Revision)
		}
		reqs := is.Primary.Requests()
		if len(reqs) != 1 || reqs[0].RedirectURI != testOrigin+CallbackPath || reqs[0].CodeChallengeMethod != "S256" ||
			reqs[0].Nonce == "" || reqs[0].Scope != "openid email profile" {
			t.Fatalf("authorize requests %+v", reqs)
		}
	})
	t.Run("openid-unverified-email", func(t *testing.T) {
		is := accesstest.StartIssuer(t)
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		is.Primary.Queue(accesstest.Identity{Subject: "u-2", Claims: map[string]any{"email": "bob@example.com", "email_verified": false}})
		got := w.signIn("corp", is.Primary.SignIn)
		if got.err != nil || got.c.Assertion.Username != "u-2" || got.c.Assertion.Email != "" {
			t.Fatalf("%+v %v", got.c.Assertion, got.err)
		}
	})
	user := accesstest.OAuthUser{Login: "octo", ID: 42, Email: "octo@example.com", Name: "Octo", Domain: "Example.COM"}
	// Every type, Google included, is sent and answers at the one 7.x
	// callback (research 44, XR-15); the Google model also refuses a token
	// request whose redirect_uri is not the authorization request's.
	for _, c := range []struct {
		name, domain      string
		start             func(testing.TB) *accesstest.OAuthProvider
		username, subject string
	}{
		{"google", "example.com", accesstest.StartGoogle, "octo@example.com", "issuer 42"},
		{"github", "", accesstest.StartGitHub, "octo", "42"},
		{"github-enterprise", "", accesstest.StartGitHub, "octo", "42"},
		{"cloudfoundry", "", accesstest.StartUAA, "octo", "42"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := c.start(t)
			w := newWorld(t, m.CAPEM())
			w.src.put(modelProvider(c.name, m, c.domain))
			m.Queue(user)
			got := w.signIn(c.name, m.SignIn)
			if got.err != nil {
				t.Fatal(got.err)
			}
			a := got.c.Assertion
			if c.subject == "issuer 42" {
				// Google's subject is its ID token's iss and sub.
				c.subject = m.URL() + " 42"
			}
			if a.Username != c.username || a.Email != "octo@example.com" || a.Subject != c.subject || a.Provider.Name != c.name {
				t.Fatalf("assertion %+v", a)
			}
			sent := map[string]string{}
			for _, r := range m.Requests() {
				if r.Endpoint != "user" {
					sent[r.Endpoint] = r.RedirectURI
				}
			}
			want := testOrigin + CallbackPath
			if sent["authorize"] != want || sent["token"] != want {
				t.Fatalf("redirect_uri %v, want %q at authorize and token", sent, want)
			}
		})
	}
	t.Run("github-missing-email", func(t *testing.T) {
		m := accesstest.StartGitHub(t)
		w := newWorld(t, m.CAPEM())
		w.src.put(modelProvider("gh", m, ""))
		m.Queue(user, accesstest.FaultOAuthMissingEmail)
		got := w.signIn("gh", m.SignIn)
		if got.err != nil || got.c.Assertion.Username != "octo" || got.c.Assertion.Email != "" {
			t.Fatalf("%+v %v", got.c.Assertion, got.err)
		}
	})
	t.Run("provider-error-answer", func(t *testing.T) {
		m := accesstest.StartUAA(t)
		w := newWorld(t, m.CAPEM())
		w.src.put(modelProvider("uaa", m, ""))
		m.Queue(user, accesstest.FaultOAuthError)
		if got := w.signIn("uaa", m.SignIn); !errors.Is(got.err, errDenied) {
			t.Fatalf("error answer: %v", got.err)
		}
	})
	t.Run("wrong-state-echo", func(t *testing.T) {
		m := accesstest.StartUAA(t)
		w := newWorld(t, m.CAPEM())
		w.src.put(modelProvider("uaa", m, ""))
		m.Queue(user, accesstest.FaultOAuthWrongState)
		if got := w.signIn("uaa", m.SignIn); !errors.Is(got.err, errState) {
			t.Fatalf("wrong state: %v", got.err)
		}
	})
	t.Run("google-id-token", func(t *testing.T) {
		// Each refusal of Google's ID token (owner decision 27), and an
		// unverified email, which names no user.
		for _, c := range []struct {
			fault accesstest.OAuthFault
			want  error
		}{
			{accesstest.FaultGoogleWrongNonce, errNonce},
			{accesstest.FaultGoogleWrongAudience, errIDToken},
			{accesstest.FaultGoogleExpired, errExpired},
			{accesstest.FaultGoogleUnknownKey, errIDToken},
			{accesstest.FaultGoogleNoIDToken, errNoIDToken},
			{accesstest.FaultGoogleUnverifiedEmail, errNoUsername},
		} {
			t.Run(string(c.fault), func(t *testing.T) {
				m := accesstest.StartGoogle(t)
				w := newWorld(t, m.CAPEM())
				w.src.put(modelProvider("google", m, "example.com"))
				m.Queue(user, c.fault)
				if got := w.signIn("google", m.SignIn); !errors.Is(got.err, c.want) {
					t.Fatalf("%s: %v, want %v", c.fault, got.err, c.want)
				}
			})
		}
		t.Run("nonce-sent", func(t *testing.T) {
			m := accesstest.StartGoogle(t)
			w := newWorld(t, m.CAPEM())
			w.src.put(modelProvider("google", m, "example.com"))
			_, authorize := w.begin("google")
			if q := mustURL(t, authorize).Query(); q.Get("nonce") == "" || q.Get("code_challenge_method") != "S256" {
				t.Fatalf("authorize %s", authorize)
			}
		})
		t.Run("documented-urls-differ-from-discovery", func(t *testing.T) {
			// The model's discovery names Google's own endpoint paths, not
			// the JFrog-documented ones configured: no equality is required.
			m := accesstest.StartGoogle(t)
			w := newWorld(t, m.CAPEM())
			p := modelProvider("google", m, "example.com")
			if p.AuthURL != m.URL()+"/o/oauth2/auth" {
				t.Fatalf("configured %s", p.AuthURL)
			}
			w.src.put(p)
			m.Queue(user)
			if got := w.signIn("google", m.SignIn); got.err != nil {
				t.Fatal(got.err)
			}
		})
	})
	t.Run("google-domain", func(t *testing.T) {
		for _, u := range []accesstest.OAuthUser{
			{Login: "x", ID: 7, Email: "x@other.example", Domain: "other.example"},
			{Login: "x", ID: 7, Email: "x@example.com"},
		} {
			m := accesstest.StartGoogle(t)
			w := newWorld(t, m.CAPEM())
			w.src.put(modelProvider("google", m, "example.com"))
			m.Queue(u)
			_, authorize := w.begin("google")
			if q := mustURL(t, authorize).Query(); q.Get("hd") != "example.com" {
				t.Fatalf("hd not sent: %s", authorize)
			}
			back, err := m.SignIn(t.Context(), w.browser, authorize)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := w.serve(back.String()); !errors.Is(got.err, errDomain) {
				t.Fatalf("hd %q: %v", u.Domain, got.err)
			}
		}
	})
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// TestUnitOAuthLoginTrustBinding holds an openId sign-in to every ID-token
// check: the signature and its algorithm, the issuer and its origin, the
// audience and azp, the nonce, the expiry with 60 s of skew, the
// discovered endpoints and a key rotation.
func TestUnitOAuthLoginTrustBinding(t *testing.T) {
	type tc struct {
		name   string
		faults []accesstest.Fault
		claims map[string]any
		setup  func(w *world, is *accesstest.Issuer, p *oauth.Provider)
		want   error
	}
	// A token expiry is in whole seconds.
	expiry := time.Now().Add(time.Hour).Truncate(time.Second)
	cases := []tc{
		{name: "valid-control"},
		{
			name: "rotated-key", faults: []accesstest.Fault{accesstest.FaultRotatedKey}, want: errIDToken,
			setup: func(_ *world, is *accesstest.Issuer, _ *oauth.Provider) { is.Primary.Rotate(); is.Primary.Rotate() },
		},
		{name: "unknown-kid", faults: []accesstest.Fault{accesstest.FaultUnknownKey}, want: errIDToken},
		{name: "wrong-nonce", faults: []accesstest.Fault{accesstest.FaultWrongNonce}, want: errNonce},
		{name: "wrong-issuer", faults: []accesstest.Fault{accesstest.FaultWrongIssuer}, want: errForeignIssuer},
		{name: "wrong-audience", faults: []accesstest.Fault{accesstest.FaultWrongAudience}, want: errIDToken},
		{name: "alg-none", faults: []accesstest.Fault{accesstest.FaultAlgNone}, want: errIDToken},
		{name: "hs256", faults: []accesstest.Fault{accesstest.FaultHS256}, want: errIDToken},
		{name: "empty-sub", faults: []accesstest.Fault{accesstest.FaultEmptySubject}, want: errIDToken},
		{name: "azp-other-client", claims: map[string]any{"azp": "another-client"}, want: errAZP},
		{name: "azp-this-client", claims: map[string]any{"azp": testClientID}},
		{name: "expired-59s-accepted", claims: map[string]any{"exp": expiry.Unix()}, setup: func(w *world, _ *accesstest.Issuer, _ *oauth.Provider) {
			w.clock.stop(expiry.Add(59 * time.Second))
		}},
		{name: "expired-61s-refused", want: errExpired, claims: map[string]any{"exp": expiry.Unix()}, setup: func(w *world, _ *accesstest.Issuer, _ *oauth.Provider) {
			w.clock.stop(expiry.Add(61 * time.Second))
		}},
		{name: "issued-in-future", want: errExpired, setup: func(w *world, _ *accesstest.Issuer, _ *oauth.Provider) {
			w.clock.set(-2 * time.Minute)
		}},
		{name: "not-before-future", want: errExpired, claims: map[string]any{"nbf": time.Now().Add(5 * time.Minute).Unix()}},
		{name: "discovery-endpoint-mismatch", want: errEndpoints, setup: func(_ *world, _ *accesstest.Issuer, p *oauth.Provider) {
			p.APIURL += "/"
		}},
		{name: "issuer-other-origin", want: errForeignIssuer, setup: func(_ *world, is *accesstest.Issuer, p *oauth.Provider) {
			// authUrl on another origin than the issuer the token names.
			p.AuthURL = is.Other.URL() + "/authorize"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			w := newWorld(t, is.Primary.CAPEM(), is.Other.CAPEM())
			p := openIDProvider("corp", is.Primary)
			if c.setup != nil {
				c.setup(w, is, &p)
			}
			w.src.put(p)
			is.Primary.Queue(accesstest.Identity{Subject: "u-1", Claims: c.claims, Faults: c.faults})
			_, authorize := w.begin("corp")
			// The browser goes to the issuer whatever authUrl says, so the
			// case reaches the ID-token checks.
			authorize = strings.Replace(authorize, is.Other.URL(), is.Primary.URL(), 1)
			back, err := is.Primary.SignIn(t.Context(), w.browser, authorize)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := w.serve(back.String())
			if !errors.Is(got.err, c.want) || (c.want == nil) != (got.err == nil) {
				t.Fatalf("got %v, want %v", got.err, c.want)
			}
			if c.want != nil && got.c.Assertion.Username != "" {
				t.Fatalf("refused sign-in still asserted %+v", got.c.Assertion)
			}
			if c.want == errForeignIssuer && is.Other.Calls("/.well-known/openid-configuration")+is.Other.Calls("/jwks") != 0 {
				t.Fatal("the foreign issuer was contacted")
			}
		})
	}
	t.Run("rotation-accepted", func(t *testing.T) {
		is := accesstest.StartIssuer(t)
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		for range 2 {
			is.Primary.Queue(accesstest.Identity{Subject: "u-1"})
			if got := w.signIn("corp", is.Primary.SignIn); got.err != nil {
				t.Fatal(got.err)
			}
			// Each sign-in verifies against the JWKS as it is now, so a
			// key published since the last one is found.
			is.Primary.Rotate()
		}
		if n := is.Primary.Calls("/jwks"); n != 2 {
			t.Fatalf("JWKS fetched %d times, want once per sign-in", n)
		}
		if n := is.Primary.Calls("/.well-known/openid-configuration"); n != 1 {
			t.Fatalf("discovery fetched %d times, want once per revision", n)
		}
	})
	t.Run("dropped-key-after-warm-sign-in", func(t *testing.T) {
		// The key a first sign-in fetched is dropped from the JWKS by two
		// rotations; a token it signs is refused, not verified against
		// the earlier sign-in's key set.
		is := accesstest.StartIssuer(t)
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		is.Primary.Queue(accesstest.Identity{Subject: "u-1"})
		if got := w.signIn("corp", is.Primary.SignIn); got.err != nil {
			t.Fatal(got.err)
		}
		is.Primary.Rotate()
		is.Primary.Rotate()
		is.Primary.Queue(accesstest.Identity{Subject: "u-1", Faults: []accesstest.Fault{accesstest.FaultRotatedKey}})
		if got := w.signIn("corp", is.Primary.SignIn); !errors.Is(got.err, errIDToken) {
			t.Fatalf("dropped key: %v", got.err)
		}
	})
	t.Run("userinfo-subject-mismatch", func(t *testing.T) {
		m := startMiniIssuer(t, "someone-else")
		w := newWorld(t, m.caPEM)
		w.src.put(m.provider("mini"))
		state, authorize := w.begin("mini")
		nonce := mustURL(t, authorize).Query().Get("nonce")
		m.nonce.Store(&nonce)
		got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=c")
		if !errors.Is(got.err, errUserinfo) {
			t.Fatalf("got %v", got.err)
		}
	})
	t.Run("no-id-token", func(t *testing.T) {
		m := accesstest.StartUAA(t)
		w := newWorld(t, m.CAPEM())
		p := modelProvider("corp", m, "")
		p.Type = oauth.TypeOpenID
		w.src.put(p)
		m.Queue(accesstest.OAuthUser{Login: "x", ID: 1})
		if got := w.signIn("corp", m.SignIn); !errors.Is(got.err, errNoIDToken) {
			t.Fatalf("got %v", got.err)
		}
	})
}

// TestUnitOAuthLoginStateRecords holds the flow records to their bound,
// their expiry and single use, and to the provider that began them, and
// proves PKCE and the nonce are sent on every authorization request
// and the PKCE verifier is the one the token request carries.
func TestUnitOAuthLoginStateRecords(t *testing.T) {
	is := accesstest.StartIssuer(t)
	t.Run("pkce-and-nonce-sent", func(t *testing.T) {
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		for range 3 {
			is.Primary.Queue(accesstest.Identity{Subject: "u"})
			if got := w.signIn("corp", is.Primary.SignIn); got.err != nil {
				t.Fatal(got.err)
			}
		}
		seen := map[string]bool{}
		for _, r := range is.Primary.Requests() {
			if r.CodeChallengeMethod != "S256" || r.CodeChallenge == "" || r.Nonce == "" || seen[r.Nonce] || seen[r.CodeChallenge] {
				t.Fatalf("authorize request %+v", r)
			}
			seen[r.Nonce], seen[r.CodeChallenge] = true, true
		}
	})
	t.Run("pkce-verifier-differs", func(t *testing.T) {
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		is.Primary.Queue(accesstest.Identity{Subject: "u"})
		state, authorize := w.begin("corp")
		w.si.states.mu.Lock()
		for k, r := range w.si.states.m {
			r.verifier = "not-the-challenged-verifier-" + strings.Repeat("x", 20)
			w.si.states.m[k] = r
		}
		w.si.states.mu.Unlock()
		back, err := is.Primary.SignIn(t.Context(), w.browser, authorize)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := w.serve(back.String())
		if !errors.Is(got.err, errToken) || !strings.Contains(got.err.Error(), "invalid_grant") || got.c.State != state {
			t.Fatalf("got %v %+v", got.err, got.c)
		}
	})
	t.Run("single-use", func(t *testing.T) {
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		is.Primary.Queue(accesstest.Identity{Subject: "u"})
		_, authorize := w.begin("corp")
		back, err := is.Primary.SignIn(t.Context(), w.browser, authorize)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := w.serve(back.String()); got.err != nil {
			t.Fatal(got.err)
		}
		if got, rec := w.serve(back.String()); !errors.Is(got.err, errState) || rec.Code != http.StatusUnauthorized {
			t.Fatalf("replayed callback: %v %d", got.err, rec.Code)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		state, _ := w.begin("corp")
		w.clock.set(stateLifetime)
		if got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=x"); !errors.Is(got.err, errState) {
			t.Fatalf("expired state: %v", got.err)
		}
	})
	t.Run("bound", func(t *testing.T) {
		w := newWorld(t, is.Primary.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		p := w.provider("corp")
		for i := range maxStates {
			if _, err := p.Redirect(t.Context(), "state-"+strconv.Itoa(i)); err != nil {
				t.Fatalf("record %d: %v", i, err)
			}
		}
		if _, err := p.Redirect(t.Context(), "one-too-many"); !errors.Is(err, errFull) {
			t.Fatalf("record %d: %v", maxStates+1, err)
		}
		// Expired records make room again.
		w.clock.set(stateLifetime)
		if _, err := p.Redirect(t.Context(), "after-expiry"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("state-of-another-provider", func(t *testing.T) {
		// The record names the provider that started the flow; the
		// assertion is that provider's, so the session service, whose
		// pending sign-in names the provider the browser chose, refuses it
		// (session.Service.CompleteSSO; TestAccOAuthLoginRefusals).
		a, b := accesstest.StartIssuer(t), accesstest.StartIssuer(t)
		w := newWorld(t, a.Primary.CAPEM(), b.Primary.CAPEM())
		w.src.put(openIDProvider("a", a.Primary))
		w.src.put(openIDProvider("b", b.Primary))
		b.Primary.Queue(accesstest.Identity{Subject: "u"})
		got := w.signIn("b", b.Primary.SignIn)
		if got.err != nil || got.c.Assertion.Provider.Name != "b" {
			t.Fatalf("%+v %v", got.c.Assertion, got.err)
		}
		if len(a.Primary.Requests()) != 0 {
			t.Fatal("the other provider was asked")
		}
	})
}

// TestUnitOAuthLoginEnableDisable proves providers follow the settings at
// run time: a provider added is offered on the next call, one disabled,
// changed or removed is not, and a flow started before the change is
// refused at its callback without a call to the provider.
func TestUnitOAuthLoginEnableDisable(t *testing.T) {
	is := accesstest.StartIssuer(t)
	w := newWorld(t, is.Primary.CAPEM())
	if ps := w.si.Providers(t.Context()); len(ps) != 0 {
		t.Fatalf("providers before any: %d", len(ps))
	}
	p := openIDProvider("corp", is.Primary)
	w.src.put(p)
	if !w.provider("corp").Available(t.Context()) {
		t.Fatal("created provider not offered")
	}
	refused := func(change func()) {
		t.Helper()
		state, _ := w.begin("corp")
		change()
		got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=x")
		if !errors.Is(got.err, errChanged) {
			t.Fatalf("flow across a change: %v", got.err)
		}
	}
	refused(func() { p.Enabled = false; w.src.put(p) })
	if w.provider("corp").Available(t.Context()) {
		t.Fatal("disabled provider offered")
	}
	p.Enabled = true
	w.src.put(p)
	refused(func() { w.src.put(p) })
	refused(func() { w.src.general(accessapi.OAuthGeneral{EnableIntegration: true}) })
	refused(func() {
		w.src.general(accessapi.OAuthGeneral{EnableIntegration: false})
	})
	if w.provider("corp").Available(t.Context()) {
		t.Fatal("provider offered with the integration off")
	}
	w.src.general(accessapi.OAuthGeneral{EnableIntegration: true})
	refused(func() { w.src.remove("corp") })
	if len(w.si.Providers(t.Context())) != 0 {
		t.Fatal("removed provider listed")
	}
	if len(is.Primary.Requests()) != 0 {
		t.Fatal("a refused flow called the provider")
	}
	// Re-enabled, a new flow signs in.
	w.src.put(p)
	is.Primary.Queue(accesstest.Identity{Subject: "u"})
	if got := w.signIn("corp", is.Primary.SignIn); got.err != nil {
		t.Fatal(got.err)
	}
	off := New(Config{Settings: w.src, SignIn: false, Origin: testOrigin})
	for _, op := range off.Providers(t.Context()) {
		if op.Available(t.Context()) {
			t.Fatal("offered without native login")
		}
	}
}

// TestUnitOAuthLoginFederatedSettings maps each provider to publication's
// settings: the OAuth realm, no groups, the switches, and enabled only
// while integration, provider and native login all are.
func TestUnitOAuthLoginFederatedSettings(t *testing.T) {
	src := &settingsSource{}
	src.general(accessapi.OAuthGeneral{EnableIntegration: true, PersistUsers: true, AllowUserToAccessProfile: true})
	src.put(oauth.Provider{OAuthProvider: accessapi.OAuthProvider{Name: "on", Enabled: true}})
	src.put(oauth.Provider{OAuthProvider: accessapi.OAuthProvider{Name: "off"}})
	for _, signIn := range []bool{true, false} {
		ps, err := FederatedSource(src, signIn)(t.Context())
		if err != nil || len(ps) != 2 {
			t.Fatal(ps, err)
		}
		snap, _ := src.Snapshot(t.Context())
		for i, p := range ps {
			s, err := p.Settings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			want := signIn && p.Ref().Name == "on"
			if p.Ref() != (accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: snap.Providers[i].Name}) ||
				s.Enabled != want || s.Realm != model.RealmOAuth || s.SyncGroups || s.ReplaceGroups ||
				!s.AutoCreate || !s.ProfileUpdatable || s.Revision != revisionOf(snap.General, snap.Providers[i]) {
				t.Fatalf("signIn %v: %s: %+v", signIn, p.Ref(), s)
			}
		}
	}
	if _, err := FederatedSource(failingSource{}, true)(t.Context()); err == nil {
		t.Fatal("unreadable settings listed providers")
	}
	si := New(Config{Settings: failingSource{}, SignIn: true})
	if ps := si.Providers(t.Context()); ps != nil {
		t.Fatal("unreadable settings offered providers")
	}
}

type failingSource struct{}

var errUnreadable = errors.New("settings unreadable")

func (failingSource) Snapshot(context.Context) (oauth.Snapshot, error) {
	return oauth.Snapshot{}, errUnreadable
}

// TestUnitOAuthLoginOrigins holds Origins to authUrl's origin for each type
// and for GitHub Enterprise, and every Redirect inside it.
func TestUnitOAuthLoginOrigins(t *testing.T) {
	w := newWorld(t)
	for _, c := range []struct{ name, kind, auth, want string }{
		{"openid", oauth.TypeOpenID, "https://idp.example.com:8443/realms/x/auth", "https://idp.example.com:8443"},
		{"google", oauth.TypeGoogle, "https://accounts.google.com/o/oauth2/auth", "https://accounts.google.com"},
		{"github", oauth.TypeGitHub, "https://github.com/login/oauth/authorize", "https://github.com"},
		{"ghe", oauth.TypeGitHub, "https://ghe.example.com/login/oauth/authorize", "https://ghe.example.com"},
		{"uaa", oauth.TypeCloudFoundry, "https://login.sys.example.com/oauth/authorize", "https://login.sys.example.com"},
		{"loopback", oauth.TypeOpenID, "http://127.0.0.1:9000/authorize", "http://127.0.0.1:9000"},
	} {
		w.src.put(oauth.Provider{OAuthProvider: accessapi.OAuthProvider{
			Name: c.name, Enabled: true, Type: c.kind, ClientID: "id", AuthURL: c.auth,
			TokenURL: "https://token.example/t", APIURL: "https://api.example/u", Domain: "example.com",
		}})
		p := w.provider(c.name)
		origins := p.Origins(t.Context())
		if len(origins) != 1 || origins[0] != c.want {
			t.Fatalf("%s: origins %v", c.name, origins)
		}
		u, err := p.Redirect(t.Context(), "state-"+c.name)
		if err != nil || originOf(u) != c.want || p.LogoutURL(t.Context()) != "" || p.Label() != c.name {
			t.Fatalf("%s: redirect %s %v", c.name, u, err)
		}
		redirect := mustURL(t, u).Query().Get("redirect_uri")
		if want := testOrigin + CallbackPath; redirect != want {
			t.Fatalf("%s: redirect_uri %s, want %s", c.name, redirect, want)
		}
	}
	w.src.put(oauth.Provider{OAuthProvider: accessapi.OAuthProvider{Name: "bad", AuthURL: "::"}})
	if o := w.provider("bad").Origins(t.Context()); o != nil {
		t.Fatalf("origins of an unparsable authUrl: %v", o)
	}
}

// TestUnitOAuthLoginMountsPerRouter mounts one SignIn on two routers and on
// one router twice: every router answers both callbacks, and none panics.
func TestUnitOAuthLoginMountsPerRouter(t *testing.T) {
	si := New(Config{Settings: &settingsSource{}, SignIn: true, Origin: testOrigin})
	if err := login.CheckAdapters([]login.Adapter{si}); err != nil {
		t.Fatal(err)
	}
	var calls int
	complete := func(w http.ResponseWriter, _ *http.Request, _ login.Completion, err error) {
		calls++
		if !errors.Is(err, errState) {
			t.Errorf("unknown state: %v", err)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}
	a, b := chi.NewRouter(), chi.NewRouter()
	si.Mount(a, complete)
	si.Mount(b, complete)
	si.Mount(a, complete)
	for _, r := range []chi.Router{a, b} {
		if rec := newRecorder(t, r, CallbackPath+"?state=unknown&code=x"); rec != http.StatusUnauthorized {
			t.Fatalf("%s: %d", CallbackPath, rec)
		}
		// Google's former auth/ path is not served (research 44, XR-15).
		if rec := newRecorder(t, r, "/artifactory/api/auth/oauth2/loginResponse?state=unknown&code=x"); rec != http.StatusNotFound {
			t.Fatalf("auth/ path: %d", rec)
		}
	}
	if calls != 2 {
		t.Fatalf("%d completions, want 2", calls)
	}
	for _, rt := range si.Callbacks() {
		if rt.Method == http.MethodGet && rt.Path != CallbackPath {
			t.Fatalf("callback %+v besides %s", rt, CallbackPath)
		}
	}
}

// TestUnitOAuthLoginSharedCallback proves that at the one callback every
// provider type shares (research 44, XR-15) the flow record, keyed by
// state, fixes the provider and its type: a Google state is verified as
// Google's ID token, an openId state as openId's, and a provider whose type
// is no longer the record's is refused before any provider call.
func TestUnitOAuthLoginSharedCallback(t *testing.T) {
	user := accesstest.OAuthUser{Login: "octo", ID: 42, Email: "octo@example.com", Domain: "example.com"}
	start := func(t *testing.T) (*world, *accesstest.Issuer, *accesstest.OAuthProvider) {
		t.Helper()
		is, g := accesstest.StartIssuer(t), accesstest.StartGoogle(t)
		w := newWorld(t, is.Primary.CAPEM(), g.CAPEM())
		w.src.put(openIDProvider("corp", is.Primary))
		w.src.put(modelProvider("google", g, "example.com"))
		return w, is, g
	}
	t.Run("google-state-gets-googles-checks", func(t *testing.T) {
		w, is, g := start(t)
		g.Queue(user)
		got := w.signIn("google", g.SignIn)
		if got.err != nil || got.c.Assertion.Provider.Name != "google" || got.c.Assertion.Subject != g.URL()+" 42" {
			t.Fatalf("google sign-in: %+v %v", got.c.Assertion, got.err)
		}
		// Refusals only Google's checks give (owner decision 27): an
		// account outside the domain, and an ID token's faults.
		for _, c := range []struct {
			user  accesstest.OAuthUser
			fault accesstest.OAuthFault
			want  error
		}{
			{accesstest.OAuthUser{Login: "x", ID: 7, Email: "x@other.com", Domain: "other.com"}, "", errDomain},
			{user, accesstest.FaultGoogleWrongNonce, errNonce},
			{user, accesstest.FaultGoogleUnknownKey, errIDToken},
			{user, accesstest.FaultGoogleNoIDToken, errNoIDToken},
		} {
			var faults []accesstest.OAuthFault
			if c.fault != "" {
				faults = append(faults, c.fault)
			}
			g.Queue(c.user, faults...)
			if got := w.signIn("google", g.SignIn); !errors.Is(got.err, c.want) {
				t.Fatalf("%s %s: %v, want %v", c.user.Domain, c.fault, got.err, c.want)
			}
		}
		if n := len(is.Primary.Requests()); n != 0 {
			t.Fatalf("%d openId issuer requests for Google states", n)
		}
	})
	t.Run("openid-state-gets-openids-checks", func(t *testing.T) {
		w, is, g := start(t)
		is.Primary.Queue(accesstest.Identity{Subject: "u-1"})
		got := w.signIn("corp", is.Primary.SignIn)
		if got.err != nil || got.c.Assertion.Provider.Name != "corp" || got.c.Assertion.Subject != is.Primary.URL()+" u-1" {
			t.Fatalf("openId sign-in: %+v %v", got.c.Assertion, got.err)
		}
		for _, c := range []struct {
			fault accesstest.Fault
			want  error
		}{
			{accesstest.FaultWrongIssuer, errForeignIssuer},
			{accesstest.FaultWrongNonce, errNonce},
			{accesstest.FaultAlgNone, errIDToken},
		} {
			is.Primary.Queue(accesstest.Identity{Subject: "u-1", Faults: []accesstest.Fault{c.fault}})
			if got := w.signIn("corp", is.Primary.SignIn); !errors.Is(got.err, c.want) {
				t.Fatalf("%s: %v, want %v", c.fault, got.err, c.want)
			}
		}
		if n := len(g.Requests()); n != 0 {
			t.Fatalf("%d Google requests for openId states", n)
		}
	})
	t.Run("type-fixed-by-record", func(t *testing.T) {
		// The record's type is compared with the provider's even were the
		// revision kept: a state begun as one type is never verified as
		// another, whichever way round.
		for _, c := range []struct{ name, now string }{
			{"google", oauth.TypeOpenID},
			{"corp", oauth.TypeGoogle},
		} {
			w, is, g := start(t)
			state, _ := w.begin(c.name)
			w.src.retype(c.name, c.now)
			got, rec := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=x")
			if !errors.Is(got.err, errChanged) || rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s retyped %s: %v %d", c.name, c.now, got.err, rec.Code)
			}
			if n := len(is.Primary.Requests()) + len(g.Requests()); n != 0 {
				t.Fatalf("%s: %d provider requests for a refused callback", c.name, n)
			}
		}
	})
}
