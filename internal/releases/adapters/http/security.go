package releaseshttp

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
)

// Security is what the Distribution security operations reach in the
// access module: the permissions they project and the tokens they issue
// (decision 0023). A nil field leaves its operations at 501.
type Security struct {
	Permissions accessapi.DestinationPermissions
	Tokens      accessapi.Tokens
	// Identity tells an administrator's token for a stored user from one for
	// a name no user has, as the Access token API does.
	Identity accessapi.Identity
}

// The Distribution spellings of the destination actions.
const (
	actionDistribute = "distribute"
	actionDelete     = "delete"
)

func (s DistributionAPI) permissions() (accessapi.DestinationPermissions, error) {
	if s.Security.Permissions == nil {
		return nil, apierror.ErrNotImplemented
	}
	return s.Security.Permissions, nil
}

func (s DistributionAPI) tokens() (accessapi.Tokens, error) {
	if s.Security.Tokens == nil {
		return nil, apierror.ErrNotImplemented
	}
	return s.Security.Tokens, nil
}

// GetAllDistributionPermissions lists every permission with a destination
// section to an administrator.
func (s DistributionAPI) GetAllDistributionPermissions(
	ctx context.Context,
	_ distributiongen.GetAllDistributionPermissionsRequestObject,
) (distributiongen.GetAllDistributionPermissionsResponseObject, error) {
	perms, err := s.permissions()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	all, err := perms.List(ctx)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := distributiongen.GetAllDistributionPermissions200JSONResponse{}
	for _, p := range all {
		out = append(out, permissionBody(p))
	}
	return out, nil
}

// GetDistributionPermissionByName answers one permission's destination
// section to an administrator, or 404 when it has none.
func (s DistributionAPI) GetDistributionPermissionByName(
	ctx context.Context,
	req distributiongen.GetDistributionPermissionByNameRequestObject,
) (distributiongen.GetDistributionPermissionByNameResponseObject, error) {
	perms, err := s.permissions()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	p, err := perms.Get(ctx, req.PermissionName)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.GetDistributionPermissionByName200JSONResponse(permissionBody(p)), nil
}

// SetDistributionPermission creates the permission or replaces its
// destination section for an administrator, keeping its other sections.
func (s DistributionAPI) SetDistributionPermission(
	ctx context.Context,
	req distributiongen.SetDistributionPermissionRequestObject,
) (distributiongen.SetDistributionPermissionResponseObject, error) {
	perms, err := s.permissions()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a destination permission body is required")
	}
	if name := httpkit.Deref(req.Body.Name); name != "" && name != req.PermissionName {
		return nil, apierror.New(http.StatusConflict,
			"The permission name in the body differs from the name in the path")
	}
	p, err := permissionOf(req.PermissionName, *req.Body)
	if err != nil {
		return nil, err
	}
	stored, err := perms.Put(ctx, p)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.SetDistributionPermission200JSONResponse(permissionBody(stored)), nil
}

// DeleteDistributionPermission removes a permission's destination section,
// and the permission when nothing else is left in it.
func (s DistributionAPI) DeleteDistributionPermission(
	ctx context.Context,
	req distributiongen.DeleteDistributionPermissionRequestObject,
) (distributiongen.DeleteDistributionPermissionResponseObject, error) {
	perms, err := s.permissions()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	if err := perms.Delete(ctx, req.PermissionName); err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.DeleteDistributionPermission204Response{}, nil
}

// permissionOf reads a body into the access view: at least one destination,
// and only the distribute and delete actions.
func permissionOf(name string, b distributiongen.DestinationPermission) (accessapi.DestinationPermission, error) {
	dests := httpkit.Deref(b.DistributionDestinations)
	if len(dests) == 0 {
		return accessapi.DestinationPermission{}, httpkit.BadRequestf(
			"distribution_destinations must name at least one destination")
	}
	p := accessapi.DestinationPermission{Name: name}
	for _, d := range dests {
		p.Destinations = append(p.Destinations, accessapi.Destination{
			SiteName: httpkit.Deref(d.SiteName), CityName: httpkit.Deref(d.CityName),
			CountryCodes: httpkit.DerefSlice(d.CountryCodes),
		})
	}
	if b.Principals == nil {
		return p, nil
	}
	var err error
	if p.Users, err = grantsOf(httpkit.Deref(b.Principals.Users)); err != nil {
		return accessapi.DestinationPermission{}, err
	}
	if p.Groups, err = grantsOf(httpkit.Deref(b.Principals.Groups)); err != nil {
		return accessapi.DestinationPermission{}, err
	}
	return p, nil
}

func grantsOf[A ~string](in map[string][]A) (map[string]accessapi.Actions, error) {
	out := make(map[string]accessapi.Actions, len(in))
	for name, actions := range in {
		var a accessapi.Actions
		for _, action := range actions {
			switch string(action) {
			case actionDistribute:
				a |= distribution.ActionDistribute
			case actionDelete:
				a |= distribution.ActionDelete
			default:
				return nil, httpkit.BadRequestf("unknown action %q for %q: want distribute or delete",
					string(action), name)
			}
		}
		out[name] = a
	}
	return out, nil
}

// permissionBody is the Distribution shape of a destination section.
func permissionBody(p accessapi.DestinationPermission) distributiongen.DestinationPermission {
	var body distributiongen.DestinationPermission
	// The entries are the generated anonymous struct, which only the field
	// names: grown from the field's own zero value, they need no copy of its
	// tags.
	dests := slices.Grow(httpkit.Deref(body.DistributionDestinations), len(p.Destinations))
	dests = dests[:len(p.Destinations)]
	for i, d := range p.Destinations {
		if d.SiteName != "" {
			dests[i].SiteName = httpkit.PtrTo(d.SiteName)
		}
		if d.CityName != "" {
			dests[i].CityName = httpkit.PtrTo(d.CityName)
		}
		if len(d.CountryCodes) > 0 {
			dests[i].CountryCodes = httpkit.PtrTo(slices.Clone(d.CountryCodes))
		}
	}
	users := actionNames[distributiongen.DestinationPermissionPrincipalsUsers](p.Users)
	groups := actionNames[distributiongen.DestinationPermissionPrincipalsGroups](p.Groups)
	body.Name = httpkit.PtrTo(p.Name)
	body.ResourceType = httpkit.PtrTo(distributiongen.DestinationPermissionResourceType("DESTINATION"))
	body.DistributionDestinations = &dests
	body.Principals = &struct {
		Groups *map[string][]distributiongen.DestinationPermissionPrincipalsGroups `json:"groups,omitempty"`
		Users  *map[string][]distributiongen.DestinationPermissionPrincipalsUsers  `json:"users,omitempty"`
	}{Groups: &groups, Users: &users}
	return body
}

func actionNames[A ~string](in map[string]accessapi.Actions) map[string][]A {
	out := make(map[string][]A, len(in))
	for name, a := range in {
		names := []A{}
		if a.Has(distribution.ActionDistribute) {
			names = append(names, A(actionDistribute))
		}
		if a.Has(distribution.ActionDelete) {
			names = append(names, A(actionDelete))
		}
		out[name] = names
	}
	return out
}

// GetTokenInfos lists the tokens the Distribution token operation issued,
// to an administrator.
func (s DistributionAPI) GetTokenInfos(
	ctx context.Context,
	_ distributiongen.GetTokenInfosRequestObject,
) (distributiongen.GetTokenInfosResponseObject, error) {
	tokens, err := s.tokens()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	infos, err := tokens.List(ctx, distribution.TokenDescription)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := make([]distributiongen.TokenInfo, 0, len(infos))
	for _, i := range infos {
		var expiry int64
		if !i.ExpiresAt.IsZero() {
			expiry = i.ExpiresAt.Unix()
		}
		out = append(out, distributiongen.TokenInfo{
			TokenId: httpkit.PtrTo(i.ID), Issuer: httpkit.PtrTo(i.Issuer), Subject: httpkit.PtrTo(i.Subject),
			Expiry: httpkit.PtrTo(expiry), IssuedAt: httpkit.PtrTo(i.IssuedAt.Unix()),
			Refreshable: httpkit.PtrTo(i.Refreshable),
		})
	}
	return distributiongen.GetTokenInfos200JSONResponse{Tokens: &out}, nil
}

// CreateOrRefreshToken issues an ordinary access token, or refreshes one,
// from a form (decision 0023).
func (s DistributionAPI) CreateOrRefreshToken(
	ctx context.Context,
	req distributiongen.CreateOrRefreshTokenRequestObject,
) (distributiongen.CreateOrRefreshTokenResponseObject, error) {
	tokens, err := s.tokens()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a token request form is required")
	}
	form := distributiongen.CreateOrRefreshTokenFormdataBody(*req.Body)
	var issued accessapi.IssuedToken
	switch httpkit.Deref(form.GrantType) {
	case "", distributiongen.ClientCredentials:
		issued, err = s.issue(ctx, tokens, form)
	case distributiongen.RefreshToken:
		issued, err = refresh(ctx, tokens, form)
	default:
		return nil, httpkit.BadRequestf("unsupported grant_type %q", string(*form.GrantType))
	}
	if err != nil {
		return nil, err
	}
	out := distributiongen.CreateOrRefreshToken200JSONResponse{
		AccessToken: httpkit.PtrTo(issued.AccessToken), ExpiresIn: httpkit.PtrTo(issued.ExpiresIn),
		Scope: httpkit.PtrTo(issued.Scope.String()), TokenType: httpkit.PtrTo("Bearer"),
	}
	if issued.RefreshToken != "" {
		out.RefreshToken = httpkit.PtrTo(issued.RefreshToken)
	}
	return out, nil
}

// tokenRoute is the Distribution token operation's route.
const tokenRoute = "POST /distribution/api/v1/security/token" //nolint:gosec // a route, not a credential

// PublicRoutes returns the Distribution routes that answer without
// credentials while anonymous access is off, in a new map the router may
// change: token creation, because a refresh grant carries its own
// credential, as the Access and Artifactory token routes do. Every other
// grant still requires a user (issue).
func PublicRoutes() map[string]bool { return map[string]bool{tokenRoute: true} }

// errNarrowed refuses a token narrowed to groups, resources or a project:
// scopes only narrow (decision 0005), so it may not mint a broader one.
var errNarrowed = apierror.New(http.StatusForbidden, "A token with a narrowed scope cannot create tokens")

// issue applies the Access token API's rules to a client_credentials form:
// a non-administrator may issue only for itself and only with its own
// scope, a narrowed token issues nothing, and a transient or synthetic
// caller's token acts as the caller does and outlives it never.
func (s DistributionAPI) issue(
	ctx context.Context,
	tokens accessapi.Tokens,
	form distributiongen.CreateOrRefreshTokenFormdataBody,
) (accessapi.IssuedToken, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return accessapi.IssuedToken{}, err //nolint:wrapcheck // the typed refusal carries its status
	}
	if accessapi.NarrowedToken(p) {
		return accessapi.IssuedToken{}, errNarrowed
	}
	username := httpkit.Deref(form.Username)
	switch {
	case username == "" || accessapi.SameUsername(username, p.Name):
		username = p.Name
	case !p.Admin:
		return accessapi.IssuedToken{}, apierror.New(http.StatusForbidden,
			"Only an administrator can create tokens for other users")
	case strings.Contains(username, "/"):
		return accessapi.IssuedToken{}, httpkit.BadRequestf("user name %q must not contain a slash", username)
	default:
		username = accessapi.FoldUsername(username)
	}
	r := accessapi.TokenRequest{
		Username: username, Refreshable: httpkit.Deref(form.Refreshable),
		// Every Distribution token is revocable, so revoke always works on
		// what the list shows.
		ForceRevocable: true, Description: distribution.TokenDescription, ByAdmin: p.Admin,
	}
	if r.Scope, err = scopeOf(httpkit.Deref(form.Scope), p.Admin); err != nil {
		return accessapi.IssuedToken{}, err
	}
	if form.ExpiresIn != nil {
		switch secs := *form.ExpiresIn; {
		case secs < 0:
			return accessapi.IssuedToken{}, httpkit.BadRequestf("expires_in must not be negative")
		case secs == 0 && !p.Admin:
			return accessapi.IssuedToken{}, apierror.New(http.StatusForbidden,
				"Only an administrator can create a token that never expires")
		default:
			d := time.Duration(secs) * time.Second
			r.ExpiresIn = &d
		}
	}
	switch {
	case p.Admin:
		if r.Identity, err = s.identityOf(ctx, username); err != nil {
			return accessapi.IssuedToken{}, err
		}
	case p.Identity != kernel.IdentityStored:
		// A transient or synthetic user exists only through its token: the
		// new one keeps its identity and scope, and ends with it. Whether
		// that token is refreshable is not visible here, so a refreshable
		// one is refused rather than allowed to outlive it.
		if r.Refreshable {
			return accessapi.IssuedToken{}, apierror.New(http.StatusForbidden,
				"A transient user's token cannot be refreshable here")
		}
		r.Identity, r.NotAfter, r.Scope = p.Identity, p.TokenExpires, p.Scope
	}
	issued, err := tokens.Issue(ctx, r)
	if err != nil {
		return accessapi.IssuedToken{}, apiError(ctx, err)
	}
	if len(issued.Scope.Entries) == 0 {
		issued.Scope = ownScope(r.Scope)
	}
	return issued, nil
}

// ownScope is the scope a token issued with s carries: the user's own when
// none was asked for.
func ownScope(s kernel.Scope) kernel.Scope {
	if len(s.Entries) == 0 {
		return kernel.UserScope()
	}
	return s
}

// identityOf is how an administrator's token for username resolves: to the
// stored user, or to a transient one when no user has the name.
func (s DistributionAPI) identityOf(ctx context.Context, username string) (kernel.TokenIdentity, error) {
	if s.Security.Identity == nil {
		return kernel.IdentityStored, nil
	}
	_, err := s.Security.Identity.User(ctx, username)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return kernel.IdentityTransient, nil
	case err != nil:
		return "", apiError(ctx, err)
	}
	return kernel.IdentityStored, nil
}

// scopeOf reads the form's scope: admin, or groups:<names>, each an
// administrator's alone, as the Access token API lets a non-administrator
// ask only for its own permissions.
func scopeOf(raw string, admin bool) (kernel.Scope, error) {
	if raw == "" {
		return kernel.Scope{}, nil
	}
	if raw != "admin" && !strings.HasPrefix(raw, "groups:") {
		return kernel.Scope{}, httpkit.BadRequestf("unknown scope %q: want admin or groups:<names>", raw)
	}
	scope, err := kernel.ParseScope("applied-permissions/" + raw)
	if err != nil {
		return kernel.Scope{}, httpkit.BadRequestf("%v", err)
	}
	if !admin {
		return kernel.Scope{}, apierror.New(http.StatusForbidden,
			"Only an administrator can create tokens with a scope other than the user's own")
	}
	return scope, nil
}

// refresh exchanges the form's refresh token, which is the credential: a
// caller who signed in must be its token's user. Access and Artifactory ask
// for the access token too; what Distribution asks for was not captured [I].
func refresh(
	ctx context.Context,
	tokens accessapi.Tokens,
	form distributiongen.CreateOrRefreshTokenFormdataBody,
) (accessapi.IssuedToken, error) {
	raw := httpkit.Deref(form.RefreshToken)
	if raw == "" {
		return accessapi.IssuedToken{}, httpkit.BadRequestf(
			"refresh_token is required with grant_type refresh_token")
	}
	r := accessapi.RefreshRequest{RefreshToken: raw}
	if p, ok := kernel.FromContext(ctx); ok && !p.Anonymous {
		r.Username = p.Name
	}
	issued, err := tokens.Refresh(ctx, r)
	switch {
	case errors.Is(err, accessapi.ErrInvalidRefresh):
		return accessapi.IssuedToken{}, httpkit.BadRequestf("The refresh token is not valid")
	case errors.Is(err, accessapi.ErrRefreshOtherUser):
		return accessapi.IssuedToken{}, apierror.New(http.StatusForbidden,
			"The authenticated user must match the user of the token being refreshed")
	case err != nil:
		return accessapi.IssuedToken{}, apiError(ctx, err)
	}
	return issued, nil
}

// errNoSuchToken is the one 404 of a revocation, in the Access token API's
// words: an unknown id, or a token too short-lived to revoke.
var errNoSuchToken = apierror.New(http.StatusNotFound, "Token not found or not revocable")

// RevokeToken revokes a token by its value or its id for an administrator.
// An unknown value answers 200, as RFC 7009 has a revocation endpoint
// answer a token it does not know; an unknown id is 404.
func (s DistributionAPI) RevokeToken(
	ctx context.Context,
	req distributiongen.RevokeTokenRequestObject,
) (distributiongen.RevokeTokenResponseObject, error) {
	tokens, err := s.tokens()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	var value, id string
	if req.Body != nil {
		value, id = httpkit.Deref(req.Body.Token), httpkit.Deref(req.Body.TokenId)
	}
	switch {
	case id != "":
		err = tokens.RevokeID(ctx, id)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil, errNoSuchToken
		}
	case value != "":
		if accessapi.LooksLikeToken(value) {
			err = tokens.RevokeValue(ctx, value)
		} else {
			err = tokens.RevokeRefresh(ctx, value)
		}
		if errors.Is(err, kernel.ErrNotFound) {
			err = nil
		}
	default:
		return nil, httpkit.BadRequestf("token or token_id is required")
	}
	switch {
	case errors.Is(err, accessapi.ErrNotRevocable):
		return nil, errNoSuchToken
	case err != nil:
		return nil, apiError(ctx, err)
	}
	return distributiongen.RevokeToken200Response{}, nil
}
