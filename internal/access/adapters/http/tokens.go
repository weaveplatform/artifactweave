package accesshttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// The Access token API (#79) and Artifactory's legacy token endpoints, over
// the token service (internal/access/core/token). Both surfaces share mint and the
// visibility rules, so a token issued through one is the same token in the
// other.

const (
	legacyTokenPath       = "/artifactory/api/security/token"
	legacyTokenRevokePath = "/artifactory/api/security/token/revoke"
	grantClient           = "client_credentials"
	grantRefresh          = "refresh_token"
)

// tokenAPI is what both token surfaces need: the configuration and the
// access helpers.
type tokenAPI struct{ accessState }

func (t tokenAPI) service() (*token.Service, error) {
	if t.deps.Tokens == nil {
		return nil, apierror.ErrNotImplemented
	}
	return t.deps.Tokens, nil
}

// mintRequest is a create or refresh request from either surface.
type mintRequest struct {
	grant                  string
	username               string
	scope                  string
	expiresIn              *int
	isRefreshable          bool
	shouldForceRevocable   bool
	shouldIncludeReference bool
	audience               string
	description            string
	projectKey             string
	refreshToken           string
	// accessToken is the legacy refresh form's access_token, the token being
	// refreshed.
	accessToken string
	// isLegacy translates the legacy scope forms first, and makes a refresh
	// present the token it refreshes as accessToken.
	isLegacy bool
	// presentsReference marks a legacy request whose caller authenticated
	// with a reference token.
	presentsReference bool
}

// mint issues or refreshes a token for the caller p.
func (t tokenAPI) mint(ctx context.Context, m mintRequest) (token.Issued, error) {
	svc, err := t.service()
	if err != nil {
		return token.Issued{}, err
	}
	if !m.isLegacy && !presentsToken(ctx, m.grant) {
		return token.Issued{}, errAccessTokenCaller
	}
	switch m.grant {
	case "", grantClient, grantRefresh:
	default:
		return token.Issued{}, httpkit.BadRequestf("unsupported grant_type %q", m.grant)
	}
	if m.isLegacy && m.presentsReference {
		return token.Issued{}, errLegacyReferenceCaller
	}
	if m.grant == grantRefresh {
		return t.refresh(ctx, svc, m)
	}
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return token.Issued{}, fmt.Errorf("tokens: %w", err)
	}
	if t.deps.Store == nil || t.deps.API.Authenticator == nil || t.deps.API.Authorizer == nil {
		return token.Issued{}, apierror.ErrNotImplemented
	}
	var issued token.Issued
	// The mint checks the caller under the project guard and stores the
	// token in one transaction; a BEFORE_CREATE_TOKEN worker decides
	// between two passes of it, never inside it (baseline rule 13).
	err = svc.GateCreates(ctx, func(ctx context.Context) error {
		return t.deps.Store.Tx(ctx, func(ctx context.Context) error {
			var err error
			issued, err = t.mintTx(ctx, svc, m, p)
			return err
		})
	})
	if err != nil {
		return token.Issued{}, tokenRefused(err) //nolint:wrapcheck // preserve token API's existing error envelope
	}
	return issued, nil
}

// mintTx is mint's transaction: it refreshes the caller under the project
// guard and issues the token.
func (t tokenAPI) mintTx(ctx context.Context, svc *token.Service, m mintRequest, p kernel.Principal) (token.Issued, error) {
	if err := t.deps.Store.Projects().Guard(ctx); err != nil {
		return token.Issued{}, fmt.Errorf("guard token mint: %w", err)
	}
	current, err := t.deps.API.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return token.Issued{}, kernel.ErrBadCredentials
	}
	if err != nil {
		return token.Issued{}, fmt.Errorf("current token mint credential: %w", err)
	}
	decider, err := t.deps.API.Authorizer.For(ctx, current)
	if err != nil {
		return token.Issued{}, fmt.Errorf("current token mint permissions: %w", err)
	}
	if decider == nil {
		return token.Issued{}, kernel.ErrForbidden
	}
	current.Admin, current.Groups = decider.IsAdmin(), decider.Groups()
	ctx = accessapi.WithCaller(ctx, current, decider)
	return t.mintCurrent(ctx, svc, m, current, decider)
}

// tokenRefused is err with a worker's refusal (HOOK-08) as the 403 it
// answers, its message in the envelope of the API called (baseline rule
// 8); any other err as it is.
func tokenRefused(err error) error {
	var refusal *accessapi.TokenRefusal
	if errors.As(err, &refusal) {
		return apierror.New(http.StatusForbidden, refusal.Message)
	}
	return err
}

// mintCurrent runs after the mint owner has refreshed the caller under the
// project guard. Credential insertion joins this same metadata transaction.
func (t tokenAPI) mintCurrent(ctx context.Context, svc *token.Service, m mintRequest, p kernel.Principal, decider accessapi.Decider) (token.Issued, error) {
	var err error
	if m.isLegacy && !p.Admin {
		if err := legacyNonAdminRefusal(m, p); err != nil {
			return token.Issued{}, err
		}
	}
	if m.isLegacy {
		if m.scope, err = legacyScope(m.scope, serviceID(svc)); err != nil {
			return token.Issued{}, err
		}
	}
	if err = t.transientRefusal(ctx, m, p); err != nil {
		return token.Issued{}, err
	}
	if narrowedToken(p) {
		return token.Issued{}, apierror.New(http.StatusForbidden,
			"A token with a narrowed scope cannot create tokens")
	}
	// A user name names its user in any case. The caller's own token keeps
	// the caller's name as it authenticated: a transient caller's is the
	// subject it was issued with, which its tokens must repeat to be listed
	// and revoked as its own. Another user's name is folded, as the user's
	// own tokens are: one minted for BOB is bob's, and stays bob's once a
	// user bob exists.
	username := m.username
	switch {
	case username == "" || model.SameUsername(username, p.Name):
		username = p.Name
	case !p.Admin:
		return token.Issued{}, apierror.New(http.StatusForbidden,
			"Only an administrator can create tokens for other users")
	default:
		username = model.FoldUsername(username)
	}
	req := token.Request{
		Username: username, Refreshable: m.isRefreshable, ForceRevocable: m.shouldForceRevocable,
		Audience: m.audience, Description: m.description, ProjectKey: m.projectKey,
		IncludeReference: m.shouldIncludeReference, ByAdmin: p.Admin,
	}
	if p.Admin {
		if req.Identity, err = t.identityOf(ctx, username); err != nil {
			return token.Issued{}, err
		}
		// An administrator a directory signed in without storing it may still
		// swap its own password for a token.
		if req.Identity == kernel.IdentityTransient && username != p.Name && actsAsUser(m.scope) {
			return token.Issued{}, unknownUser(username)
		}
	}
	if req.Scope, err = t.mintScope(ctx, m, p, decider); err != nil {
		return token.Issued{}, err
	}
	if selectsProjectRoles(req.Scope) {
		if hasMintResourceCeiling(p) {
			return token.Issued{}, kernel.ErrForbidden
		}
		if p.TokenID != "" {
			req.NotAfter = p.TokenExpires
		}
	}
	switch {
	case m.expiresIn != nil && *m.expiresIn == 0 && !p.Admin:
		// JFrog 7.184.0 answers 0 from anyone but an administrator with the
		// default lifetime, as captured, and Terraform's
		// artifactory_scoped_token always sends the field, 0 when it is not
		// set. ExpiresIn stays nil, so Issue applies the default and its
		// limits, and refuses when that default is itself 0: the token never
		// outlives what the same request without the field gives. Only the
		// Access route gets here, as legacyNonAdminRefusal has refused 0.
	case m.expiresIn != nil:
		if *m.expiresIn < 0 {
			return token.Issued{}, httpkit.BadRequestf("expires_in must not be negative")
		}
		d := time.Duration(*m.expiresIn) * time.Second
		req.ExpiresIn = &d
	case m.isLegacy:
		// The legacy route has its own default, so token.default_expiry
		// of the Access route does not reach it.
		d := model.LegacyTokenExpiry
		req.ExpiresIn = &d
	}
	if !p.Admin && p.Identity != kernel.IdentityStored {
		if err := t.asTransientCaller(ctx, p, &req); err != nil {
			return token.Issued{}, err
		}
	}
	issued, err := svc.Issue(ctx, req)
	if err != nil {
		return token.Issued{}, t.issueError(ctx, err)
	}
	return issued, nil
}

// mintScope is the scope m asks for, empty when it names none, once p may
// mint it.
func (t tokenAPI) mintScope(ctx context.Context, m mintRequest, p kernel.Principal, decider accessapi.Decider) (kernel.Scope, error) {
	if m.scope == "" {
		return kernel.Scope{}, nil
	}
	scope, err := kernel.ParseScope(m.scope)
	if err != nil {
		return kernel.Scope{}, httpkit.BadRequestf("%v", err)
	}
	if p.Admin || onlyUserScope(scope) {
		return scope, nil
	}
	allowed, err := t.projectRoleMint(ctx, p, decider, scope, m.projectKey)
	if err != nil {
		return kernel.Scope{}, err
	}
	if !allowed {
		return kernel.Scope{}, apierror.New(
			http.StatusForbidden,
			"Only an administrator can create tokens with a scope other than applied-permissions/user",
		)
	}
	return scope, nil
}

// issueError is the answer to Issue's error.
func (t tokenAPI) issueError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, token.ErrGateDeferred), errors.Is(err, accessapi.ErrTokenRefused):
		// GateCreates, around the transaction, asks the worker.
		return err //nolint:wrapcheck // GateCreates reads it as it is
	case errors.Is(err, kernel.ErrAPIRestricted):
		return kernel.ErrAPIRestricted
	case errors.Is(err, token.ErrNeverExpiresAdminOnly):
		return errNeverExpires
	case errors.Is(err, token.ErrInvalidRequest):
		return httpkit.BadRequestf("%v", err)
	default:
		return t.internalError(ctx, "issue token", err)
	}
}

func selectsProjectRoles(scope kernel.Scope) bool {
	return slices.ContainsFunc(scope.Entries, func(e kernel.ScopeEntry) bool { return e.Kind == kernel.ScopeRoles })
}

func hasMintResourceCeiling(p kernel.Principal) bool {
	return p.TokenID != "" && slices.ContainsFunc(p.Scope.Entries, func(e kernel.ScopeEntry) bool {
		return e.Kind == kernel.ScopeArtifact || e.Kind == kernel.ScopeBuild || e.Kind == kernel.ScopeRepo || e.Kind == kernel.ScopeProject
	})
}

func (t tokenAPI) projectRoleMint(ctx context.Context, p kernel.Principal, decider accessapi.Decider, scope kernel.Scope, projectKey string) (bool, error) {
	if len(scope.Entries) == 0 || hasMintResourceCeiling(p) {
		return false, nil
	}
	svc := project.Service{Store: t.deps.Store}
	caller := projectCaller{principal: p, decider: decider}
	for _, e := range scope.Entries {
		if e.Kind != kernel.ScopeRoles || projectKey != "" && e.Project != projectKey {
			return false, nil
		}
		current, err := svc.Project(ctx, e.Project)
		if errors.Is(err, project.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("token mint project: %w", err)
		}
		if !caller.projectAllowed(current.Key, projectAdministrator) {
			return false, nil
		}
	}
	return true, nil
}

// errAccessTokenCaller answers a create or a refresh on the Access route
// that presents no credentials, in the words captured on JFrog 7.184.0 there.
var errAccessTokenCaller = apierror.New(http.StatusUnauthorized, "Authentication required")

// presentsToken reports whether a request to the Access route names its
// caller: a verified user, or, for a refresh alone, the expired token that
// the refresh replaces.
func presentsToken(ctx context.Context, grant string) bool {
	if _, err := kernel.RequireAuthenticated(ctx); err == nil {
		return true
	}
	_, expired := authn.ExpiredTokenFrom(ctx)
	return expired && grant == grantRefresh
}

// refresh exchanges m's refresh token, which alone refreshes nothing. As
// captured on JFrog 7.184.0, the Access route also asks for a Bearer token
// (mint), and the legacy one for the access_token that the refresh token
// was issued with. They narrow the refresh:
//   - an authenticated caller must be the refreshed token's user, or 403
//     (createtoken.json: "The authenticated user must match the user of the
//     access token being refreshed"), and any token of that user will do;
//   - an expired Bearer token must be the refresh token's own: another
//     user's is 403 as above, and another token of the same user answers as
//     an invalid refresh token, so the pair is never confirmed;
//   - so must the form's access_token, and any other answers as an invalid
//     refresh token.
//
// An unknown, expired, revoked or malformed refresh token answers 400, the
// analogue of OAuth's invalid_grant.
func (t tokenAPI) refresh(
	ctx context.Context,
	svc *token.Service,
	m mintRequest,
) (token.Issued, error) {
	if m.refreshToken == "" {
		return token.Issued{}, httpkit.BadRequestf(
			"refresh_token is required with grant_type refresh_token",
		)
	}
	var check token.RefreshCheck
	if p, ok := kernel.FromContext(ctx); ok && !p.Anonymous {
		check.Username = p.Name
	}
	of, presented := authn.ExpiredTokenFrom(ctx)
	if m.isLegacy {
		// jfrog-client-go sends the legacy refresh with no credentials and the
		// token being refreshed, possibly expired, as access_token
		// (artifactory/services/security.go, buildRefreshTokenUrlValues).
		if m.accessToken == "" {
			if check.Username == "" {
				return token.Issued{}, kernel.ErrUnauthenticated
			}
			return token.Issued{}, httpkit.BadRequestf(
				"access_token is required with grant_type refresh_token",
			)
		}
		if t.deps.Authenticator != nil {
			of, presented = t.deps.Authenticator.ExpiredToken(ctx, m.accessToken)
		}
		if !presented {
			return token.Issued{}, kernel.ErrBadCredentials
		}
	}
	if presented {
		if check.Username != "" && !model.SameUsername(check.Username, of.User) {
			return token.Issued{}, errRefreshOtherUser
		}
		check.TokenID = of.TokenID
		if !m.isLegacy {
			check.Username = of.User
		}
	}
	issued, err := svc.RefreshAs(ctx, m.refreshToken, check)
	switch {
	case errors.Is(err, accessapi.ErrTokenRefused):
		return token.Issued{}, tokenRefused(err)
	case errors.Is(err, kernel.ErrAPIRestricted):
		return token.Issued{}, kernel.ErrAPIRestricted
	case errors.Is(err, token.ErrRefreshOtherUser):
		return token.Issued{}, errRefreshOtherUser
	case errors.Is(err, authn.ErrInvalidToken):
		return token.Issued{}, httpkit.BadRequestf("The refresh token is not valid")
	case err != nil:
		return token.Issued{}, t.internalError(ctx, "refresh token", err)
	}
	return issued, nil
}

var errRefreshOtherUser = apierror.New(http.StatusForbidden,
	"The authenticated user must match the user of the access token being refreshed")

// legacyNonAdminRefusal refuses a non-administrator's legacy create where
// 7.161.26 does, in its order (AccessServiceImpl.assertNonAdminUserCanCreateToken
// and the checks it calls). Each is an AuthorizationException there, which
// TokenResource.createOrRefreshToken answers as invalid_request: 400, not
// the 403 this package's own checks give on the Access route. The messages
// are 7.x's wire text. Requests 7.x accepts and artifactweave does not, such
// as a group scope of the caller's own groups, are left to those checks.
func legacyNonAdminRefusal(m mintRequest, p kernel.Principal) error {
	if m.username != "" && !model.SameUsername(m.username, p.Name) {
		return tokenRequestError(fmt.Sprintf(
			"The user: '%s' can only create user token(s) for themselves (requested: %s)", p.Name, m.username))
	}
	entries := strings.Fields(m.scope)
	for _, e := range entries {
		// The legacy admin scope of one instance is the one entry 7.x
		// accepts as a scope but never from a non-administrator. Its
		// pattern is for a concrete service ID: legacyScope refuses
		// jfrt@*:admin for everyone. applied-permissions/admin passes a
		// matcher whose source is not open, so its 7.x text is unknown and
		// the Access route's refusal stays.
		if id, ok := strings.CutSuffix(strings.TrimPrefix(e, "jfrt@"), ":admin"); ok &&
			strings.HasPrefix(e, "jfrt@") && id != "" && !strings.Contains(id, "*") {
			return tokenRequestError("Logged in user cannot request token with scope: " + e)
		}
	}
	if missing := legacyMissingGroups(entries, p.Groups); len(missing) > 0 {
		// 7.x joins a HashSet, so with several groups its order is not
		// knowable; sorted is at least stable.
		return tokenRequestError(fmt.Sprintf(
			"The user: '%s' is not a member of the following groups: %s", p.Name, strings.Join(missing, ",")))
	}
	if p.TokenID != "" && !scopeHas(p.Scope, kernel.ScopeUser) && slices.ContainsFunc(entries, func(e string) bool {
		return strings.EqualFold(e, "applied-permissions/user")
	}) {
		return tokenRequestError(
			"user cannot create token with 'applied-permissions/user' if it not exists in authentication token")
	}
	if m.expiresIn == nil {
		return nil
	}
	// A negative expires_in is refused here too: 7.x's bound is "larger
	// than 0", so the Access route's own 400 for it never applies.
	limit := int(model.LegacyNonAdminMaxExpiry / time.Second)
	if *m.expiresIn > 0 && *m.expiresIn <= limit {
		return nil
	}
	return tokenRequestError(fmt.Sprintf(
		"The user: '%s' can only create user token with expires in larger than 0 and smaller than %d seconds (requested: %d)",
		p.Name, limit, *m.expiresIn))
}

// legacyMissingGroups is the groups a legacy scope names that the caller is
// not in, sorted, or none when only "*" is left, as 7.161.26's
// assertValidGroupsForNonAdmin reads member-of-groups and
// applied-permissions/groups entries. Membership is exact, as there.
func legacyMissingGroups(entries, groups []string) []string {
	var missing []string
	for _, e := range entries {
		var list string
		var ok bool
		if list, ok = strings.CutPrefix(e, "member-of-groups:"); !ok {
			if list, ok = strings.CutPrefix(e, "applied-permissions/groups:"); !ok {
				continue
			}
		}
		for g := range strings.SplitSeq(list, ",") {
			if g != "" && !slices.Contains(groups, g) && !slices.Contains(missing, g) {
				missing = append(missing, g)
			}
		}
	}
	if len(missing) == 1 && missing[0] == "*" {
		return nil
	}
	slices.Sort(missing)
	return missing
}

func scopeHas(s kernel.Scope, kind kernel.ScopeKind) bool {
	return slices.ContainsFunc(s.Entries, func(e kernel.ScopeEntry) bool { return e.Kind == kind })
}

// errLegacyReferenceCaller refuses a create or refresh on the legacy route
// whose caller authenticated with a reference token, administrators
// included, as 7.161.26's TokenResource.assertNotReferenceToken does while
// access.token.block.reference.legacy.token.endpoint is at its default,
// true (ConstantValues.blockReferenceTokenOnLegacyTokenEndpoint). Its
// default provider keeps the presented value (AccessTokenAuthenticationProviderV2),
// so a reference token as Bearer, as the Basic password or as the API key
// header is refused alike. The message is 7.x's wire text.
const errLegacyReferenceCaller = tokenRequestError("This endpoint does not support reference tokens as " +
	"the bearer credential. Use the Access API to create or refresh tokens.")

// isEncryptedPassword reports whether the token with id is its user's
// encrypted password. Ours is a reference token, where 7.x's is a
// credential of its own that it checks as a password, so its legacy route
// never sees one as a reference token: jf config add stores the encrypted
// password in place of the password (encryptedPassword), and the
// refreshable token jf then asks this route for must still be issued. A
// token that cannot be read is refused as any reference token is.
func (s SecurityAPI) isEncryptedPassword(ctx context.Context, id string) bool {
	if s.deps.Store == nil {
		return false
	}
	rec, err := s.deps.Store.Tokens().Get(ctx, id)
	return err == nil && rec.Purpose == model.TokenPurposeEncryptedPassword
}

// presentsReferenceToken reports whether r's credential, read in the order
// the authentication middleware reads it, is a reference token.
func presentsReferenceToken(r *http.Request) bool {
	if key, ok := accessapi.APIKey(r.Header); ok {
		return accessapi.IsReferenceToken(key)
	}
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Basic ") {
		_, password, ok := accessapi.BasicCredentials(h)
		return ok && accessapi.IsReferenceToken(password)
	}
	token, ok := accessapi.BearerToken(h)
	return ok && accessapi.IsReferenceToken(token)
}

// tokenRequestError is a refusal both token routes answer as 7.x's
// TokenRequestException does: 400 with an OAuth error body,
// {"error":"invalid_request","error_description":...}, not the error
// envelope.
type tokenRequestError string

func (e tokenRequestError) Error() string { return string(e) }

// VisitCreateTokenResponse makes the refusal an answer of the Access route,
// whose errors are otherwise written as envelopes.
func (e tokenRequestError) VisitCreateTokenResponse(w http.ResponseWriter) error {
	httpkit.WriteJSON(w, http.StatusBadRequest, tokenErrorBody{"invalid_request", string(e)})
	return nil
}

// tokenErrorBody is TokenResponseErrorModel's JSON.
type tokenErrorBody struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

// unknownUser refuses a token that would act as a user who is not stored
// (captured on JFrog 7.184.0).
func unknownUser(name string) error {
	return tokenRequestError("User " + name + " does not exist.")
}

// actsAsUser reports whether a token with the scope asked for, translated
// from its legacy form, acts as its user, as one without a scope does. Only
// such a token needs the user to exist: a groups or admin scope says what
// the token may do by itself. A scope that does not parse is refused where
// it is read.
func actsAsUser(raw string) bool {
	if raw == "" {
		return true
	}
	scope, err := kernel.ParseScope(raw)
	return err == nil && scopeHas(scope, kernel.ScopeUser)
}

// transientRefusal refuses a caller whose token names a user who is not
// stored when it asks for a token acting as itself, and on the legacy route
// whatever scope it asks for when it names itself, where 7.x knows the
// caller as token:<name> (both captured on JFrog 7.184.0). A user a
// directory signed in without storing it presents no token and is not
// refused: no capture covers it.
func (t tokenAPI) transientRefusal(ctx context.Context, m mintRequest, p kernel.Principal) error {
	if p.TokenID == "" || p.Identity == kernel.IdentityStored ||
		m.username != "" && !model.SameUsername(m.username, p.Name) {
		return nil
	}
	isNamed := m.isLegacy && !p.Admin && m.username != ""
	if !isNamed && !actsAsUser(m.scope) {
		return nil
	}
	// A transient token acts as the stored user of its name once there is
	// one, and that user may mint.
	identity, err := t.identityOf(ctx, p.Name)
	if err != nil || identity == kernel.IdentityStored {
		return err
	}
	if isNamed {
		return tokenRequestError(fmt.Sprintf(
			"The user: 'token:%s' can only create user token(s) for themselves (requested: %s)", p.Name, m.username))
	}
	return unknownUser(p.Name)
}

// errNeverExpires answers a non-administrator whose token would never expire
// because an administrator set the default lifetime to 0: an expires_in of 0
// means that default for such a caller (mintCurrent). The status and message
// are those createtoken documents for token details the caller may not have.
// JFrog's answer with such a default was not captured [I].
var errNeverExpires = apierror.New(
	http.StatusForbidden,
	"The requested token details are forbidden: only an administrator can create a token that never expires",
)

// identityOf is how a token an administrator mints for username resolves
// to a user: stored when username is a stored user, otherwise transient.
// Access lets an administrator name a user that does not exist when the
// scope does not act as the user (actsAsUser), and such a token
// authenticates as a transient user, held in memory for the request and
// never saved, with the permissions its scope gives (JFrog's access-tokens
// page, "Support Authentication for Non-existing Users").
// Only an administrator's token is marked: anyone else mints for
// themselves alone.
func (t tokenAPI) identityOf(ctx context.Context, username string) (kernel.TokenIdentity, error) {
	_, err := t.deps.Store.Users().Get(ctx, username)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return kernel.IdentityTransient, nil
	case err != nil:
		return "", t.internalError(ctx, "token user", err)
	}
	return kernel.IdentityStored, nil
}

// asTransientCaller shapes the token a caller with a transient identity
// mints for itself (#456): one whose token was issued before its name was
// stored, or one a directory signed in without storing it. Any other is
// refused (transientRefusal). Issued as a stored user's is, the token could
// outlive the identity it stands for. It carries
// the caller's identity marker and scope instead, so it resolves to the same
// user with the same groups and acts exactly as the caller does; the one
// scope a non-administrator may ask for, applied-permissions/user, means
// "as I am". It never gains more than the caller holds: it expires no later
// than the caller's token, and is refreshable only when that token is,
// since each refresh would otherwise extend an identity that ends with the
// caller's token.
func (t tokenAPI) asTransientCaller(
	ctx context.Context,
	p kernel.Principal,
	req *token.Request,
) error {
	req.Identity, req.NotAfter = p.Identity, p.TokenExpires
	// A live project administrator's explicit role selection must not be
	// replaced by its transient parent's broader identity scope.
	if !selectsProjectRoles(req.Scope) {
		req.Scope = p.Scope
	}
	if !req.Refreshable {
		return nil
	}
	caller, err := t.deps.Store.Tokens().Get(ctx, p.TokenID)
	if err != nil {
		return t.internalError(ctx, "the caller's token", err)
	}
	if !caller.Refreshable {
		return errTransientRefreshable
	}
	return nil
}

// errTransientRefreshable answers a transient user asking for a refreshable
// token while its own token is not refreshable, with the status and message
// createtoken gives token details the caller may not have.
var errTransientRefreshable = apierror.New(
	http.StatusForbidden,
	"The requested token details are forbidden: a transient user's token can be refreshable only when the token that creates it is",
)

// narrowedToken reports whether p presented a token whose scope is narrower
// than its user's identity. Such a token must not mint a broader credential,
// a token or a password: a resource- or group-scoped token doing so would
// escalate past its own scope.
func narrowedToken(p kernel.Principal) bool {
	return p.TokenID != "" && (p.TokenProject != "" || !identityScope(p.Scope))
}

// identityScope reports whether a scope acts as its user or as an
// administrator, rather than narrowing to groups or resources.
func identityScope(s kernel.Scope) bool {
	for _, e := range s.Entries {
		if e.Kind == kernel.ScopeUser || e.Kind == kernel.ScopeAdmin {
			return true
		}
	}
	return false
}

// onlyUserScope is the one scope a non-administrator may request.
func onlyUserScope(s kernel.Scope) bool {
	return len(s.Entries) == 1 && s.Entries[0].Kind == kernel.ScopeUser
}

// serviceID is the instance's own service id, which the tokens' issuer
// carries under another prefix.
func serviceID(svc *token.Service) string {
	return "jfrt@" + strings.TrimPrefix(svc.Issuer(), "jfac@")
}

// legacyScope translates the legacy token scope forms to Access ones:
// member-of-groups:<g,...> is applied-permissions/groups, api:* the
// caller's own identity and jfrt@<id>:admin applied-permissions/admin.
// The admin form is for this instance's own id alone: another instance's
// and a pattern of ids are refused in JFrog 7.184.0's captured words.
// member-of-groups:* is the user's own identity too: Artifactory
// authenticates such a token as a copy of the real user, admin flag and
// direct permissions included (OSS 6.20 AccessTokenAuthenticationProvider,
// populateGroups), and the JFrog CLI asks for exactly that scope when it
// swaps a configured user's password for a token (jfrog-cli-core
// utils/config/tokenrefresh.go). As groups only, an administrator's jf
// configuration could upload nothing.
func legacyScope(s, own string) (string, error) {
	parts := strings.Fields(s)
	for i, p := range parts {
		switch {
		case p == "member-of-groups:*":
			parts[i] = "applied-permissions/user"
		case strings.HasPrefix(p, "member-of-groups:"):
			parts[i] = "applied-permissions/groups:" + strings.TrimPrefix(p, "member-of-groups:")
		case p == "api:*":
			parts[i] = "applied-permissions/user"
		case strings.HasPrefix(p, "jfrt@") && strings.HasSuffix(p, ":admin"):
			switch id := strings.TrimSuffix(p, ":admin"); {
			case strings.Contains(id, "*"):
				return "", tokenRequestError("Unaccepted scope: '" + p + "'")
			case id != own:
				return "", tokenRequestError("Admin can create token with admin privileges only on this " +
					"Artifactory instance: " + own + " (requested: " + id + ")")
			}
			parts[i] = "applied-permissions/admin"
		}
	}
	return strings.Join(parts, " "), nil
}

// visible walks the tokens the caller may see, a store page at a time:
// every token for an administrator, their own otherwise. keep leaves out
// expired tokens, and non-revocable ones, which Artifactory keeps no record
// of (see #79); a refreshable token is revocable, and so listed.
func (t tokenAPI) visible(ctx context.Context) (
	pages *kernel.Pages[model.Token],
	keep func(model.Token) bool,
	svc *token.Service,
	err error,
) {
	svc, err = t.service()
	if err != nil {
		return nil, nil, nil, err
	}
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("tokens: %w", err)
	}
	var filter port.TokenFilter
	if !p.Admin {
		filter.Subjects = svc.Subjects(p.Name)
	}
	// One instant for the whole list, as when it was read whole.
	now := time.Now()
	pages = kernel.NewPages(
		func(ctx context.Context, page kernel.Page) ([]model.Token, string, error) {
			return t.deps.Store.Tokens().List(ctx, filter, page)
		},
		tokenPage,
	)
	return pages, func(r model.Token) bool { return r.Revocable && !r.Expired(now) }, svc, nil
}

// tokenPage is how many token records a listing reads per store call.
const tokenPage = 500

// own resolves a token id the caller may act on: me is the caller's own
// token; another user's token is 403 unless the caller is an administrator;
// a missing or expired one is 404.
func (t tokenAPI) own(ctx context.Context, id string) (model.Token, *token.Service, error) {
	svc, err := t.service()
	if err != nil {
		return model.Token{}, nil, err
	}
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return model.Token{}, nil, fmt.Errorf("tokens: %w", err)
	}
	if id == "me" {
		id = p.TokenID
	}
	if id == "" {
		return model.Token{}, nil, tokenNotFound()
	}
	rec, err := t.deps.Store.Tokens().Get(ctx, id)
	if errors.Is(err, kernel.ErrNotFound) || (err == nil && rec.Expired(time.Now())) {
		return model.Token{}, nil, tokenNotFound()
	}
	if err != nil {
		return model.Token{}, nil, t.internalError(ctx, "get token", err)
	}
	if !slices.Contains(svc.Subjects(p.Name), rec.Subject) && !p.Admin {
		return model.Token{}, nil, apierror.New(http.StatusForbidden,
			"Only an administrator can manage other users' tokens")
	}
	return rec, svc, nil
}

func tokenNotFound() error {
	return apierror.New(http.StatusNotFound, "Token not found")
}

// errNotRevocable is revocation by value's one 404, in revoketokenbyvalue's
// words.
var errNotRevocable = apierror.New(http.StatusNotFound, "Token not found or not revocable")

func (s AccessService) tokenAPI() tokenAPI { return tokenAPI(s) }

// CreateToken mints or refreshes a token. The body may be JSON (the
// Terraform provider) or a form (the JFrog CLI); both carry the same fields.
func (s AccessService) CreateToken(
	ctx context.Context,
	req accessgen.CreateTokenRequestObject,
) (accessgen.CreateTokenResponseObject, error) {
	body := req.JSONBody
	if body == nil {
		body = req.FormdataBody
	}
	if body == nil {
		return nil, httpkit.BadRequestf("a token request body is required")
	}
	m := mintRequest{
		username: httpkit.Deref(
			body.Username,
		),
		scope:     httpkit.Deref(body.Scope),
		expiresIn: body.ExpiresIn,
		isRefreshable: httpkit.Deref(
			body.Refreshable,
		),
		shouldForceRevocable: httpkit.Deref(body.ForceRevocable),
		shouldIncludeReference: httpkit.Deref(
			body.IncludeReferenceToken,
		),
		audience:     httpkit.Deref(body.Audience),
		description:  httpkit.Deref(body.Description),
		projectKey:   httpkit.Deref(body.ProjectKey),
		refreshToken: httpkit.Deref(body.RefreshToken),
	}
	if body.GrantType != nil {
		m.grant = string(*body.GrantType)
	}
	issued, err := s.tokenAPI().mint(ctx, m)
	var refused tokenRequestError
	if errors.As(err, &refused) {
		return refused, nil
	}
	if err != nil {
		return nil, err
	}
	out := accessgen.CreateToken200JSONResponse{
		TokenId: issued.Record.ID, AccessToken: issued.AccessToken,
		ExpiresIn: int(issued.ExpiresIn), Scope: issued.Record.Scope.String(), TokenType: "Bearer",
	}
	if issued.RefreshToken != "" {
		out.RefreshToken = &issued.RefreshToken
	}
	if issued.ReferenceToken != "" {
		out.ReferenceToken = &issued.ReferenceToken
	}
	return out, nil
}

// GetTokens lists the caller's tokens, or every token for an administrator,
// keeping only those with the scope the scope parameter names.
func (s AccessService) GetTokens(
	ctx context.Context,
	req accessgen.GetTokensRequestObject,
) (accessgen.GetTokensResponseObject, error) {
	pages, keep, svc, err := s.tokenAPI().visible(ctx)
	if err != nil {
		return nil, err
	}
	env, err := httpkit.EnvelopeOf(
		accessgen.GetTokens200JSONResponse{Tokens: []accessgen.TokenDetails{}}, "tokens")
	if err != nil {
		return nil, s.internalError(ctx, "list tokens", err)
	}
	l, err := httpkit.StreamList(ctx, pages,
		func(r model.Token) (accessgen.TokenDetails, bool, error) {
			if !keep(r) || req.Params.Scope != nil && !hasScope(r.Scope, *req.Params.Scope) {
				return accessgen.TokenDetails{}, false, nil
			}
			return tokenDetails(svc, r), true, nil
		}, httpkit.ListOptions{Envelope: env})
	if err != nil {
		return nil, s.internalError(ctx, "list tokens", err)
	}
	return streamed{l}, nil
}

// hasScope reports whether sc is want, whole or as one of its
// space-separated scopes. JFrog documents the filter (7.133.3) only as
// returning "token results for a specific scope, such as group"; matching
// either form exactly is the literal reading, recorded as [I] on #216.
func hasScope(sc kernel.Scope, want string) bool {
	return sc.String() == want ||
		slices.ContainsFunc(
			sc.Entries,
			func(e kernel.ScopeEntry) bool { return e.String() == want },
		)
}

// GetTokenById returns one token's metadata. A non-revocable token is still
// found by its id: the artifactory_scoped_token resource reads its token
// back after creating it, and drops it from state on a 404.
func (s AccessService) GetTokenById(
	ctx context.Context,
	req accessgen.GetTokenByIdRequestObject,
) (accessgen.GetTokenByIdResponseObject, error) {
	rec, svc, err := s.tokenAPI().own(ctx, req.TokenId)
	if err != nil {
		return nil, err
	}
	return accessgen.GetTokenById200JSONResponse(tokenDetails(svc, rec)), nil
}

// RevokeTokenById revokes a token. A non-revocable one is 400, as 7.x
// answers it (JFrog KB 000005622, which shows the UI's DELETE of such a
// token failing with 400); revoketokenbyid lists 403 only for a caller
// without the permission.
func (s AccessService) RevokeTokenById(
	ctx context.Context,
	req accessgen.RevokeTokenByIdRequestObject,
) (accessgen.RevokeTokenByIdResponseObject, error) {
	t := s.tokenAPI()
	rec, svc, err := t.own(ctx, req.TokenId)
	if err != nil {
		return nil, err
	}
	switch err := svc.Revoke(ctx, rec.ID); {
	case errors.Is(err, accessapi.ErrTokenRefused):
		return nil, tokenRefused(err)
	case errors.Is(err, accessapi.ErrNotRevocable):
		return nil, httpkit.BadRequestf("Token is not revocable")
	case errors.Is(err, kernel.ErrNotFound):
		return nil, tokenNotFound()
	case err != nil:
		return nil, t.internalError(ctx, "revoke token", err)
	}
	return accessgen.RevokeTokenById200Response{}, nil
}

// RevokeTokenByValue revokes the token whose JWT or reference token is
// given. Admin only. An unknown token and a non-revocable one both answer
// 404, which revoketokenbyvalue documents as "Token not found or not
// revocable", so the answer does not tell which.
func (s AccessService) RevokeTokenByValue(
	ctx context.Context,
	req accessgen.RevokeTokenByValueRequestObject,
) (accessgen.RevokeTokenByValueResponseObject, error) {
	t := s.tokenAPI()
	svc, err := t.service()
	if err != nil {
		return nil, err
	}
	if err := httpkit.AdminOnly(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil || httpkit.Deref(req.Body.Token) == "" {
		return nil, httpkit.BadRequestf("token is required")
	}
	// Verify resolves either form and refuses expired and revoked tokens,
	// which the route answers 404.
	rec, err := svc.Verify(ctx, *req.Body.Token)
	if errors.Is(err, authn.ErrInvalidToken) {
		return nil, errNotRevocable
	}
	if err != nil {
		return nil, t.internalError(ctx, "verify token", err)
	}
	switch err := svc.Revoke(ctx, rec.ID); {
	case errors.Is(err, accessapi.ErrTokenRefused):
		return nil, tokenRefused(err)
	case errors.Is(err, accessapi.ErrNotRevocable), errors.Is(err, kernel.ErrNotFound):
		return nil, errNotRevocable
	case err != nil:
		return nil, t.internalError(ctx, "revoke token", err)
	}
	return accessgen.RevokeTokenByValue200JSONResponse{RevokedTokenId: rec.ID}, nil
}

// GetTokenDefaultExpiry answers the default lifetime in seconds. Admin only.
func (s AccessService) GetTokenDefaultExpiry(
	ctx context.Context,
	_ accessgen.GetTokenDefaultExpiryRequestObject,
) (accessgen.GetTokenDefaultExpiryResponseObject, error) {
	t := s.tokenAPI()
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	if err := httpkit.AdminOnly(ctx); err != nil {
		return nil, err
	}
	secs := int64(model.DefaultTokenExpiry / time.Second)
	if err := st.Settings().Get(ctx, settings.SettingDefaultTokenExpiry, &secs); err != nil &&
		!errors.Is(err, kernel.ErrNotFound) {
		return nil, t.internalError(ctx, "default token expiry", err)
	}
	v := int(secs)
	return accessgen.GetTokenDefaultExpiry200JSONResponse{DefaultTokenExpiration: &v}, nil
}

// SetTokenDefaultExpiry sets the default lifetime, in seconds as the token
// service reads it. Admin only; it applies to tokens created afterwards.
func (s AccessService) SetTokenDefaultExpiry(
	ctx context.Context,
	req accessgen.SetTokenDefaultExpiryRequestObject,
) (accessgen.SetTokenDefaultExpiryResponseObject, error) {
	t := s.tokenAPI()
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	if err := httpkit.AdminOnly(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil || req.Body.DefaultTokenExpiration < 0 {
		return nil, httpkit.BadRequestf("default_token_expiration must be zero or more seconds")
	}
	if err := st.Settings().Put(ctx, settings.SettingDefaultTokenExpiry,
		int64(req.Body.DefaultTokenExpiration)); err != nil {
		return nil, t.internalError(ctx, "default token expiry", err)
	}
	return accessgen.SetTokenDefaultExpiry200Response{}, nil
}

func tokenDetails(svc *token.Service, r model.Token) accessgen.TokenDetails {
	d := accessgen.TokenDetails{
		TokenId: r.ID, Subject: r.Subject, Issuer: svc.Issuer(), Scope: r.Scope.String(),
		IssuedAt: int(r.IssuedAt.Unix()), Refreshable: r.Refreshable,
	}
	if r.Description != "" {
		d.Description = &r.Description
	}
	if !r.ExpiresAt.IsZero() {
		d.Expiry = httpkit.PtrTo(int(r.ExpiresAt.Unix()))
	}
	if !r.LastUsed.IsZero() {
		d.LastUsed = httpkit.PtrTo(int(r.LastUsed.Unix()))
	}
	return d
}

// Legacy endpoints: /api/security/token. The create and revoke bodies are
// form-encoded, so those two routes are hand-written (Server.RegisterRoutes).

// GetLegacyTokens lists every token in the legacy shape. Unlike
// GET /access/api/v1/tokens, which shows a user their own, it is admin only,
// as the deprecated legacy API documents (#382).
func (s SecurityAPI) GetLegacyTokens(
	ctx context.Context,
	_ artgen.GetLegacyTokensRequestObject,
) (artgen.GetLegacyTokensResponseObject, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("tokens: %w", err)
	}
	pages, keep, svc, err := tokenAPI(s).visible(ctx)
	if err != nil {
		return nil, err
	}
	env, err := httpkit.EnvelopeOf(
		artgen.GetLegacyTokens200JSONResponse{Tokens: &[]artgen.LegacyTokenDetails{}}, "tokens")
	if err != nil {
		return nil, s.internalError(ctx, "list tokens", err)
	}
	l, err := httpkit.StreamList(ctx, pages,
		func(r model.Token) (artgen.LegacyTokenDetails, bool, error) {
			if !keep(r) {
				return artgen.LegacyTokenDetails{}, false, nil
			}
			d := tokenDetails(svc, r)
			return artgen.LegacyTokenDetails{
				TokenId: &d.TokenId, Subject: &d.Subject, Issuer: &d.Issuer,
				IssuedAt: &d.IssuedAt, Expiry: d.Expiry, Refreshable: &d.Refreshable,
			}, true, nil
		}, httpkit.ListOptions{Envelope: env})
	if err != nil {
		return nil, s.internalError(ctx, "list tokens", err)
	}
	return streamed{l}, nil
}

// createLegacyToken is POST /api/security/token: the form-encoded create or
// refresh the JFrog CLI still implements. A refresh carries the token being
// refreshed as access_token, which must pair with refresh_token (refresh).
func (s SecurityAPI) createLegacyToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("malformed form: %v", err))
		return
	}
	f := r.PostForm
	m := mintRequest{
		grant: f.Get("grant_type"), username: f.Get("username"), scope: f.Get("scope"),
		audience: f.Get("audience"), refreshToken: f.Get("refresh_token"),
		accessToken: f.Get("access_token"), isLegacy: true,
	}
	// Only a caller the middleware accepted presents a credential at all.
	if p, ok := kernel.FromContext(r.Context()); ok && p.TokenID != "" && presentsReferenceToken(r) {
		m.presentsReference = !s.isEncryptedPassword(r.Context(), p.TokenID)
	}
	var err error
	if v := f.Get("refreshable"); v != "" {
		if m.isRefreshable, err = strconv.ParseBool(v); err != nil {
			httpkit.WriteErr(w, r, httpkit.BadRequestf("refreshable must be true or false"))
			return
		}
	}
	if v := f.Get("expires_in"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			httpkit.WriteErr(w, r, httpkit.BadRequestf("expires_in must be a number of seconds"))
			return
		}
		m.expiresIn = &n
	}
	issued, err := tokenAPI(s).mint(r.Context(), m)
	var refused tokenRequestError
	switch {
	case errors.As(err, &refused):
		httpkit.WriteJSON(w, http.StatusBadRequest, tokenErrorBody{"invalid_request", string(refused)})
		return
	case err != nil:
		httpkit.WriteErr(w, r, err)
		return
	}
	expires := int(issued.ExpiresIn)
	scope := issued.Record.Scope.String()
	out := artgen.LegacyTokenResponse{
		AccessToken: &issued.AccessToken, ExpiresIn: &expires, Scope: &scope,
		TokenType: httpkit.PtrTo("Bearer"),
	}
	if issued.RefreshToken != "" {
		out.RefreshToken = &issued.RefreshToken
	}
	httpkit.WriteJSON(w, http.StatusOK, out)
}

// revokeLegacyToken is POST /api/security/token/revoke, by value or by id.
// It answers 200 when the token was already revoked or never existed, as
// Artifactory does, and 400 for a non-revocable one. It is admin only, even
// for the caller's own token (#382): DELETE /access/api/v1/tokens/{id} is
// where a user revokes their own.
func (s SecurityAPI) revokeLegacyToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t := tokenAPI(s)
	svc, err := t.service()
	if err == nil {
		_, err = kernel.RequireAdmin(ctx)
	}
	if err == nil {
		err = r.ParseForm()
		if err != nil {
			err = httpkit.BadRequestf("malformed form: %v", err)
		}
	}
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	value, id := r.PostForm.Get("token"), r.PostForm.Get("token_id")
	if (value == "") == (id == "") {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("exactly one of token and token_id is required"))
		return
	}
	if value != "" {
		rec, err := svc.Verify(ctx, value)
		if errors.Is(err, authn.ErrInvalidToken) {
			writeText(w, "Token not found or already revoked")
			return
		}
		if err != nil {
			httpkit.WriteErr(w, r, t.internalError(ctx, "verify token", err))
			return
		}
		id = rec.ID
	}
	rec, _, err := t.own(ctx, id)
	var e *apierror.Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		writeText(w, "Token not found or already revoked")
		return
	}
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	switch err := svc.Revoke(ctx, rec.ID); {
	case errors.Is(err, accessapi.ErrTokenRefused):
		httpkit.WriteErr(w, r, tokenRefused(err))
	case errors.Is(err, accessapi.ErrNotRevocable):
		httpkit.WriteErr(w, r, httpkit.BadRequestf("Token is not revocable"))
	case errors.Is(err, kernel.ErrNotFound):
		writeText(w, "Token not found or already revoked")
	case err != nil:
		httpkit.WriteErr(w, r, t.internalError(ctx, "revoke token", err))
	default:
		writeText(w, "Token revoked")
	}
}

// GetUserEncryptedPassword returns, in place of Artifactory's encrypted
// password, a reference token bound to the caller: every client that took
// the encrypted password accepts it as a password. Like the encrypted
// password it is the same on every call and lasts until the password is set
// or expired, which revokes it; it is also revocable through the token API.
//
// It stands for the internal password, so only a login that password proved
// may ask for one (decision 0005; 7.x: "The request needs to be
// authenticated using a clear-text password"). 7.x documents nothing for a
// directory user [I].
func (s SecurityAPI) GetUserEncryptedPassword(
	ctx context.Context,
	_ artgen.GetUserEncryptedPasswordRequestObject,
) (artgen.GetUserEncryptedPasswordResponseObject, error) {
	t := tokenAPI(s)
	svc, err := t.service()
	if err != nil {
		return nil, err
	}
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, fmt.Errorf("tokens: %w", err)
	}
	if p.TokenID != "" {
		return nil, httpkit.BadRequestf(
			"The encrypted password needs a password login, not an access token",
		)
	}
	proved, err := authn.ProvedByInternalPassword(ctx, t.deps.Store.Users(), p)
	if err != nil {
		return nil, t.internalError(ctx, "encrypted password user", err)
	}
	if !proved {
		return nil, httpkit.BadRequestf("%s", accessapi.NeedsInternalPassword)
	}
	secret, err := svc.EncryptedPassword(ctx, p.Name)
	if err != nil {
		return nil, t.internalError(ctx, "encrypted password", err)
	}
	return artgen.GetUserEncryptedPassword200TextResponse(secret), nil
}

// writeText answers 200 with a plain-text confirmation, as the legacy
// security endpoints do.
func writeText(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(msg))
}
