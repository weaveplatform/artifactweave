package accesstest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
)

// SignInCallback is the model adapter's callback pattern. It is a model's
// path under /ui/, not any vendor's.
const SignInCallback = "/ui/native-login/sso/test/{name}"

// errModelRefused is the model adapter's refusal of a callback whose
// provider no longer exists or is disabled.
var errModelRefused = errors.New("accesstest: model sign-in provider unknown or disabled")

// SignInProviders is a model of the browser sign-in providers SAML-02,
// OAUTH-02 and CRWD-02 implement: a session-level stand-in, not a protocol,
// for ID-03's tests of the approval page. It holds a mutable list of
// SignInProvider, read per request, and the federated registry their
// sign-ins publish through, so tests outside access reach
// access/core/federated only through it.
type SignInProviders struct {
	mu        sync.Mutex
	providers []*SignInProvider
	logins    *federated.Logins
	adapter   *signInAdapter
}

// SignInOption configures NewSignInProviders.
type SignInOption func(*federated.Logins)

// WithDesignated names the model provider that scim.sign_in_provider would:
// the only one that signs in a user SCIM created who has never signed in
// (P22 owner decision 47). Without it no provider does, as with the setting
// unset.
func WithDesignated(kind, name string) SignInOption {
	return func(l *federated.Logins) { l.Designated = accessapi.ExternalProvider{Kind: kind, Name: name} }
}

// NewSignInProviders returns an empty model over st, whose users, groups and
// external records publication reads and writes.
func NewSignInProviders(tb testing.TB, st port.Store, opts ...SignInOption) *SignInProviders {
	tb.Helper()
	s := &SignInProviders{}
	reg := federated.NewRegistry()
	for _, kind := range []string{accessapi.ExternalSAML, accessapi.ExternalOAuth, accessapi.ExternalCrowd} {
		if err := reg.AddSource(kind, s.federatedSource(kind)); err != nil {
			tb.Fatal(err)
		}
	}
	s.logins = &federated.Logins{Registry: reg, Store: st}
	for _, opt := range opts {
		opt(s.logins)
	}
	s.adapter = &signInAdapter{providers: s, mounted: map[chi.Router]bool{}}
	return s
}

// External is the authenticator's authn.Options.External.
func (s *SignInProviders) External() authn.External { return s.logins }

// Publisher publishes sign-ins through a, which must have been built with
// External.
func (s *SignInProviders) Publisher(a *authn.Authenticator) accessapi.ExternalIdentities {
	return federated.Publisher{Logins: s.logins, Auth: a}
}

// Source lists the providers that exist now, for the approval page.
func (s *SignInProviders) Source() login.Source {
	return func(context.Context) []login.Provider {
		s.mu.Lock()
		defer s.mu.Unlock()
		out := make([]login.Provider, 0, len(s.providers))
		for _, p := range s.providers {
			out = append(out, p.provider())
		}
		return out
	}
}

// Adapter serves every model provider's callback at SignInCallback,
// registered once per router.
func (s *SignInProviders) Adapter() login.Adapter { return s.adapter }

func (s *SignInProviders) federatedSource(kind string) federated.Source {
	return func(context.Context) ([]federated.Provider, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var out []federated.Provider
		for _, p := range s.providers {
			if p.ref.Kind == kind {
				out = append(out, p)
			}
		}
		return out, nil
	}
}

func (s *SignInProviders) find(name string) *SignInProvider {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.providers {
		if p.ref.Name == name {
			return p
		}
	}
	return nil
}

// Add creates an enabled, auto-creating provider of kind named name, whose
// model IdP sends the browser back to origin's callback. Its IdP server
// stops with the test.
func (s *SignInProviders) Add(tb testing.TB, kind, name, origin string) *SignInProvider {
	tb.Helper()
	p := &SignInProvider{
		ref: accessapi.ExternalProvider{Kind: kind, Name: name}, origin: origin,
		enabled: true, autoCreate: true, revision: "1", user: "sso-user",
	}
	r := chi.NewRouter()
	r.Get("/authorize", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.hits++
		p.mu.Unlock()
		back := origin + "/ui/native-login/sso/test/" + url.PathEscape(name) + "?state=" + url.QueryEscape(r.URL.Query().Get("state"))
		http.Redirect(w, r, back, http.StatusSeeOther)
	})
	r.Get("/logout", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	p.idp = httptest.NewServer(r)
	tb.Cleanup(p.idp.Close)
	s.mu.Lock()
	s.providers = append(s.providers, p)
	s.mu.Unlock()
	return p
}

// Remove deletes p, as an administrator deleting its settings would.
func (s *SignInProviders) Remove(p *SignInProvider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers = slices.DeleteFunc(s.providers, func(x *SignInProvider) bool { return x == p })
}

// SignInProvider is one model provider: a federated.Provider with settings a
// test changes, a login.Provider over a chi model IdP, and the optional
// login.Revalidator and login.SignOuter, toggled per test.
type SignInProvider struct {
	ref    accessapi.ExternalProvider
	origin string
	idp    *httptest.Server

	mu                          sync.Mutex
	enabled, autoCreate         bool
	revision, user              string
	revalidator, signOuter      bool
	revalidateErr               error
	hits, revalidates, signOuts int
}

// Ref names the provider.
func (p *SignInProvider) Ref() accessapi.ExternalProvider { return p.ref }

// Settings implements federated.Provider.
func (p *SignInProvider) Settings(context.Context) (federated.Settings, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return federated.Settings{Enabled: p.enabled, Revision: p.revision, AutoCreate: p.autoCreate}, nil
}

// IdPURL is the model IdP's origin.
func (p *SignInProvider) IdPURL() string { return p.idp.URL }

// LogoutURL is the model IdP's logout URL.
func (p *SignInProvider) LogoutURL() string { return p.idp.URL + "/logout" }

// SetRevision changes the provider's settings revision, as any settings
// write does, which ends its sessions (research 44, XR-13).
func (p *SignInProvider) SetRevision(r string) { p.mu.Lock(); p.revision = r; p.mu.Unlock() }

// SetEnabled enables or disables the provider.
func (p *SignInProvider) SetEnabled(on bool) { p.mu.Lock(); p.enabled = on; p.mu.Unlock() }

// SetAutoCreate sets whether a first sign-in stores the user.
func (p *SignInProvider) SetAutoCreate(on bool) { p.mu.Lock(); p.autoCreate = on; p.mu.Unlock() }

// SetUser sets the username the model IdP asserts.
func (p *SignInProvider) SetUser(name string) { p.mu.Lock(); p.user = name; p.mu.Unlock() }

// SetRevalidator makes the provider implement login.Revalidator, answering
// err.
func (p *SignInProvider) SetRevalidator(on bool, err error) {
	p.mu.Lock()
	p.revalidator, p.revalidateErr = on, err
	p.mu.Unlock()
}

// SetSignOuter makes the provider implement login.SignOuter.
func (p *SignInProvider) SetSignOuter(on bool) { p.mu.Lock(); p.signOuter = on; p.mu.Unlock() }

// Counts are the model IdP's authorize hits and the Revalidate and SignOut
// calls the provider has answered.
func (p *SignInProvider) Counts() (hits, revalidates, signOuts int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits, p.revalidates, p.signOuts
}

func (p *SignInProvider) assertion() accessapi.ExternalAssertion {
	p.mu.Lock()
	defer p.mu.Unlock()
	return accessapi.ExternalAssertion{Provider: p.ref, Username: p.user, Revision: p.revision}
}

// provider is p as the approval page sees it now, with the optional
// interfaces the test has switched on.
func (p *SignInProvider) provider() login.Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	base := modelProvider{p}
	switch {
	case p.revalidator && p.signOuter:
		return struct {
			modelProvider
			revalidating
			signingOut
		}{base, revalidating{p}, signingOut{p}}
	case p.revalidator:
		return struct {
			modelProvider
			revalidating
		}{base, revalidating{p}}
	case p.signOuter:
		return struct {
			modelProvider
			signingOut
		}{base, signingOut{p}}
	}
	return base
}

type modelProvider struct{ p *SignInProvider }

func (m modelProvider) Ref() accessapi.ExternalProvider { return m.p.ref }
func (m modelProvider) Label() string                   { return "Model " + m.p.ref.Name }
func (m modelProvider) Available(context.Context) bool {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	return m.p.enabled
}
func (m modelProvider) Origins(context.Context) []string { return []string{m.p.idp.URL} }
func (m modelProvider) Redirect(_ context.Context, state string) (string, error) {
	return m.p.idp.URL + "/authorize?state=" + url.QueryEscape(state), nil
}
func (m modelProvider) LogoutURL(context.Context) string { return m.p.LogoutURL() }

type revalidating struct{ p *SignInProvider }

func (r revalidating) Revalidate(_ context.Context, s accessapi.SSOSession) (accessapi.SSOSession, error) {
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.p.revalidates++
	return s, r.p.revalidateErr
}

type signingOut struct{ p *SignInProvider }

func (o signingOut) SignOut(context.Context, accessapi.SSOSession) error {
	o.p.mu.Lock()
	defer o.p.mu.Unlock()
	o.p.signOuts++
	return nil
}

// signInAdapter serves SignInCallback for every model provider, finding it
// by name at request time, and registers itself once per router.
type signInAdapter struct {
	providers *SignInProviders
	mu        sync.Mutex
	mounted   map[chi.Router]bool
}

func (a *signInAdapter) Callbacks() []login.Route {
	return []login.Route{{Method: http.MethodGet, Path: SignInCallback}}
}

func (a *signInAdapter) Mount(r chi.Router, complete login.Complete) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.mounted[r] {
		return
	}
	a.mounted[r] = true
	r.Get(SignInCallback, func(w http.ResponseWriter, r *http.Request) {
		state := r.URL.Query().Get("state")
		p := a.providers.find(chi.URLParam(r, "name"))
		if p == nil || !(modelProvider{p}).Available(r.Context()) {
			complete(w, r, login.Completion{State: state}, errModelRefused)
			return
		}
		complete(w, r, login.Completion{State: state, Assertion: p.assertion(), ProviderState: fmt.Sprintf("model-%s", p.ref.Name)}, nil)
	})
}
