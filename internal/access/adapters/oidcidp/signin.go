package oidcidp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

// The two 7.x redirect paths (ruling R9; research 44, XR-15): Google's
// self-hosted one, and the one every other type shares. A provider's
// RedirectURL is native_login.origin followed by its type's path.
const (
	CallbackPath       = "/artifactory/api/oauth2/loginResponse"
	GoogleCallbackPath = "/artifactory/api/auth/oauth2/loginResponse"
)

// Config is what New needs.
type Config struct {
	// Settings is the revisioned OAuth settings source (OAUTH-01).
	Settings oauth.Source
	// SignIn is accessapi.Settings.SignInAvailable: without it no provider
	// is offered or counts as enabled (owner decision 16).
	SignIn bool
	// Origin is native_login.origin, the only origin redirect URLs are
	// built from; no request header is read.
	Origin string
	// Client is NewClient's client; every provider call goes through it.
	Client *http.Client
	// Now is the clock of state expiry and ID-token times; nil is time.Now.
	Now func() time.Time
	// Log receives refusals, by provider and reason only; nil is
	// slog.Default().
	Log *slog.Logger
}

// SignIn is OAuth sign-in for every provider in the current settings: the
// approval page's login.Source (Providers), the callbacks' login.Adapter,
// and through FederatedSource the providers publication reads. One is
// built per process, so the providers a request builds and the callbacks
// share its flow records.
type SignIn struct {
	cfg    Config
	states *states

	mu      sync.Mutex
	mounted map[chi.Router]bool
	issuers map[string]*issuer
}

var _ login.Adapter = (*SignIn)(nil)

// New returns the sign-in over c.
func New(c Config) *SignIn {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	if c.Client == nil {
		// Never http.DefaultClient, which would skip revocation and the
		// cap: without the runtime's client every provider call fails.
		c.Client = &http.Client{Transport: noClient{}}
	}
	return &SignIn{cfg: c, states: newStates(), mounted: map[chi.Router]bool{}, issuers: map[string]*issuer{}}
}

// errNoClient answers every call of a SignIn built without a client.
var errNoClient = errors.New("oauth sign-in: no outbound client configured")

type noClient struct{}

func (noClient) RoundTrip(*http.Request) (*http.Response, error) { return nil, errNoClient }

// revisionOf is the revision a provider's sign-ins are published and
// checked under: its own and the switches', so a write to either ends its
// sessions (research 44, XR-13) [I].
func revisionOf(g oauth.General, p oauth.Provider) string {
	sum := sha256.Sum256([]byte(p.Revision + "\x00" + g.Revision))
	return hex.EncodeToString(sum[:])
}

// FederatedSource lists, on every call, one federated.Provider per OAuth
// provider in the current settings (ruling R17), so a provider created
// through the API counts at once and a deleted one stops counting. Its
// snapshot joins the transaction ctx carries. signIn is SignInAvailable.
func FederatedSource(src oauth.Source, signIn bool) federated.Source {
	return func(ctx context.Context) ([]federated.Provider, error) {
		snap, err := src.Snapshot(ctx)
		if err != nil {
			return nil, err //nolint:wrapcheck // the registry names the kind
		}
		out := make([]federated.Provider, 0, len(snap.Providers))
		for _, p := range snap.Providers {
			out = append(out, federatedProvider{g: snap.General, p: p, signIn: signIn})
		}
		return out, nil
	}
}

// federatedProvider is one provider as publication reads it, from the
// snapshot its source call read.
type federatedProvider struct {
	g      oauth.General
	p      oauth.Provider
	signIn bool
}

func (f federatedProvider) Ref() accessapi.ExternalProvider {
	return accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: f.p.Name}
}

// Settings maps the 7.x switches (ruling R9): no groups are read or
// synchronised, so publication leaves memberships alone (XR-06).
func (f federatedProvider) Settings(context.Context) (federated.Settings, error) {
	return federated.Settings{
		Enabled:          oauth.SignsIn(f.g.OAuthGeneral, f.p.OAuthProvider, f.signIn),
		Revision:         revisionOf(f.g, f.p),
		AutoCreate:       f.g.PersistUsers,
		ProfileUpdatable: f.g.AllowUserToAccessProfile,
		Realm:            model.RealmOAuth,
	}, nil
}

// Providers is the approval page's login.Source: one provider per OAuth
// provider in the current settings, read per request. A settings read that
// fails offers none.
func (s *SignIn) Providers(ctx context.Context) []login.Provider {
	snap, err := s.cfg.Settings.Snapshot(ctx)
	if err != nil {
		s.cfg.Log.WarnContext(ctx, "oauth sign-in: settings unreadable; no provider offered", "error", err.Error())
		return nil
	}
	out := make([]login.Provider, 0, len(snap.Providers))
	for _, p := range snap.Providers {
		out = append(out, provider{s: s, g: snap.General, p: p})
	}
	return out
}

// provider is one OAuth provider as the approval page sees it.
type provider struct {
	s *SignIn
	g oauth.General
	p oauth.Provider
}

var _ login.Provider = provider{}

func (p provider) Ref() accessapi.ExternalProvider {
	return accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: p.p.Name}
}

func (p provider) Label() string { return p.p.Name }

func (p provider) Available(context.Context) bool {
	return oauth.SignsIn(p.g.OAuthGeneral, p.p.OAuthProvider, p.s.cfg.SignIn)
}

// Origins is authUrl's origin alone (ruling R18): the browser is sent
// nowhere else. tokenUrl, apiUrl and discovery are called server to
// server, so they do not widen the page's form-action.
func (p provider) Origins(context.Context) []string {
	if o := originOf(p.p.AuthURL); o != "" {
		return []string{o}
	}
	return nil
}

// LogoutURL is "": 7.x OAuth settings have no logout URL.
func (provider) LogoutURL(context.Context) string { return "" }

// Redirect records a fresh PKCE verifier, and for openId a nonce, under
// state, and returns the authorization URL carrying them. PKCE (S256) is
// sent to every type [I].
func (p provider) Redirect(ctx context.Context, state string) (string, error) {
	rec := record{
		provider: p.p.Name, revision: revisionOf(p.g, p.p), kind: p.p.Type,
		verifier: oauth2.GenerateVerifier(),
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(rec.verifier)}
	switch p.p.Type {
	case oauth.TypeOpenID:
		rec.nonce = rand.Text()
		opts = append(opts, oidc.Nonce(rec.nonce))
	case oauth.TypeGoogle:
		// Google shows only the Workspace domain's accounts; the answer's
		// hd is checked again, since a browser can drop the parameter.
		opts = append(opts, oauth2.SetAuthURLParam("hd", p.p.Domain))
	}
	if err := p.s.states.put(p.s.cfg.Now(), state, rec); err != nil {
		return "", err
	}
	return p.s.config(p.p).AuthCodeURL(state, opts...), nil
}

// callbackOf is the redirect path of a provider type.
func callbackOf(kind string) string {
	if kind == oauth.TypeGoogle {
		return GoogleCallbackPath
	}
	return CallbackPath
}

// scopesOf are the scopes each type asks for: what its user document
// needs [I].
func scopesOf(kind string) []string {
	switch kind {
	case oauth.TypeGitHub:
		return []string{"read:user", "user:email"}
	case oauth.TypeCloudFoundry:
		return []string{"openid"}
	default:
		return []string{oidc.ScopeOpenID, "email", "profile"}
	}
}

// config is p's authorization code client. The client secret is in the
// returned value only for as long as one flow step uses it.
func (s *SignIn) config(p oauth.Provider) *oauth2.Config {
	return &oauth2.Config{
		ClientID: p.ClientID, ClientSecret: p.Secret.Reveal(),
		Endpoint:    oauth2.Endpoint{AuthURL: p.AuthURL, TokenURL: p.TokenURL, AuthStyle: oauth2.AuthStyleAutoDetect},
		RedirectURL: s.cfg.Origin + callbackOf(p.Type),
		Scopes:      scopesOf(p.Type),
	}
}

// originOf is raw's scheme and host, or "" when raw is no absolute URL.
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// Callbacks are the two 7.x redirect paths, for every OAuth provider.
func (s *SignIn) Callbacks() []login.Route {
	return []login.Route{{Method: http.MethodGet, Path: CallbackPath}, {Method: http.MethodGet, Path: GoogleCallbackPath}}
}

// Mount registers the callbacks on r once. Every OAuth provider shares the
// two patterns and chi panics on a duplicate, while the runtime and its
// tests build many routers from one SignIn, so it remembers routers rather
// than using sync.Once, which would leave every router but the first
// without callbacks.
func (s *SignIn) Mount(r chi.Router, complete login.Complete) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mounted[r] {
		return
	}
	s.mounted[r] = true
	for _, path := range []string{CallbackPath, GoogleCallbackPath} {
		r.Get(path, func(w http.ResponseWriter, req *http.Request) {
			state := req.URL.Query().Get("state")
			a, err := s.callback(req.Context(), path, req.URL.Query())
			if err != nil {
				s.cfg.Log.WarnContext(req.Context(), "oauth sign-in refused", "reason", err.Error())
			}
			complete(w, req, login.Completion{State: state, Assertion: a}, err)
		})
	}
}

// Refusals a callback answers, none of which echoes what the provider or
// the browser sent.
var (
	errState    = errors.New("oauth sign-in: unknown, expired or used state")
	errPath     = errors.New("oauth sign-in: callback on another provider type's path")
	errDenied   = errors.New("oauth sign-in: the provider answered an error")
	errNoCode   = errors.New("oauth sign-in: no authorization code")
	errChanged  = errors.New("oauth sign-in: provider removed, disabled or changed since the sign-in began")
	errSettings = errors.New("oauth sign-in: settings unreadable")
)

// callback verifies the provider's answer at path and returns the
// assertion to publish. The record goes before any provider call, so a
// replayed state finds nothing; the settings are read in their own short
// transaction, and every provider call follows it, outside any.
func (s *SignIn) callback(ctx context.Context, path string, q url.Values) (accessapi.ExternalAssertion, error) {
	rec, ok := s.states.take(s.cfg.Now(), q.Get("state"))
	switch {
	case !ok:
		return accessapi.ExternalAssertion{}, errState
	case callbackOf(rec.kind) != path:
		// A code is redeemed only under the redirect_uri it was sent to.
		return accessapi.ExternalAssertion{}, errPath
	case q.Has("error"):
		return accessapi.ExternalAssertion{}, errDenied
	case q.Get("code") == "":
		return accessapi.ExternalAssertion{}, errNoCode
	}
	snap, err := s.cfg.Settings.Snapshot(ctx)
	if err != nil {
		return accessapi.ExternalAssertion{}, errSettings
	}
	p, ok := snap.Provider(rec.provider)
	if !ok || p.Type != rec.kind || revisionOf(snap.General, p) != rec.revision ||
		!oauth.SignsIn(snap.General.OAuthGeneral, p.OAuthProvider, s.cfg.SignIn) {
		return accessapi.ExternalAssertion{}, errChanged
	}
	ctx = oidc.ClientContext(context.WithValue(ctx, oauth2.HTTPClient, s.cfg.Client), s.cfg.Client)
	tok, err := s.config(p).Exchange(ctx, q.Get("code"), oauth2.VerifierOption(rec.verifier))
	if err != nil {
		return accessapi.ExternalAssertion{}, tokenRefusal(err)
	}
	id, err := s.identify(ctx, p, rec, tok)
	if err != nil {
		return accessapi.ExternalAssertion{}, err
	}
	return accessapi.ExternalAssertion{
		Provider: accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: p.Name},
		Username: id.username, Subject: id.subject, Email: id.email,
		Revision: rec.revision,
	}, nil
}
