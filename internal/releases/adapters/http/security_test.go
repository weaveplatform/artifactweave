package releaseshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
)

var errDown = errors.New("store down")

// memPermissions keeps destination permissions in a map, refusing a user
// named "nobody" as Access refuses an unknown user, and fails every call
// while err is set.
type memPermissions struct {
	accessapi.DestinationPermissions
	byName map[string]accessapi.DestinationPermission
	err    error
}

func (m *memPermissions) List(context.Context) ([]accessapi.DestinationPermission, error) {
	if m.err != nil {
		return nil, m.err
	}
	var out []accessapi.DestinationPermission
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range m.byName {
			if !yield(k) {
				return
			}
		}
	}) {
		out = append(out, m.byName[name])
	}
	return out, nil
}

func (m *memPermissions) Get(_ context.Context, name string) (accessapi.DestinationPermission, error) {
	if m.err != nil {
		return accessapi.DestinationPermission{}, m.err
	}
	p, ok := m.byName[name]
	if !ok {
		return accessapi.DestinationPermission{}, kernel.ErrNotFound
	}
	return p, nil
}

func (m *memPermissions) Put(_ context.Context, p accessapi.DestinationPermission) (accessapi.DestinationPermission, error) {
	if m.err != nil {
		return accessapi.DestinationPermission{}, m.err
	}
	if _, ok := p.Users["nobody"]; ok {
		return accessapi.DestinationPermission{}, kernel.ErrInvalid
	}
	if m.byName == nil {
		m.byName = map[string]accessapi.DestinationPermission{}
	}
	m.byName[p.Name] = p
	return p, nil
}

func (m *memPermissions) Delete(_ context.Context, name string) error {
	if m.err != nil {
		return m.err
	}
	if _, ok := m.byName[name]; !ok {
		return kernel.ErrNotFound
	}
	delete(m.byName, name)
	return nil
}

// users knows ann and admin; "broken" fails.
type users struct{ accessapi.Identity }

func (users) User(_ context.Context, name string) (accessapi.UserInfo, error) {
	switch name {
	case "ann", "admin":
		return accessapi.UserInfo{Name: name}, nil
	case "broken":
		return accessapi.UserInfo{}, errDown
	}
	return accessapi.UserInfo{}, kernel.ErrNotFound
}

func securityAPI(perms *memPermissions, tokens *accessapitest.Tokens) DistributionAPI {
	return DistributionAPI{Security: Security{Permissions: perms, Tokens: tokens, Identity: users{}}}
}

// TestUnitSecurityWithoutAccess: without the access contracts every
// security operation answers 501.
func TestUnitSecurityWithoutAccess(t *testing.T) {
	var s DistributionAPI
	ctx := as(t.Context(), admin)
	for _, err := range []error{
		second(s.GetAllDistributionPermissions(ctx, distributiongen.GetAllDistributionPermissionsRequestObject{})),
		second(s.GetDistributionPermissionByName(ctx, distributiongen.GetDistributionPermissionByNameRequestObject{})),
		second(s.SetDistributionPermission(ctx, distributiongen.SetDistributionPermissionRequestObject{})),
		second(s.DeleteDistributionPermission(ctx, distributiongen.DeleteDistributionPermissionRequestObject{})),
		second(s.GetTokenInfos(ctx, distributiongen.GetTokenInfosRequestObject{})),
		second(s.CreateOrRefreshToken(ctx, distributiongen.CreateOrRefreshTokenRequestObject{})),
		second(s.RevokeToken(ctx, distributiongen.RevokeTokenRequestObject{})),
	} {
		wantStatus(t, err, http.StatusNotImplemented)
	}
}

func second[T any](_ T, err error) error { return err }

func permissionJSON(t *testing.T, body string) *distributiongen.DestinationPermission {
	t.Helper()
	var p distributiongen.DestinationPermission
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestUnitDistributionPermissions: an administrator puts, reads, lists and
// deletes a permission in the Distribution shape; a body without
// destinations or with an unknown action is 400, one naming another
// permission 409, a refused principal 400, and a missing one 404. A user
// is 403 and anonymous 401 on every operation.
func TestUnitDistributionPermissions(t *testing.T) {
	perms := &memPermissions{}
	s := securityAPI(perms, &accessapitest.Tokens{})
	ctx := as(t.Context(), admin)
	const body = `{"name":"eu","distribution_destinations":[{"siteName":"eu-*","cityName":"Paris","countryCodes":["FR"]},{}],` +
		`"principals":{"users":{"ann":["distribute","delete"]},"groups":{"ops":["delete"]}}}`
	res, err := s.SetDistributionPermission(ctx, distributiongen.SetDistributionPermissionRequestObject{
		PermissionName: "eu", Body: permissionJSON(t, body),
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"distribution_destinations":[{"cityName":"Paris","countryCodes":["FR"],"siteName":"eu-*"},{}],` +
		`"name":"eu","principals":{"groups":{"ops":["delete"]},"users":{"ann":["distribute","delete"]}},"resourceType":"DESTINATION"}`
	if got := jsonOf(t, res); got != want {
		t.Fatalf("put answered %s\nwant %s", got, want)
	}
	stored := perms.byName["eu"]
	if stored.Users["ann"] != distribution.ActionDistribute|distribution.ActionDelete ||
		stored.Groups["ops"] != distribution.ActionDelete || len(stored.Destinations) != 2 {
		t.Fatalf("stored %+v", stored)
	}
	got, err := s.GetDistributionPermissionByName(ctx, distributiongen.GetDistributionPermissionByNameRequestObject{PermissionName: "eu"})
	if err != nil || jsonOf(t, got) != want {
		t.Fatalf("get = %s, %v", jsonOf(t, got), err)
	}
	all, err := s.GetAllDistributionPermissions(ctx, distributiongen.GetAllDistributionPermissionsRequestObject{})
	if err != nil || jsonOf(t, all) != "["+want+"]" {
		t.Fatalf("list = %s, %v", jsonOf(t, all), err)
	}
	// No principals: a section that grants nothing yet.
	if _, err := s.SetDistributionPermission(ctx, distributiongen.SetDistributionPermissionRequestObject{
		PermissionName: "bare", Body: permissionJSON(t, `{"distribution_destinations":[{"siteName":"*"}]}`),
	}); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		body   *distributiongen.DestinationPermission
		status int
	}{
		"no body":         {nil, http.StatusBadRequest},
		"no destinations": {permissionJSON(t, `{"principals":{}}`), http.StatusBadRequest},
		"empty list":      {permissionJSON(t, `{"distribution_destinations":[]}`), http.StatusBadRequest},
		"unknown user action": {permissionJSON(t,
			`{"distribution_destinations":[{}],"principals":{"users":{"ann":["read"]}}}`), http.StatusBadRequest},
		"unknown group action": {permissionJSON(t,
			`{"distribution_destinations":[{}],"principals":{"groups":{"ops":["write"]}}}`), http.StatusBadRequest},
		"other name": {permissionJSON(t, `{"name":"other","distribution_destinations":[{}]}`), http.StatusConflict},
		"refused principal": {permissionJSON(t,
			`{"distribution_destinations":[{}],"principals":{"users":{"nobody":["distribute"]}}}`), http.StatusBadRequest},
	} {
		_, err := s.SetDistributionPermission(ctx, distributiongen.SetDistributionPermissionRequestObject{
			PermissionName: "eu", Body: c.body,
		})
		if !hasStatus(err, c.status) {
			t.Errorf("%s: %v, want %d", name, err, c.status)
		}
	}

	if _, err := s.DeleteDistributionPermission(ctx, distributiongen.DeleteDistributionPermissionRequestObject{PermissionName: "eu"}); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		second(s.DeleteDistributionPermission(ctx, distributiongen.DeleteDistributionPermissionRequestObject{PermissionName: "eu"})),
		second(s.GetDistributionPermissionByName(ctx, distributiongen.GetDistributionPermissionByNameRequestObject{PermissionName: "eu"})),
	} {
		wantStatus(t, err, http.StatusNotFound)
	}

	perms.err = errDown
	for _, err := range []error{
		second(s.GetAllDistributionPermissions(ctx, distributiongen.GetAllDistributionPermissionsRequestObject{})),
		second(s.SetDistributionPermission(ctx, distributiongen.SetDistributionPermissionRequestObject{
			PermissionName: "eu", Body: permissionJSON(t, `{"distribution_destinations":[{}]}`),
		})),
	} {
		wantStatus(t, err, http.StatusInternalServerError)
	}
	perms.err = nil

	for who, status := range map[*kernel.Principal]int{&user: http.StatusForbidden, &anonymous: http.StatusUnauthorized} {
		ctx := as(t.Context(), *who)
		for _, err := range []error{
			second(s.GetAllDistributionPermissions(ctx, distributiongen.GetAllDistributionPermissionsRequestObject{})),
			second(s.GetDistributionPermissionByName(ctx, distributiongen.GetDistributionPermissionByNameRequestObject{PermissionName: "bare"})),
			second(s.SetDistributionPermission(ctx, distributiongen.SetDistributionPermissionRequestObject{PermissionName: "bare"})),
			second(s.DeleteDistributionPermission(ctx, distributiongen.DeleteDistributionPermissionRequestObject{PermissionName: "bare"})),
			second(s.GetTokenInfos(ctx, distributiongen.GetTokenInfosRequestObject{})),
			second(s.RevokeToken(ctx, distributiongen.RevokeTokenRequestObject{})),
		} {
			wantStatus(t, err, status)
		}
	}
}

func hasStatus(err error, status int) bool {
	var typed *apierror.Error
	return errors.As(err, &typed) && typed.Status == status
}

func form(fields map[string]string) *distributiongen.CreateOrRefreshTokenFormdataRequestBody {
	var b distributiongen.CreateOrRefreshTokenFormdataRequestBody
	raw, _ := json.Marshal(fields)
	_ = json.Unmarshal(raw, &b)
	return &b
}

// TestUnitCreateToken: client_credentials issues an ordinary access token
// marked as a Distribution token, revocable, for the caller or, for an
// administrator, anyone; scopes, other users and unending lifetimes are an
// administrator's; a narrowed token mints nothing; a transient caller's
// token keeps its identity and ends with it.
func TestUnitCreateToken(t *testing.T) {
	tokens := &accessapitest.Tokens{}
	s := securityAPI(&memPermissions{}, tokens)
	create := func(p kernel.Principal, f map[string]any) (distributiongen.CreateOrRefreshToken200JSONResponse, error) {
		t.Helper()
		var b distributiongen.CreateOrRefreshTokenFormdataBody
		raw, _ := json.Marshal(f)
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		body := distributiongen.CreateOrRefreshTokenFormdataRequestBody(b)
		res, err := s.CreateOrRefreshToken(as(t.Context(), p), distributiongen.CreateOrRefreshTokenRequestObject{Body: &body})
		if err != nil {
			return distributiongen.CreateOrRefreshToken200JSONResponse{}, err
		}
		return res.(distributiongen.CreateOrRefreshToken200JSONResponse), nil
	}

	res, err := create(user, map[string]any{"grant_type": "client_credentials", "refreshable": true, "expires_in": 60})
	if err != nil {
		t.Fatal(err)
	}
	if *res.AccessToken != "access-token-1" || *res.RefreshToken != "refresh-token-1" || *res.ExpiresIn != 60 ||
		*res.TokenType != "Bearer" || *res.Scope != "applied-permissions/user" {
		t.Fatalf("issued %s", jsonOf(t, res))
	}
	minute := time.Minute
	if got := tokens.Calls().Issue[0]; !reflect.DeepEqual(got, accessapi.TokenRequest{
		Username: "user", Refreshable: true, ForceRevocable: true, ExpiresIn: &minute,
		Description: distribution.TokenDescription,
	}) {
		t.Fatalf("request %+v", got)
	}

	// An administrator: another user, in any case, with a scope; a name no
	// user has is a transient user.
	if res, err = create(admin, map[string]any{"username": "ANN", "scope": "admin", "expires_in": 0}); err != nil ||
		*res.Scope != "applied-permissions/admin" || res.RefreshToken != nil {
		t.Fatalf("admin for ann = %s, %v", jsonOf(t, res), err)
	}
	never := time.Duration(0)
	if got := tokens.Calls().Issue[1]; got.Username != "ann" || !got.ByAdmin || got.Identity != kernel.IdentityStored ||
		*got.ExpiresIn != never {
		t.Fatalf("admin request %+v", got)
	}
	if _, err = create(admin, map[string]any{"username": "ghost", "scope": "groups:ops,dev"}); err != nil {
		t.Fatal(err)
	}
	if got := tokens.Calls().Issue[2]; got.Identity != kernel.IdentityTransient || got.Scope.String() != "applied-permissions/groups:ops,dev" {
		t.Fatalf("transient request %+v (%s)", got, got.Scope)
	}

	// A transient caller's own token.
	expires := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	transient := kernel.Principal{
		Name: "oidc-user", Identity: kernel.IdentityTransient, TokenID: "t",
		TokenExpires: expires, Scope: kernel.UserScope(),
	}
	if _, err = create(transient, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if got := tokens.Calls().Issue[3]; got.Identity != kernel.IdentityTransient || !got.NotAfter.Equal(expires) {
		t.Fatalf("transient caller's request %+v", got)
	}

	narrowed := kernel.Principal{
		Name: "user", TokenID: "t",
		Scope: kernel.Scope{Entries: []kernel.ScopeEntry{{Kind: kernel.ScopeGroups, Names: []string{"ops"}}}},
	}
	for name, c := range map[string]struct {
		p      kernel.Principal
		f      map[string]any
		status int
	}{
		"anonymous":            {anonymous, map[string]any{}, http.StatusUnauthorized},
		"another user":         {user, map[string]any{"username": "ann"}, http.StatusForbidden},
		"admin scope":          {user, map[string]any{"scope": "admin"}, http.StatusForbidden},
		"groups scope":         {user, map[string]any{"scope": "groups:ops"}, http.StatusForbidden},
		"unknown scope":        {admin, map[string]any{"scope": "applied-permissions/user"}, http.StatusBadRequest},
		"malformed groups":     {admin, map[string]any{"scope": "groups:"}, http.StatusBadRequest},
		"never expires":        {user, map[string]any{"expires_in": 0}, http.StatusForbidden},
		"negative":             {user, map[string]any{"expires_in": -1}, http.StatusBadRequest},
		"slash":                {admin, map[string]any{"username": "a/b"}, http.StatusBadRequest},
		"narrowed token":       {narrowed, map[string]any{}, http.StatusForbidden},
		"transient refresh":    {transient, map[string]any{"refreshable": true}, http.StatusForbidden},
		"unknown grant":        {user, map[string]any{"grant_type": "password"}, http.StatusBadRequest},
		"identity unavailable": {admin, map[string]any{"username": "broken"}, http.StatusInternalServerError},
	} {
		if _, err := create(c.p, c.f); !hasStatus(err, c.status) {
			t.Errorf("%s: %v, want %d", name, err, c.status)
		}
	}
	if _, err := s.CreateOrRefreshToken(as(t.Context(), user), distributiongen.CreateOrRefreshTokenRequestObject{}); !hasStatus(err, http.StatusBadRequest) {
		t.Errorf("no form: %v", err)
	}

	// The service's refusals keep their status; anything else is a fault.
	tokens.IssueFunc = func(context.Context, accessapi.TokenRequest) (accessapi.IssuedToken, error) {
		return accessapi.IssuedToken{}, kernel.ErrAPIRestricted
	}
	if _, err := create(user, map[string]any{}); !hasStatus(err, http.StatusForbidden) {
		t.Errorf("restricted: %v", err)
	}
	tokens.IssueFunc = func(context.Context, accessapi.TokenRequest) (accessapi.IssuedToken, error) {
		return accessapi.IssuedToken{}, errDown
	}
	if _, err := create(user, map[string]any{}); !hasStatus(err, http.StatusInternalServerError) {
		t.Errorf("failing issue: %v", err)
	}
	// Without an identity contract an administrator's token is a stored
	// user's.
	s.Security.Identity = nil
	tokens.IssueFunc = nil
	if _, err := create(admin, map[string]any{"username": "ghost"}); err != nil {
		t.Fatal(err)
	}
	calls := tokens.Calls().Issue
	if got := calls[len(calls)-1]; got.Identity != kernel.IdentityStored {
		t.Errorf("without identity: %+v", got)
	}
}

// TestUnitRefreshToken: refresh_token exchanges the refresh token, for
// anyone holding it, checking a signed-in caller is its user; an absent
// or invalid one is 400 and another user's 403.
func TestUnitRefreshToken(t *testing.T) {
	tokens := &accessapitest.Tokens{}
	s := securityAPI(&memPermissions{}, tokens)
	tokens.RefreshFunc = func(_ context.Context, r accessapi.RefreshRequest) (accessapi.IssuedToken, error) {
		switch {
		case r.RefreshToken == "bad":
			return accessapi.IssuedToken{}, accessapi.ErrInvalidRefresh
		case r.RefreshToken == "down":
			return accessapi.IssuedToken{}, errDown
		case r.Username == "user":
			return accessapi.IssuedToken{}, accessapi.ErrRefreshOtherUser
		}
		return accessapi.IssuedToken{
			AccessToken: "new", RefreshToken: "next", ExpiresIn: 60, Scope: kernel.UserScope(),
		}, nil
	}
	refresh := func(ctx context.Context, f map[string]string) (distributiongen.CreateOrRefreshTokenResponseObject, error) {
		return s.CreateOrRefreshToken(ctx, distributiongen.CreateOrRefreshTokenRequestObject{Body: form(f)})
	}
	res, err := refresh(t.Context(), map[string]string{"grant_type": "refresh_token", "refresh_token": "r"})
	if err != nil || jsonOf(t, res) != `{"access_token":"new","expires_in":60,"refresh_token":"next","scope":"applied-permissions/user","token_type":"Bearer"}` {
		t.Fatalf("refresh = %s, %v", jsonOf(t, res), err)
	}
	if _, err := refresh(as(t.Context(), admin), map[string]string{"grant_type": "refresh_token", "refresh_token": "r"}); err != nil {
		t.Fatal(err)
	}
	if got := tokens.Calls().Refresh; !reflect.DeepEqual(got, []accessapi.RefreshRequest{
		{RefreshToken: "r"}, {RefreshToken: "r", Username: "admin"},
	}) {
		t.Fatalf("refresh requests %+v", got)
	}
	for name, c := range map[string]struct {
		ctx    context.Context
		token  string
		status int
	}{
		"missing":    {t.Context(), "", http.StatusBadRequest},
		"invalid":    {t.Context(), "bad", http.StatusBadRequest},
		"other user": {as(t.Context(), user), "r", http.StatusForbidden},
		"failing":    {t.Context(), "down", http.StatusInternalServerError},
	} {
		if _, err := refresh(c.ctx, map[string]string{"grant_type": "refresh_token", "refresh_token": c.token}); !hasStatus(err, c.status) {
			t.Errorf("%s: %v, want %d", name, err, c.status)
		}
	}
}

// TestUnitTokenInfosAndRevoke: an administrator lists the Distribution
// tokens and revokes by id (404 when unknown or not revocable) or by value
// (an access or reference token by value, anything else as a refresh
// token; unknown answers 200); neither field is 400.
func TestUnitTokenInfosAndRevoke(t *testing.T) {
	tokens := &accessapitest.Tokens{}
	s := securityAPI(&memPermissions{}, tokens)
	ctx := as(t.Context(), admin)
	issued := time.Unix(1_700_000_000, 0)
	tokens.ListFunc = func(context.Context, string) ([]accessapi.TokenInfo, error) {
		return []accessapi.TokenInfo{
			{ID: "a", Subject: "jfac@x/users/ann", Issuer: "jfac@x", IssuedAt: issued, ExpiresAt: issued.Add(time.Hour), Refreshable: true},
			{ID: "b", Subject: "jfac@x/users/bob", Issuer: "jfac@x", IssuedAt: issued},
		}, nil
	}
	res, err := s.GetTokenInfos(ctx, distributiongen.GetTokenInfosRequestObject{})
	const want = `{"tokens":[{"expiry":1700003600,"issued_at":1700000000,"issuer":"jfac@x","refreshable":true,"subject":"jfac@x/users/ann","token_id":"a"},` +
		`{"expiry":0,"issued_at":1700000000,"issuer":"jfac@x","refreshable":false,"subject":"jfac@x/users/bob","token_id":"b"}]}`
	if err != nil || jsonOf(t, res) != want {
		t.Fatalf("list = %s, %v", jsonOf(t, res), err)
	}
	if got := tokens.Calls().List; !reflect.DeepEqual(got, []string{distribution.TokenDescription}) {
		t.Fatalf("listed by %v", got)
	}
	tokens.ListFunc = func(context.Context, string) ([]accessapi.TokenInfo, error) { return nil, errDown }
	wantStatus(t, second(s.GetTokenInfos(ctx, distributiongen.GetTokenInfosRequestObject{})), http.StatusInternalServerError)

	revoke := func(f map[string]string) error {
		var b distributiongen.RevokeTokenFormdataRequestBody
		raw, _ := json.Marshal(f)
		_ = json.Unmarshal(raw, &b)
		_, err := s.RevokeToken(ctx, distributiongen.RevokeTokenRequestObject{Body: &b})
		return err
	}
	const jwt = "eyJhbGciOiJSUzI1NiJ9.e30.sig"
	for name, f := range map[string]map[string]string{
		"by id":            {"token_id": "a"},
		"by access token":  {"token": jwt},
		"by refresh token": {"token": "6f1c-refresh"},
	} {
		if err := revoke(f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	calls := tokens.Calls()
	if !reflect.DeepEqual(calls.RevokeID, []string{"a"}) || !reflect.DeepEqual(calls.RevokeValue, []string{jwt}) ||
		!reflect.DeepEqual(calls.RevokeRefresh, []string{"6f1c-refresh"}) {
		t.Fatalf("revocations %+v", calls)
	}
	tokens.RevokeIDFunc = func(context.Context, string) error { return kernel.ErrNotFound }
	tokens.RevokeValueFunc = func(context.Context, string) error { return kernel.ErrNotFound }
	tokens.RevokeRefreshFunc = func(context.Context, string) error { return accessapi.ErrNotRevocable }
	for name, c := range map[string]struct {
		f      map[string]string
		status int
	}{
		"unknown id":    {map[string]string{"token_id": "x"}, http.StatusNotFound},
		"unknown value": {map[string]string{"token": jwt}, 0},
		"not revocable": {map[string]string{"token": "short"}, http.StatusNotFound},
		"neither":       {map[string]string{}, http.StatusBadRequest},
		"both empty":    {map[string]string{"token": "", "token_id": ""}, http.StatusBadRequest},
	} {
		err := revoke(c.f)
		if c.status == 0 && err != nil || c.status != 0 && !hasStatus(err, c.status) {
			t.Errorf("%s: %v, want %d", name, err, c.status)
		}
	}
	if _, err := s.RevokeToken(ctx, distributiongen.RevokeTokenRequestObject{}); !hasStatus(err, http.StatusBadRequest) {
		t.Errorf("no form: %v", err)
	}
	tokens.RevokeIDFunc = func(context.Context, string) error { return errDown }
	if err := revoke(map[string]string{"token_id": "a"}); !hasStatus(err, http.StatusInternalServerError) {
		t.Errorf("failing revoke: %v", err)
	}
}

// TestUnitPublicRoutes: only token creation answers without credentials,
// and each call returns a map of its own.
func TestUnitPublicRoutes(t *testing.T) {
	routes := PublicRoutes()
	if !reflect.DeepEqual(routes, map[string]bool{"POST /distribution/api/v1/security/token": true}) {
		t.Fatalf("PublicRoutes = %v", routes)
	}
	routes["x"] = true
	if PublicRoutes()["x"] {
		t.Fatal("PublicRoutes shares its map")
	}
}
