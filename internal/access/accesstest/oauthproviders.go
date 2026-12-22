package accesstest

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
)

// OAuthProvider is a model of one OAuth 2.0 provider's API that the JFrog
// OAuth SSO provider types call — GitHub, Google or Cloud Foundry UAA — not
// the vendor's product. It serves the provider's authorize, token and user
// endpoints at the paths JFrog's OAuth SSO page gives as each type's
// defaults (docs.jfrog.com/administration/docs/oauth-sso, "Add a New OAuth
// Provider", read 2026-12-21), on loopback over TLS, for the users a test
// queues. Those URLs are settings in 7.x (authUrl, tokenUrl, apiUrl), so a
// test configures the model's AuthURL, TokenURL and APIURL.
//
// It models no group or organization claim: 7.x OAuth documents no group
// mapping (ruling R9).
type OAuthProvider struct {
	*fixtureServer
	kind    OAuthProviderKind
	paths   oauthPaths
	mu      sync.Mutex
	clients map[string]string
	queue   []queuedUser
	codes   map[string]queuedUser
	tokens  map[string]queuedUser
	reqs    []OAuthRequest
}

// OAuthProviderKind is the JFrog providerType a model stands for.
type OAuthProviderKind string

// The provider types with a model.
const (
	OAuthGitHub OAuthProviderKind = "github"
	OAuthGoogle OAuthProviderKind = "google"
	OAuthUAA    OAuthProviderKind = "cloudfoundry"
)

type oauthPaths struct{ authorize, token, user string }

// The paths of each provider type's default URLs on JFrog's OAuth SSO page.
// GitHub Enterprise's differ (/api/v3/user); github.com's are modelled.
var oauthProviderPaths = map[OAuthProviderKind]oauthPaths{
	OAuthGitHub: {"/login/oauth/authorize", "/login/oauth/access_token", "/user"},
	OAuthGoogle: {"/o/oauth2/auth", "/oauth2/v3/token", "/oauth2/v1/userinfo"},
	OAuthUAA:    {"/oauth/authorize", "/oauth/token", "/userinfo"},
}

// OAuthUser is who a provider signs in.
type OAuthUser struct {
	Login string
	ID    int64
	Email string
	Name  string
	// Domain is the Google Workspace domain Google's userinfo answers as
	// hd, for an account of one; other models ignore it.
	Domain string
}

// OAuthFault is a way the provider misbehaves for one sign-in.
type OAuthFault string

// The faults an OAuth sign-in can choose.
const (
	// FaultOAuthError answers the authorization request with
	// error=access_denied instead of a code.
	FaultOAuthError OAuthFault = "error-answer"
	// FaultOAuthWrongState echoes a state that is not the request's.
	FaultOAuthWrongState OAuthFault = "wrong-state"
	// FaultOAuthMissingEmail answers the user with no email anywhere:
	// GitHub's email is null and /user/emails is empty.
	FaultOAuthMissingEmail OAuthFault = "missing-email"
)

// OAuthRequest is a request a provider received: its endpoint ("authorize",
// "token" or "user"), the client and the redirect_uri it named, so a test
// can assert which callback path the server sent.
type OAuthRequest struct {
	Endpoint, ClientID, RedirectURI, State, Scope string
}

type queuedUser struct {
	user   OAuthUser
	faults []OAuthFault
}

// StartGitHub starts a model of GitHub's OAuth app endpoints and REST user
// API until t ends.
func StartGitHub(t testing.TB) *OAuthProvider { return startOAuthProvider(t, OAuthGitHub) }

// StartGoogle starts a model of Google's OAuth 2.0 and userinfo endpoints
// until t ends.
func StartGoogle(t testing.TB) *OAuthProvider { return startOAuthProvider(t, OAuthGoogle) }

// StartUAA starts a model of Cloud Foundry UAA's OAuth and userinfo
// endpoints until t ends.
func StartUAA(t testing.TB) *OAuthProvider { return startOAuthProvider(t, OAuthUAA) }

func startOAuthProvider(t testing.TB, kind OAuthProviderKind) *OAuthProvider {
	t.Helper()
	p := &OAuthProvider{
		kind: kind, paths: oauthProviderPaths[kind], clients: map[string]string{},
		codes: map[string]queuedUser{}, tokens: map[string]queuedUser{},
	}
	p.fixtureServer = startFixtureServer(t, func(r chi.Router) {
		r.Get(p.paths.authorize, p.authorize)
		r.Post(p.paths.token, p.token)
		r.Get(p.paths.user, p.user)
		if kind == OAuthGitHub {
			r.Get("/user/emails", p.emails)
		}
	})
	return p
}

// Kind is the provider type the model stands for.
func (p *OAuthProvider) Kind() OAuthProviderKind { return p.kind }

// AuthURL is the model's authUrl setting.
func (p *OAuthProvider) AuthURL() string { return p.URL() + p.paths.authorize }

// TokenURL is the model's tokenUrl setting.
func (p *OAuthProvider) TokenURL() string { return p.URL() + p.paths.token }

// APIURL is the model's apiUrl setting: the user endpoint.
func (p *OAuthProvider) APIURL() string { return p.URL() + p.paths.user }

// Client registers a client ID and secret.
func (p *OAuthProvider) Client(id, secret string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clients[id] = secret
}

// Queue adds u to who the next authorization requests sign in, in order,
// with the faults given.
func (p *OAuthProvider) Queue(u OAuthUser, faults ...OAuthFault) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, queuedUser{user: u, faults: faults})
}

// Requests are the requests the provider received, in order.
func (p *OAuthProvider) Requests() []OAuthRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.reqs)
}

func (p *OAuthProvider) record(r OAuthRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reqs = append(p.reqs, r)
}

// authorize answers with a code for the next queued user at the request's
// redirect_uri, whatever it is, so the server's own callback is what a
// test asserts from Requests.
func (p *OAuthProvider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := OAuthRequest{
		Endpoint: "authorize", ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"),
		State: q.Get("state"), Scope: q.Get("scope"),
	}
	p.record(req)
	back, err := url.Parse(req.RedirectURI)
	p.mu.Lock()
	_, known := p.clients[req.ClientID]
	var next *queuedUser
	if known && err == nil && back.IsAbs() && len(p.queue) > 0 {
		next = &p.queue[0]
		p.queue = p.queue[1:]
	}
	p.mu.Unlock()
	if next == nil {
		http.Error(w, "unknown client, bad redirect_uri or no user queued", http.StatusBadRequest)
		return
	}
	v := back.Query()
	state := req.State
	if slices.Contains(next.faults, FaultOAuthWrongState) {
		state = "not-" + state
	}
	v.Set("state", state)
	if slices.Contains(next.faults, FaultOAuthError) {
		v.Set("error", "access_denied")
	} else {
		code := randomToken()
		p.mu.Lock()
		p.codes[code] = *next
		p.mu.Unlock()
		v.Set("code", code)
	}
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

// token exchanges a code once for an access token. GitHub answers a form
// unless the client accepts JSON; Google and UAA answer JSON.
//
// ref: https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/authorizing-oauth-apps
func (p *OAuthProvider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	p.record(OAuthRequest{Endpoint: "token", ClientID: id, RedirectURI: r.PostForm.Get("redirect_uri")})
	code := r.PostForm.Get("code")
	p.mu.Lock()
	want, known := p.clients[id]
	u, ok := p.codes[code]
	delete(p.codes, code)
	p.mu.Unlock()
	switch {
	case !known || subtle.ConstantTimeCompare([]byte(secret), []byte(want)) != 1:
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	case !ok:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	access := randomToken()
	p.mu.Lock()
	p.tokens[access] = u
	p.mu.Unlock()
	if p.kind == OAuthGitHub && !strings.Contains(r.Header.Get("Accept"), "json") {
		w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
		_, _ = w.Write([]byte(url.Values{"access_token": {access}, "scope": {"user:email"}, "token_type": {"bearer"}}.Encode()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "bearer", "expires_in": 3600})
}

// bearer is the queued user of the request's access token. GitHub takes
// "token" as the scheme too.
func (p *OAuthProvider) bearer(w http.ResponseWriter, r *http.Request) (queuedUser, bool) {
	auth := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		tok, ok = strings.CutPrefix(auth, "token ")
	}
	p.record(OAuthRequest{Endpoint: "user"})
	p.mu.Lock()
	u, known := p.tokens[tok]
	p.mu.Unlock()
	if !ok || !known {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		return queuedUser{}, false
	}
	return u, true
}

// user answers the provider's user document, in the provider's own field
// names: GitHub's GET /user (login, id, email, name), Google's v1
// userinfo (id, email, verified_email, name, and hd for a Workspace
// account) and UAA's /userinfo
// (user_id, user_name, sub, email, name).
//
// ref: https://docs.github.com/en/rest/users/users
func (p *OAuthProvider) user(w http.ResponseWriter, r *http.Request) {
	q, ok := p.bearer(w, r)
	if !ok {
		return
	}
	u := q.user
	var email any = u.Email
	if slices.Contains(q.faults, FaultOAuthMissingEmail) || u.Email == "" {
		email = nil
	}
	var doc map[string]any
	switch p.kind {
	case OAuthGitHub:
		doc = map[string]any{"login": u.Login, "id": u.ID, "email": email, "name": u.Name}
	case OAuthGoogle:
		doc = map[string]any{"id": strconv.FormatInt(u.ID, 10), "email": email, "verified_email": email != nil, "name": u.Name}
		if u.Domain != "" {
			doc["hd"] = u.Domain
		}
	default:
		doc = map[string]any{
			"user_id": strconv.FormatInt(u.ID, 10), "sub": strconv.FormatInt(u.ID, 10),
			"user_name": u.Login, "email": email, "name": u.Name,
		}
	}
	if email == nil && p.kind != OAuthGitHub {
		delete(doc, "email")
	}
	writeJSON(w, http.StatusOK, doc)
}

// emails answers GitHub's GET /user/emails: the user's email as primary
// and verified, or none.
//
// ref: https://docs.github.com/en/rest/users/emails
func (p *OAuthProvider) emails(w http.ResponseWriter, r *http.Request) {
	q, ok := p.bearer(w, r)
	if !ok {
		return
	}
	out := []map[string]any{}
	if !slices.Contains(q.faults, FaultOAuthMissingEmail) && q.user.Email != "" {
		out = append(out, map[string]any{"email": q.user.Email, "primary": true, "verified": true, "visibility": "private"})
	}
	writeJSON(w, http.StatusOK, out)
}

// SignIn plays the browser at the provider: it sends authorizeURL with
// client, which must trust the provider's CertPool, and returns the
// redirect to the client's redirect_uri with a code or an error.
func (p *OAuthProvider) SignIn(ctx context.Context, client *http.Client, authorizeURL string) (*url.URL, error) {
	return followOnce(ctx, client, authorizeURL)
}
