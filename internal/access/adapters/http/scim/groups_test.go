package scim

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// groupCalls is the group half of the fake contract: what it answers and
// what it was last asked.
type groupCalls struct {
	err   error
	group accessapi.SCIMGroup
	list  accessapi.SCIMGroupList
	calls []string
	name  string
	sent  accessapi.SCIMGroup
	query accessapi.SCIMListRequest
	ops   []accessapi.SCIMPatchOp
	excl  []string
}

func (c *contract) CreateGroup(_ context.Context, g accessapi.SCIMGroup) (accessapi.SCIMGroup, error) {
	c.groups.calls, c.groups.sent = append(c.groups.calls, "create"), g
	return c.groups.group, c.groups.err
}

func (c *contract) Group(_ context.Context, name string, excluded []string) (accessapi.SCIMGroup, error) {
	c.groups.calls, c.groups.name, c.groups.excl = append(c.groups.calls, "get"), name, excluded
	return c.groups.group, c.groups.err
}

func (c *contract) Groups(_ context.Context, q accessapi.SCIMListRequest) (accessapi.SCIMGroupList, error) {
	c.groups.calls, c.groups.query = append(c.groups.calls, "list"), q
	return c.groups.list, c.groups.err
}

func (c *contract) ReplaceGroup(_ context.Context, name string, g accessapi.SCIMGroup) (accessapi.SCIMGroup, error) {
	c.groups.calls, c.groups.name, c.groups.sent = append(c.groups.calls, "replace"), name, g
	return c.groups.group, c.groups.err
}

func (c *contract) PatchGroup(_ context.Context, name string, ops []accessapi.SCIMPatchOp) error {
	c.groups.calls, c.groups.name, c.groups.ops = append(c.groups.calls, "patch"), name, ops
	return c.groups.err
}

func (c *contract) DeleteGroup(_ context.Context, name string) error {
	c.groups.calls, c.groups.name = append(c.groups.calls, "delete"), name
	return c.groups.err
}

// groupOps runs each group operation with an empty request and returns its
// error, by name.
func groupOps(a *ProvisioningAPI) map[string]error {
	ctx := context.Background()
	out := map[string]error{}
	_, out["list"] = a.GetScimGroups(ctx, accessgen.GetScimGroupsRequestObject{})
	_, out["get"] = a.GetScimGroupByName(ctx, accessgen.GetScimGroupByNameRequestObject{GroupName: "the team"})
	_, out["create"] = a.CreateScimGroup(ctx, accessgen.CreateScimGroupRequestObject{})
	_, out["replace"] = a.UpdateScimGroup(ctx, accessgen.UpdateScimGroupRequestObject{GroupName: "the team"})
	_, out["patch"] = a.PatchScimGroup(ctx, accessgen.PatchScimGroupRequestObject{GroupName: "the team"})
	_, out["delete"] = a.DeleteScimGroup(ctx, accessgen.DeleteScimGroupRequestObject{GroupName: "the team"})
	return out
}

// TestUnitSCIMGroupsAuthorizeFirst: each group operation asks for its own
// action before it calls the contract (research 45 SR-02), so a refused
// caller reaches nothing, not even a 404 for an unknown group; an
// operation without the contract answers as unimplemented.
func TestUnitSCIMGroupsAuthorizeFirst(t *testing.T) {
	admitted := &contract{}
	want := []kernel.ScopeActions{
		kernel.ScopeRead, kernel.ScopeRead, kernel.ScopeWrite, kernel.ScopeWrite, kernel.ScopeWrite, kernel.ScopeDelete,
	}
	for name, err := range groupOps(New(Deps{API: accessapi.API{SCIM: admitted}})) {
		if err != nil {
			t.Errorf("%s, admitted: %v", name, err)
		}
	}
	if !reflect.DeepEqual(admitted.wanted, want) ||
		!reflect.DeepEqual(admitted.groups.calls, []string{"list", "get", "create", "replace", "patch", "delete"}) {
		t.Errorf("the operations asked for %v and called %v, want %v", admitted.wanted, admitted.groups.calls, want)
	}
	for _, refusal := range []error{kernel.ErrForbidden, kernel.ErrUnauthenticated} {
		c := &contract{err: refusal}
		for name, err := range groupOps(New(Deps{API: accessapi.API{SCIM: c}})) {
			if !errors.Is(err, refusal) {
				t.Errorf("%s: %v, want %v", name, err, refusal)
			}
		}
		if len(c.groups.calls) != 0 {
			t.Errorf("a refused caller reached the contract: %v", c.groups.calls)
		}
	}
	for name, err := range groupOps(New(Deps{})) {
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s without the contract: %v", name, err)
		}
	}
}

// TestUnitSCIMGroupsErrors: the contract's refusal passes through with its
// status and scimType, and an unknown group is a 404 that quotes only the
// name the caller sent.
func TestUnitSCIMGroupsErrors(t *testing.T) {
	refusal := &apierror.Error{Status: http.StatusBadRequest, Code: "mutability", Message: "no"}
	c := &contract{groups: groupCalls{err: refusal}}
	for name, err := range groupOps(New(Deps{API: accessapi.API{SCIM: c}})) {
		if !errors.Is(err, refusal) {
			t.Errorf("%s: %v, want the contract's refusal", name, err)
		}
	}
	c = &contract{groups: groupCalls{err: kernel.ErrNotFound}}
	a := New(Deps{API: accessapi.API{SCIM: c}})
	_, err := a.GetScimGroupByName(context.Background(), accessgen.GetScimGroupByNameRequestObject{GroupName: "a\nb"})
	var ae *apierror.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusNotFound || ae.Message != `no group is named "a\nb"` {
		t.Errorf("an unknown group: %v", err)
	}
	for name, err := range groupOps(a) {
		if name == "list" || name == "create" {
			continue
		}
		if !errors.As(err, &ae) || ae.Status != http.StatusNotFound || ae.Message != `no group is named "the team"` {
			t.Errorf("%s of an unknown group: %v", name, err)
		}
	}
}

// TestUnitSCIMGroupsMapping: a request reaches the contract with exactly
// the members SCIM stores, every other property of the body left behind,
// and a result is written with its schema and meta. A PATCH answers 204
// whatever the contract did (research 45 SR-15).
func TestUnitSCIMGroupsMapping(t *testing.T) {
	ctx := context.Background()
	stored := accessapi.SCIMGroup{
		ID: ptr("Team A"), DisplayName: ptr("Team A"), Description: ptr("first"), ExternalID: ptr("ext-1"),
		Members: &[]accessapi.SCIMMember{{Value: "ann", Display: "ann"}},
	}
	c := &contract{groups: groupCalls{group: stored}}
	a := New(Deps{API: accessapi.API{SCIM: c}})

	body := accessgen.ScimGroup{
		Id: ptr("x"), DisplayName: ptr("Team A"), Description: ptr("first"), ExternalId: ptr("ext-1"),
		AdditionalProperties: map[string]any{"adminPrivileges": true},
	}
	members := allocList(&body.Members, 2)
	members[0].Value, members[0].Display = ptr("Ann"), ptr("Ann the First")
	want := accessapi.SCIMGroup{
		ID: ptr("x"), DisplayName: ptr("Team A"), Description: ptr("first"), ExternalID: ptr("ext-1"),
		Members: &[]accessapi.SCIMMember{{Value: "Ann"}, {}},
	}
	created, err := a.CreateScimGroup(ctx, accessgen.CreateScimGroupRequestObject{Body: &body})
	if err != nil || !reflect.DeepEqual(c.groups.sent, want) {
		t.Fatalf("create sent %+v, %v; want %+v", c.groups.sent, err, want)
	}
	replaced, err := a.UpdateScimGroup(ctx, accessgen.UpdateScimGroupRequestObject{GroupName: "Team A", Body: &body})
	if err != nil || c.groups.name != "Team A" || !reflect.DeepEqual(c.groups.sent, want) {
		t.Fatalf("replace sent %q %+v, %v", c.groups.name, c.groups.sent, err)
	}
	// A body without members sends none, which a replace reads as nobody.
	if _, err := a.UpdateScimGroup(ctx, accessgen.UpdateScimGroupRequestObject{GroupName: "Team A", Body: &accessgen.ScimGroup{}}); err != nil ||
		c.groups.sent.Members != nil {
		t.Errorf("a body without members sent %+v, %v", c.groups.sent, err)
	}

	wire := groupWire(stored)
	if got := accessgen.ScimGroup(created.(accessgen.CreateScimGroup201ApplicationScimPlusJSONResponse)); !reflect.DeepEqual(got, wire) {
		t.Errorf("create answered %+v", got)
	}
	if got := accessgen.ScimGroup(replaced.(accessgen.UpdateScimGroup200ApplicationScimPlusJSONResponse)); !reflect.DeepEqual(got, wire) {
		t.Errorf("replace answered %+v", got)
	}
	if *wire.Id != "Team A" || *wire.DisplayName != "Team A" || *wire.Description != "first" || *wire.ExternalId != "ext-1" ||
		!reflect.DeepEqual(*wire.Schemas, []string{schemaGroup}) || *wire.Meta.ResourceType != "Group" || len(*wire.Members) != 1 ||
		*(*wire.Members)[0].Value != "ann" || *(*wire.Members)[0].Display != "ann" || wire.AdditionalProperties != nil {
		t.Errorf("the wire group: %+v", wire)
	}
	if bare := groupWire(accessapi.SCIMGroup{ID: ptr("x")}); bare.Members != nil || bare.Description != nil || bare.ExternalId != nil {
		t.Errorf("a bare group: %+v", bare)
	}

	got, err := a.GetScimGroupByName(ctx, accessgen.GetScimGroupByNameRequestObject{
		GroupName: "Team A", Params: accessgen.GetScimGroupByNameParams{ExcludedAttributes: ptr("members")},
	})
	if err != nil || c.groups.name != "Team A" || !reflect.DeepEqual(c.groups.excl, []string{"members"}) ||
		!reflect.DeepEqual(accessgen.ScimGroup(got.(accessgen.GetScimGroupByName200ApplicationScimPlusJSONResponse)), wire) {
		t.Errorf("get: %q %v %v", c.groups.name, c.groups.excl, err)
	}

	var patch accessgen.ScimPatchRequest
	ops := allocList(&patch.Operations, 2)
	ops[0].Op, ops[0].Path, ops[0].Value = ptr("Add"), ptr("members"), []any{map[string]any{"value": "bob"}}
	ops[1].Op, ops[1].Path = ptr("remove"), ptr(`members[value eq "ann"]`)
	patched, err := a.PatchScimGroup(ctx, accessgen.PatchScimGroupRequestObject{GroupName: "Team A", Body: &patch})
	wantOps := []accessapi.SCIMPatchOp{
		{Op: "Add", Path: "members", Value: []any{map[string]any{"value": "bob"}}}, {Op: "remove", Path: `members[value eq "ann"]`},
	}
	if _, ok := patched.(accessgen.PatchScimGroup204Response); err != nil || !ok || c.groups.name != "Team A" ||
		!reflect.DeepEqual(c.groups.ops, wantOps) {
		t.Errorf("patch: %T, sent %+v, %v", patched, c.groups.ops, err)
	}

	deleted, err := a.DeleteScimGroup(ctx, accessgen.DeleteScimGroupRequestObject{GroupName: "Team A"})
	if _, ok := deleted.(accessgen.DeleteScimGroup204Response); err != nil || !ok || c.groups.name != "Team A" {
		t.Errorf("delete: %T, %v", deleted, err)
	}
}

// TestUnitSCIMGroupsList: the list passes the query as sent, answers the
// window with its three counts, and names the next window in a Link header
// that keeps the client's query, only while one follows (decision 0043).
func TestUnitSCIMGroupsList(t *testing.T) {
	group := func(name string) accessapi.SCIMGroup {
		return accessapi.SCIMGroup{ID: ptr(name), DisplayName: ptr(name)}
	}
	const query = `filter=displayName%20sw%20%22t%22&startIndex=2&count=2`
	ctx := httpkit.WithSearchQuery(context.Background(), query)
	for _, c := range []struct {
		name string
		list accessapi.SCIMGroupList
		link string
	}{
		{
			"a window with more after it",
			accessapi.SCIMGroupList{Groups: []accessapi.SCIMGroup{group("b"), group("c")}, TotalResults: 5, StartIndex: 2, ItemsPerPage: 2},
			`</access/api/v1/scim/v2/Groups?filter=displayName%20sw%20%22t%22&startIndex=4&count=2>; rel="next"`,
		},
		{
			"the last window",
			accessapi.SCIMGroupList{Groups: []accessapi.SCIMGroup{group("d"), group("e")}, TotalResults: 5, StartIndex: 4, ItemsPerPage: 2},
			"",
		},
		{"a start beyond the end", accessapi.SCIMGroupList{TotalResults: 5, StartIndex: 9}, ""},
	} {
		fake := &contract{groups: groupCalls{list: c.list}}
		a := New(Deps{API: accessapi.API{SCIM: fake}})
		res, err := a.GetScimGroups(ctx, accessgen.GetScimGroupsRequestObject{Params: accessgen.GetScimGroupsParams{
			Filter: ptr(`displayName sw "t"`), StartIndex: ptr(2), Count: ptr(2), ExcludedAttributes: ptr("members"),
		}})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		wantQuery := accessapi.SCIMListRequest{Filter: `displayName sw "t"`, StartIndex: ptr(2), Count: ptr(2), Excluded: []string{"members"}}
		if !reflect.DeepEqual(fake.groups.query, wantQuery) {
			t.Errorf("%s: the contract was asked %+v", c.name, fake.groups.query)
		}
		out, _ := res.(accessgen.GetScimGroups200ApplicationScimPlusJSONResponse)
		if *out.Body.TotalResults != c.list.TotalResults || *out.Body.StartIndex != c.list.StartIndex ||
			*out.Body.ItemsPerPage != c.list.ItemsPerPage || len(*out.Body.Resources) != len(c.list.Groups) ||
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
	fake := &contract{}
	if _, err := New(Deps{API: accessapi.API{SCIM: fake}}).GetScimGroups(context.Background(), accessgen.GetScimGroupsRequestObject{}); err != nil ||
		!reflect.DeepEqual(fake.groups.query, accessapi.SCIMListRequest{}) {
		t.Errorf("a bare list asked %+v, %v", fake.groups.query, err)
	}
}
