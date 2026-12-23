package accesstest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// TestUnitOAuthProviders signs in through each model with x/oauth2, reads
// the user document in the provider's own field names, and shows each
// fault: an error answer, a wrong state echo and a missing email.
func TestUnitOAuthProviders(t *testing.T) {
	for _, tc := range []struct {
		start func(testing.TB) *OAuthProvider
		kind  OAuthProviderKind
		paths [3]string
		// login and email are the user document's fields for them.
		login, email string
	}{
		{StartGitHub, OAuthGitHub, [3]string{"/login/oauth/authorize", "/login/oauth/access_token", "/user"}, "login", "email"},
		{StartGoogle, OAuthGoogle, [3]string{"/o/oauth2/auth", "/oauth2/v3/token", "/oauth2/v1/userinfo"}, "id", "email"},
		{StartUAA, OAuthUAA, [3]string{"/oauth/authorize", "/oauth/token", "/userinfo"}, "user_name", "email"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			p := tc.start(t)
			if p.Kind() != tc.kind || p.AuthURL() != p.URL()+tc.paths[0] || p.TokenURL() != p.URL()+tc.paths[1] ||
				p.APIURL() != p.URL()+tc.paths[2] {
				t.Fatalf("URLs %s %s %s", p.AuthURL(), p.TokenURL(), p.APIURL())
			}
			p.Client("jfrog", "secret")
			client := clientFor(p.CertPool())
			ctx := oauth2Ctx(t, client)
			cfg := oauth2.Config{
				ClientID: "jfrog", ClientSecret: "secret",
				Endpoint:    oauth2.Endpoint{AuthURL: p.AuthURL(), TokenURL: p.TokenURL()},
				RedirectURL: "https://rp.test/artifactory/api/oauth2/loginResponse",
			}
			alice := OAuthUser{Login: "alice", ID: 42, Email: "alice@example.test", Name: "Alice"}
			signIn := func(faults ...OAuthFault) *url.URL {
				t.Helper()
				p.Queue(alice, faults...)
				back, err := p.SignIn(ctx, client, cfg.AuthCodeURL("st"))
				if err != nil {
					t.Fatal(err)
				}
				return back
			}
			user := func(back *url.URL) map[string]any {
				t.Helper()
				tok, err := cfg.Exchange(ctx, back.Query().Get("code"))
				if err != nil {
					t.Fatal(err)
				}
				resp, err := cfg.Client(ctx, tok).Get(p.APIURL())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				var doc map[string]any
				if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("user: %d %v", resp.StatusCode, err)
				}
				return doc
			}

			back := signIn()
			if back.Query().Get("state") != "st" || back.Path != "/artifactory/api/oauth2/loginResponse" {
				t.Fatalf("redirect %s", back)
			}
			doc := user(back)
			want := map[OAuthProviderKind]any{OAuthGitHub: "alice", OAuthGoogle: "42", OAuthUAA: "alice"}[tc.kind]
			if doc[tc.login] != want || doc[tc.email] != "alice@example.test" || doc["name"] != "Alice" {
				t.Fatalf("user %v", doc)
			}
			reqs := p.Requests()
			if reqs[0].Endpoint != "authorize" || reqs[0].RedirectURI != cfg.RedirectURL || reqs[1].Endpoint != "token" {
				t.Fatalf("requests %+v", reqs)
			}

			if q := signIn(FaultOAuthError).Query(); q.Get("error") != "access_denied" || q.Get("code") != "" {
				t.Fatalf("error answer %v", q)
			}
			if q := signIn(FaultOAuthWrongState).Query(); q.Get("state") == "st" {
				t.Fatalf("wrong state %v", q)
			}
			doc = user(signIn(FaultOAuthMissingEmail))
			if e, present := doc[tc.email]; tc.kind == OAuthGitHub && (!present || e != nil) || tc.kind != OAuthGitHub && present {
				t.Fatalf("missing email: %v", doc)
			}
			if p.Calls(tc.paths[0]) != 4 || p.Calls(tc.paths[1]) != 2 || p.Calls(tc.paths[2]) != 2 {
				t.Fatalf("calls %d %d %d", p.Calls(tc.paths[0]), p.Calls(tc.paths[1]), p.Calls(tc.paths[2]))
			}

			// Refusals: nobody queued, a wrong secret, a used code, no token.
			if _, err := p.SignIn(ctx, client, cfg.AuthCodeURL("st")); err == nil {
				t.Fatal("a sign-in with nobody queued was answered")
			}
			wrong := cfg
			wrong.ClientSecret = "nope"
			if _, err := wrong.Exchange(ctx, "x"); err == nil || !strings.Contains(err.Error(), "invalid_client") {
				t.Fatalf("a wrong secret: %v", err)
			}
			if _, err := cfg.Exchange(ctx, "x"); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
				t.Fatalf("an unknown code: %v", err)
			}
			// The Google model redeems a code only under the redirect_uri
			// it was issued to; the other models take any.
			elsewhere := cfg
			elsewhere.RedirectURL = "https://rp.test/artifactory/api/auth/oauth2/loginResponse"
			p.Queue(alice)
			back, err := p.SignIn(ctx, client, cfg.AuthCodeURL("st"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = elsewhere.Exchange(ctx, back.Query().Get("code"))
			if mismatch := err != nil && strings.Contains(err.Error(), "invalid_grant"); mismatch != (tc.kind == OAuthGoogle) {
				t.Fatalf("a token request under another redirect_uri: %v", err)
			}
			resp, err := client.Get(p.APIURL())
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("user without a token: %d", resp.StatusCode)
			}
		})
	}
}

// TestUnitOAuthProvidersGitHub covers GitHub's own shapes: the form-encoded
// token answer for a client that does not ask for JSON, the "token"
// authorization scheme, and /user/emails with and without the email.
func TestUnitOAuthProvidersGitHub(t *testing.T) {
	p := StartGitHub(t)
	p.Client("jfrog", "secret")
	client := clientFor(p.CertPool())
	ctx := t.Context()
	p.Queue(OAuthUser{Login: "bob", ID: 7, Email: "bob@example.test"})
	p.Queue(OAuthUser{Login: "bob", ID: 7, Email: "bob@example.test"}, FaultOAuthMissingEmail)
	emails := func() []map[string]any {
		t.Helper()
		back, err := p.SignIn(ctx, client, p.AuthURL()+"?client_id=jfrog&redirect_uri=https://rp.test/cb&state=s")
		if err != nil {
			t.Fatal(err)
		}
		form := url.Values{"client_id": {"jfrog"}, "client_secret": {"secret"}, "code": {back.Query().Get("code")}}
		resp, err := client.PostForm(p.TokenURL(), form)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		v, err := url.ParseQuery(string(raw))
		if err != nil || v.Get("token_type") != "bearer" || v.Get("access_token") == "" {
			t.Fatalf("token answer %q", raw)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.URL()+"/user/emails", nil)
		req.Header.Set("Authorization", "token "+v.Get("access_token"))
		er, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = er.Body.Close() }()
		var out []map[string]any
		if err := json.NewDecoder(er.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := emails(); len(got) != 1 || got[0]["email"] != "bob@example.test" || got[0]["primary"] != true || got[0]["verified"] != true {
		t.Fatalf("emails %v", got)
	}
	if got := emails(); len(got) != 0 {
		t.Fatalf("emails with missing-email %v", got)
	}
	resp, err := client.Get(p.URL() + "/user/emails")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || p.Calls("/user/emails") != 3 {
		t.Fatalf("emails without a token: %d, calls %d", resp.StatusCode, p.Calls("/user/emails"))
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL(), strings.NewReader("%zz"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a malformed token request: %d", resp.StatusCode)
	}
}

func oauth2Ctx(t *testing.T, client *http.Client) context.Context {
	return context.WithValue(t.Context(), oauth2.HTTPClient, client)
}

func TestUnitStaticOAuthSettings(t *testing.T) {
	snap, err := StaticOAuthSettings(accessapi.OAuthProvider{Name: "corp", Enabled: true}, "s").Snapshot(t.Context())
	if err != nil || !snap.General.EnableIntegration || len(snap.Providers) != 1 ||
		snap.Providers[0].Name != "corp" || snap.Providers[0].Revision == "" {
		t.Fatalf("%+v %v", snap, err)
	}
}
