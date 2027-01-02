package scim

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// userCalls is the user half of the fake contract: what it answers and what
// it was last asked.
type userCalls struct {
	err   error
	user  accessapi.SCIMUser
	list  accessapi.SCIMUserList
	calls []string
	name  string
	sent  accessapi.SCIMUser
	query accessapi.SCIMListRequest
	ops   []accessapi.SCIMPatchOp
	excl  []string
}

func (c *contract) CreateUser(_ context.Context, u accessapi.SCIMUser) (accessapi.SCIMUser, error) {
	c.users.calls, c.users.sent = append(c.users.calls, "create"), u
	return c.users.user, c.users.err
}

func (c *contract) User(_ context.Context, name string, excluded []string) (accessapi.SCIMUser, error) {
	c.users.calls, c.users.name, c.users.excl = append(c.users.calls, "get"), name, excluded
	return c.users.user, c.users.err
}

func (c *contract) Users(_ context.Context, q accessapi.SCIMListRequest) (accessapi.SCIMUserList, error) {
	c.users.calls, c.users.query = append(c.users.calls, "list"), q
	return c.users.list, c.users.err
}

func (c *contract) ReplaceUser(_ context.Context, name string, u accessapi.SCIMUser) (accessapi.SCIMUser, error) {
	c.users.calls, c.users.name, c.users.sent = append(c.users.calls, "replace"), name, u
	return c.users.user, c.users.err
}

func (c *contract) PatchUser(_ context.Context, name string, ops []accessapi.SCIMPatchOp) (accessapi.SCIMUser, error) {
	c.users.calls, c.users.name, c.users.ops = append(c.users.calls, "patch"), name, ops
	return c.users.user, c.users.err
}

func (c *contract) DeleteUser(_ context.Context, name string) error {
	c.users.calls, c.users.name = append(c.users.calls, "delete"), name
	return c.users.err
}

// userOps runs each user operation with an empty request and returns its
// error and the action it must ask for, by name.
func userOps(a *ProvisioningAPI) map[string]struct {
	err  error
	want kernel.ScopeActions
} {
	ctx := context.Background()
	type result = struct {
		err  error
		want kernel.ScopeActions
	}
	out := map[string]result{}
	_, err := a.GetScimUsers(ctx, accessgen.GetScimUsersRequestObject{})
	out["list"] = result{err, kernel.ScopeRead}
	_, err = a.GetScimUserByUsername(ctx, accessgen.GetScimUserByUsernameRequestObject{Username: "eve"})
	out["get"] = result{err, kernel.ScopeRead}
	_, err = a.CreateScimUser(ctx, accessgen.CreateScimUserRequestObject{})
	out["create"] = result{err, kernel.ScopeWrite}
	_, err = a.UpdateScimUser(ctx, accessgen.UpdateScimUserRequestObject{Username: "eve"})
	out["replace"] = result{err, kernel.ScopeWrite}
	_, err = a.PatchScimUser(ctx, accessgen.PatchScimUserRequestObject{Username: "eve"})
	out["patch"] = result{err, kernel.ScopeWrite}
	_, err = a.DeleteScimUser(ctx, accessgen.DeleteScimUserRequestObject{Username: "eve"})
	out["delete"] = result{err, kernel.ScopeDelete}
	return out
}

// TestUnitSCIMUsersAuthorizeFirst: each user operation asks for its own
// action before it calls the contract (research 45 SR-02), so a refused
// caller reaches nothing, not even a 404 for an unknown user; an operation
// without the contract answers as unimplemented.
func TestUnitSCIMUsersAuthorizeFirst(t *testing.T) {
	admitted := &contract{}
	want := []kernel.ScopeActions{
		kernel.ScopeRead, kernel.ScopeRead, kernel.ScopeWrite, kernel.ScopeWrite, kernel.ScopeWrite, kernel.ScopeDelete,
	}
	for name, res := range userOps(New(Deps{API: accessapi.API{SCIM: admitted}})) {
		if res.err != nil {
			t.Errorf("%s, admitted: %v", name, res.err)
		}
	}
	if !reflect.DeepEqual(admitted.wanted, want) ||
		!reflect.DeepEqual(admitted.users.calls, []string{"list", "get", "create", "replace", "patch", "delete"}) {
		t.Errorf("the operations asked for %v and called %v, want %v", admitted.wanted, admitted.users.calls, want)
	}
	for _, refusal := range []error{kernel.ErrForbidden, kernel.ErrUnauthenticated} {
		c := &contract{err: refusal}
		for name, res := range userOps(New(Deps{API: accessapi.API{SCIM: c}})) {
			if !errors.Is(res.err, refusal) {
				t.Errorf("%s: %v, want %v", name, res.err, refusal)
			}
		}
		if len(c.users.calls) != 0 {
			t.Errorf("a refused caller reached the contract: %v", c.users.calls)
		}
	}
	for name, res := range userOps(New(Deps{})) {
		if !errors.Is(res.err, apierror.ErrNotImplemented) {
			t.Errorf("%s without the contract: %v", name, res.err)
		}
	}
}

// TestUnitSCIMUsersErrors: the contract's refusal passes through with its
// status and scimType, and an unknown user is a 404 that quotes only the
// name the caller sent.
func TestUnitSCIMUsersErrors(t *testing.T) {
	refusal := &apierror.Error{Status: http.StatusBadRequest, Code: "mutability", Message: "no"}
	c := &contract{users: userCalls{err: refusal}}
	for name, res := range userOps(New(Deps{API: accessapi.API{SCIM: c}})) {
		if !errors.Is(res.err, refusal) {
			t.Errorf("%s: %v, want the contract's refusal", name, res.err)
		}
	}
	c = &contract{users: userCalls{err: kernel.ErrNotFound}}
	a := New(Deps{API: accessapi.API{SCIM: c}})
	_, err := a.GetScimUserByUsername(context.Background(), accessgen.GetScimUserByUsernameRequestObject{Username: "e\nve"})
	var ae *apierror.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusNotFound || ae.Message != `no user is named "e\nve"` {
		t.Errorf("an unknown user: %v", err)
	}
	for name, res := range userOps(a) {
		if name == "list" || name == "create" {
			continue
		}
		if !errors.As(res.err, &ae) || ae.Status != http.StatusNotFound || ae.Message != `no user is named "eve"` {
			t.Errorf("%s of an unknown user: %v", name, res.err)
		}
	}
}

// TestUnitSCIMUsersMapping: a request reaches the contract with exactly the
// members SCIM stores, a password and every other property of the body left
// behind, and a result is written with its schema and meta.
func TestUnitSCIMUsersMapping(t *testing.T) {
	ctx := context.Background()
	stored := accessapi.SCIMUser{
		ID: ptr("eve"), UserName: ptr("eve"), Active: ptr(true), ExternalID: ptr("ext-1"),
		Emails: &[]accessapi.SCIMEmail{{Value: "eve@example.com", Primary: true}}, Groups: []string{"readers"},
	}
	c := &contract{users: userCalls{user: stored}}
	a := New(Deps{API: accessapi.API{SCIM: c}})

	body := accessgen.ScimUser{
		Id: ptr("Eve"), UserName: ptr("Eve"), Active: ptr(false), ExternalId: ptr("ext-2"),
		AdditionalProperties: map[string]any{"password": "s3cret-value", "name": map[string]any{"givenName": "Eve"}},
	}
	emails := allocList(&body.Emails, 3)
	emails[0].Value, emails[0].Type, emails[0].Primary = ptr("w@example.com"), ptr("work"), ptr(true)
	emails[1].Value = ptr("h@example.com")
	emails[2].Primary = ptr(false)
	groups := allocList(&body.Groups, 1)
	groups[0].Value = ptr("admins")
	want := accessapi.SCIMUser{
		ID: ptr("Eve"), UserName: ptr("Eve"), Active: ptr(false), ExternalID: ptr("ext-2"),
		Emails: &[]accessapi.SCIMEmail{{Value: "w@example.com", Type: "work", Primary: true}, {Value: "h@example.com"}, {}},
	}
	created, err := a.CreateScimUser(ctx, accessgen.CreateScimUserRequestObject{Body: &body})
	if err != nil || !reflect.DeepEqual(c.users.sent, want) {
		t.Fatalf("create sent %+v, %v; want %+v", c.users.sent, err, want)
	}
	replaced, err := a.UpdateScimUser(ctx, accessgen.UpdateScimUserRequestObject{Username: "EVE", Body: &body})
	if err != nil || c.users.name != "EVE" || !reflect.DeepEqual(c.users.sent, want) {
		t.Fatalf("replace sent %q %+v, %v", c.users.name, c.users.sent, err)
	}

	wire := userWire(stored)
	if got := accessgen.ScimUser(created.(accessgen.CreateScimUser201ApplicationScimPlusJSONResponse)); !reflect.DeepEqual(got, wire) {
		t.Errorf("create answered %+v", got)
	}
	if got := accessgen.ScimUser(replaced.(accessgen.UpdateScimUser200ApplicationScimPlusJSONResponse)); !reflect.DeepEqual(got, wire) {
		t.Errorf("replace answered %+v", got)
	}
	if *wire.Id != "eve" || *wire.UserName != "eve" || !*wire.Active || *wire.ExternalId != "ext-1" || !reflect.DeepEqual(*wire.Schemas, []string{schemaUser}) ||
		*wire.Meta.ResourceType != "User" || len(*wire.Emails) != 1 || *(*wire.Emails)[0].Value != "eve@example.com" ||
		!*(*wire.Emails)[0].Primary || (*wire.Emails)[0].Type != nil || len(*wire.Groups) != 1 || *(*wire.Groups)[0].Value != "readers" ||
		wire.AdditionalProperties != nil {
		t.Errorf("the wire user: %+v", wire)
	}
	// A user without an address, an externalId or a group carries none of them.
	if bare := userWire(accessapi.SCIMUser{ID: ptr("x")}); bare.Emails != nil || bare.ExternalId != nil || bare.Groups != nil {
		t.Errorf("a bare user: %+v", bare)
	}

	got, err := a.GetScimUserByUsername(ctx, accessgen.GetScimUserByUsernameRequestObject{
		Username: "Eve", Params: accessgen.GetScimUserByUsernameParams{ExcludedAttributes: ptr("groups,members")},
	})
	if err != nil || c.users.name != "Eve" || !reflect.DeepEqual(c.users.excl, []string{"groups", "members"}) ||
		!reflect.DeepEqual(accessgen.ScimUser(got.(accessgen.GetScimUserByUsername200ApplicationScimPlusJSONResponse)), wire) {
		t.Errorf("get: %q %v %v", c.users.name, c.users.excl, err)
	}

	var patch accessgen.ScimPatchRequest
	ops := allocList(&patch.Operations, 3)
	ops[0].Op, ops[0].Path, ops[0].Value = ptr("Replace"), ptr("active"), "False"
	ops[1].Op, ops[1].Value = ptr("add"), map[string]any{"active": true}
	patched, err := a.PatchScimUser(ctx, accessgen.PatchScimUserRequestObject{Username: "eve", Body: &patch})
	wantOps := []accessapi.SCIMPatchOp{
		{Op: "Replace", Path: "active", Value: "False"}, {Op: "add", Value: map[string]any{"active": true}}, {},
	}
	if err != nil || !reflect.DeepEqual(c.users.ops, wantOps) ||
		!reflect.DeepEqual(accessgen.ScimUser(patched.(accessgen.PatchScimUser200ApplicationScimPlusJSONResponse)), wire) {
		t.Errorf("patch sent %+v, %v", c.users.ops, err)
	}
	if _, err := a.PatchScimUser(ctx, accessgen.PatchScimUserRequestObject{Username: "eve", Body: &accessgen.ScimPatchRequest{}}); err != nil ||
		c.users.ops != nil {
		t.Errorf("a body without operations sent %+v, %v", c.users.ops, err)
	}

	deleted, err := a.DeleteScimUser(ctx, accessgen.DeleteScimUserRequestObject{Username: "eve"})
	if _, ok := deleted.(accessgen.DeleteScimUser204Response); err != nil || !ok || c.users.name != "eve" {
		t.Errorf("delete: %T, %v", deleted, err)
	}
}

// TestUnitSCIMUsersList: the list passes the query as sent, answers the
// window with its three counts, and names the next window in a Link header
// that keeps the client's query, only while one follows (decision 0043).
func TestUnitSCIMUsersList(t *testing.T) {
	user := func(name string) accessapi.SCIMUser { return accessapi.SCIMUser{ID: ptr(name), UserName: ptr(name)} }
	const query = `filter=active%20eq%20true&startIndex=2&count=2`
	ctx := httpkit.WithSearchQuery(context.Background(), query)
	for _, c := range []struct {
		name string
		list accessapi.SCIMUserList
		link string
	}{
		{
			"a window with more after it",
			accessapi.SCIMUserList{Users: []accessapi.SCIMUser{user("b"), user("c")}, TotalResults: 5, StartIndex: 2, ItemsPerPage: 2},
			`</access/api/v1/scim/v2/Users?filter=active%20eq%20true&startIndex=4&count=2>; rel="next"`,
		},
		{
			"the last window",
			accessapi.SCIMUserList{Users: []accessapi.SCIMUser{user("d"), user("e")}, TotalResults: 5, StartIndex: 4, ItemsPerPage: 2},
			"",
		},
		{"a count of 0", accessapi.SCIMUserList{Users: []accessapi.SCIMUser{}, TotalResults: 5, StartIndex: 1}, ""},
		{"a start beyond the end", accessapi.SCIMUserList{TotalResults: 5, StartIndex: 9}, ""},
	} {
		fake := &contract{users: userCalls{list: c.list}}
		a := New(Deps{API: accessapi.API{SCIM: fake}})
		res, err := a.GetScimUsers(ctx, accessgen.GetScimUsersRequestObject{Params: accessgen.GetScimUsersParams{
			Filter: ptr("active eq true"), StartIndex: ptr(2), Count: ptr(2), ExcludedAttributes: ptr("groups"),
		}})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		wantQuery := accessapi.SCIMListRequest{Filter: "active eq true", StartIndex: ptr(2), Count: ptr(2), Excluded: []string{"groups"}}
		if !reflect.DeepEqual(fake.users.query, wantQuery) {
			t.Errorf("%s: the contract was asked %+v", c.name, fake.users.query)
		}
		out, _ := res.(accessgen.GetScimUsers200ApplicationScimPlusJSONResponse)
		if *out.Body.TotalResults != c.list.TotalResults || *out.Body.StartIndex != c.list.StartIndex ||
			*out.Body.ItemsPerPage != c.list.ItemsPerPage || len(*out.Body.Resources) != len(c.list.Users) ||
			!reflect.DeepEqual(*out.Body.Schemas, []string{schemaListResponse}) {
			t.Errorf("%s: answered %+v", c.name, out.Body)
		}
		link := ""
		if out.Headers.Link != nil {
			link = *out.Headers.Link
		}
		if link != c.link {
			t.Errorf("%s: Link %q, want %q", c.name, link, c.link)
		}
	}
	// A list without parameters sends none on.
	fake := &contract{}
	if _, err := New(Deps{API: accessapi.API{SCIM: fake}}).GetScimUsers(context.Background(), accessgen.GetScimUsersRequestObject{}); err != nil ||
		!reflect.DeepEqual(fake.users.query, accessapi.SCIMListRequest{}) {
		t.Errorf("a bare list asked %+v, %v", fake.users.query, err)
	}
}

// TestUnitSCIMKeepsSearchQuery: the router keeps the raw query of the two
// SCIM lists only.
func TestUnitSCIMKeepsSearchQuery(t *testing.T) {
	for target, want := range map[string]bool{
		"GET /access/api/v1/scim/v2/Users":           true,
		"GET /access/api/v1/scim/v2/Users?count=1":   true,
		"POST /access/api/v1/scim/v2/Users":          false,
		"GET /access/api/v1/scim/v2/Users/eve":       false,
		"GET /access/api/v1/scim/v2/Schemas":         false,
		"GET /access/api/v1/scim/v2/ResourceTypes":   false,
		"DELETE /access/api/v1/scim/v2/Users":        false,
		"GET /artifactory/api/v1/scim/v2/Users":      false,
		"GET /access/api/v1/scim/v2/Users/":          false,
		"GET /access/api/v1/scim/v2/UsersAndFriends": false,
		"GET /access/api/v1/scim/v2/Groups":          true,
		"GET /access/api/v1/scim/v2/Groups?count=1":  true,
		"GET /access/api/v1/scim/v2/Groups/team":     false,
		"PUT /access/api/v1/scim/v2/Groups":          false,
	} {
		method, path, _ := strings.Cut(target, " ")
		if got := KeepsSearchQuery(httptest.NewRequest(method, path, nil)); got != want {
			t.Errorf("KeepsSearchQuery(%s) = %v, want %v", target, got, want)
		}
	}
}
