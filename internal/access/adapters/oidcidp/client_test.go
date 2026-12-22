package oidcidp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	jose "github.com/go-jose/go-jose/v4"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

func newRecorder(t *testing.T, h http.Handler, target string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
	return rec.Code
}

// testServer is a loopback TLS server with the routes a test gives it,
// and the PEM of its certificate.
func testServer(t *testing.T, routes func(chi.Router)) (*httptest.Server, []byte) {
	t.Helper()
	r := chi.NewRouter()
	routes(r)
	srv := httptest.NewTLSServer(r)
	t.Cleanup(srv.Close)
	return srv, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

// provider is an openId provider whose endpoints are srv's.
func serverProvider(name, base string) oauth.Provider {
	return oauth.Provider{
		OAuthProvider: accessapi.OAuthProvider{
			Name: name, Enabled: true, Type: oauth.TypeOpenID, ClientID: testClientID,
			AuthURL: base + "/authorize", TokenURL: base + "/token", APIURL: base + "/userinfo",
		},
		Secret: oauth.SecretOf(testSecret),
	}
}

// miniIssuer is an OpenID Provider reduced to what one refusal needs: its
// discovery lists no userinfo endpoint, so apiUrl may name any userinfo,
// and its userinfo answers a subject the ID token does not carry.
type miniIssuer struct {
	srv   *httptest.Server
	caPEM []byte
	nonce atomic.Pointer[string]
}

func startMiniIssuer(t *testing.T, userinfoSub string) *miniIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := &miniIssuer{}
	m.srv, m.caPEM = testServer(t, func(r chi.Router) {
		r.Get("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
			u := m.srv.URL
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": u, "authorization_endpoint": u + "/authorize", "token_endpoint": u + "/token", "jwks_uri": u + "/jwks",
			})
		})
		r.Get("/jwks", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
		})
		r.Post("/token", func(w http.ResponseWriter, _ *http.Request) {
			nonce := ""
			if n := m.nonce.Load(); n != nil {
				nonce = *n
			}
			claims, _ := json.Marshal(map[string]any{
				"iss": m.srv.URL, "sub": "u-1", "aud": testClientID, "nonce": nonce,
				"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
			})
			signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k"))
			jws, _ := signer.Sign(claims)
			raw, _ := jws.CompactSerialize()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": raw})
		})
		r.Get("/userinfo", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"sub": userinfoSub})
		})
	})
	return m
}

func (m *miniIssuer) provider(name string) oauth.Provider { return serverProvider(name, m.srv.URL) }

// TestUnitOAuthLoginTokenErrors holds every way a token endpoint can fail
// to a fixed refusal: the endpoint's answer, which a provider may fill
// with the client secret and the code it was sent, reaches no error, page
// or log, and only an RFC 6749 error code is kept.
func TestUnitOAuthLoginTokenErrors(t *testing.T) {
	const code = "authorization-code-fixture-9d2e"
	echo := func(w http.ResponseWriter, r *http.Request, status int, contentType string) {
		_ = r.ParseForm()
		_, secret, _ := r.BasicAuth()
		body := "client_secret=" + secret + r.PostForm.Get("client_secret") + " code=" + r.PostForm.Get("code")
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		if contentType == "application/json" {
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": body})
			return
		}
		_, _ = io.WriteString(w, body)
	}
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		want    error
		code    string
	}{
		{"oauth-error-json", func(w http.ResponseWriter, r *http.Request) { echo(w, r, http.StatusBadRequest, "application/json") }, errToken, "invalid_grant"},
		{"server-error-text", func(w http.ResponseWriter, r *http.Request) { echo(w, r, http.StatusInternalServerError, "text/plain") }, errToken, "unrecognised"},
		{"github-200-error", func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
			_, _ = io.WriteString(w, url.Values{"error": {"bad_verification_code"}, "error_description": {"code " + r.PostForm.Get("code") + " " + testSecret}}.Encode())
		}, errToken, "bad_verification_code"},
		{"error-code-not-a-code", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "<b>" + testSecret + "</b>"})
		}, errToken, "unrecognised"},
		{"no-access-token", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"token_type":"bearer","note":"`+testSecret+`"}`)
		}, errUnreachable, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, ca := testServer(t, func(r chi.Router) { r.Post("/token", c.handler) })
			w := newWorld(t, ca)
			p := serverProvider("corp", srv.URL)
			p.Type = oauth.TypeCloudFoundry
			w.src.put(p)
			state, _ := w.begin("corp")
			got, rec := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=" + code)
			if !errors.Is(got.err, c.want) || (c.code != "" && !strings.HasSuffix(got.err.Error(), ": "+c.code)) {
				t.Fatalf("got %v, want %v with %q", got.err, c.want, c.code)
			}
			noLeak(t, "the refusal", got.err.Error(), code)
			noLeak(t, "the page", rec.Body.String(), code)
			noLeak(t, "the log", w.logged(), code)
			if !strings.Contains(w.logged(), "oauth sign-in refused") {
				t.Fatalf("refusal not logged: %s", w.logged())
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		srv, ca := testServer(t, func(chi.Router) {})
		srv.Close()
		w := newWorld(t, ca)
		w.src.put(serverProvider("corp", srv.URL))
		state, _ := w.begin("corp")
		if got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=" + code); !errors.Is(got.err, errUnreachable) {
			t.Fatalf("got %v", got.err)
		}
	})
	t.Run("settings-unreadable", func(t *testing.T) {
		w := newWorld(t)
		w.src.put(serverProvider("corp", "https://idp.example"))
		state, _ := w.begin("corp")
		w.si.cfg.Settings = failingSource{}
		if got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=" + code); !errors.Is(got.err, errSettings) {
			t.Fatalf("got %v", got.err)
		}
	})
	t.Run("no-code", func(t *testing.T) {
		w := newWorld(t)
		w.src.put(serverProvider("corp", "https://idp.example"))
		state, _ := w.begin("corp")
		if got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state)); !errors.Is(got.err, errNoCode) {
			t.Fatalf("got %v", got.err)
		}
	})
	if oauthCode(strings.Repeat("a", 65)) != "unrecognised" {
		t.Fatal("an overlong code kept")
	}
}

// counting counts the requests the registered client sends.
type counting struct {
	base http.RoundTripper
	mu   sync.Mutex
	n    int
}

func (c *counting) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.base.RoundTrip(r) //nolint:wrapcheck // the counted transport's own error
}

func (c *counting) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.n }

// failingTransport stands in for http.DefaultTransport: any request through
// it is a call that skipped the registered client.
type failingTransport struct{ t *testing.T }

func (f failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("a request went through http.DefaultTransport: %s", r.URL.Redacted())
	return nil, errors.New("default transport used")
}

// TestUnitOAuthLoginClientOnly runs every type's flow with
// http.DefaultTransport failing the test, so a call that fell back to the
// default client (x/oauth2 and go-oidc both do without a client in the
// context) fails it, and counts that every provider call went through the
// registered client. It also holds the client to its 1 MiB cap and to
// following no redirect.
func TestUnitOAuthLoginClientOnly(t *testing.T) {
	before := http.DefaultTransport
	http.DefaultTransport = failingTransport{t}
	t.Cleanup(func() { http.DefaultTransport = before })
	is := accesstest.StartIssuer(t)
	gh, google, uaa := accesstest.StartGitHub(t), accesstest.StartGoogle(t), accesstest.StartUAA(t)
	var counter *counting
	w := newWorldWith(t, func(rt http.RoundTripper) http.RoundTripper { counter = &counting{base: rt}; return counter },
		is.Primary.CAPEM(), gh.CAPEM(), google.CAPEM(), uaa.CAPEM())
	w.src.put(openIDProvider("openid", is.Primary))
	w.src.put(modelProvider("github", gh, ""))
	w.src.put(modelProvider("google", google, "example.com"))
	w.src.put(modelProvider("uaa", uaa, ""))
	user := accesstest.OAuthUser{Login: "u", ID: 1, Email: "u@example.com", Domain: "example.com"}
	// token, discovery, keys and userinfo; token, user and emails; token and
	// userinfo twice.
	want := 4 + 3 + 2 + 2
	is.Primary.Queue(accesstest.Identity{Subject: "u"})
	gh.Queue(user)
	google.Queue(user)
	uaa.Queue(user)
	for _, s := range []struct {
		name string
		in   signer
	}{{"openid", is.Primary}, {"github", gh}, {"google", google}, {"uaa", uaa}} {
		if got := w.signIn(s.name, s.in.SignIn); got.err != nil {
			t.Fatalf("%s: %v", s.name, got.err)
		}
	}
	if n := counter.count(); n != want {
		t.Fatalf("the registered client sent %d requests, want %d", n, want)
	}
	t.Run("cap", func(t *testing.T) {
		for _, c := range []struct {
			size int
			ok   bool
		}{{MaxBody, true}, {MaxBody + 1, false}} {
			srv, ca := testServer(t, func(r chi.Router) {
				r.Get("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, c.size)) })
			})
			roots := newWorld(t, ca).browser.Transport.(*http.Transport).TLSClientConfig.RootCAs
			client := NewClient(Options{RootCAs: roots})
			resp, err := client.Get(srv.URL) //nolint:noctx // a test's one request
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if c.ok != (err == nil) || (!c.ok && (!errors.Is(err, errTooLarge) || len(body) > MaxBody)) {
				t.Fatalf("%d bytes: read %d, %v", c.size, len(body), err)
			}
		}
	})
	t.Run("token-over-cap", func(t *testing.T) {
		// A valid token padded past the cap: cut at 1 MiB, as x/oauth2's
		// own limit would cut it, it still parses, so only the client's
		// cap refuses it, with a declared length or without one.
		valid := `{"access_token":"at","token_type":"bearer"}`
		padded := valid + strings.Repeat(" ", MaxBody+1-len(valid))
		for _, declared := range []bool{true, false} {
			srv, ca := testServer(t, func(r chi.Router) {
				r.Post("/token", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if declared {
						w.Header().Set("Content-Length", strconv.Itoa(len(padded)))
					}
					_, _ = io.WriteString(w, padded)
				})
			})
			w := newWorld(t, ca)
			p := serverProvider("big", srv.URL)
			p.Type = oauth.TypeCloudFoundry
			w.src.put(p)
			state, _ := w.begin("big")
			got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=c")
			// x/oauth2 keeps a body read error as text only, so the cut
			// answer is refused as unreadable rather than as too large.
			if !errors.Is(got.err, errTooLarge) && !(errors.Is(got.err, errUnreachable) && !declared) {
				t.Fatalf("declared %v: got %v", declared, got.err)
			}
		}
	})
	t.Run("userinfo-over-cap", func(t *testing.T) {
		srv, ca := testServer(t, func(r chi.Router) {
			r.Post("/token", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"access_token":"at","token_type":"bearer"}`)
			})
			r.Get("/userinfo", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"user_name":"`+strings.Repeat("a", MaxBody)+`"}`)
			})
		})
		w := newWorld(t, ca)
		p := serverProvider("big", srv.URL)
		p.Type = oauth.TypeCloudFoundry
		w.src.put(p)
		state, _ := w.begin("big")
		if got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=c"); !errors.Is(got.err, errTooLarge) {
			t.Fatalf("got %v", got.err)
		}
	})
	t.Run("no-redirect", func(t *testing.T) {
		var elsewhere atomic.Int32
		other, otherCA := testServer(t, func(r chi.Router) {
			r.Post("/token", func(w http.ResponseWriter, _ *http.Request) { elsewhere.Add(1); w.WriteHeader(http.StatusOK) })
		})
		srv, ca := testServer(t, func(r chi.Router) {
			r.Post("/token", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/token", http.StatusTemporaryRedirect)
			})
		})
		w := newWorld(t, ca, otherCA)
		w.src.put(serverProvider("hop", srv.URL))
		state, _ := w.begin("hop")
		if got, _ := w.serve(testOrigin + CallbackPath + "?state=" + url.QueryEscape(state) + "&code=c"); !errors.Is(got.err, errToken) {
			t.Fatalf("got %v", got.err)
		}
		if elsewhere.Load() != 0 {
			t.Fatal("the redirect was followed with the code and secret")
		}
	})
	t.Run("no-client", func(t *testing.T) {
		si := New(Config{Settings: w.src, SignIn: true, Origin: testOrigin})
		if _, err := si.cfg.Client.Get("https://idp.example"); !errors.Is(err, errNoClient) { //nolint:noctx // never sent
			t.Fatalf("got %v", err)
		}
	})
}

// signer is a fixture's browser step.
type signer interface {
	SignIn(ctx context.Context, client *http.Client, authorizeURL string) (*url.URL, error)
}

// TestUnitOAuthLoginUserDocuments refuses each user document a type cannot
// sign anyone in from, and ID tokens that are no JWT, without publishing.
func TestUnitOAuthLoginUserDocuments(t *testing.T) {
	type answer struct {
		status int
		body   string
	}
	for _, c := range []struct {
		name, kind string
		idToken    string
		docs       map[string]answer
		want       error
		email      string
	}{
		{name: "uaa-unreachable", kind: oauth.TypeCloudFoundry, docs: map[string]answer{"/userinfo": {500, `{}`}}, want: errUnreachable},
		{name: "uaa-not-json", kind: oauth.TypeCloudFoundry, docs: map[string]answer{"/userinfo": {200, `<html>`}}, want: errUser},
		{name: "uaa-no-name", kind: oauth.TypeCloudFoundry, docs: map[string]answer{"/userinfo": {200, `{"sub":"s"}`}}, want: errNoUsername},
		{name: "uaa-unverified-email", kind: oauth.TypeCloudFoundry, docs: map[string]answer{
			"/userinfo": {200, `{"user_name":"u","sub":"s","email":"u@example.com","email_verified":false}`},
		}},
		{name: "github-no-login", kind: oauth.TypeGitHub, docs: map[string]answer{"/userinfo": {200, `{"id":1}`}}, want: errNoUsername},
		{name: "github-emails-unreachable", kind: oauth.TypeGitHub, docs: map[string]answer{
			"/userinfo": {200, `{"login":"u","id":1}`}, "/userinfo/emails": {502, `[]`},
		}, want: errUnreachable},
		{name: "github-unverified-primary", kind: oauth.TypeGitHub, docs: map[string]answer{
			"/userinfo":        {200, `{"login":"u","id":1}`},
			"/userinfo/emails": {200, `[{"email":"a@example.com","primary":true,"verified":false},{"email":"b@example.com","primary":false,"verified":true}]`},
		}},
		{name: "github-user-unreachable", kind: oauth.TypeGitHub, docs: map[string]answer{"/userinfo": {401, `{}`}}, want: errUnreachable},
		{name: "google-unverified", kind: oauth.TypeGoogle, docs: map[string]answer{
			"/userinfo": {200, `{"id":"1","email":"a@example.com","verified_email":false,"hd":"example.com"}`},
		}, want: errNoUsername},
		{name: "google-unreachable", kind: oauth.TypeGoogle, docs: map[string]answer{"/userinfo": {404, `{}`}}, want: errUnreachable},
		{name: "openid-not-a-jwt", kind: oauth.TypeOpenID, idToken: "a.b", want: errIDToken},
		{name: "openid-payload-not-base64", kind: oauth.TypeOpenID, idToken: "a.!!!.c", want: errIDToken},
		{name: "openid-no-issuer", kind: oauth.TypeOpenID, idToken: "a." + base64URL(`{"sub":"s"}`) + ".c", want: errIDToken},
		{name: "openid-no-discovery", kind: oauth.TypeOpenID, idToken: "self", want: errDiscovery},
	} {
		t.Run(c.name, func(t *testing.T) {
			var base string
			srv, ca := testServer(t, func(r chi.Router) {
				r.Post("/token", func(w http.ResponseWriter, _ *http.Request) {
					tok := map[string]any{"access_token": "at", "token_type": "bearer"}
					switch c.idToken {
					case "":
					case "self":
						tok["id_token"] = "a." + base64URL(`{"iss":"`+base+`"}`) + ".c"
					default:
						tok["id_token"] = c.idToken
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(tok)
				})
				for path, a := range c.docs {
					r.Get(path, func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(a.status)
						_, _ = io.WriteString(w, a.body)
					})
				}
			})
			base = srv.URL
			w := newWorld(t, ca)
			p := serverProvider("corp", srv.URL)
			p.Type = c.kind
			p.Domain = "example.com"
			w.src.put(p)
			state, _ := w.begin("corp")
			got, _ := w.serve(testOrigin + callbackOf(c.kind) + "?state=" + url.QueryEscape(state) + "&code=c")
			if !errors.Is(got.err, c.want) || (c.want == nil) != (got.err == nil) {
				t.Fatalf("got %v, want %v", got.err, c.want)
			}
			if c.want == nil && got.c.Assertion.Email != c.email {
				t.Fatalf("email %q", got.c.Assertion.Email)
			}
		})
	}
}

func base64URL(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
