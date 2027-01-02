package scim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// groupWorld is world with the group rules over the same store, and the
// plain users ann, bob, cy and dee to be members.
type groupWorld struct {
	*world
	groups Groups
	// seen is every memberWrite that reached setMembers.
	seen []memberWrite
}

func newGroupWorld(t *testing.T) *groupWorld {
	t.Helper()
	w := &groupWorld{world: newWorld(t)}
	for _, name := range []string{"ann", "bob", "cy", "dee"} {
		w.seed(t, name)
	}
	w.groups = Groups{
		Identity: w.users.Identity, Store: w.db, Authority: w.users.Authority,
		members: func(m memberWrite) { w.seen = append(w.seen, m) },
	}
	return w
}

func (w *groupWorld) group(t *testing.T, name string) model.Group {
	t.Helper()
	g, err := w.db.Store.Groups().Get(w.ctx, name)
	if err != nil {
		t.Fatalf("stored group %s: %v", name, err)
	}
	return g
}

// team creates the group team with members through SCIM itself.
func (w *groupWorld) team(t *testing.T, members ...string) {
	t.Helper()
	list := make([]string, 0, len(members))
	for _, m := range members {
		list = append(list, fmt.Sprintf(`{"value":%q}`, m))
	}
	src := `{"displayName":"team","description":"the team","members":[` + strings.Join(list, ",") + `]}`
	if _, err := w.groups.Create(w.ctx, body(t, src)); err != nil {
		t.Fatalf("create team: %v", err)
	}
}

func (w *groupWorld) absent(t *testing.T, name string) {
	t.Helper()
	if _, err := w.db.Store.Groups().Get(w.ctx, name); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("group %s is stored: %v", name, err)
	}
}

// TestUnitSCIMGroupsCreate: a create stores the group research 45 SR-15
// describes: the exact name, the description and externalId, the body's
// members folded, in the internal realm, never auto-join and never with
// administrator privileges, whatever else the body carries.
func TestUnitSCIMGroupsCreate(t *testing.T) {
	w := newGroupWorld(t)
	got, err := w.groups.Create(w.ctx, body(t, `{
		"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group","urn:example:other"],
		"id":"ignored","displayName":"Team A","description":"first","externalId":"ext-1",
		"adminPrivileges":true,"autoJoin":true,"meta":{"resourceType":"X"},
		"members":[{"value":"ANN","display":"Ann","$ref":null,"type":"User"},{"value":"bob"},{"value":"Bob"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Resource{
		"schemas": []any{SchemaGroup}, "id": "Team A", "displayName": "Team A", "description": "first", "externalId": "ext-1",
		"members": []any{
			map[string]any{"value": "ann", "display": "ann"}, map[string]any{"value": "bob", "display": "bob"},
		},
		"meta": map[string]any{"resourceType": "Group"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("created\n got %s\nwant %s", asJSON(got), asJSON(want))
	}
	g := w.group(t, "Team A")
	if g.Realm != model.RealmInternal || g.AutoJoin || g.AdminPrivileges || g.Roles != (model.RoleFlags{}) ||
		!reflect.DeepEqual(g.Members, []string{"ann", "bob"}) || g.Description != "first" || g.ExternalID != "ext-1" {
		t.Errorf("stored %+v", g)
	}
	if u := w.stored(t, "ann"); !reflect.DeepEqual(u.Groups, []string{"Team A", "joiners"}) {
		t.Errorf("ann's groups: %v", u.Groups)
	}

	// Without members, a description or an externalId the resource has none.
	bare, err := w.groups.Create(w.ctx, body(t, `{"displayName":"empty"}`))
	if err != nil {
		t.Fatal(err)
	}
	wantBare := Resource{
		"schemas": []any{SchemaGroup}, "id": "empty", "displayName": "empty", "meta": map[string]any{"resourceType": "Group"},
	}
	if !reflect.DeepEqual(bare, wantBare) {
		t.Errorf("a bare group: %s", asJSON(bare))
	}
	if len(w.seen) != 0 {
		t.Errorf("a create went through setMembers: %+v", w.seen)
	}

	// A name is exact: another case is another group. A repeat is refused
	// and changes nothing.
	if _, err := w.groups.Create(w.ctx, body(t, `{"displayName":"team a"}`)); err != nil {
		t.Errorf("another case of an existing name: %v", err)
	}
	before := w.group(t, "Team A")
	_, err = w.groups.Create(w.ctx, body(t, `{"displayName":"Team A","description":"second","members":[{"value":"cy"}]}`))
	wantRefusal(t, "an existing name", err, http.StatusConflict, TypeUniqueness)
	if after := w.group(t, "Team A"); !reflect.DeepEqual(after, before) {
		t.Errorf("the refused create changed the group: %+v", after)
	}

	for name, c := range map[string]struct {
		src      string
		status   int
		scimType string
	}{
		"no displayName":           {`{"members":[{"value":"ann"}]}`, http.StatusBadRequest, TypeInvalidValue},
		"an empty displayName":     {`{"displayName":""}`, http.StatusBadRequest, TypeInvalidValue},
		"a displayName not text":   {`{"displayName":7}`, http.StatusBadRequest, TypeInvalidValue},
		"an id not text":           {`{"displayName":"n","id":7}`, http.StatusBadRequest, TypeInvalidValue},
		"a description not text":   {`{"displayName":"n","description":7}`, http.StatusBadRequest, TypeInvalidValue},
		"an externalId with a NUL": {`{"displayName":"n","externalId":"a\u0000b"}`, http.StatusBadRequest, TypeInvalidValue},
		"an externalId not text":   {`{"displayName":"n","externalId":7}`, http.StatusBadRequest, TypeInvalidValue},
		"a name with a slash":      {`{"displayName":"a/b"}`, http.StatusBadRequest, TypeInvalidValue},
		"an unknown member":        {`{"displayName":"n","members":[{"value":"ann"},{"value":"ghost"}]}`, http.StatusBadRequest, TypeInvalidValue},
		"a member without value":   {`{"displayName":"n","members":[{"display":"ann"}]}`, http.StatusBadRequest, TypeInvalidValue},
		"a blank member":           {`{"displayName":"n","members":[{"value":"  "}]}`, http.StatusBadRequest, TypeInvalidValue},
		"a member not an object":   {`{"displayName":"n","members":["ann"]}`, http.StatusBadRequest, TypeInvalidValue},
		"members not a list":       {`{"displayName":"n","members":{"value":"ann"}}`, http.StatusBadRequest, TypeInvalidValue},
	} {
		_, err := w.groups.Create(w.ctx, body(t, c.src))
		wantRefusal(t, name, err, c.status, c.scimType)
	}
	w.absent(t, "n")
	// A null members is no members.
	if _, err := w.groups.Create(w.ctx, body(t, `{"displayName":"nulled","members":null}`)); err != nil {
		t.Errorf("null members: %v", err)
	}

	// One member over the bound is refused before any is looked up.
	many := make([]any, MaxMembers+1)
	for i := range many {
		many[i] = map[string]any{"value": fmt.Sprintf("u%d", i)}
	}
	_, err = w.groups.Create(w.ctx, Resource{"displayName": "big", "members": many})
	wantRefusal(t, "over the member bound", err, http.StatusRequestEntityTooLarge, "")
	w.absent(t, "big")
}

// TestUnitSCIMGroupsGetAndList: a group is read by its exact name, the
// list is in name order with the count of every match, displayName eq is
// an exact lookup, and excludedAttributes leaves members out of what is
// returned without changing what a filter sees.
func TestUnitSCIMGroupsGetAndList(t *testing.T) {
	w := newGroupWorld(t)
	w.team(t, "ann", "bob")
	got, err := w.groups.Get(w.ctx, "team", nil)
	if err != nil || got["id"] != "team" || len(got["members"].([]any)) != 2 {
		t.Fatalf("Get: %s, %v", asJSON(got), err)
	}
	if got, err := w.groups.Get(w.ctx, "team", []string{" Members "}); err != nil || got["members"] != nil {
		t.Errorf("excluded members: %s, %v", asJSON(got), err)
	}
	// A group with administrator privileges is read like any other.
	if got, err := w.groups.Get(w.ctx, "bosses", nil); err != nil || got["id"] != "bosses" {
		t.Errorf("Get bosses: %s, %v", asJSON(got), err)
	}
	for _, name := range []string{"Team", "nobody"} {
		if _, err := w.groups.Get(w.ctx, name, nil); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("Get %s: %v", name, err)
		}
	}

	ids := func(res ListResult) []string {
		out := []string{}
		for _, r := range res.Resources {
			out = append(out, r["id"].(string))
		}
		return out
	}
	one, two := 1, 2
	for _, c := range []struct {
		name  string
		q     ListRequest
		total int
		ids   []string
	}{
		{"every group", ListRequest{}, 4, []string{"bosses", "devs", "joiners", "team"}},
		{"the exact name", ListRequest{Filter: `displayName eq "team"`}, 1, []string{"team"}},
		{"another case", ListRequest{Filter: `displayName eq "Team"`}, 0, []string{}},
		{"by id", ListRequest{Filter: `id eq "team"`}, 1, []string{"team"}},
		// Every seeded user is in the auto-join group as well.
		{"by a member, in any case", ListRequest{Filter: `members.value eq "ANN"`}, 2, []string{"joiners", "team"}},
		{"by two members", ListRequest{Filter: `members[value eq "ann"] and members[value eq "viagroup"]`}, 0, []string{}},
		{"by a member of no group", ListRequest{Filter: `members[value eq "root"]`}, 0, []string{}},
		{"a prefix", ListRequest{Filter: `displayName sw "t" or displayName sw "d"`}, 2, []string{"devs", "team"}},
		{"a window", ListRequest{StartIndex: &two, Count: &two}, 4, []string{"devs", "joiners"}},
		{"excluded members still match", ListRequest{Filter: `members.value eq "bob"`, Excluded: []string{"members"}, Count: &one}, 2, []string{"joiners"}},
	} {
		res, err := w.groups.List(w.ctx, c.q)
		if err != nil || res.TotalResults != c.total || !reflect.DeepEqual(ids(res), c.ids) || res.ItemsPerPage != len(c.ids) {
			t.Errorf("%s: total %d, ids %v, %v; want %d, %v", c.name, res.TotalResults, ids(res), err, c.total, c.ids)
		}
		for _, r := range res.Resources {
			if _, has := r["members"]; has && len(c.q.Excluded) > 0 {
				t.Errorf("%s: members were returned", c.name)
			}
		}
	}
	_, err = w.groups.List(w.ctx, ListRequest{Filter: `shoeSize eq 9`})
	wantRefusal(t, "an unknown attribute", err, http.StatusBadRequest, TypeInvalidFilter)

	w.db.fail = "groups.list"
	if _, err := w.groups.List(w.ctx, ListRequest{}); !errors.Is(err, errBoom) {
		t.Errorf("a failing list: %v", err)
	}
	w.db.fail = "groups.get"
	if _, err := w.groups.List(w.ctx, ListRequest{Filter: `displayName eq "team"`}); !errors.Is(err, errBoom) {
		t.Errorf("a failing lookup: %v", err)
	}
}

// TestUnitSCIMGroupsReplace: a PUT leaves the group with exactly the
// body's members, and changes the description and the externalId only when
// the body carries them. It never renames, never creates and never touches
// auto-join, the privilege or a role flag.
func TestUnitSCIMGroupsReplace(t *testing.T) {
	w := newGroupWorld(t)
	w.team(t, "ann", "bob")
	g := w.group(t, "team")
	g.AutoJoin, g.Roles.WatchManager = true, true
	if err := w.db.Store.Groups().Update(w.ctx, g); err != nil {
		t.Fatal(err)
	}

	got, err := w.groups.Replace(w.ctx, "team", body(t, `{"displayName":"team","id":"team","members":[{"value":"Bob"},{"value":"cy"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	after := w.group(t, "team")
	if !reflect.DeepEqual(after.Members, []string{"bob", "cy"}) || after.Description != "the team" || !after.AutoJoin ||
		!after.Roles.WatchManager || after.AdminPrivileges || got["description"] != "the team" || len(got["members"].([]any)) != 2 {
		t.Errorf("replaced %+v, answered %s", after, asJSON(got))
	}
	if u := w.stored(t, "ann"); u.Groups != nil && reflect.DeepEqual(u.Groups, []string{"joiners", "team"}) {
		t.Errorf("ann is still in team: %v", u.Groups)
	}

	// The description and externalId are set when sent, to "" as well.
	if _, err := w.groups.Replace(w.ctx, "team", body(t, `{"description":"","externalId":"ext","members":[{"value":"cy"}]}`)); err != nil {
		t.Fatal(err)
	}
	if after := w.group(t, "team"); after.Description != "" || after.ExternalID != "ext" || !reflect.DeepEqual(after.Members, []string{"cy"}) {
		t.Errorf("a PUT with a description: %+v", after)
	}
	// A body without members empties the group and keeps the rest.
	got, err = w.groups.Replace(w.ctx, "team", body(t, `{"displayName":"team"}`))
	if after := w.group(t, "team"); err != nil || len(after.Members) != 0 || after.ExternalID != "ext" || got["members"] != nil {
		t.Errorf("a PUT without members: %+v, %s, %v", after, asJSON(got), err)
	}
	// The same body again changes nothing and answers the same.
	again, err := w.groups.Replace(w.ctx, "team", body(t, `{"displayName":"team"}`))
	if err != nil || !reflect.DeepEqual(again, got) {
		t.Errorf("a repeated PUT: %s, %v", asJSON(again), err)
	}

	before := w.group(t, "team")
	for name, c := range map[string]struct {
		target, src string
		scimType    string
	}{
		"another displayName":  {"team", `{"displayName":"Team","description":"x"}`, TypeMutability},
		"another id":           {"team", `{"id":"other","description":"x"}`, TypeMutability},
		"an unknown member":    {"team", `{"description":"x","members":[{"value":"ghost"}]}`, TypeInvalidValue},
		"a member not a value": {"team", `{"members":[{"value":7}]}`, TypeInvalidValue},
	} {
		_, err := w.groups.Replace(w.ctx, c.target, body(t, c.src))
		wantRefusal(t, name, err, http.StatusBadRequest, c.scimType)
		if after := w.group(t, "team"); !reflect.DeepEqual(after, before) {
			t.Errorf("%s changed the group: %+v", name, after)
		}
	}
	if _, err := w.groups.Replace(w.ctx, "nobody", body(t, `{"displayName":"nobody"}`)); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a PUT of an unknown group: %v", err)
	}
	w.absent(t, "nobody")
}

// TestUnitSCIMGroupsPatch: each member form research 45 SR-17 accepts, with
// whether it stored anything; a remove of somebody who is no member and an
// add of somebody who is one change nothing and are no error (SR-19).
func TestUnitSCIMGroupsPatch(t *testing.T) {
	for _, c := range []struct {
		name, ops string
		changed   bool
		members   []string
		desc      string
	}{
		{"add with a member list", `[{"op":"add","path":"members","value":[{"value":"cy"},{"value":"DEE"}]}]`, true, []string{"ann", "bob", "cy", "dee"}, "the team"},
		{"Add capitalised, pathless", `[{"op":"Add","value":{"members":[{"value":"cy"}]}}]`, true, []string{"ann", "bob", "cy"}, "the team"},
		{"add of an existing member", `[{"op":"add","path":"members","value":[{"value":"Ann","display":"x"}]}]`, false, []string{"ann", "bob"}, "the team"},
		{"remove by a value filter", `[{"op":"remove","path":"members[value eq \"ANN\"]"}]`, true, []string{"bob"}, "the team"},
		{"remove with the members in value", `[{"op":"Remove","path":"members","value":[{"value":"bob"}]}]`, true, []string{"ann"}, "the team"},
		{"remove of a non-member", `[{"op":"remove","path":"members[value eq \"cy\"]"}]`, false, []string{"ann", "bob"}, "the team"},
		{"remove of every member", `[{"op":"remove","path":"members"}]`, true, nil, "the team"},
		{"replace of members", `[{"op":"replace","path":"members","value":[{"value":"dee"}]}]`, true, []string{"dee"}, "the team"},
		{"replace of the description", `[{"op":"replace","path":"description","value":"new"}]`, true, []string{"ann", "bob"}, "new"},
		{"remove of the description", `[{"op":"remove","path":"description"}]`, true, []string{"ann", "bob"}, ""},
		{"the same displayName", `[{"op":"replace","value":{"displayName":"team","id":"team"}}]`, false, []string{"ann", "bob"}, "the team"},
		{"add then remove of one member", `[{"op":"add","path":"members","value":[{"value":"cy"}]},{"op":"remove","path":"members[value eq \"cy\"]"}]`, false, []string{"ann", "bob"}, "the team"},
		{"no operations", `[]`, false, []string{"ann", "bob"}, "the team"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newGroupWorld(t)
			w.team(t, "ann", "bob")
			changed, got, err := w.groups.Patch(w.ctx, "team", ops(t, c.ops))
			if err != nil {
				t.Fatal(err)
			}
			g := w.group(t, "team")
			if changed != c.changed || !reflect.DeepEqual(g.Members, c.members) && (len(g.Members) != 0 || len(c.members) != 0) || g.Description != c.desc {
				t.Errorf("changed %v, stored %v %q; want %v, %v %q", changed, g.Members, g.Description, c.changed, c.members, c.desc)
			}
			if !reflect.DeepEqual(got, groupResource(g, nil)) {
				t.Errorf("answered %s", asJSON(got))
			}
		})
	}

	w := newGroupWorld(t)
	w.team(t, "ann", "bob")
	before := w.group(t, "team")
	for name, c := range map[string]struct {
		ops      string
		status   int
		scimType string
	}{
		"an unknown path":              {`[{"op":"replace","path":"shoeSize","value":9}]`, http.StatusBadRequest, TypeInvalidPath},
		"an unknown member":            {`[{"op":"add","path":"members","value":[{"value":"ghost"}]}]`, http.StatusBadRequest, TypeInvalidValue},
		"a rename":                     {`[{"op":"replace","path":"displayName","value":"Team"}]`, http.StatusBadRequest, TypeMutability},
		"a rename by id":               {`[{"op":"replace","value":{"id":"other"}}]`, http.StatusBadRequest, TypeMutability},
		"a removed displayName":        {`[{"op":"remove","path":"displayName"}]`, http.StatusBadRequest, TypeMutability},
		"a member without a name":      {`[{"op":"add","path":"members[type eq \"User\"].display2","value":"x"}]`, http.StatusBadRequest, TypeInvalidValue},
		"a valid then an invalid":      {`[{"op":"remove","path":"members[value eq \"ann\"]"},{"op":"add","path":"members","value":[{"value":"ghost"}]}]`, http.StatusBadRequest, TypeInvalidValue},
		"a remove with no target":      {`[{"op":"remove"}]`, http.StatusBadRequest, TypeNoTarget},
		"a filter that selects nobody": {`[{"op":"replace","path":"members[value eq \"q\" or value eq \"r\"].type","value":"User"}]`, http.StatusBadRequest, TypeNoTarget},
	} {
		_, _, err := w.groups.Patch(w.ctx, "team", ops(t, c.ops))
		wantRefusal(t, name, err, c.status, c.scimType)
		if after := w.group(t, "team"); !reflect.DeepEqual(after, before) {
			t.Errorf("%s changed the group: %+v", name, after)
		}
	}
	if _, _, err := w.groups.Patch(w.ctx, "nobody", ops(t, `[{"op":"remove","path":"members"}]`)); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a PATCH of an unknown group: %v", err)
	}
}

// TestUnitSCIMGroupsListedMembers: setMembers is told the members each
// request lists, whether or not the request changes them (P22 ruling R11):
// a PUT lists its whole body, an add lists what it names even when the
// user is a member already, a remove lists nobody and a replace lists its
// whole value. A create does not go through setMembers.
func TestUnitSCIMGroupsListedMembers(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(w *groupWorld) error
		want memberWrite
	}{
		{
			"a PUT lists its whole body",
			func(w *groupWorld) error {
				_, err := w.groups.Replace(w.ctx, "team", body(t, `{"members":[{"value":"Bob"},{"value":"cy"}]}`))
				return err
			},
			memberWrite{Next: []string{"bob", "cy"}, Listed: []string{"bob", "cy"}},
		},
		{
			"a PUT without members lists nobody",
			func(w *groupWorld) error {
				_, err := w.groups.Replace(w.ctx, "team", body(t, `{"displayName":"team"}`))
				return err
			},
			memberWrite{},
		},
		{
			"an add of an existing member lists it, with nothing added",
			func(w *groupWorld) error {
				changed, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"add","path":"members","value":[{"value":"ANN"}]}]`))
				if changed {
					return errors.New("the add of a member stored something")
				}
				return err
			},
			memberWrite{Next: []string{"ann", "bob"}, Listed: []string{"ann"}},
		},
		{
			"an add of a new member lists it",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"Add","value":{"members":[{"value":"cy"}]}}]`))
				return err
			},
			memberWrite{Next: []string{"ann", "bob", "cy"}, Listed: []string{"cy"}},
		},
		{
			"a remove lists nobody",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"remove","path":"members[value eq \"ann\"]"}]`))
				return err
			},
			memberWrite{Next: []string{"bob"}},
		},
		{
			"a replace lists its whole value",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"replace","path":"members","value":[{"value":"ann"},{"value":"dee"}]}]`))
				return err
			},
			memberWrite{Next: []string{"ann", "dee"}, Listed: []string{"ann", "dee"}},
		},
		{
			"an add and a remove in one request",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t,
					`[{"op":"add","path":"members","value":[{"value":"bob"},{"value":"cy"}]},{"op":"remove","path":"members[value eq \"ann\"]"}]`))
				return err
			},
			memberWrite{Next: []string{"bob", "cy"}, Listed: []string{"bob", "cy"}},
		},
		{
			"a value path names its member",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"add","path":"members[value eq \"dee\"].type","value":"User"}]`))
				return err
			},
			memberWrite{Next: []string{"ann", "bob", "dee"}, Listed: []string{"dee"}},
		},
		{
			// The operation changes the members its filter selects and
			// names none itself.
			"an operation on selected members lists nobody",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t,
					`[{"op":"replace","path":"members[value eq \"ann\" or value eq \"zed\"].type","value":"User"}]`))
				return err
			},
			memberWrite{Next: []string{"ann", "bob"}},
		},
		{
			"a description alone lists nobody",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"replace","path":"description","value":"x"}]`))
				return err
			},
			memberWrite{Next: []string{"ann", "bob"}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newGroupWorld(t)
			w.team(t, "ann", "bob")
			if len(w.seen) != 0 {
				t.Fatalf("the create went through setMembers: %+v", w.seen)
			}
			if err := c.call(w); err != nil {
				t.Fatal(err)
			}
			if len(w.seen) != 1 || !sameNames(w.seen[0].Next, c.want.Next) || !sameNames(w.seen[0].Listed, c.want.Listed) {
				t.Errorf("setMembers was reached with %+v, want once with %+v", w.seen, c.want)
			}
			if g := w.group(t, "team"); !sameNames(g.Members, c.want.Next) {
				t.Errorf("stored members %v, want %v", g.Members, c.want.Next)
			}
		})
	}
}

// TestUnitSCIMGroupsReleaseListedMembers: a member a SCIM write lists stops
// being owned by any sign-in provider, whether or not the write changes
// the list; a member it does not list stays owned; and a write that fails
// releases nothing (P22 ruling R11, research 45 SR-38).
func TestUnitSCIMGroupsReleaseListedMembers(t *testing.T) {
	const saml, crowd = "saml:corp", "crowd:default"
	setup := func(t *testing.T) *groupWorld {
		t.Helper()
		w := newGroupWorld(t)
		w.team(t, "ann", "bob")
		for _, provider := range []string{saml, crowd} {
			for _, member := range []string{"ann", "bob"} {
				if err := w.db.Store.ExternalMemberships().Own(w.ctx, provider, member, "team"); err != nil {
					t.Fatal(err)
				}
			}
		}
		return w
	}
	owned := func(t *testing.T, w *groupWorld, user string) int {
		t.Helper()
		n := 0
		for _, provider := range []string{saml, crowd} {
			got, err := w.db.Store.ExternalMemberships().Owned(w.ctx, provider, user)
			if err != nil {
				t.Fatal(err)
			}
			n += len(got)
		}
		return n
	}
	for _, c := range []struct {
		name     string
		call     func(w *groupWorld) error
		ann, bob int
		members  []string
	}{
		{
			"a PUT with the same members releases all of them",
			func(w *groupWorld) error {
				_, err := w.groups.Replace(w.ctx, "team", body(t, `{"members":[{"value":"ann"},{"value":"BOB"}]}`))
				return err
			},
			0, 0,
			[]string{"ann", "bob"},
		},
		{
			"a PUT releases the member it keeps and removes the other",
			func(w *groupWorld) error {
				_, err := w.groups.Replace(w.ctx, "team", body(t, `{"members":[{"value":"ann"},{"value":"cy"}]}`))
				return err
			},
			0, 0,
			[]string{"ann", "cy"},
		},
		{
			"a PATCH add of an existing member releases that member alone",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"add","path":"members","value":[{"value":"ann"}]}]`))
				return err
			},
			0, 2,
			[]string{"ann", "bob"},
		},
		{
			"a PATCH remove lists nobody, so the member that stays is still the providers'",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"remove","path":"members[value eq \"ann\"]"}]`))
				return err
			},
			0, 2,
			[]string{"bob"},
		},
		{
			"a description change alone releases nobody",
			func(w *groupWorld) error {
				_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"replace","path":"description","value":"x"}]`))
				return err
			},
			2, 2,
			[]string{"ann", "bob"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := setup(t)
			if err := c.call(w); err != nil {
				t.Fatal(err)
			}
			if ann, bob := owned(t, w, "ann"), owned(t, w, "bob"); ann != c.ann || bob != c.bob {
				t.Errorf("records left: ann %d, bob %d; want %d, %d", ann, bob, c.ann, c.bob)
			}
			if got := w.group(t, "team").Members; !sameNames(got, c.members) {
				t.Errorf("members %v, want %v", got, c.members)
			}
		})
	}
	t.Run("a write that fails after the release releases nothing", func(t *testing.T) {
		w := setup(t)
		w.db.fail = "groups.addmembers"
		_, err := w.groups.Replace(w.ctx, "team", body(t, `{"members":[{"value":"ann"},{"value":"bob"},{"value":"cy"}]}`))
		w.db.fail = ""
		if !errors.Is(err, errBoom) {
			t.Fatalf("the PUT answered %v", err)
		}
		if ann, bob := owned(t, w, "ann"), owned(t, w, "bob"); ann != 2 || bob != 2 {
			t.Errorf("records left after a rolled-back write: ann %d, bob %d", ann, bob)
		}
	})
	t.Run("a release that fails stores nothing", func(t *testing.T) {
		w := setup(t)
		w.db.fail = "memberships.release"
		_, err := w.groups.Replace(w.ctx, "team", body(t, `{"members":[{"value":"cy"}]}`))
		w.db.fail = ""
		if !errors.Is(err, errBoom) {
			t.Fatalf("the PUT answered %v", err)
		}
		if got := w.group(t, "team").Members; !sameNames(got, []string{"ann", "bob"}) {
			t.Errorf("members %v after a refused write", got)
		}
	})
}

func sameNames(a, b []string) bool {
	return len(a) == len(b) && (len(a) == 0 || reflect.DeepEqual(a, b))
}

// TestUnitSCIMGroupsMemberBound: setMembers refuses a list over research 45
// SR-20's bound itself, before it is told to anyone or stored, whatever
// its caller checked.
func TestUnitSCIMGroupsMemberBound(t *testing.T) {
	w := newGroupWorld(t)
	w.team(t, "ann")
	next := make([]string, MaxMembers+1)
	for i := range next {
		next[i] = fmt.Sprintf("u%05d", i)
	}
	_, _, err := w.groups.setMembers(w.ctx, w.group(t, "team"), memberWrite{Next: next})
	wantRefusal(t, "over the bound", err, http.StatusRequestEntityTooLarge, "")
	if len(w.seen) != 0 || len(w.group(t, "team").Members) != 1 {
		t.Errorf("the refused list went on: %d writes seen, members %v", len(w.seen), w.group(t, "team").Members)
	}
}

// TestUnitSCIMGroupsWritesAreAtomic: a PUT that changes the description
// and the members stores the description first; when the member write then
// fails, neither is stored. The same holds for a PATCH and for a create.
func TestUnitSCIMGroupsWritesAreAtomic(t *testing.T) {
	w := newGroupWorld(t)
	w.team(t, "ann", "bob")
	before := w.group(t, "team")

	w.db.fail, w.db.groupUpdates = "groups.addmembers", 0
	_, err := w.groups.Replace(w.ctx, "team", body(t, `{"description":"changed","members":[{"value":"ann"},{"value":"cy"}]}`))
	if !errors.Is(err, errBoom) || w.db.groupUpdates != 1 {
		t.Fatalf("the PUT returned %v after %d group updates, want the store's error after the description was written", err, w.db.groupUpdates)
	}
	if after := w.group(t, "team"); !reflect.DeepEqual(after, before) {
		t.Errorf("half of the PUT was stored:\n got %+v\nwant %+v", after, before)
	}

	w.db.fail, w.db.groupUpdates = "groups.removemembers", 0
	_, _, err = w.groups.Patch(w.ctx, "team", ops(t,
		`[{"op":"replace","path":"description","value":"changed"},{"op":"replace","path":"members","value":[{"value":"cy"}]}]`))
	if !errors.Is(err, errBoom) || w.db.groupUpdates != 1 {
		t.Fatalf("the PATCH returned %v after %d group updates", err, w.db.groupUpdates)
	}
	if after := w.group(t, "team"); !reflect.DeepEqual(after, before) {
		t.Errorf("half of the PATCH was stored:\n got %+v\nwant %+v", after, before)
	}
	if u := w.stored(t, "cy"); !reflect.DeepEqual(u.Groups, []string{"joiners"}) {
		t.Errorf("cy kept a membership of the failed PATCH: %v", u.Groups)
	}
	w.db.fail = ""
}

// TestUnitSCIMGroupsDelete: a delete removes the group and its members'
// memberships; a repeat finds nothing.
func TestUnitSCIMGroupsDelete(t *testing.T) {
	w := newGroupWorld(t)
	w.team(t, "ann")
	if err := w.groups.Delete(w.ctx, "team"); err != nil {
		t.Fatal(err)
	}
	w.absent(t, "team")
	if u := w.stored(t, "ann"); !reflect.DeepEqual(u.Groups, []string{"joiners"}) {
		t.Errorf("ann's groups after the delete: %v", u.Groups)
	}
	if err := w.groups.Delete(w.ctx, "team"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repeated delete: %v", err)
	}
}

// TestUnitSCIMGroupsNeverGrantAdministrator: every write to a group with
// administrator privileges is refused with 403 and no scimType, whatever
// it would change (owner decision 46, P22 ruling R27), and an administrator
// is a member of an ordinary group like anyone (owner decision 49).
func TestUnitSCIMGroupsNeverGrantAdministrator(t *testing.T) {
	w := newGroupWorld(t)
	before := w.group(t, "bosses")
	writes := map[string]func() error{
		"a PUT": func() error {
			_, err := w.groups.Replace(w.ctx, "bosses", body(t, `{"members":[{"value":"ann"}]}`))
			return err
		},
		"a PUT that changes nothing": func() error {
			_, err := w.groups.Replace(w.ctx, "bosses", body(t, `{"displayName":"bosses","members":[{"value":"viagroup"}]}`))
			return err
		},
		"a member PATCH": func() error {
			_, _, err := w.groups.Patch(w.ctx, "bosses", ops(t, `[{"op":"add","path":"members","value":[{"value":"ann"}]}]`))
			return err
		},
		"a description PATCH": func() error {
			_, _, err := w.groups.Patch(w.ctx, "bosses", ops(t, `[{"op":"replace","path":"description","value":"x"}]`))
			return err
		},
		"a member removal": func() error {
			_, _, err := w.groups.Patch(w.ctx, "bosses", ops(t, `[{"op":"remove","path":"members[value eq \"viagroup\"]"}]`))
			return err
		},
		"a DELETE": func() error { return w.groups.Delete(w.ctx, "bosses") },
	}
	for name, call := range writes {
		wantRefusal(t, name, call(), http.StatusForbidden, "")
		if after := w.group(t, "bosses"); !reflect.DeepEqual(after, before) {
			t.Errorf("%s changed the group: %+v", name, after)
		}
	}
	if len(w.seen) != 0 {
		t.Errorf("a refused write reached setMembers: %+v", w.seen)
	}
	if u := w.stored(t, "ann"); !reflect.DeepEqual(u.Groups, []string{"joiners"}) {
		t.Errorf("ann's groups: %v", u.Groups)
	}

	// root is an administrator; an ordinary group takes and loses it.
	root := w.stored(t, "root")
	w.team(t, "root")
	if _, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"remove","path":"members[value eq \"root\"]"}]`)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.groups.Replace(w.ctx, "team", body(t, `{"members":[{"value":"root"},{"value":"admin"}]}`)); err != nil {
		t.Fatal(err)
	}
	if g := w.group(t, "team"); !reflect.DeepEqual(g.Members, []string{"admin", "root"}) {
		t.Errorf("team: %v", g.Members)
	}
	after := w.stored(t, "root")
	after.Groups = root.Groups
	if !reflect.DeepEqual(after, root) {
		t.Errorf("the administrator's record changed: %+v", after)
	}
}

// TestUnitSCIMGroupsRecheck: each write admits the caller again inside its
// transaction, for its own action, and a caller it refuses writes nothing.
func TestUnitSCIMGroupsRecheck(t *testing.T) {
	w := newGroupWorld(t)
	w.team(t, "ann")
	before := w.group(t, "team")
	writes := func(ctx context.Context) map[string]error {
		out := map[string]error{}
		_, out["create"] = w.groups.Create(ctx, body(t, `{"displayName":"late"}`))
		_, out["replace"] = w.groups.Replace(ctx, "team", body(t, `{"members":[]}`))
		_, _, out["patch"] = w.groups.Patch(ctx, "team", ops(t, `[{"op":"remove","path":"members"}]`))
		out["delete"] = w.groups.Delete(ctx, "team")
		return out
	}
	w.auth.CurrentFunc = func(context.Context, kernel.Principal) (kernel.Principal, error) {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	for name, err := range writes(w.ctx) {
		if !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("%s with a revoked credential: %v", name, err)
		}
	}
	w.auth.CurrentFunc = nil
	for name, err := range writes(kernel.WithPrincipal(t.Context(), scoped(t, "system:identities:r"))) {
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("%s with a read scope: %v", name, err)
		}
	}
	w.db.fail = "guard"
	for name, err := range writes(w.ctx) {
		if !errors.Is(err, errBoom) {
			t.Errorf("%s without the guard: %v", name, err)
		}
	}
	w.db.fail = ""
	if after := w.group(t, "team"); !reflect.DeepEqual(after, before) {
		t.Errorf("a refused write changed the group: %+v", after)
	}
	w.absent(t, "late")
	// A delete scope deletes and does nothing else.
	del := kernel.WithPrincipal(t.Context(), scoped(t, "system:identities:d"))
	if err := w.groups.Delete(del, "team"); err != nil {
		t.Errorf("a delete with the delete scope: %v", err)
	}
}

// TestUnitSCIMGroupsStoreFailures: a store error in any step of a write is
// returned as it is, not as a refusal, and the write is rolled back.
func TestUnitSCIMGroupsStoreFailures(t *testing.T) {
	w := newGroupWorld(t)
	w.team(t, "ann")
	before := w.group(t, "team")
	put := func() error {
		_, err := w.groups.Replace(w.ctx, "team", body(t, `{"description":"changed","members":[{"value":"bob"}]}`))
		return err
	}
	for name, c := range map[string]struct {
		fail    string
		failGet int
		call    func() error
	}{
		"the read before a PUT":  {"groups.get", 0, put},
		"the description":        {"groups.update", 0, put},
		"the members":            {"groups.addmembers", 0, put},
		"the release":            {"memberships.release", 0, put},
		"the read after a PUT":   {"", 5, put},
		"the read before a GET":  {"groups.get", 0, func() error { _, err := w.groups.Get(w.ctx, "team", nil); return err }},
		"the read before DELETE": {"groups.get", 0, func() error { return w.groups.Delete(w.ctx, "team") }},
		"the delete":             {"groups.delete", 0, func() error { return w.groups.Delete(w.ctx, "team") }},
		"the read before PATCH": {"groups.get", 0, func() error {
			_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"remove","path":"members"}]`))
			return err
		}},
		"the description of a PATCH": {"groups.update", 0, func() error {
			_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"replace","path":"description","value":"x"}]`))
			return err
		}},
		"the members of a PATCH": {"groups.removemembers", 0, func() error {
			_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"remove","path":"members"}]`))
			return err
		}},
		"the read after a PATCH": {"", 3, func() error {
			_, _, err := w.groups.Patch(w.ctx, "team", ops(t, `[{"op":"replace","path":"description","value":"x"}]`))
			return err
		}},
		"the create": {"groups.create", 0, func() error {
			_, err := w.groups.Create(w.ctx, body(t, `{"displayName":"fresh"}`))
			return err
		}},
		"the read after a create": {"", 1, func() error {
			_, err := w.groups.Create(w.ctx, body(t, `{"displayName":"fresh"}`))
			return err
		}},
	} {
		w.db.fail, w.db.groupGets, w.db.failGroupGet = c.fail, 0, c.failGet
		err := c.call()
		w.db.fail, w.db.failGroupGet = "", 0
		if !errors.Is(err, errBoom) {
			t.Errorf("%s: %v, want the store's error", name, err)
		}
		if after := w.group(t, "team"); !reflect.DeepEqual(after, before) {
			t.Errorf("%s left the group changed: %+v", name, after)
		}
		w.absent(t, "fresh")
	}
}
