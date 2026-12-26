package api

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrNativeLogin refuses an unknown, expired, denied or already consumed capability.
// These cases deliberately have the same public answer.
var ErrNativeLogin = errors.New("native login: approval unavailable")

// ErrNativePending reports an approval that has not been granted yet.
var ErrNativePending = errors.New("native login: approval pending")

// ErrNativeCapacity bounds the number of simultaneously outstanding approvals.
var ErrNativeCapacity = errors.New("native login: too many outstanding approvals")

// ErrNativeTransient refuses an approval by a user an external provider
// signed in without storing (auto-creation off): no token is minted for an
// identity nobody can revoke by name (research 44, XR-16; owner decision 13).
// It wraps ErrNativeLogin, so every caller that refuses that refuses this.
var ErrNativeTransient = fmt.Errorf("%w: the account is not stored", ErrNativeLogin)

// NativeRequest binds a client to the exact approval and redemption protocol.
type NativeRequest struct {
	Kind, Repository             string
	ClientID, RedirectURI, State string
	Challenge, ChallengeMethod   string
}

// NativeStart contains secret browser and polling capabilities, not P4 tokens.
// Browser opens the approval form and binds its authenticated session; Poll can
// redeem the approved npm request. Keep each handle private to that capability.
// Possessing either handle alone does not authenticate or approve a user.
type NativeStart struct{ Browser, Poll string }

// NativePage is the escaped approval form's state. Session is a cookie value,
// never a URL parameter. CSRF belongs to that session and approval together.
type NativePage struct {
	Session, CSRF, User, Client, Repository string
	Approved                                bool
	// Browser is the approval handle, the page URL's request value. The form
	// posts to it explicitly because the SSO completion page is served at
	// another URL.
	Browser string
	// SSOCookie is the aw_sso_session cookie value to set; only FinishSSO,
	// which starts a browser SSO session, returns one.
	SSOCookie string
	// Providers are the sign-in choices the page offers. The HTTP adapter
	// fills them per request; the service never does.
	Providers []SignInOption
	// Provider is the provider whose SSO session signed User in, or the zero
	// value for a password sign-in or none.
	Provider ExternalProvider
	// MFARequired asks for a code: the password verified for a user enrolled
	// in MFA, and nobody is signed in until the code verifies too.
	MFARequired bool
}

// SignInOption is one external provider the approval page offers.
type SignInOption struct {
	Provider ExternalProvider
	Label    string
}

// SSOSession is a browser SSO session as its provider sees it. ProviderState
// is opaque provider data held only in server memory, such as a Crowd
// session token: it is a credential, never logged, rendered or put in a
// cookie. The service owns Provider, User, Created and LastUse; a provider
// may change only ProviderState and LastValidated.
type SSOSession struct {
	Provider                        ExternalProvider
	User                            string
	ProviderState                   string
	Created, LastUse, LastValidated time.Time
}

// SSOProviders is the providers' side of browser SSO sessions, which the
// login HTTP adapter implements over its registered providers and the access
// module injects into the session service. Revalidate and SignOut may do
// network I/O with the provider, so they are never called inside a store
// transaction or under the service's mutex.
type SSOProviders interface {
	// LogoutURL is the provider logout URL to send the browser to after
	// EndSession ended s, or "". It reads local state only: s carries what
	// the provider kept at sign-in (OIDC's id_token_hint, OAUTH-02).
	LogoutURL(ctx context.Context, s SSOSession) string
	// Revalidate is called before each guarded recheck of an SSO session. It
	// returns the session, possibly with a new ProviderState and
	// LastValidated, or an error, which ends the session.
	Revalidate(ctx context.Context, s SSOSession) (SSOSession, error)
	// SignOut ends the provider-side session after the service has ended its
	// own; an error does not keep the session.
	SignOut(ctx context.Context, s SSOSession) error
}

// NativeExchange binds an authorization code to the original public client.
type NativeExchange struct{ Code, ClientID, RedirectURI, Verifier string }

// NativeRepository binds an npm approval without exposing repository secrets.
type NativeRepository struct{ Key, Class, Project, Incarnation string }

// NativeLogin is the access-owned, bounded single-process browser approval
// service. Restart invalidates approvals and sessions; issued P4 tokens retain
// their ordinary storage and revocation semantics. Methods are safe for concurrent
// use; transitions reserve one winner without holding a mutex over store or
// directory I/O. Invalid, expired, denied and consumed capabilities return
// ErrNativeLogin; store, identity and policy failures may return wrapped errors.
//
// Call context-taking methods outside a caller-owned store transaction. The
// service owns its short guarded transactions and process-local transitions
// cannot be rolled back by a caller. In particular, Login may perform directory
// I/O before its identity-publication transaction.
//
// Poll and Exchange consume a matching approved capability before issuance. Only
// one concurrent call can mint; an issuance failure, cancellation or lost response
// does not restore the capability. Start a new approval rather than retrying it.
type NativeLogin interface {
	// Start validates the client protocol bindings and captures the npm repository
	// incarnation in its own guarded transaction. It returns independent secret
	// handles, ErrNativeCapacity when full, or an error without creating approval.
	Start(ctx context.Context, request NativeRequest) (NativeStart, error)
	// Open creates or resumes the session-cookie/CSRF binding for browser. A
	// foreign session cannot adopt an authenticated or approved browser request.
	// With ssoSession naming a live browser SSO session, an approval nobody has
	// signed in to adopts that session's user; an approval bound to an SSO
	// session is rechecked. Either asks the provider to revalidate outside any
	// transaction, then runs the guarded recheck in its own; a refusal ends the
	// session and shows the sign-in choices again. GET still only displays: no
	// capability is issued to a foreign cookie.
	Open(ctx context.Context, browser, session, ssoSession string) (NativePage, error)
	// Login verifies username/password outside its own guarded publication
	// transaction, rechecks current browser eligibility/repository access, then
	// rotates the session and CSRF secrets. It retains no submitted password.
	Login(ctx context.Context, browser, session, csrf, username, password string) (NativePage, error)
	// VerifyMFA completes a sign-in that MFARequired holds with a code. It
	// checks the pending account under the guard before any code is used,
	// verifies the code once, and checks again before signing it in. A
	// wrong code counts toward the lock policy, and the fifth cancels the
	// approval.
	VerifyMFA(ctx context.Context, browser, session, csrf, code string) (NativePage, error)
	// Consent validates the session/CSRF binding and current authority in its own
	// guarded transaction. Allow starts the separate delivery lifetime; refusal
	// consumes the request. The result is Terraform's bound code/error callback
	// URL, or an empty string for npm; it never contains an access token.
	Consent(ctx context.Context, browser, session, csrf string, allow bool) (string, error)
	// Logout validates the session/CSRF binding and consumes a pending browser
	// approval. Previously issued tokens retain ordinary token revocation rules.
	Logout(browser, session, csrf string) error
	// BeginSSO validates the session/CSRF binding of an approval nobody has
	// signed in to and records a single-use, five-minute sign-in through
	// provider. state is the handle the provider carries to the IdP and back;
	// stateCookie binds the answer to this browser and must be set as its
	// aw_sso_state cookie. It does no I/O.
	BeginSSO(browser, session, csrf string, provider ExternalProvider) (state, stateCookie string, err error)
	// CancelSSO discards the sign-in state names, which the caller could not
	// use (a provider redirect that failed or left the provider's origins).
	CancelSSO(state string)
	// CompleteSSO is the only method called from an IdP callback. It carries
	// no browser cookie, and runs outside any caller transaction: it consumes
	// state once, refuses an assertion from another provider than BeginSSO's,
	// publishes the assertion through ExternalIdentities.Publish, and returns a
	// single-use, one-minute completion handle. providerState is kept only in
	// server memory. Errors wrap ErrNativeLogin.
	CompleteSSO(ctx context.Context, state string, assertion ExternalAssertion, providerState string) (completion string, err error)
	// FinishSSO requires the stateCookie BeginSSO issued, consumes completion
	// once, reserves its approval, rechecks the published user in its own
	// guarded transaction, then signs the approval in, rotates its session and
	// CSRF secrets and starts a browser SSO session, whose cookie value the
	// page's SSOCookie carries. A transient user answers ErrNativeTransient.
	FinishSSO(ctx context.Context, completion, stateCookie string) (NativePage, error)
	// EndSession validates the session/CSRF binding. When ssoSession names the
	// browser SSO session this approval is bound to, it ends that session,
	// cancels every approval bound to it that is not yet approved, asks the
	// provider to sign out outside the service's mutex, and returns the
	// provider's logout URL, if any, with ended true. Otherwise it behaves
	// exactly like Logout. Approved approvals stay redeemable and issued
	// tokens are not revoked (research 44, XR-12).
	EndSession(ctx context.Context, browser, session, csrf, ssoSession string) (logoutURL string, ended bool, err error)
	// EndProviderSessions ends every browser SSO session of provider that
	// match accepts, as EndSession ends one (pending approvals bound to it
	// are cancelled, approved ones stay redeemable, no token is revoked),
	// without asking the provider to sign out: the provider itself reported
	// the end (OIDC back-channel logout, research 44 XR-12). match runs under
	// the service's mutex, so it must do no I/O. It returns how many ended.
	EndProviderSessions(provider ExternalProvider, match func(SSOSession) bool) int
	// EndUserSessions ends every browser SSO session of user and deletes
	// every approval user is signed in to or is entering an MFA code for,
	// approved ones included: unlike a logout (research 44, XR-12), a
	// deactivated or deleted user redeems nothing (research 45,
	// "Deactivation, deletion and membership change"). It asks no provider
	// to sign out and does no I/O, so the write that calls it never waits
	// on an identity provider. Names match in any letter case. It returns
	// how many sessions and approvals it ended. Security does not rest on
	// it: every use rechecks the user, so a call that never ran leaves
	// nothing usable.
	EndUserSessions(user string) int
	// Poll redeems poll only for its original npm repository. A valid unapproved
	// request, including concurrent browser work, returns ErrNativePending and is
	// safe to poll again. Successful redemption rechecks current authority and
	// issues one token in the service's guarded transaction; terminal failures
	// require a fresh approval as described above.
	Poll(ctx context.Context, poll, repository string) (IssuedToken, error)
	// Exchange redeems a Terraform code only for its original client, exact
	// callback and S256 verifier. It rechecks current authority and issues one
	// token in the service's guarded transaction; consumed or invalid bindings
	// return ErrNativeLogin. No refresh token is issued.
	Exchange(ctx context.Context, request NativeExchange) (IssuedToken, error)
}
