package oidcidp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

// OIDC logout (research 44, XR-12; owner decision 26): sign-out sends the
// browser to the provider's end_session_endpoint (OpenID Connect
// RP-Initiated Logout 1.0), and the provider may end sessions through
// back-channel logout (OpenID Connect Back-Channel Logout 1.0), each
// logout token's jti accepted once. Front-channel logout is not served: it
// relies on third-party cookies.

// BackchannelPath is where a provider POSTs its logout tokens, one path per
// provider (the provider's backchannel_logout_uri). It sits under /ui/, as
// every callback but the two 7.x redirect paths must (ID-03).
const BackchannelPath = "/ui/native-login/oauth/{provider}/backchannel-logout"

// PostLogoutPath is the post_logout_redirect_uri sign-out names: the
// approval page, on native_login.origin.
const PostLogoutPath = "/ui/native-login"

// maxLogoutBody bounds a back-channel request: one form field holding a
// signed JWT [I].
const maxLogoutBody = 64 << 10

// maxJTIs bounds the replay set: a full set of live entries refuses new
// tokens rather than forgetting one that could then be replayed [I].
const maxJTIs = 4096

var (
	_ login.Ender         = (*SignIn)(nil)
	_ login.SessionLogout = provider{}
)

// SessionLogoutURL is the end-session URL for s: the end_session_endpoint
// discovery named at sign-in, with the session's ID token as
// id_token_hint, the client, and the approval page as
// post_logout_redirect_uri. Registered keeps it only inside the
// provider's Origins (authUrl's origin, ruling R18). Types without OIDC
// discovery, and a provider whose discovery names no endpoint, log only
// the local session out.
func (p provider) SessionLogoutURL(_ context.Context, s accessapi.SSOSession) string {
	st, ok := parseState(s.ProviderState)
	if !ok || st.EndSession == "" {
		return ""
	}
	u, err := url.Parse(st.EndSession)
	if err != nil || !u.IsAbs() {
		return ""
	}
	q := u.Query()
	if st.IDToken != "" {
		q.Set("id_token_hint", st.IDToken)
	}
	q.Set("client_id", p.p.ClientID)
	q.Set("post_logout_redirect_uri", p.s.cfg.Origin+PostLogoutPath)
	u.RawQuery = q.Encode()
	return u.String()
}

// jtis is the set of logout token IDs accepted, each kept until its token
// can no longer pass the expiry check.
type jtis struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

var errJTIFull = errors.New("oauth logout: too many live logout tokens")

// first records key until until and reports whether it was new.
func (j *jtis) first(now time.Time, key string, until time.Time) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.seen[key]; ok {
		return false, nil
	}
	if len(j.seen) >= maxJTIs {
		for k, t := range j.seen {
			if !now.Before(t) {
				delete(j.seen, k)
			}
		}
		if len(j.seen) >= maxJTIs {
			return false, errJTIFull
		}
	}
	j.seen[key] = until
	return true, nil
}

// Refusals of a back-channel logout request.
var (
	errLogoutRequest = errors.New("oauth logout: no logout_token form field")
	errLogoutProv    = errors.New("oauth logout: no enabled openId provider of that name")
	errLogoutToken   = errors.New("oauth logout: logout token refused")
	errLogoutReplay  = errors.New("oauth logout: logout token already used")
)

// Mount registers the redirect callbacks without back-channel logout,
// which needs the router's session service: Handler.Mount calls
// MountEnding instead.
func (s *SignIn) Mount(r chi.Router, complete login.Complete) { s.MountEnding(r, complete, nil) }

// MountEnding registers the callbacks on r once, and with end the
// back-channel logout route. Every OAuth provider shares the patterns and
// chi panics on a duplicate, while the runtime and its tests build many
// routers from one SignIn, so it remembers routers rather than using
// sync.Once, which would leave every router but the first without
// callbacks.
func (s *SignIn) MountEnding(r chi.Router, complete login.Complete, end login.EndSessions) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mounted[r] {
		return
	}
	s.mounted[r] = true
	for _, path := range []string{CallbackPath, GoogleCallbackPath} {
		r.Get(path, func(w http.ResponseWriter, req *http.Request) {
			state := req.URL.Query().Get("state")
			a, providerState, err := s.callback(req.Context(), path, req.URL.Query())
			if err != nil {
				s.cfg.Log.WarnContext(req.Context(), "oauth sign-in refused", "reason", err.Error())
			}
			complete(w, req, login.Completion{State: state, Assertion: a, ProviderState: providerState}, err)
		})
	}
	if end != nil {
		r.Post(BackchannelPath, func(w http.ResponseWriter, req *http.Request) {
			s.backchannel(w, req, end)
		})
	}
}

// backchannel answers one logout request: 200 when the token was
// accepted, whether or not a session it names was live, and 400 with the
// spec's error code otherwise (Back-Channel Logout 1.0, section 2.8). It
// carries no cookie, so nothing of a browser is read.
func (s *SignIn) backchannel(w http.ResponseWriter, req *http.Request, end login.EndSessions) {
	w.Header().Set("Cache-Control", "no-store")
	name := chi.URLParam(req, "provider")
	req.Body = http.MaxBytesReader(w, req.Body, maxLogoutBody)
	n, err := s.logout(req, name, end)
	if err != nil {
		s.cfg.Log.WarnContext(req.Context(), "oauth back-channel logout refused", "provider", name, "reason", err.Error())
		writeLogoutError(w)
		return
	}
	s.cfg.Log.InfoContext(req.Context(), "oauth back-channel logout", "provider", name, "sessions", n)
	w.WriteHeader(http.StatusOK)
}

func writeLogoutError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write([]byte(`{"error":"invalid_request"}` + "\n"))
}

// logout verifies the logout token posted for provider name and ends the
// sessions it names: that provider's sessions of its issuer with its sid,
// or with its sub when it names no sid. The token is verified as an ID
// token is (issuer on authUrl's origin before any fetch, discovery bound to
// the configured endpoints, the JWKS as it is now, aud, times within skew),
// plus go-oidc's VerifyLogout rules: the back-channel event, a jti, sub or
// sid, and no nonce.
func (s *SignIn) logout(req *http.Request, name string, end login.EndSessions) (int, error) {
	if req.ParseForm() != nil || req.PostForm.Get("logout_token") == "" {
		return 0, errLogoutRequest
	}
	raw := req.PostForm.Get("logout_token")
	ctx := req.Context()
	snap, err := s.cfg.Settings.Snapshot(ctx)
	if err != nil {
		return 0, errSettings
	}
	p, ok := snap.Provider(name)
	if !ok || p.Type != oauth.TypeOpenID || !oauth.SignsIn(snap.General.OAuthGeneral, p.OAuthProvider, s.cfg.SignIn) {
		return 0, errLogoutProv
	}
	iss, ok := unverifiedIssuer(raw)
	if !ok {
		return 0, errLogoutToken
	}
	ctx = oidc.ClientContext(context.WithValue(ctx, oauth2.HTTPClient, s.cfg.Client), s.cfg.Client)
	is, err := s.discover(ctx, p, revisionOf(snap.General, p), iss)
	if err != nil {
		return 0, err
	}
	lt, err := s.verifier(ctx, is, p).VerifyLogout(ctx, raw)
	if err != nil {
		return 0, errLogoutToken
	}
	now := s.cfg.Now()
	if !now.Before(lt.Expiry.Add(skew)) || lt.IssuedAt.After(now.Add(skew)) {
		return 0, errExpired
	}
	fresh, err := s.jtis.first(now, p.Name+"\x00"+lt.Issuer+"\x00"+lt.TokenID, lt.Expiry.Add(skew))
	switch {
	case err != nil:
		return 0, err
	case !fresh:
		return 0, errLogoutReplay
	}
	ref := accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: p.Name}
	return end(ref, func(sess accessapi.SSOSession) bool {
		st, ok := parseState(sess.ProviderState)
		switch {
		case !ok || st.Issuer != lt.Issuer:
			return false
		case lt.SessionID != "":
			return st.SessionID == lt.SessionID && (lt.Subject == "" || st.Subject == lt.Subject)
		default:
			return st.Subject == lt.Subject
		}
	}), nil
}
