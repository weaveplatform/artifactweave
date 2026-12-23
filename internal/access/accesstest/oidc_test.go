package accesstest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	rpClient   = "artifactweave"
	rpSecret   = "rp-secret"
	rpCallback = "https://rp.test/callback"
	rpMaxAge   = 300
)

// relyingParty is the minimal client the OIDC self-tests sign in with:
// go-oidc's verifier and x/oauth2's code exchange with PKCE, plus the
// checks go-oidc leaves to its caller. The verifier refuses wrong-issuer,
// wrong-audience, hs256, alg-none, unknown-kid and rotated-key; the test's
// own checks refuse wrong-nonce, empty-sub, no-auth-time and old-auth-time
// (go-oidc returns the nonce and auth_time without judging them, and does
// not require a subject); the token exchange refuses a wrong PKCE
// verifier.
type relyingParty struct {
	p        *OIDCProvider
	client   *http.Client
	cfg      oauth2.Config
	verifier *oidc.IDTokenVerifier
}

var (
	errNonce    = errors.New("the ID token's nonce is not the request's")
	errSubject  = errors.New("the ID token has no subject")
	errAuthTime = errors.New("the ID token's auth_time is missing or older than max_age")
)

func newRelyingParty(t *testing.T, p *OIDCProvider) *relyingParty {
	t.Helper()
	p.Client(rpClient, rpSecret, rpCallback)
	rp := &relyingParty{p: p, client: clientFor(p.CertPool())}
	provider, err := oidc.NewProvider(rp.ctx(t.Context()), p.URL())
	if err != nil {
		t.Fatal(err)
	}
	rp.verifier = provider.Verifier(&oidc.Config{ClientID: rpClient})
	rp.cfg = oauth2.Config{
		ClientID: rpClient, ClientSecret: rpSecret, Endpoint: provider.Endpoint(),
		RedirectURL: rpCallback, Scopes: []string{oidc.ScopeOpenID, "email"},
	}
	return rp
}

func (rp *relyingParty) ctx(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, rp.client)
}

// code runs the authorization request for the next queued identity and
// returns the code and the PKCE verifier and nonce it was sent with.
func (rp *relyingParty) code(t *testing.T) (code, verifier, nonce string) {
	t.Helper()
	verifier, nonce = oauth2.GenerateVerifier(), randomToken()
	at := rp.cfg.AuthCodeURL("state-1", oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("max_age", "300"))
	back, err := rp.p.SignIn(t.Context(), rp.client, at)
	if err != nil {
		t.Fatal(err)
	}
	if back.Query().Get("state") != "state-1" || back.Query().Get("error") != "" {
		t.Fatalf("redirect %s", back)
	}
	return back.Query().Get("code"), verifier, nonce
}

// signIn is a whole sign-in through the relying party: the ID token it
// would accept, or why it refuses.
func (rp *relyingParty) signIn(t *testing.T, id Identity) (*oidc.IDToken, error) {
	t.Helper()
	rp.p.Queue(id)
	code, verifier, nonce := rp.code(t)
	tok, err := rp.cfg.Exchange(rp.ctx(t.Context()), code, oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := rp.verifier.Verify(rp.ctx(t.Context()), raw)
	if err != nil {
		return nil, err
	}
	var claims struct {
		AuthTime *int64 `json:"auth_time"`
	}
	if err := idt.Claims(&claims); err != nil {
		return nil, err
	}
	switch {
	case idt.Nonce != nonce:
		return nil, errNonce
	case idt.Subject == "":
		return nil, errSubject
	case claims.AuthTime == nil || time.Since(time.Unix(*claims.AuthTime, 0)) > rpMaxAge*time.Second:
		return nil, errAuthTime
	}
	return idt, nil
}

// TestUnitIssuerFaults proves each fault real: the clean sign-in is
// accepted, and each fault is refused by the verifier or by the relying
// party's own checks, for its own reason.
func TestUnitIssuerFaults(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		iss := StartIssuer(t)
		rp := newRelyingParty(t, iss.Primary)
		idt, err := rp.signIn(t, Identity{Subject: "alice", Claims: map[string]any{"email": "alice@example.test"}})
		if err != nil {
			t.Fatal(err)
		}
		var c struct{ Email string }
		if err := idt.Claims(&c); err != nil || idt.Subject != "alice" || c.Email != "alice@example.test" {
			t.Fatalf("claims %+v, %v", c, err)
		}
	})
	for _, tc := range []struct {
		fault Fault
		// want is the relying party's own refusal, or nil for the
		// verifier's, whose message carries text.
		want error
		text string
	}{
		{FaultWrongNonce, errNonce, ""},
		{FaultWrongIssuer, nil, "id token issued by a different provider"},
		{FaultWrongAudience, nil, "expected audience"},
		{FaultHS256, nil, "unexpected signature algorithm"},
		{FaultAlgNone, nil, "malformed jwt"},
		{FaultUnknownKey, nil, "failed to verify signature"},
		{FaultEmptySubject, errSubject, ""},
		{FaultNoAuthTime, errAuthTime, ""},
		{FaultOldAuthTime, errAuthTime, ""},
		{FaultRotatedKey, nil, "failed to verify signature"},
	} {
		t.Run(string(tc.fault), func(t *testing.T) {
			iss := StartIssuer(t)
			if tc.fault == FaultRotatedKey {
				iss.Primary.Rotate()
				iss.Primary.Rotate()
			}
			rp := newRelyingParty(t, iss.Primary)
			_, err := rp.signIn(t, Identity{Subject: "alice", Faults: []Fault{tc.fault}})
			switch {
			case err == nil:
				t.Fatalf("%s was accepted", tc.fault)
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("refused for another reason: %v, want %v", err, tc.want)
			case tc.want == nil && !strings.Contains(err.Error(), tc.text):
				t.Fatalf("refused for another reason: %v, want %q", err, tc.text)
			}
		})
	}
}

// TestUnitIssuerRotatedKeyNeedsAFreshKeySet: a relying party that verified
// a token before two rotations still holds the dropped key in go-oidc's
// key set cache, and accepts rotated-key's token, which shows the token is
// otherwise valid and signed by a key that was once published. A fresh
// key set refuses it (TestUnitIssuerFaults), which is what a relying party
// that trusts only the current JWKS must do.
func TestUnitIssuerRotatedKeyNeedsAFreshKeySet(t *testing.T) {
	iss := StartIssuer(t)
	rp := newRelyingParty(t, iss.Primary)
	if _, err := rp.signIn(t, Identity{Subject: "alice"}); err != nil {
		t.Fatal(err)
	}
	first := iss.Primary.KeyID()
	iss.Primary.Rotate()
	iss.Primary.Rotate()
	if iss.Primary.KeyID() == first {
		t.Fatal("Rotate kept the kid")
	}
	if _, err := rp.signIn(t, Identity{Subject: "alice", Faults: []Fault{FaultRotatedKey}}); err != nil {
		t.Fatalf("the cached key set refused the dropped key's token: %v", err)
	}
	keys := jwksKids(t, rp)
	if len(keys) != 2 || keys[0] != iss.Primary.KeyID() || keys[1] == first {
		t.Fatalf("JWKS kids %v after two rotations from %s", keys, first)
	}
}

func jwksKids(t *testing.T, rp *relyingParty) []string {
	t.Helper()
	resp, err := rp.client.Get(rp.p.URL() + "/jwks")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var set struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		t.Fatal(err)
	}
	var kids []string
	for _, k := range set.Keys {
		if _, ok := k["x5t"]; ok || k["x5t#S256"] == nil || k["x5c"] == nil {
			t.Fatalf("key %v: want x5c and x5t#S256 and no x5t", k)
		}
		kids = append(kids, k["kid"].(string))
	}
	return kids
}

// TestUnitIssuerEnforcesPKCE: a token request whose code_verifier does
// not match the code_challenge is refused with invalid_grant, and the
// matching one succeeds.
func TestUnitIssuerEnforcesPKCE(t *testing.T) {
	iss := StartIssuer(t)
	rp := newRelyingParty(t, iss.Primary)
	iss.Primary.Queue(Identity{Subject: "alice"})
	code, _, _ := rp.code(t)
	_, err := rp.cfg.Exchange(rp.ctx(t.Context()), code, oauth2.VerifierOption(oauth2.GenerateVerifier()))
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) || re.ErrorCode != "invalid_grant" {
		t.Fatalf("a mismatched verifier: %v", err)
	}
	iss.Primary.Queue(Identity{Subject: "alice"})
	code, verifier, _ := rp.code(t)
	if _, err := rp.cfg.Exchange(rp.ctx(t.Context()), code, oauth2.VerifierOption(verifier)); err != nil {
		t.Fatalf("the matching verifier: %v", err)
	}
	reqs := iss.Primary.Requests()
	if len(reqs) != 2 || reqs[0].CodeChallengeMethod != "S256" || reqs[0].Nonce == "" || reqs[0].MaxAge != rpMaxAge {
		t.Fatalf("requests %+v", reqs)
	}
}

// TestUnitIssuerEndpoints covers the issuer's answers outside the happy
// path: userinfo, the refusals of authorize and token, and the request
// counts.
func TestUnitIssuerEndpoints(t *testing.T) {
	iss := StartIssuer(t)
	p := iss.Primary
	rp := newRelyingParty(t, p)
	ctx := t.Context()

	// userinfo for an issued access token, and not without one.
	p.Queue(Identity{Subject: "bob", Claims: map[string]any{"email": "bob@example.test"}})
	code, verifier, _ := rp.code(t)
	tok, err := rp.cfg.Exchange(rp.ctx(ctx), code, oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatal(err)
	}
	provider, err := oidc.NewProvider(rp.ctx(ctx), p.URL())
	if err != nil {
		t.Fatal(err)
	}
	info, err := provider.UserInfo(rp.ctx(ctx), oauth2.StaticTokenSource(tok))
	if err != nil || info.Subject != "bob" || info.Email != "bob@example.test" {
		t.Fatalf("userinfo %+v, %v", info, err)
	}
	if _, err := provider.UserInfo(rp.ctx(ctx), oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "nope"})); err == nil {
		t.Fatal("userinfo answered an unknown token")
	}
	// The same code twice.
	if _, err := rp.cfg.Exchange(rp.ctx(ctx), code, oauth2.VerifierOption(verifier)); err == nil {
		t.Fatal("a code was exchanged twice")
	}

	authorize := func(q url.Values) (int, url.Values) {
		t.Helper()
		resp, err := rp.client.Get(p.URL() + "/authorize?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		loc, _ := resp.Location()
		if loc == nil {
			return resp.StatusCode, nil
		}
		return resp.StatusCode, loc.Query()
	}
	base := func() url.Values {
		return url.Values{
			"client_id": {rpClient}, "redirect_uri": {rpCallback}, "response_type": {"code"},
			"code_challenge": {"x"}, "code_challenge_method": {"S256"}, "state": {"s"},
		}
	}
	for name, tc := range map[string]struct {
		edit   func(url.Values)
		status int
		err    string
	}{
		"unknown client":   {func(v url.Values) { v.Set("client_id", "nobody") }, http.StatusBadRequest, ""},
		"unregistered uri": {func(v url.Values) { v.Set("redirect_uri", "https://evil.test/cb") }, http.StatusBadRequest, ""},
		"implicit flow":    {func(v url.Values) { v.Set("response_type", "token") }, http.StatusFound, "unsupported_response_type"},
		"plain PKCE":       {func(v url.Values) { v.Set("code_challenge_method", "plain") }, http.StatusFound, "invalid_request"},
		"nobody queued":    {func(url.Values) {}, http.StatusFound, "login_required"},
	} {
		v := base()
		tc.edit(v)
		status, q := authorize(v)
		if status != tc.status || (tc.err != "" && (q.Get("error") != tc.err || q.Get("state") != "s")) {
			t.Errorf("%s: %d %v", name, status, q)
		}
	}

	token := func(form url.Values, basic bool) string {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.URL()+"/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if basic {
			req.SetBasicAuth(rpClient, rpSecret)
		}
		resp, err := rp.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var e struct{ Error string }
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return e.Error
	}
	if got := token(url.Values{"client_id": {rpClient}, "client_secret": {"wrong"}}, false); got != "invalid_client" {
		t.Errorf("a wrong secret: %s", got)
	}
	if got := token(url.Values{"grant_type": {"password"}}, true); got != "unsupported_grant_type" {
		t.Errorf("another grant: %s", got)
	}
	p.Queue(Identity{Subject: "carol"})
	code, verifier, _ = rp.code(t)
	if got := token(url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
		"redirect_uri": {"https://rp.test/other"},
	}, true); got != "invalid_grant" {
		t.Errorf("another redirect_uri: %s", got)
	}
	// rotated-key before any key was dropped.
	p.Queue(Identity{Subject: "carol", Faults: []Fault{FaultRotatedKey}})
	code, verifier, _ = rp.code(t)
	if got := token(url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {rpCallback},
	}, true); got != "server_error" {
		t.Errorf("rotated-key with no dropped key: %s", got)
	}
	if _, err := p.SignIn(ctx, rp.client, p.URL()+"/jwks"); err == nil {
		t.Error("a page that is not a redirect was read as one")
	}
	if _, err := p.SignIn(ctx, rp.client, "://"); err == nil {
		t.Error("a bad URL was followed")
	}
	if _, err := p.SignIn(ctx, rp.client, "https://127.0.0.1:1/"); err == nil {
		t.Error("an unreachable issuer answered")
	}
	if p.Calls("/authorize") < 8 || p.Calls("/token") < 6 || p.Calls("/userinfo") != 2 ||
		p.Calls("/.well-known/openid-configuration") != 2 {
		t.Errorf("calls: authorize %d, token %d, userinfo %d, discovery %d", p.Calls("/authorize"),
			p.Calls("/token"), p.Calls("/userinfo"), p.Calls("/.well-known/openid-configuration"))
	}
	if iss.Other.URL() == p.URL() {
		t.Error("the pair shares a URL")
	}
}

func TestUnitIssuerLogoutToken(t *testing.T) {
	p := StartIssuer(t).Primary
	raw, err := p.LogoutToken("client", map[string]any{"sub": "s", "jti": nil})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		t.Fatal(raw)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["sub"] != "s" || claims["aud"] != "client" || claims["iss"] != p.URL() || claims["jti"] != nil || claims["events"] == nil {
		t.Fatalf("%v", claims)
	}
}
