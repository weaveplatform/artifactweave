package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const scimGroups = scimBase + "/Groups"

// scimGroupPath is the path of one group; a name may hold a space.
func scimGroupPath(name string) string { return scimGroups + "/" + url.PathEscape(name) }

// scimMembers is a members list of the user names.
func scimMembers(names ...string) string {
	list := make([]string, 0, len(names))
	for _, n := range names {
		list = append(list, fmt.Sprintf(`{"value":%q,"display":%q}`, n, n))
	}
	return "[" + strings.Join(list, ",") + "]"
}

// scimGroupBody is a create or replace body for the group name.
func scimGroupBody(name string, members ...string) string {
	return fmt.Sprintf(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":%q,"members":%s}`,
		name, scimMembers(members...))
}

func scimPatch(ops string) string {
	return `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + ops + `]}`
}

// newUsers creates plain users through the Access API.
func (w scimWorldT) newUsers(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
			fmt.Sprintf(`{"username":%q,"email":"%s@example.com","password":"Scim-member-pass-1"}`, name, name), http.StatusCreated)
	}
}

// newGroup creates a group through the Access API; extra is more members of
// the JSON body, such as `"auto_join":true`.
func (w scimWorldT) newGroup(t *testing.T, name, extra string, members ...string) {
	t.Helper()
	list, err := json.Marshal(append([]string{}, members...))
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"name":%q,"members":%s`, name, list)
	if extra != "" {
		body += "," + extra
	}
	ldapCall(t, w.h, http.MethodPost, "/access/api/v2/groups", w.admin, body+"}", http.StatusCreated)
}

func (w scimWorldT) storedGroup(t *testing.T, name string) accesstest.Group {
	t.Helper()
	g, err := w.rt.Store.Groups().Get(t.Context(), name)
	if err != nil {
		t.Fatalf("stored group %s: %v", name, err)
	}
	return g
}

func (w scimWorldT) noGroup(t *testing.T, name string) {
	t.Helper()
	if g, err := w.rt.Store.Groups().Get(t.Context(), name); err == nil {
		t.Errorf("group %s is stored: %+v", name, g)
	}
}

// groupView is the Access API's view of a group, as its raw body.
func (w scimWorldT) groupView(t *testing.T, name string) string {
	t.Helper()
	return ldapCall(t, w.h, http.MethodGet, "/access/api/v2/groups/"+url.PathEscape(name), w.admin, "", http.StatusOK)
}

// members asserts the stored member list of a group.
func (w scimWorldT) members(t *testing.T, what, group string, want ...string) {
	t.Helper()
	got := w.storedGroup(t, group).Members
	if len(got) != len(want) || (len(want) > 0 && !slices.Equal(got, want)) {
		t.Errorf("%s: members of %s are %v, want %v", what, group, got, want)
	}
}

// scimNoContent asserts the answer of a group PATCH or a DELETE: 204
// without a body (research 45 SR-15).
func scimNoContent(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("%s: %d with %d body bytes, want 204 and none: %s", what, rec.Code, rec.Body.Len(), rec.Body)
	}
}

// TestAccSCIMGroupsCreate: a token scoped system:identities:w creates a
// group without members and with two; it is internal, not auto-join and
// without administrator privileges (research 45 SR-15). A repeat answers
// 409 and changes nothing, and a member that names no user stores no group.
func TestAccSCIMGroupsCreate(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.newUsers(t, "ann", "bob")
		write := bearerAuth(w.tokens["w"])
		got := scimOK(t, w.h, http.MethodPost, scimGroups, write, `{"displayName":"empty"}`, http.StatusCreated)
		want := map[string]any{
			"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:Group"},
			"id":      "empty", "displayName": "empty", "meta": map[string]any{"resourceType": "Group"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("created without members\n got %v\nwant %v", got, want)
		}

		body := `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Team A","description":"first",` +
			`"externalId":"ext-1","members":` + scimMembers("ANN", "bob") + `}`
		got = scimOK(t, w.h, http.MethodPost, scimGroups, write, body, http.StatusCreated)
		want = map[string]any{
			"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:Group"},
			"id":      "Team A", "displayName": "Team A", "description": "first", "externalId": "ext-1",
			"members": []any{
				map[string]any{"value": "ann", "display": "ann"}, map[string]any{"value": "bob", "display": "bob"},
			},
			"meta": map[string]any{"resourceType": "Group"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("created with members\n got %v\nwant %v", got, want)
		}
		view := decodeObject(t, w.groupView(t, "Team A"))
		for field, value := range map[string]any{
			"name": "Team A", "description": "first", "external_id": "ext-1", "realm": "internal",
			"auto_join": false, "admin_privileges": false, "members": []any{"ann", "bob"},
		} {
			if !reflect.DeepEqual(view[field], value) {
				t.Errorf("Access view %s = %v, want %v", field, view[field], value)
			}
		}
		// The path names it with its space.
		if got := scimOK(t, w.h, http.MethodGet, scimGroupPath("Team A"), bearerAuth(w.tokens["r"]), "", http.StatusOK); got["id"] != "Team A" {
			t.Errorf("GET Team A: %v", got)
		}

		before := w.groupView(t, "Team A")
		rec := scimCall(t, w.h, http.MethodPost, scimGroups, write, scimGroupBody("Team A", "bob"))
		scimRefused(t, "a repeated create", rec, http.StatusConflict, "uniqueness")
		if after := w.groupView(t, "Team A"); after != before {
			t.Errorf("the refused create changed the group:\n%s\n%s", before, after)
		}

		rec = scimCall(t, w.h, http.MethodPost, scimGroups, write, scimGroupBody("ghosts", "ann", "nobody"))
		scimRefused(t, "an unknown member", rec, http.StatusBadRequest, "invalidValue")
		w.noGroup(t, "ghosts")
		rec = scimCall(t, w.h, http.MethodPost, scimGroups, write, `{"members":`+scimMembers("ann")+`}`)
		scimRefused(t, "no displayName", rec, http.StatusBadRequest, "invalidValue")
	})
}

// TestAccSCIMGroupsReadAndList: a group is read by its exact name and in
// the list; the equality filter finds the exact name and not another case;
// startIndex and count window the matches as research 45 SR-13 records
// while totalResults counts them all; excludedAttributes=members leaves
// the members out.
func TestAccSCIMGroupsReadAndList(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.newUsers(t, "ann")
		var all []string
		for i := 1; i <= 25; i++ {
			g := accesstest.Group{Name: fmt.Sprintf("g%02d", i), Realm: "internal"}
			if i == 1 {
				g.Members, g.Description, g.ExternalID = []string{"ann"}, "the first", "ext-01"
			}
			if err := w.rt.Store.Groups().Create(t.Context(), g); err != nil {
				t.Fatal(err)
			}
			all = append(all, g.Name)
		}
		read := bearerAuth(w.tokens["r"])

		one := scimOK(t, w.h, http.MethodGet, scimGroups+"/g01", read, "", http.StatusOK)
		want := map[string]any{
			"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:Group"},
			"id":      "g01", "displayName": "g01", "description": "the first", "externalId": "ext-01",
			"members": []any{map[string]any{"value": "ann", "display": "ann"}},
			"meta":    map[string]any{"resourceType": "Group"},
		}
		if !reflect.DeepEqual(one, want) {
			t.Errorf("GET g01\n got %v\nwant %v", one, want)
		}
		if _, has := scimOK(t, w.h, http.MethodGet, scimGroups+"/g01?excludedAttributes=members", read, "", http.StatusOK)["members"]; has {
			t.Error("excludedAttributes=members: the single read has a members member")
		}
		// A group name is exact: another case is another, unknown, group.
		scimRefused(t, "another case", scimCall(t, w.h, http.MethodGet, scimGroups+"/G01", read, ""), http.StatusNotFound, "")
		scimRefused(t, "unknown group", scimCall(t, w.h, http.MethodGet, scimGroups+"/nobody", read, ""), http.StatusNotFound, "")

		whole := scimOK(t, w.h, http.MethodGet, scimGroups, read, "", http.StatusOK)
		names := scimNames(t, whole)
		if whole["totalResults"] != float64(len(names)) || len(names) < 26 || whole["startIndex"] != float64(1) ||
			whole["itemsPerPage"] != float64(len(names)) || !slices.IsSorted(names) || !slices.Contains(names, "readers") ||
			!reflect.DeepEqual(whole["schemas"], []any{"urn:ietf:params:scim:api:messages:2.0:ListResponse"}) {
			t.Errorf("whole list: %d groups %v in %v", len(names), names, whole)
		}

		const seeded = "filter=displayName%20sw%20%22g%22"
		for _, c := range []struct {
			name, query        string
			total, start, size int
			ids                []string
			next               bool
		}{
			{"equality", `filter=displayName%20eq%20%22g07%22`, 1, 1, 1, []string{"g07"}, false},
			{"equality in another case", `filter=displayName%20eq%20%22G07%22`, 0, 1, 0, []string{}, false},
			{"equality on a name nobody has", `filter=displayName%20eq%20%22nobody%22`, 0, 1, 0, []string{}, false},
			// The runtime's readers group is auto-join, so ann is in it too.
			{"by a member", `filter=members.value%20eq%20%22ANN%22`, 2, 1, 2, []string{"g01", "readers"}, false},
			{"startIndex 0", seeded + "&startIndex=0", 25, 1, 25, all, false},
			{"startIndex 1", seeded + "&startIndex=1", 25, 1, 25, all, false},
			{"startIndex beyond the end", seeded + "&startIndex=26", 25, 26, 0, []string{}, false},
			{"count absent", seeded, 25, 1, 25, all, false},
			{"count 0", seeded + "&count=0", 25, 1, 0, []string{}, false},
			{"count 1", seeded + "&count=1", 25, 1, 1, all[:1], true},
			{"count above the maximum", seeded + "&count=5000", 25, 1, 25, all, false},
			{"a window in the middle", seeded + "&startIndex=6&count=10", 25, 6, 10, all[5:15], true},
			{"the last window", seeded + "&startIndex=21&count=10", 25, 21, 5, all[20:], false},
		} {
			rec := scimCall(t, w.h, http.MethodGet, scimGroups+"?"+c.query, read, "")
			if rec.Code != http.StatusOK {
				t.Errorf("%s: %d: %s", c.name, rec.Code, rec.Body)
				continue
			}
			list := decodeObject(t, rec.Body.String())
			if list["totalResults"] != float64(c.total) || list["startIndex"] != float64(c.start) || list["itemsPerPage"] != float64(c.size) ||
				!reflect.DeepEqual(scimNames(t, list), c.ids) {
				t.Errorf("%s: total %v, start %v, size %v, ids %v; want %d, %d, %d, %v",
					c.name, list["totalResults"], list["startIndex"], list["itemsPerPage"], scimNames(t, list), c.total, c.start, c.size, c.ids)
			}
			link := rec.Header().Get("Link")
			if (link != "") != c.next || (c.next && (!strings.Contains(link, `rel="next"`) || !strings.Contains(link, "filter="))) {
				t.Errorf("%s: Link %q, want a next link %v that keeps the filter", c.name, link, c.next)
			}
		}

		listed := scimOK(t, w.h, http.MethodGet, scimGroups+"?"+seeded+"&count=1", read, "", http.StatusOK)["Resources"].([]any)[0]
		if _, has := listed.(map[string]any)["members"]; !has {
			t.Errorf("the list leaves out g01's members unasked: %v", listed)
		}
		excluded := scimOK(t, w.h, http.MethodGet, scimGroups+"?"+seeded+"&excludedAttributes=members", read, "", http.StatusOK)
		for _, r := range excluded["Resources"].([]any) {
			if _, has := r.(map[string]any)["members"]; has {
				t.Errorf("excludedAttributes=members: a listed group has a members member: %v", r)
			}
		}
	})
}

// TestAccSCIMGroupsReplaceIsAuthoritative: a PUT, and a PATCH replace of
// members, leave the group with exactly the members sent (owner decision
// 42). A member an administrator added, one who joined automatically and
// one a sign-in provider's record owns are all removed, and that record
// goes with its membership.
func TestAccSCIMGroupsReplaceIsAuthoritative(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		for route, send := range map[string]func(group, member string) *httptest.ResponseRecorder{
			"put": func(group, member string) *httptest.ResponseRecorder {
				return scimCall(t, w.h, http.MethodPut, scimGroupPath(group), bearerAuth(w.tokens["w"]), scimGroupBody(group, member))
			},
			"patch": func(group, member string) *httptest.ResponseRecorder {
				return scimCall(t, w.h, http.MethodPatch, scimGroupPath(group), bearerAuth(w.tokens["w"]),
					scimPatch(`{"op":"replace","path":"members","value":`+scimMembers(member)+`}`))
			},
		} {
			t.Run(route, func(t *testing.T) {
				group := "auth-" + route
				a, b, c, d := "a-"+route, "b-"+route, "c-"+route, "d-"+route
				w.newUsers(t, a, c, d)
				// b joins because the group is auto-join when b is created;
				// a is added by an administrator; c's membership is recorded
				// as a sign-in provider's.
				w.newGroup(t, group, `"auto_join":true`)
				w.newUsers(t, b)
				ldapCall(t, w.h, http.MethodPatch, "/access/api/v2/groups/"+group+"/members", w.admin,
					fmt.Sprintf(`{"add":[%q,%q]}`, a, c), http.StatusOK)
				if err := w.rt.Store.ExternalMemberships().Own(t.Context(), "crowd", c, group); err != nil {
					t.Fatal(err)
				}
				w.members(t, "seeded", group, a, b, c)
				if owned, err := w.rt.Store.ExternalMemberships().Owned(t.Context(), "crowd", c); err != nil || !slices.Contains(owned, group) {
					t.Fatalf("the provider's record was not stored: %v, %v", owned, err)
				}

				rec := send(group, d)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
					t.Fatalf("the replace: %d: %s", rec.Code, rec.Body)
				}
				w.members(t, "after the replace", group, d)
				owned, err := w.rt.Store.ExternalMemberships().Owned(t.Context(), "crowd", c)
				if err != nil || slices.Contains(owned, group) {
					t.Errorf("the provider's record outlived the membership: %v, %v", owned, err)
				}
				for _, gone := range []string{a, b, c} {
					if groups := w.stored(t, gone).Groups; slices.Contains(groups, group) {
						t.Errorf("%s is still in %s: %v", gone, group, groups)
					}
				}
				// The group is still auto-join: the replace changes members only.
				if g := w.storedGroup(t, group); !g.AutoJoin {
					t.Errorf("the replace cleared auto-join: %+v", g)
				}
			})
		}
	})
}

// TestAccSCIMGroupsPatchMembers: each member form research 45 SR-17
// accepts. An add removes nobody, a remove takes exactly the named member,
// an add of a member and a remove of a non-member change nothing (SR-19),
// and every one answers 204 without a body (SR-15).
func TestAccSCIMGroupsPatchMembers(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.newUsers(t, "x", "y", "z")
		for i, c := range []struct {
			name, ops string
			want      []string
		}{
			{"add with a member list", `{"op":"add","path":"members","value":` + scimMembers("z") + `}`, []string{"x", "y", "z"}},
			{"Add capitalised and pathless", `{"op":"Add","value":{"members":` + scimMembers("Z") + `}}`, []string{"x", "y", "z"}},
			{"remove by a value filter", `{"op":"remove","path":"members[value eq \"x\"]"}`, []string{"y"}},
			{"remove with the members in value", `{"op":"Remove","path":"members","value":` + scimMembers("X") + `}`, []string{"y"}},
			{"add of an existing member", `{"op":"add","path":"members","value":` + scimMembers("x") + `}`, []string{"x", "y"}},
			{"remove of a non-member", `{"op":"remove","path":"members[value eq \"z\"]"}`, []string{"x", "y"}},
			{"remove of a user nobody is", `{"op":"remove","path":"members[value eq \"nobody\"]"}`, []string{"x", "y"}},
			{"replace of members", `{"op":"replace","path":"members","value":` + scimMembers("z") + `}`, []string{"z"}},
			{"several operations", `{"op":"add","path":"members","value":` + scimMembers("z") + `},{"op":"remove","path":"members[value eq \"y\"]"}`, []string{"x", "z"}},
		} {
			t.Run(c.name, func(t *testing.T) {
				group := fmt.Sprintf("patch-%d", i)
				w.newGroup(t, group, `"description":"kept"`, "x", "y")
				rec := scimCall(t, w.h, http.MethodPatch, scimGroupPath(group), bearerAuth(w.tokens["w"]), scimPatch(c.ops))
				scimNoContent(t, c.name, rec)
				w.members(t, c.name, group, c.want...)
				if g := w.storedGroup(t, group); g.Description != "kept" {
					t.Errorf("the member PATCH changed the description: %q", g.Description)
				}
				// A repeat answers as the first did.
				scimNoContent(t, c.name+", repeated", scimCall(t, w.h, http.MethodPatch, scimGroupPath(group), bearerAuth(w.tokens["w"]), scimPatch(c.ops)))
				w.members(t, c.name+", repeated", group, c.want...)
			})
		}
	})
}

// TestAccSCIMGroupsReplaceKeepsOtherFields: a PUT changes the members, and
// the description and externalId when it carries them (research 45 SR-15).
// Auto-join, the role flags and the realm stay; a PUT cannot rename.
func TestAccSCIMGroupsReplaceKeepsOtherFields(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.newUsers(t, "x", "y")
		w.newGroup(t, "kept", `"auto_join":true,"description":"as it was","external_id":"ext-0","watch_manager":true,"manage_resources":true`, "x")
		view := func() map[string]any {
			v := decodeObject(t, w.groupView(t, "kept"))
			delete(v, "members")
			return v
		}
		before := view()
		if before["auto_join"] != true || before["watch_manager"] != true || before["description"] != "as it was" {
			t.Fatalf("the seeded group: %v", before)
		}
		write := bearerAuth(w.tokens["w"])

		got := scimOK(t, w.h, http.MethodPut, scimGroupPath("kept"), write, scimGroupBody("kept", "y"), http.StatusOK)
		if !reflect.DeepEqual(got["members"], []any{map[string]any{"value": "y", "display": "y"}}) || got["description"] != "as it was" ||
			got["externalId"] != "ext-0" {
			t.Errorf("replaced: %v", got)
		}
		w.members(t, "the PUT", "kept", "y")
		if after := view(); !reflect.DeepEqual(after, before) {
			t.Errorf("a PUT of members changed more:\n got %v\nwant %v", after, before)
		}

		body := `{"displayName":"kept","description":"now this","externalId":"ext-1","members":` + scimMembers("y") + `}`
		scimOK(t, w.h, http.MethodPut, scimGroupPath("kept"), write, body, http.StatusOK)
		after := view()
		if after["description"] != "now this" || after["external_id"] != "ext-1" {
			t.Errorf("a PUT with a description: %v", after)
		}
		after["description"], after["external_id"] = before["description"], before["external_id"]
		if !reflect.DeepEqual(after, before) {
			t.Errorf("a PUT with a description changed more:\n got %v\nwant %v", after, before)
		}

		stored := w.storedGroup(t, "kept")
		rec := scimCall(t, w.h, http.MethodPut, scimGroupPath("kept"), write, scimGroupBody("Kept", "x"))
		scimRefused(t, "a rename", rec, http.StatusBadRequest, "mutability")
		if now := w.storedGroup(t, "kept"); !reflect.DeepEqual(now, stored) {
			t.Errorf("the refused rename changed the group: %+v", now)
		}
		w.noGroup(t, "Kept")
		rec = scimCall(t, w.h, http.MethodPut, scimGroupPath("nobody"), write, scimGroupBody("nobody"))
		scimRefused(t, "an unknown group", rec, http.StatusNotFound, "")
		w.noGroup(t, "nobody")
	})
}

// TestAccSCIMGroupsRefusals: a member that names no user, an invalid PATCH
// path, a malformed filter and one member more than research 45 SR-20
// allows are each refused with their status, and the group is unchanged.
func TestAccSCIMGroupsRefusals(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.newUsers(t, "x")
		w.newGroup(t, "firm", `"description":"kept"`, "x")
		before := w.storedGroup(t, "firm")
		write, path := bearerAuth(w.tokens["w"]), scimGroupPath("firm")
		tooMany := make([]string, 10001)
		for i := range tooMany {
			tooMany[i] = fmt.Sprintf("u%05d", i)
		}
		for _, c := range []struct {
			name, method, path, body string
			creds                    map[string]string
			status                   int
			scimType                 string
		}{
			{"a PUT with an unknown member", http.MethodPut, path, `{"description":"changed","members":` + scimMembers("x", "nobody") + `}`, write, 400, "invalidValue"},
			{"a PATCH add of an unknown member", http.MethodPatch, path, scimPatch(`{"op":"add","path":"members","value":` + scimMembers("nobody") + `}`), write, 400, "invalidValue"},
			{"a member without a value", http.MethodPut, path, `{"members":[{"display":"x"}]}`, write, 400, "invalidValue"},
			{"an invalid path", http.MethodPatch, path, scimPatch(`{"op":"replace","path":"shoeSize","value":9}`), write, 400, "invalidPath"},
			{"a malformed path", http.MethodPatch, path, scimPatch(`{"op":"remove","path":"members[value eq"}`), write, 400, "invalidPath"},
			{"a remove without a target", http.MethodPatch, path, scimPatch(`{"op":"remove"}`), write, 400, "noTarget"},
			{"a valid operation before an invalid one", http.MethodPatch, path, scimPatch(`{"op":"remove","path":"members"},{"op":"replace","path":"shoeSize","value":9}`), write, 400, "invalidPath"},
			{"a malformed filter", http.MethodGet, scimGroups + "?filter=displayName%20eq", "", bearerAuth(w.tokens["r"]), 400, "invalidFilter"},
			{"an unknown filter attribute", http.MethodGet, scimGroups + "?filter=shoeSize%20eq%209", "", bearerAuth(w.tokens["r"]), 400, "invalidFilter"},
			// Exactly the bound passes it and fails on who the members are,
			// so the 413 of one more is the bound's and not the body cap's.
			{"as many members as the bound, none a user", http.MethodPut, path, scimGroupBody("firm", tooMany[1:]...), write, 400, "invalidValue"},
			{"one member over the bound, by PUT", http.MethodPut, path, scimGroupBody("firm", tooMany...), write, 413, ""},
			{"one member over the bound, by PATCH", http.MethodPatch, path, scimPatch(`{"op":"replace","path":"members","value":` + scimMembers(tooMany...) + `}`), write, 413, ""},
			{"one member over the bound, by POST", http.MethodPost, scimGroups, scimGroupBody("huge", tooMany...), write, 413, ""},
		} {
			scimRefused(t, c.name, scimCall(t, w.h, c.method, c.path, c.creds, c.body), c.status, c.scimType)
			if after := w.storedGroup(t, "firm"); !reflect.DeepEqual(after, before) {
				t.Errorf("%s changed the group:\n%+v\n%+v", c.name, before, after)
			}
		}
		w.noGroup(t, "huge")
	})
}

// scimAdminGroup stores a group with administrator privileges and the
// member boss, who is thereby an effective administrator.
func (w scimWorldT) scimAdminGroup(t *testing.T, name string) {
	t.Helper()
	w.newGroup(t, name, `"admin_privileges":true,"description":"the bosses"`, "boss")
}

// TestAccSCIMGroupsNeverGrantAdministrator: no SCIM write makes a user an
// administrator. Every write to a group with administrator privileges is
// refused (owner decision 46, P22 ruling R27), no body sets the privilege,
// and a group given it while a request runs is refused inside the write's
// transaction.
func TestAccSCIMGroupsNeverGrantAdministrator(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.newUsers(t, "boss", "ann")
		w.scimAdminGroup(t, "bosses")
		before := w.groupView(t, "bosses")
		path := scimGroupPath("bosses")
		for _, c := range []struct {
			name, method, body string
			creds              map[string]string
		}{
			{"a PUT", http.MethodPut, scimGroupBody("bosses", "boss", "ann"), bearerAuth(w.tokens["w"])},
			{"a PUT of the same members", http.MethodPut, scimGroupBody("bosses", "boss"), bearerAuth(w.tokens["w"])},
			{"a PUT under another name", http.MethodPut, scimGroupBody("chiefs", "boss"), bearerAuth(w.tokens["w"])},
			{"a PATCH add", http.MethodPatch, scimPatch(`{"op":"add","path":"members","value":` + scimMembers("ann") + `}`), bearerAuth(w.tokens["w"])},
			{"a PATCH remove", http.MethodPatch, scimPatch(`{"op":"remove","path":"members[value eq \"boss\"]"}`), bearerAuth(w.tokens["w"])},
			{"a PATCH of the description alone", http.MethodPatch, scimPatch(`{"op":"replace","path":"description","value":"x"}`), bearerAuth(w.tokens["w"])},
			{"a DELETE", http.MethodDelete, "", bearerAuth(w.tokens["d"])},
			{"an administrator's PUT", http.MethodPut, scimGroupBody("bosses", "ann"), w.admin},
			{"an administrator's DELETE", http.MethodDelete, "", w.admin},
		} {
			scimRefused(t, c.name, scimCall(t, w.h, c.method, path, c.creds, c.body), http.StatusForbidden, "")
			if after := w.groupView(t, "bosses"); after != before {
				t.Errorf("%s changed the group:\n%s\n%s", c.name, before, after)
			}
		}
		// It is read like any group.
		if got := scimOK(t, w.h, http.MethodGet, path, bearerAuth(w.tokens["r"]), "", http.StatusOK); got["id"] != "bosses" {
			t.Errorf("GET bosses: %v", got)
		}
		effective := func(name string) any {
			return decodeObject(t, ldapCall(t, w.h, http.MethodGet, "/access/api/v2/users/"+name, w.admin, "", http.StatusOK))["effective_admin"]
		}
		if effective("ann") != false || effective("boss") != true {
			t.Errorf("effective_admin: ann %v, boss %v", effective("ann"), effective("boss"))
		}

		// No body sets the privilege, under either spelling.
		body := `{"displayName":"plain","adminPrivileges":true,"admin_privileges":true,"autoJoin":true,"auto_join":true,"members":` + scimMembers("ann") + `}`
		scimOK(t, w.h, http.MethodPost, scimGroups, bearerAuth(w.tokens["w"]), body, http.StatusCreated)
		if g := w.storedGroup(t, "plain"); g.AdminPrivileges || g.AutoJoin {
			t.Errorf("a body set a privilege: %+v", g)
		}
		scimOK(t, w.h, http.MethodPut, scimGroupPath("plain"), bearerAuth(w.tokens["w"]), body, http.StatusOK)
		scimNoContent(t, "a PATCH naming the privilege", scimCall(t, w.h, http.MethodPatch, scimGroupPath("plain"), bearerAuth(w.tokens["w"]),
			scimPatch(`{"op":"add","value":{"members":`+scimMembers("ann")+`}}`)))
		if g := w.storedGroup(t, "plain"); g.AdminPrivileges || g.AutoJoin {
			t.Errorf("a write set a privilege: %+v", g)
		}
		if effective("ann") != false {
			t.Error("ann became an effective administrator")
		}

		// Given the privilege between admission and the write: the
		// transaction's own read sees it and refuses. The refusal rolls the
		// change back with it, which shows it was made inside.
		for _, c := range []struct {
			method, body string
			creds        map[string]string
		}{
			{http.MethodPut, scimGroupBody("rising", "ann"), bearerAuth(w.tokens["w"])},
			{http.MethodPatch, scimPatch(`{"op":"add","path":"members","value":` + scimMembers("ann") + `}`), bearerAuth(w.tokens["w"])},
			{http.MethodDelete, "", bearerAuth(w.tokens["d"])},
		} {
			w.newGroup(t, "rising", "")
			stored := w.storedGroup(t, "rising")
			h, arm, fired := w.guarded(func(ctx context.Context, st harness.Store) error {
				g, err := st.Groups().Get(ctx, "rising")
				if err != nil {
					return err
				}
				g.AdminPrivileges = true
				return st.Groups().Update(ctx, g)
			})
			arm()
			scimRefused(t, c.method+" a group promoted meanwhile", scimCall(t, h, c.method, scimGroupPath("rising"), c.creds, c.body), http.StatusForbidden, "")
			if fired() != 1 {
				t.Fatalf("%s: the promotion ran %d times, want once", c.method, fired())
			}
			if after := w.storedGroup(t, "rising"); !reflect.DeepEqual(after, stored) {
				t.Errorf("%s: the refused write left\n%+v, want\n%+v", c.method, after, stored)
			}
			if effective("ann") != false {
				t.Errorf("%s: ann became an effective administrator", c.method)
			}
			// Unarmed, the same request through the same router succeeds.
			if rec := scimCall(t, h, c.method, scimGroupPath("rising"), c.creds, c.body); rec.Code/100 != 2 {
				t.Errorf("%s without the promotion: %d: %s", c.method, rec.Code, rec.Body)
			}
			if c.method != http.MethodDelete {
				ldapCall(t, w.h, http.MethodDelete, "/access/api/v2/groups/rising", w.admin, "", http.StatusNoContent)
			}
		}
	})
}

// TestAccSCIMGroupsAdministratorMember: an administrator is a member of an
// ordinary group like anyone (owner decision 49): SCIM adds and removes
// it, and nothing of the administrator's own record changes but its groups.
func TestAccSCIMGroupsAdministratorMember(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
			`{"username":"root2","email":"root2@example.com","password":"Scim-root2-pass-1","admin":true}`, http.StatusCreated)
		w.newUsers(t, "ann")
		w.newGroup(t, "team", "", "ann")
		record := func() map[string]any {
			v := decodeObject(t, ldapCall(t, w.h, http.MethodGet, "/access/api/v2/users/root2", w.admin, "", http.StatusOK))
			delete(v, "groups")
			return v
		}
		before := record()
		if before["admin"] != true {
			t.Fatalf("root2 is no administrator: %v", before)
		}
		write, path := bearerAuth(w.tokens["w"]), scimGroupPath("team")
		unchanged := func(what string) {
			t.Helper()
			if after := record(); !reflect.DeepEqual(after, before) {
				t.Errorf("%s changed the administrator's record:\n got %v\nwant %v", what, after, before)
			}
		}

		scimOK(t, w.h, http.MethodPut, path, write, scimGroupBody("team", "ann", "root2"), http.StatusOK)
		w.members(t, "the PUT", "team", "ann", "root2")
		unchanged("the PUT")
		scimNoContent(t, "the remove", scimCall(t, w.h, http.MethodPatch, path, write, scimPatch(`{"op":"remove","path":"members[value eq \"root2\"]"}`)))
		w.members(t, "the remove", "team", "ann")
		unchanged("the remove")
		scimNoContent(t, "the add", scimCall(t, w.h, http.MethodPatch, path, write, scimPatch(`{"op":"add","path":"members","value":`+scimMembers("root2")+`}`)))
		w.members(t, "the add", "team", "ann", "root2")
		unchanged("the add")
		if groups := w.stored(t, "root2").Groups; !slices.Contains(groups, "team") {
			t.Errorf("root2's groups: %v", groups)
		}
		scimNoContent(t, "the last remove", scimCall(t, w.h, http.MethodPatch, path, write, scimPatch(`{"op":"remove","path":"members","value":`+scimMembers("root2")+`}`)))
		w.members(t, "the last remove", "team", "ann")
		unchanged("the last remove")
	})
}

// TestAccSCIMGroupsDelete: a delete removes the group with its members'
// memberships, its membership of a project and its grants in every
// permission (P22 ruling R3), and a repeat answers 404.
func TestAccSCIMGroupsDelete(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		ctx := t.Context()
		w.newUsers(t, "ann")
		w.newGroup(t, "leaving", "", "ann")
		ldapCall(t, w.h, http.MethodPut, "/access/api/v1/projects/alpha/groups/leaving", w.admin, `{"roles":["Viewer"]}`, http.StatusOK)
		if err := w.rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "scim-libs", Class: repo.Local})); err != nil {
			t.Fatal(err)
		}
		if err := w.rt.Store.Permissions().Create(ctx, accesstest.Permission{
			Name: "leaving-read",
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Groups: map[string]api.Actions{"leaving": api.ActionRead, "readers": api.ActionRead}},
				Targets: map[string]accesstest.Target{"scim-libs": {Include: []string{"**"}}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		projectGroups := func() string {
			return ldapCall(t, w.h, http.MethodGet, "/access/api/v1/projects/alpha/groups", w.admin, "", http.StatusOK)
		}
		grants := func() map[string]api.Actions {
			p, err := w.rt.Store.Permissions().Get(ctx, "leaving-read")
			if err != nil {
				t.Fatal(err)
			}
			return p.Resources[api.ResourceArtifact].Actions.Groups
		}
		if !strings.Contains(projectGroups(), "leaving") || grants()["leaving"] == 0 || !slices.Contains(w.stored(t, "ann").Groups, "leaving") {
			t.Fatalf("the fixture is incomplete: %s, %v, %v", projectGroups(), grants(), w.stored(t, "ann").Groups)
		}

		del := bearerAuth(w.tokens["d"])
		scimNoContent(t, "DELETE", scimCall(t, w.h, http.MethodDelete, scimGroupPath("leaving"), del, ""))
		w.noGroup(t, "leaving")
		if groups := w.stored(t, "ann").Groups; slices.Contains(groups, "leaving") {
			t.Errorf("the member still lists the group: %v", groups)
		}
		if strings.Contains(projectGroups(), "leaving") {
			t.Errorf("the project still lists the group: %s", projectGroups())
		}
		if g := grants(); len(g) != 1 || g["readers"] == 0 {
			t.Errorf("the permission's group grants are %v, want readers alone", g)
		}
		scimRefused(t, "repeat", scimCall(t, w.h, http.MethodDelete, scimGroupPath("leaving"), del, ""), http.StatusNotFound, "")
		scimRefused(t, "read", scimCall(t, w.h, http.MethodGet, scimGroupPath("leaving"), bearerAuth(w.tokens["r"]), ""), http.StatusNotFound, "")
	})
}

// TestAccSCIMGroupsAuthorization: each of the six operations admits an
// administrator and a token of its own action on the identities area, and
// nobody else (research 45 SR-02). A refused caller is refused before the
// name is looked up.
func TestAccSCIMGroupsAuthorization(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.newUsers(t, "ann")
		seq := 0
		fresh := func() string {
			seq++
			name := fmt.Sprintf("az%03d", seq)
			w.newGroup(t, name, "")
			return name
		}
		routes := []struct {
			method, scope string
			collection    bool
			body          func(name string) string
			ok            int
		}{
			{http.MethodGet, "r", true, nil, http.StatusOK},
			{http.MethodPost, "w", true, func(name string) string { return scimGroupBody(name, "ann") }, http.StatusCreated},
			{http.MethodGet, "r", false, nil, http.StatusOK},
			{http.MethodPut, "w", false, func(name string) string { return scimGroupBody(name, "ann") }, http.StatusOK},
			{http.MethodPatch, "w", false, func(string) string {
				return scimPatch(`{"op":"add","path":"members","value":` + scimMembers("ann") + `}`)
			}, http.StatusNoContent},
			{http.MethodDelete, "d", false, nil, http.StatusNoContent},
		}
		for _, r := range routes {
			request := func(creds map[string]string, name string) *httptest.ResponseRecorder {
				path, body := scimGroups, ""
				if !r.collection {
					path = scimGroupPath(name)
				}
				if r.body != nil {
					body = r.body(name)
				}
				return scimCall(t, w.h, r.method, path, creds, body)
			}
			what := r.method + " /Groups"
			if !r.collection {
				what += "/{groupName}"
			}
			for caller, creds := range map[string]map[string]string{"administrator": w.admin, "its token": bearerAuth(w.tokens[r.scope])} {
				name := fresh()
				if r.method == http.MethodPost {
					name = "new-" + name
				}
				if rec := request(creds, name); rec.Code != r.ok {
					t.Errorf("%s as %s: %d, want %d: %s", what, caller, rec.Code, r.ok, rec.Body)
				}
				switch r.method {
				case http.MethodPost, http.MethodPut, http.MethodPatch:
					w.members(t, what+" as "+caller, name, "ann")
				case http.MethodDelete:
					w.noGroup(t, name)
				}
			}
			refused := map[string]map[string]string{"a user without the scope": basic("dev", scimDevPassword), "a project token": bearerAuth(w.tokens["project"])}
			for _, other := range []string{"r", "w", "d"} {
				if other != r.scope {
					refused["a token scoped "+other] = bearerAuth(w.tokens[other])
				}
			}
			refused["nobody"] = nil
			for caller, creds := range refused {
				status := http.StatusForbidden
				if creds == nil {
					status = http.StatusUnauthorized
				}
				name := fresh()
				before := w.storedGroup(t, name)
				target := name
				if r.method == http.MethodPost {
					target = "new-" + name
				}
				scimRefused(t, what+" as "+caller, request(creds, target), status, "")
				if after := w.storedGroup(t, name); !reflect.DeepEqual(after, before) {
					t.Errorf("%s as %s changed the group", what, caller)
				}
				w.noGroup(t, "new-"+name)
				if !r.collection {
					// The same answer for a name nobody has: the refusal
					// comes before the lookup.
					scimRefused(t, what+" as "+caller+" on an unknown name", request(creds, "nobody-here"), status, "")
				}
			}
		}
	})
}
