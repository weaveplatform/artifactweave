package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

const (
	approvalLifetime = 2 * time.Minute
	codeLifetime     = time.Minute
	maxApprovals     = 1024
	// maxWrongCodes is the wrong MFA codes one approval or enrolment
	// session takes before it is cancelled [I]: the lock policy counts each
	// too (research 44, XR-20), but a lock may be off.
	maxWrongCodes = 5
)

// MFAState is what a password sign-in needs before it signs anybody in
// (research 44, XR-23).
type MFAState int

const (
	// MFAOff is no code: the password suffices.
	MFAOff MFAState = iota
	// MFAEnrol is a user who must enrol first; the page refuses with
	// accessapi.ErrNativeMFAEnroll.
	MFAEnrol
	// MFACode is a code from the user's authenticator, which must verify.
	MFACode
)

// mfaGate is how check applies MFA to the principal it checks.
type mfaGate int

const (
	// mfaEnforced refuses a principal whose code is required unless the
	// approval's verified MFA user is that principal: consent, redemption
	// and the final check of a code step.
	mfaEnforced mfaGate = iota
	// mfaPending reports that a code is required instead of refusing: the
	// password step, and the recheck before a code is used.
	mfaPending
	// mfaSSO applies no code: a SAML or OAuth sign-in relies on its IdP's
	// MFA (research 44, XR-23; decisions 2 and 21).
	mfaSSO
)

// errMFAUnbound refuses every password sign-in of a service built without
// Deps.MFARequired: a missing policy must never read as "no code needed".
var errMFAUnbound = errors.New("native login: no MFA policy is bound")

// Repository describes an npm repository in the caller's guarded transaction.
// Its binding includes the immutable incarnation and current owner; the service
// separately checks current user visibility before consent and issuance.
type Repository func(context.Context, string) (accessapi.NativeRepository, error)

// Deps supplies local identity publication. Guard serializes current security
// and repository policy with token issuance; Basic runs outside that transaction
// because an enabled directory can perform network I/O.
type Deps struct {
	Store tx.Runner
	Auth  accessapi.Authenticator
	// Authenticate applies the access-owned browser-password context. It must
	// never mark an ordinary API request as an interactive login.
	Authenticate func(context.Context, string, string) (kernel.Principal, error)
	Authorizer   accessapi.Authorizer
	Tokens       accessapi.Tokens
	Guard        func(context.Context) error
	Eligible     func(context.Context, kernel.Principal) error
	Repository   Repository
	Now          func() time.Time
	TokenExpiry  time.Duration
	// PublishExternal publishes an external provider's verified assertion
	// (accessapi.ExternalIdentities.Publish). It is called outside any
	// transaction and with the service's mutex released. Nil refuses every
	// external sign-in.
	PublishExternal func(context.Context, accessapi.ExternalAssertion) (kernel.Principal, error)
	// SSO revalidates and signs out browser SSO sessions with their provider;
	// nil means providers that keep sessions unchanged, log nothing out and
	// have no logout URL.
	SSO accessapi.SSOProviders
	// SessionIdle and SessionLifetime bound a browser SSO session: it ends
	// once unused for SessionIdle or SessionLifetime after its sign-in
	// (research 44, XR-11). The access module fills both; zero ends a
	// session at once.
	SessionIdle, SessionLifetime time.Duration
	// MFARequired is what a password sign-in by the principal needs
	// (federated.MFA.Required), in the transaction ctx carries. An error
	// refuses the sign-in. Nil refuses every password sign-in.
	MFARequired func(context.Context, kernel.Principal) (MFAState, error)
	// VerifyMFA verifies and uses a code for user (federated.MFA.Verify),
	// in its own guarded transaction; it is called outside any transaction
	// and with the mutex released. Nil verifies nothing.
	VerifyMFA func(ctx context.Context, user, code string) (bool, error)
}

type approval struct {
	request                           accessapi.NativeRequest
	browser, poll, cookie, csrf, code string
	binding                           accessapi.NativeRepository
	principal                         kernel.Principal
	expires, codeExpires              time.Time
	approved, busy                    bool
	// sso is the key (cookie digest) of the browser SSO session that signed
	// this approval in, or "" for a password sign-in or none.
	sso string
	// pending is a password sign-in waiting for its MFA code; principal
	// stays empty until the code verifies. mfaUser is the folded name of the
	// user whose code verified: a code verified for one account never
	// passes the gate for another. wrongCodes counts toward maxWrongCodes.
	pending    kernel.Principal
	mfaUser    string
	wrongCodes int
}

// Service owns bounded approvals. It starts no goroutines. Short map operations
// reserve each transition, then release the mutex before credential/store I/O.
// A claimed redemption is consumed even when issuance fails or its response is
// lost: retrying a capability can never mint a second token.
type Service struct {
	d       Deps
	mu      sync.Mutex
	entries map[string]*approval
	// pending and completions are external sign-ins in flight, keyed by the
	// digest of their state and completion handles; sessions are browser
	// SSO sessions keyed by the digest of their cookie. No map holds a usable
	// capability, so a dump of them signs nobody in.
	pending     map[string]*pendingSSO
	completions map[string]*completedSSO
	sessions    map[string]*browserSession
}

// New creates an empty process-local service. Dependencies must be fully bound
// by the access module; constructing it performs no store or directory I/O.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Authenticate == nil {
		d.Authenticate = d.Auth.Basic
	}
	if d.SSO == nil {
		d.SSO = noProviders{}
	}
	if d.MFARequired == nil {
		d.MFARequired = func(context.Context, kernel.Principal) (MFAState, error) { return MFAOff, errMFAUnbound }
	}
	if d.VerifyMFA == nil {
		d.VerifyMFA = func(context.Context, string, string) (bool, error) { return false, nil }
	}
	return &Service{
		d: d, entries: make(map[string]*approval),
		pending: make(map[string]*pendingSSO), completions: make(map[string]*completedSSO), sessions: make(map[string]*browserSession),
	}
}

func secret() string         { return base64.RawURLEncoding.EncodeToString(randBytes()) }
func randBytes() []byte      { b := make([]byte, 32); _, _ = rand.Read(b); return b }
func digest(s string) string { h := sha256.Sum256([]byte(s)); return string(h[:]) }
func same(a, b string) bool  { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// Start creates independent browser and client capabilities after validating
// protocol bindings. The caller constructs URLs from a trusted configured origin.
func (s *Service) Start(ctx context.Context, r accessapi.NativeRequest) (accessapi.NativeStart, error) {
	if err := validateRequest(r); err != nil {
		return accessapi.NativeStart{}, err
	}
	var binding accessapi.NativeRepository
	if r.Kind == "npm" {
		if s.d.Repository == nil {
			return accessapi.NativeStart{}, accessapi.ErrNativeLogin
		}
		err := s.d.Store.Tx(ctx, func(ctx context.Context) error {
			if err := s.d.Guard(ctx); err != nil {
				return err
			}
			var err error
			binding, err = s.d.Repository(ctx, r.Repository)
			return err
		})
		if err != nil {
			return accessapi.NativeStart{}, fmt.Errorf("native login repository: %w", err)
		}
	}
	b, p := secret(), secret()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	if s.outstanding() >= maxApprovals {
		return accessapi.NativeStart{}, accessapi.ErrNativeCapacity
	}
	s.entries[digest(b)] = &approval{request: r, binding: binding, browser: b, poll: p, expires: s.d.Now().Add(approvalLifetime)}
	return accessapi.NativeStart{Browser: b, Poll: p}, nil
}

func validateRequest(r accessapi.NativeRequest) error {
	switch r.Kind {
	case "npm":
		if r.Repository != "" && len(r.Repository) <= 255 && r.ClientID == "" && r.RedirectURI == "" && r.State == "" && r.Challenge == "" {
			return nil
		}
	case "terraform":
		if r.Repository == "" && r.ClientID == "terraform-cli" && len(r.State) > 0 && len(r.State) <= 1024 &&
			ValidateRedirect(r.RedirectURI, PortRange{Min: 10000, Max: 10010}) == nil && ValidatePKCEChallenge(r.Challenge, r.ChallengeMethod) == nil {
			return nil
		}
	}
	return ErrInvalidRequest
}

func (s *Service) current(browser string) (*approval, error) {
	a := s.entries[digest(browser)]
	if a == nil || a.busy || !s.d.Now().Before(a.expires) {
		return nil, accessapi.ErrNativeLogin
	}
	return a, nil
}

func (s *Service) page(a *approval) accessapi.NativePage {
	p := accessapi.NativePage{
		Session: a.cookie, CSRF: a.csrf, User: a.principal.Name, Client: a.request.Kind, Repository: a.request.Repository,
		Approved: a.approved, Browser: a.browser, MFARequired: a.pending.Name != "" && a.principal.Name == "",
	}
	if bs := s.sessions[a.sso]; a.sso != "" && bs != nil {
		p.Provider = bs.sso.Provider
	}
	return p
}

func (s *Service) claim(browser, cookie, csrf string) (*approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.current(browser)
	if err != nil {
		return nil, err
	}
	if a.approved || !same(cookie, a.cookie) || !same(csrf, a.csrf) {
		return nil, accessapi.ErrNativeLogin
	}
	a.busy = true
	return a, nil
}

// check rechecks a's principal under the guard: identity, eligibility, MFA
// as gate says, and the npm repository's binding and visibility. code
// reports, for mfaPending, that a code is required before the principal may
// be signed in.
func (s *Service) check(ctx context.Context, a *approval, gate mfaGate) (p kernel.Principal, code bool, err error) {
	if err := s.d.Guard(ctx); err != nil {
		return kernel.Principal{}, false, fmt.Errorf("native login authority: %w", err)
	}
	if !s.d.Now().Before(a.expires) {
		return kernel.Principal{}, false, accessapi.ErrNativeLogin
	}
	p, err = s.d.Auth.Current(ctx, a.principal)
	if err != nil {
		return kernel.Principal{}, false, fmt.Errorf("native login current identity: %w", err)
	}
	if p.Anonymous || !p.Password {
		return kernel.Principal{}, false, accessapi.ErrNativeLogin
	}
	// An external provider's sign-in publishes a password principal with
	// its revision proof, so it passes above. A transient user, which a
	// provider without auto-creation signs in, is refused (decision 13).
	if p.Identity != kernel.IdentityStored {
		return kernel.Principal{}, false, accessapi.ErrNativeTransient
	}
	if err := s.d.Eligible(ctx, p); err != nil {
		return kernel.Principal{}, false, fmt.Errorf("native login browser eligibility: %w", err)
	}
	if code, err = s.mfa(ctx, a, p, gate); err != nil {
		return kernel.Principal{}, false, err
	}
	if a.request.Kind == "npm" {
		binding, err := s.d.Repository(ctx, a.request.Repository)
		if err != nil {
			return kernel.Principal{}, false, fmt.Errorf("native login current repository: %w", err)
		}
		if binding != a.binding {
			return kernel.Principal{}, false, accessapi.ErrNativeLogin
		}
		decider, err := s.d.Authorizer.For(ctx, p)
		if err != nil {
			return kernel.Principal{}, false, fmt.Errorf("native login permissions: %w", err)
		}
		if !decider.IsRepoVisible(accessapi.Repo{Key: binding.Key, Class: binding.Class}) {
			return kernel.Principal{}, false, accessapi.ErrNativeLogin
		}
	}
	return p, code, nil
}

// mfa is check's MFA gate. Never turn recorded MFA into a bypass: a password
// principal MFA covers reaches consent only with a code verified for that
// same user, every unknown answer refuses, and so does any error from the
// policy, so a store fault cannot read as "no code needed". It runs on
// every recheck, so a reset or an enrolment between sign-in and consent is
// seen there.
func (s *Service) mfa(ctx context.Context, a *approval, p kernel.Principal, gate mfaGate) (bool, error) {
	if gate == mfaSSO {
		return false, nil
	}
	state, err := s.d.MFARequired(ctx, p)
	if err != nil {
		return false, fmt.Errorf("native login MFA: %w", err)
	}
	switch state {
	case MFAOff:
		return false, nil
	case MFACode:
		if gate == mfaPending {
			return true, nil
		}
		if a.mfaUser == "" || a.mfaUser != accessapi.FoldUsername(p.Name) {
			return false, accessapi.ErrNativeLogin
		}
		return false, nil
	case MFAEnrol:
		return false, accessapi.ErrNativeMFAEnroll
	}
	return false, accessapi.ErrNativeLogin
}

// gateOf is the MFA gate consent and redemption apply to a: none for an
// approval an SSO session signed in, the code for a password sign-in.
func gateOf(a *approval) mfaGate {
	if a.sso != "" {
		return mfaSSO
	}
	return mfaEnforced
}

// Login authenticates only the submitted password and rotates session and CSRF
// capabilities after a guarded publication. No password is retained.
func (s *Service) Login(ctx context.Context, browser, cookie, csrf, name, password string) (accessapi.NativePage, error) {
	a, err := s.claim(browser, cookie, csrf)
	if err != nil {
		return accessapi.NativePage{}, err
	}
	defer func() { s.mu.Lock(); a.busy = false; s.mu.Unlock() }()
	// Every sign-in starts with no MFA pass: a code verified for an earlier
	// sign-in on this approval never carries over to this one.
	s.mu.Lock()
	a.pending, a.mfaUser, a.wrongCodes = kernel.Principal{}, "", 0
	candidate := *a
	s.mu.Unlock()
	p, err := s.d.Authenticate(ctx, name, password)
	if err != nil {
		return accessapi.NativePage{}, fmt.Errorf("native login credentials: %w", err)
	}
	candidate.principal = p
	var code bool
	err = s.d.Store.Tx(ctx, func(ctx context.Context) error {
		var e error
		_, code, e = s.check(ctx, &candidate, mfaPending)
		return e
	})
	if err != nil {
		return accessapi.NativePage{}, fmt.Errorf("native login publication: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.d.Now().Before(a.expires) {
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	if s.entries[digest(browser)] != a {
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	// A password sign-in replaces an SSO one: the approval no longer rests on
	// that session, so the session's end must not unbind it.
	s.unbind(a)
	a.principal = p
	if code {
		// Nobody is signed in until the code verifies.
		a.principal, a.pending = kernel.Principal{}, p
	}
	a.cookie, a.csrf = secret(), secret()
	return s.page(a), nil
}

// VerifyMFA completes the pending password sign-in with a code. The pending
// account is checked under the guard before any code is used, so a refusal
// there uses no code and counts nothing; the code is verified once outside
// any transaction and the mutex; and the account is checked again, with the
// verified user as the gate's, before it is signed in. A refusal at that
// second check cancels the approval but counts no wrong code: the code was
// right.
func (s *Service) VerifyMFA(ctx context.Context, browser, cookie, csrf, code string) (accessapi.NativePage, error) {
	a, err := s.claim(browser, cookie, csrf)
	if err != nil {
		return accessapi.NativePage{}, err
	}
	defer func() { s.mu.Lock(); a.busy = false; s.mu.Unlock() }()
	s.mu.Lock()
	candidate := *a
	s.mu.Unlock()
	pending := candidate.pending
	if pending.Name == "" || candidate.principal.Name != "" {
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	candidate.principal = pending
	err = s.d.Store.Tx(ctx, func(ctx context.Context) error { _, _, e := s.check(ctx, &candidate, mfaPending); return e })
	if err != nil {
		return accessapi.NativePage{}, fmt.Errorf("native login MFA recheck: %w", err)
	}
	ok, err := s.d.VerifyMFA(ctx, pending.Name, code)
	if err != nil {
		return accessapi.NativePage{}, fmt.Errorf("native login MFA code: %w", err)
	}
	if !ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		a.wrongCodes++
		if a.wrongCodes >= maxWrongCodes && s.entries[digest(browser)] == a {
			delete(s.entries, digest(browser))
		}
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	candidate.mfaUser = accessapi.FoldUsername(pending.Name)
	err = s.d.Store.Tx(ctx, func(ctx context.Context) error { _, _, e := s.check(ctx, &candidate, mfaEnforced); return e })
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if s.entries[digest(browser)] == a {
			delete(s.entries, digest(browser))
		}
		return accessapi.NativePage{}, fmt.Errorf("native login MFA publication: %w", err)
	}
	if s.entries[digest(browser)] != a || !s.d.Now().Before(a.expires) || a.principal.Name != "" ||
		a.pending.Name != pending.Name || a.pending.PasswordRevision != pending.PasswordRevision {
		return accessapi.NativePage{}, accessapi.ErrNativeLogin
	}
	a.mfaUser, a.principal, a.pending = candidate.mfaUser, pending, kernel.Principal{}
	a.cookie, a.csrf = secret(), secret()
	return s.page(a), nil
}

// Consent grants only this client approval. Terraform receives a code, never a
// token, at the exact validated callback; npm's token stays behind its poll handle.
func (s *Service) Consent(ctx context.Context, browser, cookie, csrf string, allow bool) (string, error) {
	a, err := s.claim(browser, cookie, csrf)
	if err != nil {
		return "", err
	}
	defer func() { s.mu.Lock(); a.busy = false; s.mu.Unlock() }()
	use, err := s.recheckBound(ctx, a)
	if err != nil {
		return "", fmt.Errorf("native login consent: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The approval may have been cancelled or unbound (a sign-out or a
	// refusal on another approval of its session) while it was checked.
	if !s.d.Now().Before(a.expires) || s.entries[digest(browser)] != a || a.sso != use.key || (use.key != "" && s.sessions[use.key] != use.bs) {
		return "", accessapi.ErrNativeLogin
	}
	use.commit(s)
	if !allow {
		delete(s.entries, digest(browser))
		if a.request.Kind == "terraform" {
			return callback(a, "error", "access_denied"), nil
		}
		return "", nil
	}
	a.approved = true
	// An approval near its pending deadline still receives its complete, separate
	// delivery/code lifetime. No expired pending request can enter this transition.
	a.expires = s.d.Now().Add(codeLifetime)
	if a.request.Kind == "terraform" {
		a.code = secret()
		a.codeExpires = s.d.Now().Add(codeLifetime)
		return callback(a, "code", a.code), nil
	}
	return "", nil
}

func callback(a *approval, key, value string) string {
	return a.request.RedirectURI + "?" + url.Values{key: {value}, "state": {a.request.State}}.Encode()
}

// Logout cancels this browser approval; separately issued client tokens retain
// normal token revocation semantics and are never implicitly broadened.
func (s *Service) Logout(browser, cookie, csrf string) error {
	a, err := s.claim(browser, cookie, csrf)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, digest(a.browser))
	return nil
}

// Poll consumes an approved npm capability for its original repository.
func (s *Service) Poll(ctx context.Context, poll, repository string) (accessapi.IssuedToken, error) {
	return s.redeem(ctx, func(a *approval) bool {
		return a.request.Kind == "npm" && a.request.Repository == repository && same(a.poll, poll)
	}, false)
}

// Exchange consumes a code only with its original client, callback and verifier.
func (s *Service) Exchange(ctx context.Context, r accessapi.NativeExchange) (accessapi.IssuedToken, error) {
	return s.redeem(ctx, func(a *approval) bool {
		return a.request.Kind == "terraform" && same(a.code, r.Code) && a.request.ClientID == r.ClientID && a.request.RedirectURI == r.RedirectURI &&
			VerifyPKCE(a.request.Challenge, r.Verifier) &&
			s.d.Now().Before(a.codeExpires)
	}, true)
}

func (s *Service) redeem(ctx context.Context, match func(*approval) bool, code bool) (accessapi.IssuedToken, error) {
	s.mu.Lock()
	var selected *approval
	for k, a := range s.entries {
		if !match(a) {
			continue
		}
		if !s.d.Now().Before(a.expires) {
			break
		}
		if !a.approved || a.busy && !code {
			s.mu.Unlock()
			return accessapi.IssuedToken{}, accessapi.ErrNativePending
		}
		if a.busy {
			break
		}
		a.busy = true
		selected = a
		delete(s.entries, k)
		break
	}
	s.mu.Unlock()
	if selected == nil {
		return accessapi.IssuedToken{}, accessapi.ErrNativeLogin
	}
	var out accessapi.IssuedToken
	err := s.d.Store.Tx(ctx, func(ctx context.Context) error {
		p, _, err := s.check(ctx, selected, gateOf(selected))
		if err != nil {
			return err
		}
		if code && !s.d.Now().Before(selected.codeExpires) {
			return accessapi.ErrNativeLogin
		}
		if !s.d.Now().Before(selected.expires) {
			return accessapi.ErrNativeLogin
		}
		// Not gated by BEFORE_CREATE_TOKEN [I]: the token redeems an approval
		// the user already gave in the browser, inside this transaction,
		// where no worker may run (baseline rule 13), and neither npm's web
		// login nor terraform login shows a server's refusal text.
		out, err = s.d.Tokens.Issue(
			accessapi.WithoutTokenGate(ctx),
			accessapi.TokenRequest{Username: p.Name, ExpiresIn: &s.d.TokenExpiry, ForceRevocable: true, Description: "native " + selected.request.Kind + " login"},
		)
		if err != nil {
			return fmt.Errorf("issue native P4 token: %w", err)
		}
		return nil
	})
	if err != nil {
		return accessapi.IssuedToken{}, fmt.Errorf("native login token publication: %w", err)
	}
	return out, nil
}
