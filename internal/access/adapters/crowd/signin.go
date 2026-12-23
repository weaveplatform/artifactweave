package crowd

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
)

// CallbackPath is the Crowd cookie sign-in's callback [I]: 7.x documents
// none, so it sits under the approval page's path (research 44, XR-15) on
// native_login.origin, where login.CheckAdapters accepts it.
const CallbackPath = "/ui/native-login/sso/crowd"

// errNoSession is a callback without a Crowd SSO cookie.
var errNoSession = errors.New("crowd: no Crowd session cookie")

// SignIn is the approval page's "Sign in with Crowd" (CRWD-02): it adopts
// the browser's existing Crowd SSO cookie while direct_authentication is
// off. Provider is its login.Provider, which also revalidates and signs
// out, and Adapter serves its callback. Use it by pointer.
type SignIn struct {
	// Settings reads the Crowd settings per call; its Tx and Guard give the
	// snapshot its own transaction, which ends before Crowd is asked.
	Settings crowd.Service
	// Server is the Crowd client.
	Server crowd.Server
	// NativeLoginEnabled and Origin are native_login.enabled and
	// native_login.origin, the router's own values: the entry exists only
	// while both are set (owner decision 16).
	NativeLoginEnabled bool
	Origin             string
	// Now is the clock revalidation compares LastValidated with, the
	// session service's own; nil means time.Now.
	Now func() time.Time
	// Log receives sign-out failures, never a token; nil means
	// slog.Default().
	Log *slog.Logger

	mu      sync.Mutex
	mounted map[chi.Router]bool
}

func (s *SignIn) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *SignIn) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

// available reports whether snap offers the cookie sign-in: Crowd enabled,
// direct_authentication off, and native login on with an origin. With
// direct_authentication on, the password form alone serves Crowd users.
func (s *SignIn) available(snap crowd.Snapshot) bool {
	return snap.Settings.EnableIntegration && !snap.Settings.DirectAuthentication &&
		s.NativeLoginEnabled && s.Origin != ""
}

// Provider is the login.Provider of the Crowd sign-in.
func (s *SignIn) Provider() login.Provider { return provider{s} }

// Adapter is the login.Adapter serving the Crowd callback.
func (s *SignIn) Adapter() login.Adapter { return adapter{s} }

type provider struct{ s *SignIn }

var (
	_ login.Revalidator = provider{}
	_ login.SignOuter   = provider{}
)

func (p provider) Ref() accessapi.ExternalProvider { return crowd.Ref }
func (p provider) Label() string                   { return "Crowd" }

// Available reads the settings now; a failed read is unavailable.
func (p provider) Available(ctx context.Context) bool {
	snap, err := p.s.Settings.Snapshot(ctx)
	return err == nil && p.s.available(snap)
}

func (p provider) Origins(context.Context) []string { return []string{p.s.Origin} }

// Redirect sends the browser to this server's own callback, carrying state.
func (p provider) Redirect(_ context.Context, state string) (string, error) {
	return p.s.Origin + CallbackPath + "?state=" + url.QueryEscape(state), nil
}

// LogoutURL is "": SignOut ends the Crowd session itself.
func (p provider) LogoutURL(context.Context) string { return "" }

// Revalidate implements login.Revalidator. A session validated less than
// session_validation_interval minutes ago, or under an interval of 0 (no
// revalidation within the artifactweave session, [I]), is returned
// unchanged; otherwise Crowd is asked with the token and the
// remote_address the callback validated it with, and any error ends the
// session (fails closed, [I]).
func (p provider) Revalidate(ctx context.Context, sess accessapi.SSOSession) (accessapi.SSOSession, error) {
	snap, err := p.s.Settings.Snapshot(ctx)
	if err != nil {
		return accessapi.SSOSession{}, err //nolint:wrapcheck // any error ends the session
	}
	interval := time.Duration(snap.Settings.SessionValidationInterval) * time.Minute
	now := p.s.now()
	if interval == 0 || now.Sub(sess.LastValidated) < interval {
		return sess, nil
	}
	token, remote, ok := strings.Cut(sess.ProviderState, "\x00")
	if !ok || token == "" {
		return accessapi.SSOSession{}, errNoSession
	}
	if err := p.s.Server.ValidateSession(ctx, snap, token, remote); err != nil {
		return accessapi.SSOSession{}, err //nolint:wrapcheck // any error ends the session
	}
	sess.LastValidated = now
	return sess, nil
}

// SignOut implements login.SignOuter: it ends the Crowd session. A failure
// is logged without the token and not returned (research 44, XR-12): the
// artifactweave session has ended already.
func (p provider) SignOut(ctx context.Context, sess accessapi.SSOSession) error {
	token, _, _ := strings.Cut(sess.ProviderState, "\x00")
	if token == "" {
		return nil
	}
	snap, err := p.s.Settings.Snapshot(ctx)
	if err == nil {
		err = p.s.Server.InvalidateSession(ctx, snap, token)
	}
	if err != nil {
		p.s.log().WarnContext(ctx, "Crowd sign-out could not end the Crowd session", "error", err.Error())
	}
	return nil
}

type adapter struct{ s *SignIn }

func (a adapter) Callbacks() []login.Route {
	return []login.Route{{Method: http.MethodGet, Path: CallbackPath}}
}

// Mount registers the callback at most once per router: tests build many
// routers from one adapter in one process, so a sync.Once would leave all
// but the first without it.
func (a adapter) Mount(r chi.Router, complete login.Complete) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if a.s.mounted == nil {
		a.s.mounted = map[chi.Router]bool{}
	}
	if a.s.mounted[r] {
		return
	}
	a.s.mounted[r] = true
	r.Get(CallbackPath, a.s.callback(complete))
}

// callback adopts the browser's Crowd cookie, outside any transaction, and
// calls complete exactly once. While the sign-in is not available it
// answers 404 before asking Crowd anything.
func (s *SignIn) callback(complete login.Complete) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		snap, err := s.Settings.Snapshot(ctx)
		if err != nil || !s.available(snap) {
			http.NotFound(w, r)
			return
		}
		state := r.URL.Query().Get("state")
		c, err := s.verify(ctx, r, snap)
		if err != nil {
			complete(w, r, login.Completion{State: state}, err)
			return
		}
		c.State = state
		complete(w, r, c, nil)
	}
}

// verify validates the Crowd cookie against the raw TCP peer, the one
// validation factor sent. Behind a reverse proxy that peer is the proxy, so
// cross-application SSO then depends on Crowd's own trusted-proxy setting.
// The token is a credential: it is kept only in the server-side session's
// ProviderState, with the factor that revalidation must send again.
func (s *SignIn) verify(ctx context.Context, r *http.Request, snap crowd.Snapshot) (login.Completion, error) {
	token := s.cookie(ctx, r, snap)
	if token == "" {
		return login.Completion{}, errNoSession
	}
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remote = r.RemoteAddr
	}
	if err := s.Server.ValidateSession(ctx, snap, token, remote); err != nil {
		return login.Completion{}, err //nolint:wrapcheck // the provider's refusal, shown as one page
	}
	name, err := s.Server.SessionUser(ctx, snap, token)
	if err != nil {
		return login.Completion{}, err //nolint:wrapcheck // the provider's refusal, shown as one page
	}
	u, err := s.Server.User(ctx, snap, name)
	if err != nil {
		return login.Completion{}, err //nolint:wrapcheck // the provider's refusal, shown as one page
	}
	if !u.Active {
		return login.Completion{}, crowd.ErrRefused
	}
	groups, err := s.Server.Groups(ctx, snap, name)
	read := err == nil
	if !read {
		groups = nil
	}
	return login.Completion{
		Assertion: accessapi.ExternalAssertion{
			Provider: crowd.Ref, Username: name, Email: u.Email, Groups: groups, GroupsRead: read,
			Revision: snap.Revision,
		},
		ProviderState: token + "\x00" + remote,
	}, nil
}

// cookie is the Crowd SSO token the browser sent: custom_cookie_token_key,
// else the name Crowd's cookie configuration gives, else crowd.token_key.
func (s *SignIn) cookie(ctx context.Context, r *http.Request, snap crowd.Snapshot) string {
	name := snap.Settings.CustomCookieTokenKey
	if name == "" {
		if cc, err := s.Server.CookieConfig(ctx, snap); err == nil && cc.Name != "" {
			name = cc.Name
		} else {
			name = crowd.DefaultCookieName
		}
	}
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}
