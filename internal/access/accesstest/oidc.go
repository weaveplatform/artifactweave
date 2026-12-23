package accesstest

import (
	"context"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	jose "github.com/go-jose/go-jose/v4"
)

// Issuer is a model of an OpenID Provider, not any vendor's product: two
// independent issuers, Primary and Other, each in process on loopback over
// TLS, on chi, with its own RSA-2048 keys and TLS CA. A test points its
// relying party at Primary. Other is a real second issuer, whose
// identifier FaultWrongIssuer names.
type Issuer struct {
	Primary *OIDCProvider
	Other   *OIDCProvider
}

// OIDCProvider is one issuer of an Issuer. It publishes a discovery
// document and a JWKS whose keys carry x5c and x5t#S256 (and no x5t, a
// SHA-1 digest), runs the authorization code flow with PKCE (S256) for the
// identities a test queues, mints RS256 ID tokens with the claims each
// chooses, answers userinfo for the access tokens it issued, and gets
// wrong what each identity's Faults say. It refuses a token request whose
// PKCE verifier does not match, as a real provider does, so a client's
// PKCE is proven.
//
// Routes, as Calls names them: "/.well-known/openid-configuration",
// "/jwks", "/authorize", "/token" and "/userinfo".
type OIDCProvider struct {
	*fixtureServer
	t     testing.TB
	other *OIDCProvider
	// unpublished signs FaultUnknownKey's tokens: no JWKS carries it.
	unpublished *rsa.PrivateKey

	mu sync.Mutex
	// keys are the signing keys, oldest first. The JWKS publishes the last
	// two, the current one and the one Rotate replaced; a key older than
	// that has been dropped.
	keys     []oidcKey
	clients  map[string]oidcClient
	queue    []Identity
	codes    map[string]*grant
	access   map[string]*grant
	requests []AuthorizeRequest
}

type oidcKey struct {
	kid  string
	key  *rsa.PrivateKey
	cert []byte
}

type oidcClient struct {
	secret    string
	redirects []string
}

// Identity is who the issuer signs in at its next authorization request:
// the subject, and the claims it adds to the ID token and userinfo, which
// override the standard ones.
type Identity struct {
	Subject string
	Claims  map[string]any
	Faults  []Fault
}

// Fault is a way the issuer misbehaves for one sign-in, which a relying
// party must refuse.
type Fault string

// The faults an OIDC sign-in can choose.
const (
	// FaultWrongNonce answers an ID token whose nonce is not the request's.
	FaultWrongNonce Fault = "wrong-nonce"
	// FaultWrongIssuer answers an ID token whose iss is the Other issuer's
	// identifier, signed with this issuer's published key, so only the
	// issuer check refuses it.
	FaultWrongIssuer Fault = "wrong-issuer"
	// FaultWrongAudience answers an ID token for another client.
	FaultWrongAudience Fault = "wrong-audience"
	// FaultHS256 signs the ID token with HMAC-SHA256 keyed with the current
	// public key in PEM: the algorithm confusion attack.
	FaultHS256 Fault = "hs256"
	// FaultAlgNone answers an unsigned ID token with alg none.
	FaultAlgNone Fault = "alg-none"
	// FaultUnknownKey signs with a key under a kid no JWKS ever published.
	FaultUnknownKey Fault = "unknown-kid"
	// FaultEmptySubject answers an ID token whose sub is empty.
	FaultEmptySubject Fault = "empty-sub"
	// FaultNoAuthTime answers an ID token without auth_time.
	FaultNoAuthTime Fault = "no-auth-time"
	// FaultOldAuthTime answers an ID token whose auth_time is an hour
	// before the request, as an issuer that ignores max_age does.
	FaultOldAuthTime Fault = "old-auth-time"
	// FaultRotatedKey signs with the newest key the JWKS has dropped: one
	// published before two Rotates. A relying party that kept the old key
	// set accepts it; one that refetches for an unknown kid refuses it.
	// With no key dropped yet, the token endpoint answers server_error.
	FaultRotatedKey Fault = "rotated-key"
)

// Faults are every OIDC fault.
var Faults = []Fault{
	FaultWrongNonce, FaultWrongIssuer, FaultWrongAudience, FaultHS256, FaultAlgNone,
	FaultUnknownKey, FaultEmptySubject, FaultNoAuthTime, FaultOldAuthTime, FaultRotatedKey,
}

// AuthorizeRequest is an authorization request as the issuer received it.
type AuthorizeRequest struct {
	ClientID, RedirectURI, ResponseType, Scope, State, Nonce string
	CodeChallenge, CodeChallengeMethod, Prompt               string
	// MaxAge is the max_age parameter, or -1 when there is none or it is
	// not a number.
	MaxAge int
}

type grant struct {
	req      AuthorizeRequest
	identity Identity
	at       time.Time
}

var errIssuer = errors.New("oidc issuer")

// StartIssuer starts Primary and Other until t ends.
func StartIssuer(t testing.TB) *Issuer {
	t.Helper()
	p, o := newOIDCProvider(t), newOIDCProvider(t)
	p.other, o.other = o, p
	return &Issuer{Primary: p, Other: o}
}

func newOIDCProvider(t testing.TB) *OIDCProvider {
	t.Helper()
	unpublished, _ := signingKey(t)
	p := &OIDCProvider{
		t:           t,
		unpublished: unpublished,
		clients:     map[string]oidcClient{},
		codes:       map[string]*grant{},
		access:      map[string]*grant{},
	}
	p.addKey()
	p.fixtureServer = startFixtureServer(t, func(r chi.Router) {
		r.Get("/.well-known/openid-configuration", p.discovery)
		r.Get("/jwks", p.jwks)
		r.Get("/authorize", p.authorize)
		r.Post("/token", p.token)
		r.Get("/userinfo", p.userinfo)
	})
	return p
}

// addKey makes a fresh key the current one, under the next kid.
func (p *OIDCProvider) addKey() {
	p.t.Helper()
	key, cert := signingKey(p.t)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = append(p.keys, oidcKey{kid: "key-" + strconv.Itoa(len(p.keys)), key: key, cert: cert.Raw})
}

// Rotate publishes a new signing key and keeps the one it replaces in the
// JWKS for one rotation, dropping the key before that.
func (p *OIDCProvider) Rotate() { p.addKey() }

// KeyID is the kid of the current signing key.
func (p *OIDCProvider) KeyID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.keys[len(p.keys)-1].kid
}

// Client registers a client with its secret, which the token endpoint
// takes as HTTP Basic or in the form, and the redirect URIs its
// authorization requests may name.
func (p *OIDCProvider) Client(id, secret string, redirectURIs ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clients[id] = oidcClient{secret: secret, redirects: redirectURIs}
}

// Queue adds id to who the next authorization requests sign in, in order.
// A request with none queued is answered login_required.
func (p *OIDCProvider) Queue(id Identity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, id)
}

// Requests are the authorization requests the issuer received, in order,
// with their PKCE code_challenge_method and nonce.
func (p *OIDCProvider) Requests() []AuthorizeRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

func (p *OIDCProvider) discovery(w http.ResponseWriter, _ *http.Request) {
	u := p.URL()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                u,
		"authorization_endpoint":                u + "/authorize",
		"token_endpoint":                        u + "/token",
		"userinfo_endpoint":                     u + "/userinfo",
		"jwks_uri":                              u + "/jwks",
		"end_session_endpoint":                  u + "/logout",
		"backchannel_logout_supported":          true,
		"backchannel_logout_session_supported":  true,
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"scopes_supported":                      []string{"openid", "profile", "email"},
		"claims_supported":                      []string{"sub", "iss", "aud", "exp", "iat", "auth_time", "nonce", "email", "name"},
	})
}

func (p *OIDCProvider) jwks(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	published := slices.Clone(p.keys[max(0, len(p.keys)-2):])
	p.mu.Unlock()
	keys := make([]map[string]any, 0, len(published))
	for _, k := range slices.Backward(published) {
		thumb := sha256.Sum256(k.cert)
		keys = append(keys, map[string]any{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": k.kid,
			"n": b64(k.key.N.Bytes()), "e": b64(big.NewInt(int64(k.key.E)).Bytes()),
			"x5c":      []string{base64.StdEncoding.EncodeToString(k.cert)},
			"x5t#S256": b64(thumb[:]),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

// authorize answers an authorization request for the next queued identity
// with a code at the client's redirect_uri. A request whose client or
// redirect_uri it cannot trust is answered 400 itself; any other error
// goes back to the redirect_uri.
//
// ref: RFC 6749, section 4.1.2.1
func (p *OIDCProvider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := AuthorizeRequest{
		ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"), ResponseType: q.Get("response_type"),
		Scope: q.Get("scope"), State: q.Get("state"), Nonce: q.Get("nonce"), CodeChallenge: q.Get("code_challenge"),
		CodeChallengeMethod: q.Get("code_challenge_method"), Prompt: q.Get("prompt"), MaxAge: -1,
	}
	if n, err := strconv.Atoi(q.Get("max_age")); err == nil {
		req.MaxAge = n
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	c, known := p.clients[req.ClientID]
	redirect, err := url.Parse(req.RedirectURI)
	if !known || err != nil || !slices.Contains(c.redirects, req.RedirectURI) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid_request", "error_description": "unknown client or redirect_uri",
		})
		return
	}
	back := func(params ...string) {
		v := redirect.Query()
		for k := 0; k+1 < len(params); k += 2 {
			v.Set(params[k], params[k+1])
		}
		if req.State != "" {
			v.Set("state", req.State)
		}
		redirect.RawQuery = v.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	}
	switch {
	case req.ResponseType != "code":
		back("error", "unsupported_response_type")
		return
	case req.CodeChallengeMethod != "S256" || req.CodeChallenge == "":
		back("error", "invalid_request", "error_description", "PKCE with S256 is required")
		return
	case len(p.queue) == 0:
		back("error", "login_required")
		return
	}
	id := p.queue[0]
	p.queue = p.queue[1:]
	code := randomToken()
	p.codes[code] = &grant{req: req, identity: id, at: time.Now()}
	back("code", code)
}

// token exchanges an authorization code once, for the client it was issued
// to, with the redirect_uri and PKCE verifier of its request.
func (p *OIDCProvider) token(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, code, why string) {
		writeJSON(w, status, map[string]string{"error": code, "error_description": why})
	}
	if err := r.ParseForm(); err != nil {
		refuse(http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	id, secret, basic := r.BasicAuth()
	if basic {
		// ref: RFC 6749, section 2.3.1
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	code := r.PostForm.Get("code")
	p.mu.Lock()
	c, known := p.clients[id]
	g := p.codes[code]
	delete(p.codes, code)
	p.mu.Unlock()
	switch {
	case !known || subtle.ConstantTimeCompare([]byte(secret), []byte(c.secret)) != 1:
		refuse(http.StatusUnauthorized, "invalid_client", "unknown client or wrong secret")
		return
	case r.PostForm.Get("grant_type") != "authorization_code":
		refuse(http.StatusBadRequest, "unsupported_grant_type", r.PostForm.Get("grant_type"))
		return
	case g == nil || g.req.ClientID != id:
		refuse(http.StatusBadRequest, "invalid_grant", "unknown or already used code")
		return
	case r.PostForm.Get("redirect_uri") != g.req.RedirectURI:
		refuse(http.StatusBadRequest, "invalid_grant", "redirect_uri is not the request's")
		return
	case !verifierMatches(r.PostForm.Get("code_verifier"), g.req.CodeChallenge):
		refuse(http.StatusBadRequest, "invalid_grant", "code_verifier does not match the code_challenge")
		return
	}
	idToken, err := p.idToken(g)
	if err != nil {
		refuse(http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	access := randomToken()
	p.mu.Lock()
	p.access[access] = g
	p.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": 3600, "id_token": idToken,
	})
}

// userinfo answers the subject and claims of the sign-in an access token
// was issued for.
//
// ref: OpenID Connect Core 1.0, section 5.3
func (p *OIDCProvider) userinfo(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	p.mu.Lock()
	g := p.access[token]
	p.mu.Unlock()
	if !ok || g == nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return
	}
	claims := map[string]any{"sub": g.identity.Subject}
	for k, v := range g.identity.Claims {
		claims[k] = v
	}
	writeJSON(w, http.StatusOK, claims)
}

// idToken is g's ID token: the standard claims, then the identity's, then
// its faults.
func (p *OIDCProvider) idToken(g *grant) (string, error) {
	id := g.identity
	now := time.Now()
	claims := map[string]any{
		"iss": p.URL(), "sub": id.Subject, "aud": g.req.ClientID,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "auth_time": g.at.Unix(),
	}
	if g.req.Nonce != "" {
		claims["nonce"] = g.req.Nonce
	}
	for k, v := range id.Claims {
		claims[k] = v
	}
	p.mu.Lock()
	signer := p.keys[len(p.keys)-1]
	var dropped *oidcKey
	if n := len(p.keys); n > 2 {
		dropped = &p.keys[n-3]
	}
	p.mu.Unlock()
	alg := "RS256"
	for _, f := range id.Faults {
		switch f {
		case FaultWrongNonce:
			claims["nonce"] = "not-" + g.req.Nonce
		case FaultWrongIssuer:
			claims["iss"] = p.other.URL()
		case FaultWrongAudience:
			claims["aud"] = "another-client"
		case FaultEmptySubject:
			claims["sub"] = ""
		case FaultNoAuthTime:
			delete(claims, "auth_time")
		case FaultOldAuthTime:
			claims["auth_time"] = g.at.Add(-time.Hour).Unix()
		case FaultHS256:
			alg = "HS256"
		case FaultAlgNone:
			alg = "none"
		case FaultUnknownKey:
			signer = oidcKey{kid: "unpublished", key: p.unpublished}
		case FaultRotatedKey:
			if dropped == nil {
				return "", fmt.Errorf("%w: rotated-key needs a dropped key: call Rotate twice first", errIssuer)
			}
			signer = *dropped
		}
	}
	return sign(alg, signer, claims)
}

// LogoutToken is a back-channel logout token (OpenID Connect Back-Channel
// Logout 1.0, section 2.4) for the client aud, signed with the current
// key: iss, aud, iat, a two-minute exp, a fresh jti and the logout event,
// then claims, where a nil value removes the claim. A test sets sub and
// sid, or reuses a jti.
func (p *OIDCProvider) LogoutToken(aud string, claims map[string]any) (string, error) {
	now := time.Now()
	all := map[string]any{
		"iss": p.URL(), "aud": aud, "iat": now.Unix(), "exp": now.Add(2 * time.Minute).Unix(), "jti": randomToken(),
		"events": map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}},
	}
	for k, v := range claims {
		if v == nil {
			delete(all, k)
			continue
		}
		all[k] = v
	}
	p.mu.Lock()
	signer := p.keys[len(p.keys)-1]
	p.mu.Unlock()
	return sign("RS256", signer, all)
}

// sign serializes claims as a compact JWS: RS256 with go-jose under the
// signer's key and kid; HS256 keyed with the signer's public key in PEM;
// or unsigned with alg none. go-jose refuses to make the last two, which
// is why they are written by hand.
func sign(alg string, signer oidcKey, claims map[string]any) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("%w: claims: %w", errIssuer, err)
	}
	if alg == "RS256" {
		s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: signer.key},
			(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", signer.kid))
		if err != nil {
			return "", fmt.Errorf("%w: signer: %w", errIssuer, err)
		}
		jws, err := s.Sign(payload)
		if err != nil {
			return "", fmt.Errorf("%w: sign: %w", errIssuer, err)
		}
		return jws.CompactSerialize() //nolint:wrapcheck // go-jose's serialization of a JWS it just made
	}
	header, _ := json.Marshal(map[string]string{"alg": alg, "typ": "JWT", "kid": signer.kid})
	signing := b64(header) + "." + b64(payload)
	if alg == "none" {
		return signing + ".", nil
	}
	pub, err := x509.MarshalPKIXPublicKey(&signer.key.PublicKey)
	if err != nil {
		return "", fmt.Errorf("%w: public key: %w", errIssuer, err)
	}
	mac := hmac.New(sha256.New, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}))
	mac.Write([]byte(signing))
	return signing + "." + b64(mac.Sum(nil)), nil
}

// verifierMatches reports whether verifier is the S256 PKCE verifier of
// challenge.
//
// ref: RFC 7636, section 4.6
func verifierMatches(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return verifier != "" && subtle.ConstantTimeCompare([]byte(b64(sum[:])), []byte(challenge)) == 1
}

// SignIn plays the browser at the issuer: it sends the authorization
// request authorizeURL with client, which must trust the issuer's
// CertPool, and returns the redirect the issuer answers, to the client's
// redirect URI with a code or an error, and the state. The issuer shows no
// form: it signs in the identity queued with it.
func (p *OIDCProvider) SignIn(ctx context.Context, client *http.Client, authorizeURL string) (*url.URL, error) {
	return followOnce(ctx, client, authorizeURL)
}

// followOnce sends a GET for target and returns the Location of its
// redirect, without following it.
func followOnce(ctx context.Context, client *http.Client, target string) (*url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFixture, err)
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFixture, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return nil, fmt.Errorf("%w: %s answered %d, not a redirect", errFixture, req.URL.Redacted(), resp.StatusCode)
	}
	return resp.Location() //nolint:wrapcheck // a 302 without a Location is the only error
}
