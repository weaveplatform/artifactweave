package accesshttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/authz"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// accessPublicRoutes are Access's routes that answer without credentials
// even when anonymous access is off: its probes, which clients make before
// they authenticate, its version, token creation and the OIDC exchange.
var accessPublicRoutes = map[string]bool{
	"GET /access/api/v1/system/ping":      true,
	"GET /access/api/v1/system/version":   true,
	"GET /access/api/v1/system/readiness": true,
	"GET /access/api/v1/system/liveness":  true,
	// Token creation, because a legacy refresh carries its credentials, the
	// refresh token and the access token it replaces, in the form. The
	// handlers require a user for everything else, which the Access route
	// refuses in words of its own (errAccessTokenCaller).
	"POST /access/api/v1/tokens":           true,
	"POST /artifactory/api/security/token": true,
	// The OIDC token exchange, whose subject token is the credential.
	oidcTokenRoute: true,
}

// refreshRoute is the one route an expired access token reaches.
const refreshRoute = "POST /access/api/v1/tokens"

// accessAPI prefixes the Access API, which takes no Basic credentials
// (accessBasic).
const accessAPI = "/access/"

// errAccessBasic answers Basic credentials whose password is right on the
// Access API, and errAccessBasicToken a token sent as the password there,
// both as captured on JFrog 7.184.0. The first carries no challenge: no
// Basic credentials would do better.
var (
	errAccessBasic = &apierror.Error{
		Status: http.StatusUnauthorized, Code: "UNAUTHORIZED",
		Message: "Unsupported authentication method Basic", NoChallenge: true,
	}
	errAccessBasicToken = &apierror.Error{
		Status: http.StatusUnauthorized, Code: "UNAUTHORIZED", Message: "HTTP 401 Unauthorized",
		Detail: "Request has failed. Due to incorrect username/password or locked user.",
	}
)

// AuthnOptions are the values Authenticate takes from the modules, which
// the router composes. Credential parsing (credentials) is not among them
// but for Basic on the Access API: every other credential form is accepted
// the same way on every route.
// RegistryPath and ChallengeAnonymous must be set, because Authenticate calls
// them without a nil check; the maps and lists may be empty.
type AuthnOptions struct {
	// Auth verifies credentials and answers whether anonymous access is on.
	Auth *authn.Authenticator
	// Store holds the permissions each principal is authorised with.
	Store Store
	// Authorizer supplies the application's current project-aware snapshot.
	// Nil retains native evaluation for a standalone middleware embedding.
	Authorizer accessapi.Authorizer
	// SelfAuthenticated holds "METHOD path" of the routes that verify their
	// own credential, which pass untouched.
	SelfAuthenticated map[string]bool
	// Skip reports the requests that pass untouched, credentials or not,
	// asked in order.
	Skip []func(*http.Request) bool
	// RegistryPath reports whether path is the registry's, the only place a
	// registry token is good.
	RegistryPath func(path string) bool
	// ChallengeAnonymous reports whether a request to path without
	// credentials is challenged even while anonymous access is on.
	ChallengeAnonymous func(path string) bool
	// CredentialKeepers each return the context an authenticated request
	// goes on with, in order: the hook for the operations that need the
	// credential itself, which no other request carries further than here.
	CredentialKeepers []func(context.Context, *http.Request, kernel.Principal) context.Context
	// PublicRoutes holds "METHOD path" of the routes that answer without
	// credentials while anonymous access is off.
	PublicRoutes map[string]bool
	// AllowBasicAuthTokens is token.allow_basic_auth: Basic credentials
	// reach the Access token route, and no other route of that API.
	AllowBasicAuthTokens bool
	// Asserted reports the principal a trusted reverse proxy asserted for
	// the request, without credentials (httpsso.Trust.Asserted, HSSO-02):
	// asserted false when none did, and an error for a refused assertion.
	// Nil asserts none.
	Asserted func(ctx context.Context) (p kernel.Principal, asserted bool, err error)
}

// Authenticate puts the request's principal in its context. It decides in
// this order, and the order matters:
//
//  0. An in-process request a project-scoped remote makes for its caller
//     (accessapi.WithInternalCaller) acts as that caller, with the decider
//     it carries.
//  1. A self-authenticated route passes untouched.
//  2. So does a request a skip reports, credentials or not, the skips asked
//     in order. npm's login and logout come first (npmUserPath): they check
//     the password and the token they carry themselves, and a stale
//     credential read there could suspend the very login that replaces it.
//     Then a protocol's absent path, such as Go's checksum database, which
//     its router answers 404 whoever asks, a host route served to anyone,
//     such as Terraform's discovery document, and a signed URL, such as
//     Terraform's downloads, whose handler checks the signature
//     (pkgroute.Protocol.SkipsAuthentication).
//  3. Credentials that do not verify answer 401 at once, even on a public
//     route, as Artifactory does: a client with a wrong password learns it
//     on its first call. A refused API key (refusedAPIKey) and a NuGet
//     client's refused password (refusedNuGetPassword) answer 403 instead,
//     and so do a locked account, an expired password and a suspended
//     login, each with the challenge (entryPoint). Basic credentials that
//     do verify answer 401 on the Access API (accessBasic). Basic
//     credentials of the anonymous name are no credentials (declinedBasic)
//     but there, where they answer 401 too (accessAnonymous). An expired
//     password may still change itself (legacyPasswordChange), and a
//     registry token is good for the registry alone (decision 0005).
//  4. The exception is an expired Bearer access token on refreshRoute
//     (expiredRefresh).
//  5. A principal that verified is authorised once (authn.Authorize): its
//     permissions are evaluated for the request, and the principal is
//     stored with that evaluator (authn.WithAuthorized), which handlers ask
//     every question through authn.DeciderFrom. The credential keepers add
//     to its context first, in order. The principal's name goes to the
//     access log (httpkit.NoteUser).
//  6. Without credentials, a user a trusted reverse proxy asserted
//     (Asserted, HSSO-02) is authorised and kept as in 5; a refused
//     assertion answers 401 with the challenge, and counts toward no lock.
//     Explicit credentials always win over the assertion, which 5 has
//     already acted on.
//  7. Without credentials or an assertion, a path that challenges
//     anonymous requests answers 401 even while anonymous access is on
//     (decision 0031).
//  8. Otherwise the request acts as anonymous, authorised the same way,
//     when anonymous access is on.
//  9. With anonymous access off, only public routes answer.
func Authenticate(o AuthnOptions) func(http.Handler) http.Handler {
	skipped := func(r *http.Request) bool {
		return slices.ContainsFunc(
			o.Skip,
			func(skip func(*http.Request) bool) bool { return skip(r) },
		)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if p, d, ok := accessapi.InternalCaller(ctx); ok {
				// An in-process read a project-scoped remote makes for its
				// caller carries no credential: it acts as that caller,
				// with the share's narrowed decider.
				httpkit.NoteUser(ctx, p.Name)
				next.ServeHTTP(w, r.WithContext(accessapi.WithCaller(ctx, p, d)))
				return
			}
			if o.SelfAuthenticated[r.Method+" "+r.URL.Path] || skipped(r) {
				next.ServeHTTP(w, r)
				return
			}
			if p, presented, err := credentials(ctx, o, r); presented {
				if errors.Is(err, kernel.ErrPasswordExpired) && p.Name != "" &&
					r.Method+" "+r.URL.Path == legacyPasswordChange {
					err = nil
				}
				if err == nil && p.Registry != nil && !o.RegistryPath(r.URL.Path) {
					// A registry token is good for the registry alone
					// (decision 0005).
					err = kernel.ErrBadCredentials
				}
				if err != nil {
					if who, ok := expiredRefresh(ctx, o.Auth, r, err); ok {
						next.ServeHTTP(w, r.WithContext(authn.WithExpiredToken(ctx, who)))
						return
					}
				}
				serveVerified(w, r, next, o, p, err)
				return
			}
			if o.Asserted != nil {
				if p, asserted, err := o.Asserted(ctx); asserted {
					if err == nil && p.Registry != nil && !o.RegistryPath(r.URL.Path) {
						err = kernel.ErrBadCredentials
					}
					serveVerified(w, r, next, o, p, err)
					return
				}
			}
			if o.ChallengeAnonymous(r.URL.Path) {
				// The registry challenges a request without credentials even
				// while anonymous access is on: an anonymous client then
				// fetches an anonymous token and pulls with it, and one with
				// credentials learns at once to send them (decision 0031).
				apierror.Write(w, apierror.ProfileOCI, kernel.ErrUnauthenticated)
				return
			}
			anonymous, err := o.Auth.AnonymousAllowed(ctx)
			if err != nil {
				httpkit.WriteErr(w, r, err)
				return
			}
			switch {
			case anonymous:
				p, d, err := authorize(ctx, o, kernel.Anonymous, true)
				if err != nil {
					httpkit.WriteErr(w, r, err)
					return
				}
				httpkit.NoteUser(ctx, p.Name)
				next.ServeHTTP(w, r.WithContext(accessapi.WithCaller(ctx, p, d)))
			case o.PublicRoutes[r.Method+" "+r.URL.Path]:
				next.ServeHTTP(w, r)
			default:
				apierror.Write(w, httpkit.ErrorProfile(r), kernel.ErrUnauthenticated)
			}
		})
	}
}

// serveVerified is the tail of every verified request, presented
// credentials and proxy assertions alike, so the two cannot drift: a
// refusal err is written through entryPoint; otherwise p is authorised
// once, named in the access log, passed through the credential keepers in
// order, and served with its decider.
func serveVerified(
	w http.ResponseWriter,
	r *http.Request,
	next http.Handler,
	o AuthnOptions,
	p kernel.Principal,
	err error,
) {
	ctx := r.Context()
	var d accessapi.Decider
	if err == nil {
		p, d, err = authorize(ctx, o, p, p.Anonymous)
	}
	if errors.Is(err, errAccessBasic) || errors.Is(err, errAccessBasicToken) {
		// SCIM's routes answer it in Access's envelope too, as captured.
		apierror.Write(w, apierror.ProfileAccess, err)
		return
	}
	if err != nil {
		httpkit.WriteErr(w, r, entryPoint(r, err))
		return
	}
	httpkit.NoteUser(ctx, p.Name)
	kept := ctx
	for _, keep := range o.CredentialKeepers {
		kept = keep(kept, r, p)
	}
	next.ServeHTTP(w, r.WithContext(accessapi.WithCaller(kept, p, d)))
}

// legacyPasswordChange is the legacy security API's password change, the
// one request an expired password may still make: without it, a user whose
// password expired could not choose a new one. It names its user in the
// body, which the middleware does not read, so the handler holds an expired
// password to its own name (ChangePassword).
const legacyPasswordChange = "POST " + securityUsers + "authorization/changePassword"

// takesBasic reports whether r's route takes Basic credentials: every one
// but the Access API's, whose token route takes them while the setting is
// on.
func (o AuthnOptions) takesBasic(r *http.Request) bool {
	return !strings.HasPrefix(r.URL.Path, accessAPI) ||
		o.AllowBasicAuthTokens && r.Method+" "+r.URL.Path == refreshRoute
}

// accessBasic is the Access API's refusal of Basic credentials, captured on
// JFrog 7.184.0 for every route, its public ping included. A password is
// verified first, so that a wrong one counts as the failed login it is, and
// a locked or expired account answers as it does everywhere; JFrog's answer
// to those there was not captured. The legacy token route, which is
// Artifactory's own, takes a password still: jf c add swaps one for a token
// there (jfrog-cli-core utils/config/tokenrefresh.go), and a fresh
// installation's first token comes from it.
func accessBasic(ctx context.Context, a *authn.Authenticator, user, secret string) error {
	if accessapi.LooksLikeToken(secret) {
		return errAccessBasicToken
	}
	if _, err := a.Basic(ctx, user, secret); err != nil {
		return err //nolint:wrapcheck // apierror values, rendered by status
	}
	return errAccessBasic
}

// credentials verifies whatever credential the request presents, reporting
// presented false when there is none. Every form decision 0005 accepts:
// an API key header with a reference token (API keys are retired);
// Basic with a password, or with an access or reference token as the
// password (the user name must be the token's subject), except on the
// Access API (accessBasic); Bearer with either
// token; and on the NuGet routes alone, X-NuGet-ApiKey (nugetAPIKey). A
// credential that does not verify answers 401 rather than quietly becoming
// anonymous, and so does a Basic value 7.x reads but cannot decode, but for
// the 403s of refusedAPIKey and refusedNuGetPassword.
//
// An API key is read first, and alone (accessapi.APIKey): 7.161.26's props
// filter, which reads X-JFrog-Art-Api unless it is blank and otherwise
// X-Api-Key, comes before the Basic filter and accepts every request that
// sends a key, so a key authenticates the request whatever its
// Authorization header says, and a Basic password beside it is never
// checked, nor counted as a failed login.
//
// An Authorization value 7.x reads no credential from counts as no
// Authorization header at all: the request goes on to the other headers
// and otherwise to anonymous, and no failed login is counted against any
// name. 7.161.26's open source chain reads Basic only as "Basic " followed
// by a value neither blank nor "Og==" (accessapi.IgnoredAuthorization),
// Bearer only as the props filter and RequestUtils read it
// (accessapi.BearerToken), and no other scheme. Basic credentials of the
// anonymous user name are declined too (declinedBasic), but for the Access
// API's refusal of them (accessAnonymous). Cargo's and RubyGems' bare
// tokens are read on their own paths.
func credentials(
	ctx context.Context,
	o AuthnOptions,
	r *http.Request,
) (p kernel.Principal, presented bool, err error) {
	a := o.Auth
	if key, ok := accessapi.APIKey(r.Header); ok {
		p, err = apiKeyCredentials(ctx, a, key)
		return p, true, refusedAPIKey(r, err)
	}
	if uiRequest(r) {
		// The required password encryption policy still takes a clear-text
		// password from the UI, where 7.x's users obtain the encrypted one.
		ctx = authn.WithUIRequest(ctx)
	}
	h := r.Header.Get("Authorization")
	switch {
	case accessapi.IgnoredAuthorization(h):
		h = ""
	case strings.HasPrefix(h, "Basic "):
		user, password, ok := accessapi.BasicCredentials(h)
		if !ok {
			return kernel.Principal{}, true, kernel.ErrBadCredentials
		}
		declined := declinedBasic(user)
		switch {
		case declined && !o.takesBasic(r):
			if err := accessAnonymous(ctx, a, password); err != nil {
				return kernel.Principal{}, true, err
			}
		case !o.takesBasic(r):
			return kernel.Principal{}, true, accessBasic(ctx, a, user, password)
		case !declined:
			p, err = basicCredentials(ctx, a, user, password)
			return p, true, refusedNuGetPassword(r, password, err)
		}
		h = ""
	case h != "":
		if p, ok, err := packageToken(ctx, a, r, h); ok {
			return p, true, err
		}
		if token, ok := accessapi.BearerToken(h); ok {
			p, err = a.Token(ctx, token, "")
			return p, true, err //nolint:wrapcheck // apierror values, rendered by status
		}
		h = ""
	}
	if user, secret, ok := nugetAPIKey(r, h); ok {
		if user == "" || secret == "" {
			return kernel.Principal{}, true, kernel.ErrBadCredentials
		}
		p, err = basicCredentials(ctx, a, user, secret)
		return p, true, refusedNuGetPassword(r, secret, err)
	}
	return kernel.Principal{}, false, nil
}

// apiKeyCredentials verifies an API key: a reference token alone, since
// API keys are retired and 7.x refuses an access token sent as one
// (AccessTokenAuthenticationProviderV2.assertNotTokenWithApiKeyHeader).
func apiKeyCredentials(
	ctx context.Context,
	a *authn.Authenticator,
	key string,
) (kernel.Principal, error) {
	if !accessapi.IsReferenceToken(key) {
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	return a.Token(ctx, key, "") //nolint:wrapcheck // apierror values, rendered by status
}

// refusedAPIKey is err, an API key's refusal, as 7.x's entry point answers
// it: a 401 becomes 403 with its message and the Basic challenge while
// either API key header is not blank (accessapi.APIKeySent), "if not the
// client keeps asking for credentials indefinitely on 401 responses"
// (ArtifactoryBasicAuthenticationEntryPoint.isAlreadyAuthedApiKeyRequest
// and sendErrorResponse, 7.161.26). The message is the provider's: 7.x's
// Access providers answer "Bad Credentials" when Access refuses the key
// (AccessAuthProviderUtils), and which provider reads it is not open
// source [I]. Any other error
// keeps its status, as the entry point keeps a 403's.
func refusedAPIKey(r *http.Request, err error) error {
	var e *apierror.Error
	if !errors.As(err, &e) || e.Status != http.StatusUnauthorized ||
		!accessapi.APIKeySent(r.Header) {
		return err
	}
	return challengedForbidden(e.Message)
}

// refusedNuGetPassword is err, a password's refusal, as 7.x's entry point
// answers a NuGet client: 403 "Bad Credentials" with the Basic challenge,
// rather than 401, when the client's User-Agent names NuGet in any case
// and it sent an Authorization or X-NuGet-ApiKey value that is not blank,
// so that the client stops asking for credentials, which it "keeps asking
// for ... indefinitely on 401 responses"
// (ArtifactoryBasicAuthenticationEntryPoint.isAlreadyAuthedNuGetRequest,
// 7.161.26). The rule is 7.x's for a BadCredentialsException, which its
// providers throw for a password that does not verify
// (AccessAuthProviderUtils), on any route; a token that does not verify
// throws another exception and keeps its 401, and so does a key without a
// password, which decision 0038 answers 401 (RTDEV-37982).
func refusedNuGetPassword(r *http.Request, secret string, err error) error {
	if !errors.Is(err, kernel.ErrBadCredentials) || accessapi.LooksLikeToken(secret) ||
		!strings.Contains(strings.ToLower(r.UserAgent()), "nuget") ||
		accessapi.Blank(r.Header.Get("Authorization")) &&
			accessapi.Blank(r.Header.Get("X-NuGet-ApiKey")) {
		return err
	}
	return challengedForbidden(kernel.ErrBadCredentials.Message)
}

// challengedForbidden is a 403 with message that carries the challenge,
// the answer 7.x's entry point gives the credentials it refuses with 403.
func challengedForbidden(message string) *apierror.Error {
	e := apierror.New(http.StatusForbidden, message)
	e.Challenge = true
	return e
}

// entryPoint is err, the refusal of the credentials a request presented, as
// 7.x's ArtifactoryBasicAuthenticationEntryPoint answers it (7.161.26).
// sendErrorResponseToClient answers 403 rather than 401 for a locked
// account, an expired password and a suspended login (refusedAccount), and
// sendErrorResponse adds its Basic challenge to every answer, those
// included, unless the request is the UI's (uiRequest): without the
// challenge, a client that read only a 401's would not tell these 403s
// from an authenticated user's lack of a right. That 403, kernel.ErrForbidden,
// and decision 0043's API restriction never reach the entry point and keep
// their answers, as does any error that is not a refusal.
func entryPoint(r *http.Request, err error) error {
	var e *apierror.Error
	if !errors.As(err, &e) {
		return err
	}
	if refusedAccount(err) {
		e = challengedForbidden(e.Message)
		err = e
	}
	if uiRequest(r) && (e.Status == http.StatusUnauthorized || e.Challenge) {
		quiet := *e
		quiet.Challenge, quiet.NoChallenge = false, true
		return &quiet
	}
	return err
}

// refusedAccount reports whether err refuses the account rather than the
// credential, which 7.x's entry point answers 403 (isUserLocked,
// isCredentialsExpired and isLoginDisabled): a locked account, whose
// UserLockedException is a LockedException; a correct but expired password,
// a CredentialsExpiredException; and a login suspended after failures, a
// LoginDisabledException, or from 7.98, when Access suspends it, the
// LockedException AccessAuthProviderUtils makes of Access's 429.
func refusedAccount(err error) bool {
	return errors.Is(err, kernel.ErrAccountLocked) || errors.Is(err, kernel.ErrPasswordExpired) ||
		errors.Is(err, authn.ErrLoginSuspended)
}

// uiPath prefixes the paths of 7.x's UI REST API, Artifactory's context
// path followed by "/ui/".
const uiPath = "/artifactory/ui/"

// uiRequest reports whether r is the UI's, which 7.x's entry point answers
// without a challenge, lest a browser show its own login dialog over the
// UI's: a request URI under uiPath, compared as sent, or a Request-Agent
// header whose first value is exactly "artifactoryUI"
// (UiRequestUtils.isUiRestRequest, 7.161.26). artifactweave serves no UI,
// so only a client that names itself so is one.
func uiRequest(r *http.Request) bool {
	return strings.HasPrefix(r.URL.EscapedPath(), uiPath) ||
		r.Header.Get("Request-Agent") == "artifactoryUI"
}

// declinedBasic reports whether Basic credentials naming user count as none:
// those of the anonymous user name, in any case. The request then goes on as
// one without credentials does, whatever the password is: as anonymous, with
// anonymous's rights alone, while anonymous access is on, which build tools
// that must send a user name rely on, and refused while it is off. Nothing is
// verified, so nothing is counted as a failed login and no name is suspended.
// While anonymous access is on, this is as captured on JFrog 7.184.0. While
// it is off, 7.161.26's ArtifactoryBasicAuthenticationFilter.acceptFilter
// accepts only when "securityService.isAnonAccessEnabled() ||
// !UserInfo.isAnonymous(username)", and UserInfo.isAnonymous matches the name
// lower-cased. The filter also declines a password that fails the password
// policy, but only while Access's security.authentication.verify-password-policy
// is on, which the supported Access configurations page documents as off by
// default and artifactweave has no setting for.
func declinedBasic(user string) bool {
	return accessapi.SameUsername(user, kernel.AnonymousUser)
}

// accessAnonymous is the Access API's refusal of Basic credentials naming the
// anonymous user, 401 while anonymous access is on, as captured on JFrog
// 7.184.0. Without it declinedBasic would let them through there, its public
// ping included, where no other Basic credentials pass (accessBasic). The
// password is not verified: the name has none, and a request must not count
// toward a lock or a suspension here when it does not on any other route.
// While anonymous access is off it refuses nothing, and the request goes on
// without credentials.
func accessAnonymous(ctx context.Context, a *authn.Authenticator, secret string) error {
	on, err := a.AnonymousAllowed(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("basic authorization: %w", err)
	case !on:
		return nil
	case accessapi.LooksLikeToken(secret):
		return errAccessBasicToken
	}
	return kernel.ErrBadCredentials
}

// packageToken verifies the bare token a package client sends as the whole
// Authorization value on its own paths, reporting whether h is one.
// Cargo sends the configured registry token so on sparse registry and web
// API requests, and RubyGems sends its API key so.
func packageToken(
	ctx context.Context,
	a *authn.Authenticator,
	r *http.Request,
	h string,
) (kernel.Principal, bool, error) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/artifactory/api/cargo/") && !strings.ContainsAny(h, " \t"):
		p, err := a.Token(ctx, h, "")
		if err != nil {
			return p, true, fmt.Errorf("cargo authorization: %w", err)
		}
		return p, true, nil
	case strings.HasPrefix(r.URL.Path, "/artifactory/api/gems/") && !strings.Contains(h, " ") &&
		accessapi.LooksLikeToken(h):
		p, err := a.Token(ctx, h, "")
		return p, true, err //nolint:wrapcheck // Authentication errors are rendered by status.
	}
	return kernel.Principal{}, false, nil
}

// basicCredentials verifies a user and the secret Basic carries with it: a
// password, or an access or reference token whose subject is the user.
func basicCredentials(
	ctx context.Context,
	a *authn.Authenticator,
	user, secret string,
) (kernel.Principal, error) {
	if accessapi.LooksLikeToken(secret) {
		return a.Token(ctx, secret, user) //nolint:wrapcheck // apierror values, rendered by status
	}
	return a.Basic(ctx, user, secret) //nolint:wrapcheck // apierror values, rendered by status
}

// nugetAPI prefixes the NuGet routes, the only ones that read
// X-NuGet-ApiKey.
const nugetAPI = "/artifactory/api/nuget/"

// nugetAPIKey returns the user and secret of the request's X-NuGet-ApiKey,
// which 7.x reads as Basic credentials "<user>:<password or token>"
// (decision 0038), reporting whether the request sends one this route
// reads. Only the NuGet routes read it, and only without authorization,
// the Authorization value credentials counts: the NuGet client sends its
// key with a push or a delete and its stored credentials only after a 401,
// so a stale key must not hide credentials that would succeed. A value
// without a ":" has no secret, and credentials answers it 401, as JFrog
// supports no key alone (RTFACT-20340).
func nugetAPIKey(r *http.Request, authorization string) (string, string, bool) {
	v := r.Header.Get("X-NuGet-ApiKey")
	if v == "" || authorization != "" || !strings.HasPrefix(r.URL.Path, nugetAPI) {
		return "", "", false
	}
	user, secret, _ := strings.Cut(v, ":")
	return user, secret, true
}

// expiredRefresh reports the Bearer access token a request to refreshRoute
// presented when it failed only for having expired. The JFrog CLI refreshes
// with the token it is replacing as its Bearer credential (jfrog-client-go's
// handleUnauthenticated), and it refreshes because that token is expiring or
// has expired. The request then reaches the handler with no principal, which
// accepts only a refresh grant whose refresh token belongs to that token;
// revoked and forged tokens still answer 401.
func expiredRefresh(
	ctx context.Context,
	a *authn.Authenticator,
	r *http.Request,
	err error,
) (authn.Refresher, bool) {
	if !errors.Is(err, kernel.ErrBadCredentials) || r.Method+" "+r.URL.Path != refreshRoute {
		return authn.Refresher{}, false
	}
	token, ok := accessapi.BearerToken(r.Header.Get("Authorization"))
	if !ok {
		return authn.Refresher{}, false
	}
	return a.ExpiredToken(ctx, token)
}

// authorize evaluates p's permissions for the request, returning p and its
// decider as authn.Authorize does. A handler built without a store (tests of
// the system endpoints) has nothing to evaluate, and p passes through
// without a decider.
//
// A store that stayed busy for as long as it waits has decided nothing about
// the caller, and the same request can succeed a moment later, so it answers
// 503 with Retry-After, as admission does (decision 0043).
func authorize(
	ctx context.Context,
	o AuthnOptions,
	p kernel.Principal,
	anonymous bool,
) (kernel.Principal, accessapi.Decider, error) {
	p, d, err := evaluate(ctx, o, p, anonymous)
	if !errors.Is(err, kernel.ErrStoreBusy) {
		return p, d, err
	}
	// A typed answer is not logged on its own.
	httpkit.NoteCause(ctx, err)
	busy := apierror.New(http.StatusServiceUnavailable, "Authorization is temporarily unavailable")
	busy.RetryAfterSeconds = 1
	return kernel.Principal{}, nil, busy
}

// evaluate is authorize before a busy store gets its answer.
func evaluate(
	ctx context.Context,
	o AuthnOptions,
	p kernel.Principal,
	anonymous bool,
) (kernel.Principal, accessapi.Decider, error) {
	if o.Authorizer != nil {
		return o.Authorizer.Authorize(ctx, p, anonymous) //nolint:wrapcheck // authorizer supplies the binding's error envelope
	}
	if o.Store == nil {
		return p, nil, nil
	}
	p, d, err := authn.Authorize(ctx, authz.Sources{
		Permissions: o.Store.Permissions(), Groups: o.Store.Groups(), AnonymousEnabled: anonymous,
	}, p)
	return p, authz.AsAPI(d), err //nolint:wrapcheck // auth wraps its own errors
}
