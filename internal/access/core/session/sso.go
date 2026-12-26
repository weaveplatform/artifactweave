package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	// pendingLifetime matches the aw_sso_state cookie's Max-Age and the 300
	// seconds research 44 XR-14 takes from Access's security.saml.request.cache.
	pendingLifetime = 5 * time.Minute
	// completionLifetime covers one browser redirect from the callback to
	// the completion page.
	completionLifetime = time.Minute
	// maxSessions bounds browser SSO sessions apart from approvals, so
	// long-lived sessions never take a slot an approval needs [I].
	maxSessions = 1024
	// maxSessionApprovals bounds the approvals one session signs in at a
	// time [I]; pruning frees the slots of approvals that have gone.
	maxSessionApprovals = 64
)

// pendingSSO is a sign-in sent to a provider and not yet answered. used
// holds its slot while CompleteSSO publishes outside the mutex.
type pendingSSO struct {
	stateCookie, browser string
	provider             accessapi.ExternalProvider
	expires              time.Time
	used                 bool
}

// completedSSO is a published sign-in waiting for the browser that started
// it to arrive at the completion page with its state cookie.
type completedSSO struct {
	stateCookie, browser string
	principal            kernel.Principal
	provider             accessapi.ExternalProvider
	providerState        string
	expires              time.Time
}

// browserSession is a browser SSO session: the principal its provider
// signed in, the session as the provider sees it, and the digests of the
// approvals it has signed in.
type browserSession struct {
	key       string
	principal kernel.Principal
	sso       accessapi.SSOSession
	approvals map[string]bool
}

// noProviders keeps every session as it is and logs nothing out.
type noProviders struct{}

func (noProviders) LogoutURL(context.Context, accessapi.SSOSession) string { return "" }
func (noProviders) Revalidate(_ context.Context, s accessapi.SSOSession) (accessapi.SSOSession, error) {
	return s, nil
}
func (noProviders) SignOut(context.Context, accessapi.SSOSession) error { return nil }

// revalidationError marks a provider's refusal to revalidate a session: a
// refusal, whatever its cause, since the provider no longer vouches for it.
type revalidationError struct{ err error }

func (e revalidationError) Error() string {
	return "native login session revalidation: " + e.err.Error()
}
func (e revalidationError) Unwrap() error { return e.err }

// refused reports a policy answer that ends an SSO session, as opposed to a
// guard or store failure, which must leave the session and its approvals in
// place: an outage is not a reason to sign everybody out.
func refused(err error) bool {
	var r revalidationError
	return errors.Is(err, accessapi.ErrNativeLogin) || errors.Is(err, kernel.ErrBadCredentials) ||
		errors.Is(err, kernel.ErrAccountLocked) || errors.As(err, &r)
}

// outstanding counts the entries that share maxApprovals.
func (s *Service) outstanding() int { return len(s.entries) + len(s.pending) + len(s.completions) }

// live reports whether bs is inside both lifetimes now. Every use checks
// it; purge only reclaims memory.
func (s *Service) live(bs *browserSession) bool {
	now := s.d.Now()
	return bs != nil && now.Sub(bs.sso.LastUse) < s.d.SessionIdle && now.Sub(bs.sso.Created) < s.d.SessionLifetime
}

// purge drops expired entries that no transition holds. Callers hold s.mu.
func (s *Service) purge() {
	now := s.d.Now()
	for k, a := range s.entries {
		if !a.busy && !now.Before(a.expires) {
			delete(s.entries, k)
		}
	}
	for k, p := range s.pending {
		if !p.used && !now.Before(p.expires) {
			delete(s.pending, k)
		}
	}
	for k, c := range s.completions {
		if !now.Before(c.expires) {
			delete(s.completions, k)
		}
	}
	for k, bs := range s.sessions {
		if !s.live(bs) {
			s.end(k, false)
			continue
		}
		s.prune(bs)
	}
}

// prune forgets bound approvals that have gone or were bound elsewhere.
func (s *Service) prune(bs *browserSession) {
	for d := range bs.approvals {
		if a := s.entries[d]; a == nil || a.sso != bs.key {
			delete(bs.approvals, d)
		}
	}
}

// bind signs a in through bs, within maxSessionApprovals.
func (s *Service) bind(bs *browserSession, a *approval) error {
	s.prune(bs)
	if len(bs.approvals) >= maxSessionApprovals {
		return accessapi.ErrNativeCapacity
	}
	bs.approvals[digest(a.browser)] = true
	a.sso = bs.key
	return nil
}

// unbind detaches a from its session, if any.
func (s *Service) unbind(a *approval) {
	if bs := s.sessions[a.sso]; bs != nil {
		delete(bs.approvals, digest(a.browser))
	}
	a.sso = ""
}

// end deletes the session key names. Its approvals that are not yet
// approved are cancelled (a sign-out) or signed out (a refusal or expiry),
// keeping their cookie so the page offers the sign-in choices again. An
// approved approval is left to its client: redemption rechecks it, and it
// expires on its own. Callers hold s.mu.
func (s *Service) end(key string, cancel bool) {
	bs := s.sessions[key]
	if bs == nil {
		return
	}
	delete(s.sessions, key)
	for d := range bs.approvals {
		a := s.entries[d]
		if a == nil || a.sso != key || a.approved {
			continue
		}
		if cancel {
			delete(s.entries, d)
			continue
		}
		a.principal, a.sso = kernel.Principal{}, ""
	}
}

// sessionUse is one use of a browser SSO session by an approval: the
// session as it stood when the use began, and as the provider revalidated it.
type sessionUse struct {
	key       string
	bs        *browserSession
	sso       accessapi.SSOSession
	principal kernel.Principal
	adopt     bool
}

// commit records a successful use: the provider's revalidated state, and
// the last use. Callers hold s.mu.
func (u sessionUse) commit(s *Service) {
	if u.bs == nil {
		return
	}
	u.bs.sso.ProviderState, u.bs.sso.LastValidated = u.sso.ProviderState, u.sso.LastValidated
	u.bs.sso.LastUse = s.d.Now()
}

// refuse ends the session u used, unless it has already gone or been
// replaced.
func (s *Service) refuse(u sessionUse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.bs != nil && s.sessions[u.key] == u.bs {
		s.end(u.key, false)
	}
}

// revalidate asks the provider about snap outside any transaction and the
// mutex. Only the provider's own fields are taken from its answer, so a
// provider can neither move a session to another user nor extend it.
func (s *Service) revalidate(ctx context.Context, snap accessapi.SSOSession) (accessapi.SSOSession, error) {
	got, err := s.d.SSO.Revalidate(ctx, snap)
	if err != nil {
		return accessapi.SSOSession{}, revalidationError{err: err}
	}
	snap.ProviderState, snap.LastValidated = got.ProviderState, got.LastValidated
	return snap, nil
}

// recheckBound runs Consent's guarded check, preceded, for an approval an
// SSO session signed in, by the session's lifetimes and the provider's
// revalidation. A refusal ends the session. a is reserved by the caller.
func (s *Service) recheckBound(ctx context.Context, a *approval) (sessionUse, error) {
	s.mu.Lock()
	use := sessionUse{key: a.sso}
	if a.sso != "" {
		bs := s.sessions[a.sso]
		if !s.live(bs) {
			s.end(a.sso, false)
			s.unbind(a)
			a.principal = kernel.Principal{}
			s.mu.Unlock()
			return use, accessapi.ErrNativeLogin
		}
		use.bs, use.sso = bs, bs.sso
	}
	candidate := *a
	s.mu.Unlock()
	if use.bs != nil {
		got, err := s.revalidate(ctx, use.sso)
		if err != nil {
			s.refuse(use)
			return use, err
		}
		use.sso = got
	}
	err := s.d.Store.Tx(ctx, func(ctx context.Context) error { _, _, e := s.check(ctx, &candidate, gateOf(&candidate)); return e })
	if err == nil {
		return use, nil
	}
	if use.bs != nil && refused(err) {
		s.refuse(use)
	}
	return use, fmt.Errorf("native login recheck: %w", err)
}

// Open binds a form to an unpredictable cookie. A foreign cookie cannot adopt
// an authenticated session, even when the browser capability is known. An
// approval nobody has signed in to adopts the user of the live SSO session
// ssoCookie names, and an approval an SSO session signed in is rechecked; both
// revalidate with the provider and run the guarded check first, with the
// approval reserved, so a concurrent form submission on it answers
// ErrNativeLogin.
func (s *Service) Open(ctx context.Context, browser, cookie, ssoCookie string) (accessapi.NativePage, error) {
	s.mu.Lock()
	a, err := s.current(browser)
	if err != nil {
		s.mu.Unlock()
		return accessapi.NativePage{}, err
	}
	if !same(cookie, a.cookie) {
		// A copied browser URL is not the authenticated browser session. A GET
		// with a foreign cookie must not sign that browser out or revoke its
		// approved poll capability while the client is redeeming it.
		// A sign-in waiting for its code is held like a signed-in one.
		if a.principal.Name != "" || a.pending.Name != "" || a.approved {
			s.mu.Unlock()
			return accessapi.NativePage{}, accessapi.ErrNativeLogin
		}
		a.cookie, a.csrf = secret(), secret()
		a.principal = kernel.Principal{}
	}
	use, ok := s.openUse(a, ssoCookie)
	if !ok {
		p := s.page(a)
		s.mu.Unlock()
		return p, nil
	}
	a.busy = true
	candidate := *a
	candidate.principal = use.principal
	s.mu.Unlock()
	defer func() { s.mu.Lock(); a.busy = false; s.mu.Unlock() }()
	got, err := s.revalidate(ctx, use.sso)
	if err == nil {
		use.sso = got
		err = s.d.Store.Tx(ctx, func(ctx context.Context) error { _, _, e := s.check(ctx, &candidate, mfaSSO); return e })
	}
	if err != nil {
		if !refused(err) {
			return accessapi.NativePage{}, fmt.Errorf("native login session: %w", err)
		}
		s.refuse(use)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.entries[digest(browser)] != a || !s.d.Now().Before(a.expires) {
			return accessapi.NativePage{}, accessapi.ErrNativeLogin
		}
		return s.page(a), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries[digest(browser)] != a || !s.d.Now().Before(a.expires) || s.sessions[use.key] != use.bs || !s.live(use.bs) {
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	if use.adopt {
		if a.principal.Name != "" || a.pending.Name != "" || a.approved {
			return accessapi.NativePage{}, accessapi.ErrNativeLogin
		}
		if err := s.bind(use.bs, a); err != nil {
			return accessapi.NativePage{}, err
		}
		// Adoption authenticates the approval, so its capabilities rotate as
		// after a password sign-in.
		a.principal = use.principal
		a.cookie, a.csrf = secret(), secret()
	} else if a.sso != use.key {
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	use.commit(s)
	return s.page(a), nil
}

// openUse decides which session use, if any, Open makes of a. A bound
// approval whose session has ended or expired is signed out here, so the page
// asks for sign-in again. Callers hold s.mu.
func (s *Service) openUse(a *approval, ssoCookie string) (sessionUse, bool) {
	if a.approved {
		return sessionUse{}, false
	}
	if a.sso != "" {
		bs := s.sessions[a.sso]
		if !s.live(bs) {
			s.end(a.sso, false)
			s.unbind(a)
			a.principal = kernel.Principal{}
			return sessionUse{}, false
		}
		return sessionUse{key: a.sso, bs: bs, sso: bs.sso, principal: a.principal}, true
	}
	if a.principal.Name != "" || a.pending.Name != "" || ssoCookie == "" {
		return sessionUse{}, false
	}
	key := digest(ssoCookie)
	bs := s.sessions[key]
	if bs == nil {
		return sessionUse{}, false
	}
	if !s.live(bs) {
		s.end(key, false)
		return sessionUse{}, false
	}
	return sessionUse{key: key, bs: bs, sso: bs.sso, principal: bs.principal, adopt: true}, true
}

// BeginSSO records a sign-in through provider for an approval nobody has
// signed in to. It shares maxApprovals with approvals and completions.
func (s *Service) BeginSSO(browser, cookie, csrf string, provider accessapi.ExternalProvider) (string, string, error) {
	a, err := s.claim(browser, cookie, csrf)
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a.busy = false
	if a.principal.Name != "" || a.pending.Name != "" {
		return "", "", accessapi.ErrNativeLogin
	}
	s.purge()
	if s.outstanding() >= maxApprovals {
		return "", "", accessapi.ErrNativeCapacity
	}
	state, stateCookie := secret(), secret()
	s.pending[digest(state)] = &pendingSSO{
		stateCookie: digest(stateCookie), browser: digest(browser), provider: provider, expires: s.d.Now().Add(pendingLifetime),
	}
	return state, stateCookie, nil
}

// CancelSSO discards a pending sign-in the caller could not send.
func (s *Service) CancelSSO(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pending[digest(state)]; p != nil && !p.used {
		delete(s.pending, digest(state))
	}
}

// CompleteSSO consumes state once and publishes the provider's assertion
// with the mutex released and no transaction open. The pending entry keeps
// its slot while publication runs, so the completion that replaces it never
// exceeds the shared bound. Nothing counts toward the lock policy (XR-10).
func (s *Service) CompleteSSO(ctx context.Context, state string, assertion accessapi.ExternalAssertion, providerState string) (string, error) {
	key := digest(state)
	s.mu.Lock()
	p := s.pending[key]
	if p == nil || p.used || !s.d.Now().Before(p.expires) {
		if p != nil && !p.used {
			delete(s.pending, key)
		}
		s.mu.Unlock()
		return "", accessapi.ErrNativeLogin
	}
	p.used = true
	s.mu.Unlock()
	release := func() { s.mu.Lock(); delete(s.pending, key); s.mu.Unlock() }
	if assertion.Provider != p.provider {
		release()
		return "", fmt.Errorf("%w: assertion from another provider", accessapi.ErrNativeLogin)
	}
	if s.d.PublishExternal == nil {
		release()
		return "", fmt.Errorf("%w: no external identity publication", accessapi.ErrNativeLogin)
	}
	principal, err := s.d.PublishExternal(ctx, assertion)
	if err != nil {
		release()
		return "", fmt.Errorf("%w: %w", accessapi.ErrNativeLogin, err)
	}
	completion := secret()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, key)
	s.completions[digest(completion)] = &completedSSO{
		stateCookie: p.stateCookie, browser: p.browser, principal: principal, provider: p.provider, providerState: providerState,
		expires: s.d.Now().Add(completionLifetime),
	}
	return completion, nil
}

// FinishSSO consumes completion once in the browser that holds its state
// cookie, reserves the approval, checks the published principal under the
// guard and then signs the approval in through a new browser SSO session.
func (s *Service) FinishSSO(ctx context.Context, completion, stateCookie string) (accessapi.NativePage, error) {
	s.mu.Lock()
	c := s.completions[digest(completion)]
	delete(s.completions, digest(completion))
	if c == nil || stateCookie == "" || !same(digest(stateCookie), c.stateCookie) || !s.d.Now().Before(c.expires) {
		s.mu.Unlock()
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	a := s.entries[c.browser]
	if a == nil || a.busy || !s.d.Now().Before(a.expires) || a.principal.Name != "" || a.pending.Name != "" || a.approved {
		s.mu.Unlock()
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	s.purge()
	if len(s.sessions) >= maxSessions {
		s.mu.Unlock()
		return accessapi.NativePage{}, accessapi.ErrNativeCapacity
	}
	a.busy = true
	candidate := *a
	candidate.principal = c.principal
	s.mu.Unlock()
	defer func() { s.mu.Lock(); a.busy = false; s.mu.Unlock() }()
	err := s.d.Store.Tx(ctx, func(ctx context.Context) error { _, _, e := s.check(ctx, &candidate, mfaSSO); return e })
	if err != nil {
		return accessapi.NativePage{}, fmt.Errorf("native login external sign-in: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries[c.browser] != a || !s.d.Now().Before(a.expires) || a.principal.Name != "" || a.pending.Name != "" || a.approved {
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	if len(s.sessions) >= maxSessions {
		return accessapi.NativePage{}, accessapi.ErrNativeCapacity
	}
	cookie, now := secret(), s.d.Now()
	bs := &browserSession{
		key: digest(cookie), principal: c.principal, approvals: map[string]bool{},
		sso: accessapi.SSOSession{
			Provider: c.provider, User: c.principal.Name, ProviderState: c.providerState, Created: now, LastUse: now, LastValidated: now,
		},
	}
	s.sessions[bs.key] = bs
	// A fresh session has no approvals, so the bound cannot refuse this one.
	_ = s.bind(bs, a)
	a.principal = c.principal
	a.cookie, a.csrf = secret(), secret()
	p := s.page(a)
	p.SSOCookie = cookie
	return p, nil
}

// EndSession ends the SSO session this approval is bound to when ssoCookie
// names it, and otherwise behaves exactly like Logout.
func (s *Service) EndSession(ctx context.Context, browser, cookie, csrf, ssoCookie string) (string, bool, error) {
	a, err := s.claim(browser, cookie, csrf)
	if err != nil {
		return "", false, err
	}
	s.mu.Lock()
	key := digest(ssoCookie)
	bs := s.sessions[key]
	if ssoCookie == "" || bs == nil || a.sso != key {
		delete(s.entries, digest(a.browser))
		s.mu.Unlock()
		return "", false, nil
	}
	snap := bs.sso
	s.end(key, true)
	s.mu.Unlock()
	// The session has already ended: a provider that cannot be reached keeps
	// nothing alive here. The adapter logs the failure without provider state.
	_ = s.d.SSO.SignOut(ctx, snap)
	return s.d.SSO.LogoutURL(ctx, snap), true, nil
}

// EndUserSessions implements accessapi.NativeLogin. An approval that is
// busy is deleted too: its transition in flight then finds the entry gone
// and answers ErrNativeLogin, as it does when a logout removed it.
func (s *Service) EndUserSessions(user string) int {
	if user == "" {
		// An approval nobody has signed in to has an empty principal.
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	// Approvals first, so that each is counted once: end cancels the
	// pending ones of a session and would leave the approved ones, which
	// stay redeemable after a logout but not here.
	for d, a := range s.entries {
		if model.SameUsername(a.principal.Name, user) || model.SameUsername(a.pending.Name, user) {
			delete(s.entries, d)
			n++
		}
	}
	for key, bs := range s.sessions {
		if model.SameUsername(bs.sso.User, user) {
			s.end(key, true)
			n++
		}
	}
	// A completion is a sign-in already published and not yet finished in
	// the browser; finishing it would open a new session.
	for key, c := range s.completions {
		if model.SameUsername(c.principal.Name, user) {
			delete(s.completions, key)
		}
	}
	return n
}

// EndProviderSessions implements accessapi.NativeLogin.
func (s *Service) EndProviderSessions(provider accessapi.ExternalProvider, match func(accessapi.SSOSession) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for key, bs := range s.sessions {
		if bs.sso.Provider == provider && match(bs.sso) {
			s.end(key, true)
			n++
		}
	}
	return n
}
