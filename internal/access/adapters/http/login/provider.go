package login

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// Provider is a browser sign-in provider (SAML-02, OAUTH-02, CRWD-02).
type Provider interface {
	// Ref names the provider; Kind is "saml", "oauth" or "crowd".
	Ref() accessapi.ExternalProvider
	Label() string
	// Available reports whether its settings are enabled now. Local state only.
	Available(ctx context.Context) bool
	// Origins lists the exact origins Redirect and LogoutURL may return. The page's
	// CSP form-action admits them, and a URL outside them is refused.
	Origins(ctx context.Context) []string
	// Redirect returns the URL that carries state (SAML RelayState, OAuth state,
	// or this server's own Crowd callback). Any nonce or PKCE verifier is kept
	// keyed by the state's digest, bounded, and expires with it. URLs are built
	// only from the configured origin.
	Redirect(ctx context.Context, state string) (string, error)
	// LogoutURL is the IdP logout URL to send the browser to after EndSession, or "".
	LogoutURL(ctx context.Context) string
}

// Source lists the providers that exist now. Providers are created through the
// API at run time (ruling R15), so the page, action=sso, the CSP and Registered
// call it per request; nothing caches its answer across requests.
type Source func(ctx context.Context) []Provider

// Adapter is one provider kind's HTTP side (SAML-02, OAUTH-02, CRWD-02), fixed
// at router build. Its routes are chi patterns that find the provider by name
// or state at request time, so a provider created later needs no new route.
type Adapter interface {
	// Callbacks lists the method and chi pattern of each callback (research 44 XR-15).
	Callbacks() []Route
	// Mount registers those callbacks on r. Each verifies the response outside any
	// transaction, then calls complete exactly once. Handler.Mount calls it once
	// per router; an adapter whose providers share a pattern (all OAuth providers
	// share the two 7.x callbacks) guards with a map[chi.Router]bool under a
	// mutex, never sync.Once, because tests build many routers in one process.
	Mount(r chi.Router, complete Complete)
}

// Revalidator is optional. Revalidate is called before each guarded recheck of an
// SSO session, outside any transaction; it decides itself whether a check is due
// (Crowd's session_validation_interval) and returns the session unchanged if not.
// Any error ends the session.
type Revalidator interface {
	Revalidate(ctx context.Context, s accessapi.SSOSession) (accessapi.SSOSession, error)
}

// AutoRedirector is optional. AutoRedirect reports whether the approval
// page, when this is the only provider it would offer, sends the browser
// straight to it instead of listing it (SAML's auto_redirect, owner
// decision 31). Local state only.
type AutoRedirector interface {
	AutoRedirect(ctx context.Context) bool
}

// SessionLogout is optional. SessionLogoutURL is LogoutURL for the session
// EndSession ended, for a provider whose logout URL names the session
// (OIDC's id_token_hint); Registered asks it instead of LogoutURL.
type SessionLogout interface {
	SessionLogoutURL(ctx context.Context, s accessapi.SSOSession) string
}

// EndSessions is accessapi.NativeLogin.EndProviderSessions of the router's
// session service.
type EndSessions func(provider accessapi.ExternalProvider, match func(accessapi.SSOSession) bool) int

// Ender is optional: an Adapter with a callback through which the provider
// reports sessions ended (OIDC back-channel logout) is mounted through
// MountEnding, which Handler.Mount calls instead of Mount, with the
// router's own session service, since each router has its own sessions.
type Ender interface {
	MountEnding(r chi.Router, complete Complete, end EndSessions)
}

// SignOuter is optional. SignOut ends the provider-side session after EndSession
// has ended artifactweave's own.
type SignOuter interface {
	SignOut(ctx context.Context, s accessapi.SSOSession) error
}

// Route is one callback an Adapter serves.
type Route struct{ Method, Path string }

// Completion is what a callback hands to Complete.
type Completion struct {
	State         string
	Assertion     accessapi.ExternalAssertion
	ProviderState string // opaque; kept only in the server-side session
}

// Complete is called exactly once per callback request. w and r are that request.
// c.State is the state the provider received back from the IdP (SAML RelayState,
// OAuth state, or this server's Crowd callback query). err is non-nil when the
// provider refused the response; c is then ignored and the failure page is shown.
type Complete func(w http.ResponseWriter, r *http.Request, c Completion, err error)

// The two 7.x OAuth redirect paths and 7.x's legacy SAML ACS (research 44,
// XR-15), the only callbacks allowed outside /ui/. OAUTH-02 mounts the
// OAuth paths once for every OAuth provider; SAML-02 answers the legacy ACS
// with 307 to a setting's ACS.
const (
	oauthCallback       = "/artifactory/api/oauth2/loginResponse"
	oauthCallbackLegacy = "/artifactory/api/auth/oauth2/loginResponse"
	samlACSLegacy       = "/artifactory/ui/saml/loginResponse"
)

// ErrAdapters refuses a set of adapters CheckAdapters does not accept.
var ErrAdapters = errors.New("native login: invalid sign-in adapter callbacks")

// CheckAdapters is run once at router build. It refuses a callback pattern
// outside /ui/ other than the 7.x callbacks above, a pattern using chi
// syntax other than literal segments and {name} parameters (Public matches
// patterns itself, without building a router per request), and a method and
// pattern that two callbacks declare.
func CheckAdapters(as []Adapter) error {
	seen := map[Route]bool{}
	for _, a := range as {
		for _, rt := range a.Callbacks() {
			if rt.Method != http.MethodGet && rt.Method != http.MethodPost {
				return fmt.Errorf("%w: %s %s: method", ErrAdapters, rt.Method, rt.Path)
			}
			if !strings.HasPrefix(rt.Path, "/ui/") && rt.Path != oauthCallback && rt.Path != oauthCallbackLegacy && rt.Path != samlACSLegacy {
				return fmt.Errorf("%w: %s %s: outside /ui/", ErrAdapters, rt.Method, rt.Path)
			}
			if !simplePattern(rt.Path) {
				return fmt.Errorf("%w: %s %s: pattern", ErrAdapters, rt.Method, rt.Path)
			}
			if seen[rt] {
				return fmt.Errorf("%w: %s %s: declared twice", ErrAdapters, rt.Method, rt.Path)
			}
			seen[rt] = true
		}
	}
	return nil
}

// simplePattern accepts literal segments and whole-segment {name}
// parameters, the subset of chi's syntax matchPattern implements.
func simplePattern(p string) bool {
	if strings.ContainsAny(p, "*?#") || strings.Contains(p, "//") {
		return false
	}
	for _, seg := range strings.Split(p, "/")[1:] {
		inner, param := strings.CutPrefix(seg, "{")
		if param {
			name, ok := strings.CutSuffix(inner, "}")
			if !ok || name == "" || strings.ContainsAny(name, "{}:") {
				return false
			}
			continue
		}
		if strings.ContainsAny(seg, "{}") {
			return false
		}
	}
	return true
}

// matchPattern reports whether path matches a simplePattern as chi would
// route it: a {name} segment matches one non-empty segment.
func matchPattern(pattern, path string) bool {
	ps, xs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(ps) != len(xs) {
		return false
	}
	for i, seg := range ps {
		if strings.HasPrefix(seg, "{") {
			if xs[i] == "" {
				return false
			}
			continue
		}
		if seg != xs[i] {
			return false
		}
	}
	return true
}

// kinds are the provider kinds the approval page offers (research 44,
// XR-16): HTTP SSO has no session to approve from.
var kinds = []string{accessapi.ExternalSAML, accessapi.ExternalOAuth, accessapi.ExternalCrowd}

// usable is the only reader of a Source. It drops, and logs by Ref, never by
// settings value, a provider of another kind, every provider sharing a
// duplicated Ref (neither can be told from the other) and a provider that is
// not available now.
func usable(ctx context.Context, src Source) []Provider {
	if src == nil {
		return nil
	}
	all := src(ctx)
	count := map[accessapi.ExternalProvider]int{}
	for _, p := range all {
		count[p.Ref()]++
	}
	out := make([]Provider, 0, len(all))
	for _, p := range all {
		ref := p.Ref()
		switch {
		case !slices.Contains(kinds, ref.Kind):
			slog.WarnContext(ctx, "native login: sign-in provider of an unknown kind ignored", "provider", ref.String())
		case count[ref] > 1:
			slog.WarnContext(ctx, "native login: sign-in providers sharing a name ignored", "provider", ref.String())
		case p.Available(ctx):
			out = append(out, p)
		}
	}
	return out
}

// find is the usable provider ref names.
func find(ctx context.Context, src Source, ref accessapi.ExternalProvider) (Provider, bool) {
	for _, p := range usable(ctx, src) {
		if p.Ref() == ref {
			return p, true
		}
	}
	return nil, false
}

// validOrigin accepts an origin a CSP source list can hold as one exact
// source: http or https, a host, no path, query, user or fragment, and no
// character that would end the source or the directive.
func validOrigin(o string) bool {
	if o == "" || strings.ContainsAny(o, " \t\r\n;,'\"") {
		return false
	}
	u, err := url.Parse(o)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil &&
		u.Path == "" && u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery && u.Opaque == "" &&
		u.Scheme+"://"+u.Host == o
}

// origins are p's valid declared origins.
func origins(ctx context.Context, p Provider) []string {
	var out []string
	for _, o := range p.Origins(ctx) {
		if validOrigin(o) && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// within reports whether target is an absolute URL at one of allowed.
func within(target string, allowed []string) bool {
	u, err := url.Parse(target)
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	return slices.Contains(allowed, u.Scheme+"://"+u.Host)
}

var errUnknownProvider = errors.New("native login: sign-in provider unknown or unavailable")

// Registered implements accessapi.SSOProviders over the providers Source
// lists now, found through usable on every call: a provider deleted,
// disabled or duplicated since its sign-in no longer revalidates, which ends
// its sessions.
type Registered struct {
	Source Source
	// Log receives SignOut failures, without provider state; nil means
	// slog.Default().
	Log *slog.Logger
}

var _ accessapi.SSOProviders = Registered{}

// LogoutURL is the provider's logout URL for s when it is inside its
// Origins, and "" otherwise.
func (g Registered) LogoutURL(ctx context.Context, s accessapi.SSOSession) string {
	p, ok := find(ctx, g.Source, s.Provider)
	if !ok {
		return ""
	}
	var u string
	if l, ok := p.(SessionLogout); ok {
		u = l.SessionLogoutURL(ctx, s)
	} else {
		u = p.LogoutURL(ctx)
	}
	if u == "" || !within(u, origins(ctx, p)) {
		return ""
	}
	return u
}

// Revalidate asks a provider that implements Revalidator, passes the session
// through unchanged for one that does not, and refuses an unknown provider.
func (g Registered) Revalidate(ctx context.Context, s accessapi.SSOSession) (accessapi.SSOSession, error) {
	p, ok := find(ctx, g.Source, s.Provider)
	if !ok {
		return accessapi.SSOSession{}, fmt.Errorf("%w: %s", errUnknownProvider, s.Provider)
	}
	if r, ok := p.(Revalidator); ok {
		return r.Revalidate(ctx, s) //nolint:wrapcheck // the session service treats every error as a refusal
	}
	return s, nil
}

// SignOut asks a provider that implements SignOuter, and logs its failure by
// provider name only.
func (g Registered) SignOut(ctx context.Context, s accessapi.SSOSession) error {
	p, ok := find(ctx, g.Source, s.Provider)
	if !ok {
		return nil
	}
	o, ok := p.(SignOuter)
	if !ok {
		return nil
	}
	if err := o.SignOut(ctx, s); err != nil {
		log := g.Log
		if log == nil {
			log = slog.Default()
		}
		log.WarnContext(ctx, "native login: provider sign-out failed", "provider", s.Provider.String(), "error", err.Error())
		return fmt.Errorf("native login: %s sign-out: %w", s.Provider, err)
	}
	return nil
}
