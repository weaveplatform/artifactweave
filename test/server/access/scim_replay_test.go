package access_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// scimStored is the stored users and groups of the given names as one
// comparable text: every field of each record, or that it is absent. It is
// read through the store and not through SCIM's GET, which shows a part of
// a user and would hide a second row.
func scimStored(t *testing.T, rt *harness.Runtime, users, groups []string) string {
	t.Helper()
	state := map[string]any{}
	record := func(key string, v any, extra map[string]any, err error) {
		t.Helper()
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			state[key] = "absent"
		case err != nil:
			t.Fatalf("read %s: %v", key, err)
		default:
			state[key] = map[string]any{"record": v, "also": extra}
		}
	}
	for _, name := range users {
		u, err := rt.Store.Users().Get(t.Context(), name)
		// The hash has no JSON form, so its length stands for it.
		record("user "+name, u, map[string]any{"hash": len(u.PasswordHash)}, err)
	}
	for _, name := range groups {
		g, err := rt.Store.Groups().Get(t.Context(), name)
		record("group "+name, g, nil, err)
	}
	out, err := json.MarshalIndent(state, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// replayRequest is one SCIM request and what research 45, "Replay,
// concurrency and conflicts", says of sending it three times.
type replayRequest struct {
	method, path, body string
	// again is the body of the second and third send when it is not the
	// first one's.
	again string
	creds map[string]string
	// first and repeat are the documented statuses of the first send and of
	// each later one.
	first, repeat int
	// noop is set when the first send must change nothing either.
	noop bool
	// users and groups name the stored records every send is compared on.
	users, groups []string
	// holds checks what every send must leave stored.
	holds func(t *testing.T, what string)
}

// replay sends r three times. The stored state after the second and the
// third send must be the state after the first, and each status the
// documented one. A refused send, and one marked noop, must also leave the
// state it found.
func (w scimWorldT) replay(t *testing.T, r replayRequest) {
	t.Helper()
	before := scimStored(t, w.rt, r.users, r.groups)
	var first string
	for n, what := range []string{"the first send", "the second send", "the third send"} {
		body, want := r.body, r.first
		if n > 0 {
			want = r.repeat
			if r.again != "" {
				body = r.again
			}
		}
		rec := scimCall(t, w.h, r.method, r.path, r.creds, body)
		if rec.Code != want {
			t.Fatalf("%s of %s %s answered %d, want %d: %s", what, r.method, r.path, rec.Code, want, rec.Body)
		}
		switch want {
		case http.StatusConflict:
			scimRefused(t, what, rec, want, "uniqueness")
		case http.StatusNotFound:
			scimRefused(t, what, rec, want, "")
		}
		got := scimStored(t, w.rt, r.users, r.groups)
		if n == 0 {
			first = got
			if (want >= http.StatusBadRequest || r.noop) && got != before {
				t.Fatalf("%s of %s %s changed the stored state:\n%s\nbefore it:\n%s", what, r.method, r.path, got, before)
			}
		}
		if got != first {
			t.Fatalf("%s of %s %s left another state than the first:\n%s\nafter the first:\n%s", what, r.method, r.path, got, first)
		}
		if r.holds != nil {
			r.holds(t, what)
		}
	}
}

// memberSet requires that group holds exactly want, in any order.
func (w scimWorldT) memberSet(t *testing.T, what, group string, want ...string) {
	t.Helper()
	got := slices.Clone(w.storedGroup(t, group).Members)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: the members of %s are %v, want %v", what, group, got, want)
	}
}

// summaries is how many users the summary listing returns for name. The
// listing reads the table and not one row by its key, so it would show a
// second row of the name.
func scimSummaries(t *testing.T, rt *harness.Runtime, name string) int {
	t.Helper()
	var f accesstest.UserFilter
	f.NameContains = name
	rows, _, err := rt.Store.Users().ListSummaries(t.Context(), f, kernel.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// provisionUser creates name through SCIM, as a provisioning client does.
func (w scimWorldT) provisionUser(t *testing.T, name string) {
	t.Helper()
	scimOK(t, w.h, http.MethodPost, scimUsers, w.admin, scimUserBody(name, name+"@scim.example"), http.StatusCreated)
}

// provisionGroup creates name through SCIM with members.
func (w scimWorldT) provisionGroup(t *testing.T, name string, members ...string) {
	t.Helper()
	scimOK(t, w.h, http.MethodPost, scimGroups, w.admin, scimGroupBody(name, members...), http.StatusCreated)
}

func scimUserPath(name string) string { return scimUsers + "/" + name }

// scimReplayCases are the sixteen replay cases. Each prepares its own
// records under its own names, so one case runs alone.
func scimReplayCases(w scimWorldT) []struct {
	name string
	run  func(t *testing.T) []replayRequest
} {
	write, remove := bearerAuth(w.tokens["w"]), bearerAuth(w.tokens["d"])
	op := func(ops string) string { return scimPatch(ops) }
	return []struct {
		name string
		run  func(t *testing.T) []replayRequest
	}{
		{"create-user", func(t *testing.T) []replayRequest {
			const name = "rp-create-user"
			return []replayRequest{{
				method: http.MethodPost, path: scimUsers, body: scimUserBody(name, name+"@scim.example"), creds: write,
				first: http.StatusCreated, repeat: http.StatusConflict,
				users: []string{name}, groups: []string{"readers"},
				// The compared state holds the creation time and the
				// groups; a 409 that wrote either fails there.
				holds: func(t *testing.T, what string) {
					u := w.stored(t, name)
					if !u.SignInPending || u.Created.IsZero() || !slices.Contains(u.Groups, "readers") || scimSummaries(t, w.rt, name) != 1 {
						t.Fatalf("%s: the user is %+v in %d rows", what, u, scimSummaries(t, w.rt, name))
					}
				},
			}}
		}},
		{"create-user-other-case", func(t *testing.T) []replayRequest {
			const name, other = "rp-other-case", "RP-Other-CASE"
			return []replayRequest{{
				method: http.MethodPost, path: scimUsers, body: scimUserBody(name, name+"@scim.example"), creds: write,
				again: scimUserBody(other, "another@scim.example"),
				first: http.StatusCreated, repeat: http.StatusConflict,
				users: []string{name, other}, groups: []string{"readers"},
				holds: func(t *testing.T, what string) {
					if u := w.stored(t, name); u.Email != name+"@scim.example" || !u.SignInPending || scimSummaries(t, w.rt, name) != 1 {
						t.Fatalf("%s: the user is %+v in %d rows", what, u, scimSummaries(t, w.rt, name))
					}
				},
			}}
		}},
		{"create-group", func(t *testing.T) []replayRequest {
			const name, member = "rp-create-group", "rp-create-group-member"
			w.newUsers(t, member)
			return []replayRequest{{
				method: http.MethodPost, path: scimGroups, body: scimGroupBody(name, member), creds: write,
				first: http.StatusCreated, repeat: http.StatusConflict,
				users: []string{member}, groups: []string{name},
				holds: func(t *testing.T, what string) { w.memberSet(t, what, name, member) },
			}}
		}},
		{"create-user-after-sign-in", func(t *testing.T) []replayRequest {
			const name = "rp-signed-in"
			w.provisionUser(t, name)
			// The first sign-in through the designated provider clears
			// the mark; here the store does.
			u := w.stored(t, name)
			u.SignInPending = false
			if err := w.rt.Store.Users().Update(t.Context(), u); err != nil {
				t.Fatal(err)
			}
			return []replayRequest{{
				method: http.MethodPost, path: scimUsers, body: scimUserBody(name, name+"@scim.example"), creds: write,
				first: http.StatusConflict, repeat: http.StatusConflict,
				users: []string{name}, groups: []string{"readers"},
				holds: func(t *testing.T, what string) {
					if w.stored(t, name).SignInPending {
						t.Fatalf("%s: a repeated create marked a signed-in user pending again", what)
					}
				},
			}}
		}},
		{"replace-user", func(t *testing.T) []replayRequest {
			const name = "rp-replace-user"
			w.provisionUser(t, name)
			return []replayRequest{{
				method: http.MethodPut, path: scimUserPath(name), body: scimUserBody(name, "replaced@scim.example"), creds: write,
				first: http.StatusOK, repeat: http.StatusOK,
				users: []string{name},
				holds: func(t *testing.T, what string) {
					if u := w.stored(t, name); u.Email != "replaced@scim.example" || u.Status != accesstest.UserEnabled || !u.SignInPending {
						t.Fatalf("%s: the user is %+v", what, u)
					}
				},
			}}
		}},
		{"replace-group", func(t *testing.T) []replayRequest {
			const name, member = "rp-replace-group", "rp-replace-group-member"
			w.newUsers(t, member)
			w.provisionGroup(t, name, member)
			return []replayRequest{{
				method: http.MethodPut, path: scimGroupPath(name), body: scimGroupBody(name, member), creds: write,
				first: http.StatusOK, repeat: http.StatusOK, noop: true,
				users: []string{member}, groups: []string{name},
				holds: func(t *testing.T, what string) { w.memberSet(t, what, name, member) },
			}}
		}},
		{"replace-group-members", func(t *testing.T) []replayRequest {
			const name, a, b, c = "rp-replace-members", "rp-replace-members-a", "rp-replace-members-b", "rp-replace-members-c"
			w.newUsers(t, a, b, c)
			w.provisionGroup(t, name, a, b)
			return []replayRequest{{
				method: http.MethodPut, path: scimGroupPath(name), body: scimGroupBody(name, b, c), creds: write,
				first: http.StatusOK, repeat: http.StatusOK,
				users: []string{a, b, c}, groups: []string{name},
				holds: func(t *testing.T, what string) { w.memberSet(t, what, name, b, c) },
			}}
		}},
		{"patch-user-attributes", func(t *testing.T) []replayRequest {
			const name = "rp-patch-attributes"
			w.provisionUser(t, name)
			return []replayRequest{{
				method: http.MethodPatch, path: scimUserPath(name), creds: write,
				body:  op(`{"op":"replace","path":"emails[type eq \"work\"].value","value":"patched@scim.example"}`),
				first: http.StatusOK, repeat: http.StatusOK,
				users: []string{name},
				holds: func(t *testing.T, what string) {
					if u := w.stored(t, name); u.Email != "patched@scim.example" || u.Status != accesstest.UserEnabled {
						t.Fatalf("%s: the user is %+v", what, u)
					}
				},
			}}
		}},
		{"patch-user-deactivate", func(t *testing.T) []replayRequest {
			const name = "rp-deactivate"
			w.provisionUser(t, name)
			return []replayRequest{{
				method: http.MethodPatch, path: scimUserPath(name), body: scimDeactivate, creds: write,
				first: http.StatusOK, repeat: http.StatusOK,
				users: []string{name}, groups: []string{"readers"},
				holds: func(t *testing.T, what string) {
					if u := w.stored(t, name); u.Status != accesstest.UserDisabled {
						t.Fatalf("%s: the user is %s", what, u.Status)
					}
				},
			}}
		}},
		// P22 owner decision 50: active true enables a disabled user, and
		// on an enabled or a locked one it changes nothing. The repeats of
		// the first request are the enabled case.
		{"patch-user-reactivate", func(t *testing.T) []replayRequest {
			const disabled, locked = "rp-reactivate", "rp-reactivate-locked"
			w.seedUser(t, accesstest.User{Name: disabled, Status: accesstest.UserDisabled})
			w.seedUser(t, accesstest.User{Name: locked, Status: accesstest.UserLocked})
			status := func(name string, want accesstest.User) func(t *testing.T, what string) {
				return func(t *testing.T, what string) {
					if got := w.stored(t, name).Status; got != want.Status {
						t.Fatalf("%s: %s is %s, want %s", what, name, got, want.Status)
					}
				}
			}
			return []replayRequest{
				{
					method: http.MethodPatch, path: scimUserPath(disabled), body: scimActivate, creds: write,
					first: http.StatusOK, repeat: http.StatusOK,
					users: []string{disabled}, holds: status(disabled, accesstest.User{Status: accesstest.UserEnabled}),
				},
				{
					method: http.MethodPatch, path: scimUserPath(locked), body: scimActivate, creds: write,
					first: http.StatusOK, repeat: http.StatusOK, noop: true,
					users: []string{locked}, holds: status(locked, accesstest.User{Status: accesstest.UserLocked}),
				},
			}
		}},
		// P22 owner decision 49: an administrator may be a member SCIM
		// adds to an ordinary group.
		{"patch-group-add-member", func(t *testing.T) []replayRequest {
			const name, member = "rp-add-member", "rp-add-member-user"
			w.newUsers(t, member)
			w.provisionGroup(t, name)
			return []replayRequest{{
				method: http.MethodPatch, path: scimGroupPath(name), creds: write,
				body:  op(`{"op":"add","path":"members","value":` + scimMembers(member, "admin") + `}`),
				first: http.StatusNoContent, repeat: http.StatusNoContent,
				users: []string{member, "admin"}, groups: []string{name},
				holds: func(t *testing.T, what string) { w.memberSet(t, what, name, member, "admin") },
			}}
		}},
		{"patch-group-remove-member", func(t *testing.T) []replayRequest {
			const name, a, b = "rp-remove-member", "rp-remove-member-a", "rp-remove-member-b"
			w.newUsers(t, a, b)
			w.provisionGroup(t, name, a, b)
			return []replayRequest{{
				method: http.MethodPatch, path: scimGroupPath(name), creds: write,
				body:  op(`{"op":"remove","path":"members[value eq \"` + a + `\"]"}`),
				first: http.StatusNoContent, repeat: http.StatusNoContent,
				users: []string{a, b}, groups: []string{name},
				holds: func(t *testing.T, what string) { w.memberSet(t, what, name, b) },
			}}
		}},
		{"patch-group-replace-members", func(t *testing.T) []replayRequest {
			const name, a, b, c = "rp-patch-replace", "rp-patch-replace-a", "rp-patch-replace-b", "rp-patch-replace-c"
			w.newUsers(t, a, b, c)
			w.provisionGroup(t, name, a, b)
			return []replayRequest{{
				method: http.MethodPatch, path: scimGroupPath(name), creds: write,
				body:  op(`{"op":"replace","path":"members","value":` + scimMembers(c) + `}`),
				first: http.StatusNoContent, repeat: http.StatusNoContent,
				users: []string{a, b, c}, groups: []string{name},
				holds: func(t *testing.T, what string) { w.memberSet(t, what, name, c) },
			}}
		}},
		{"patch-group-mixed", func(t *testing.T) []replayRequest {
			const name, a, b, c = "rp-mixed", "rp-mixed-a", "rp-mixed-b", "rp-mixed-c"
			w.newUsers(t, a, b, c)
			w.provisionGroup(t, name, a, b)
			return []replayRequest{{
				method: http.MethodPatch, path: scimGroupPath(name), creds: write,
				body: op(`{"op":"add","path":"members","value":` + scimMembers(c) + `},` +
					`{"op":"remove","path":"members[value eq \"` + a + `\"]"}`),
				first: http.StatusNoContent, repeat: http.StatusNoContent,
				users: []string{a, b, c}, groups: []string{name},
				holds: func(t *testing.T, what string) { w.memberSet(t, what, name, b, c) },
			}}
		}},
		{"delete-user", func(t *testing.T) []replayRequest {
			const name, group = "rp-delete-user", "rp-delete-user-group"
			w.provisionUser(t, name)
			w.provisionGroup(t, group, name)
			return []replayRequest{{
				method: http.MethodDelete, path: scimUserPath(name), creds: remove,
				first: http.StatusNoContent, repeat: http.StatusNotFound,
				users: []string{name}, groups: []string{group, "readers"},
				holds: func(t *testing.T, what string) {
					w.absent(t, name)
					w.memberSet(t, what, group)
					if slices.Contains(w.storedGroup(t, "readers").Members, name) {
						t.Fatalf("%s: readers still lists the deleted user", what)
					}
				},
			}}
		}},
		{"delete-group", func(t *testing.T) []replayRequest {
			const name, member = "rp-delete-group", "rp-delete-group-member"
			w.newUsers(t, member)
			w.provisionGroup(t, name, member)
			return []replayRequest{{
				method: http.MethodDelete, path: scimGroupPath(name), creds: remove,
				first: http.StatusNoContent, repeat: http.StatusNotFound,
				users: []string{member}, groups: []string{name},
				holds: func(t *testing.T, what string) {
					w.noGroup(t, name)
					if slices.Contains(w.stored(t, member).Groups, name) {
						t.Fatalf("%s: the member still lists the deleted group", what)
					}
				},
			}}
		}},
	}
}

// TestAccSCIMReplay: each SCIM write sent three times leaves, after the
// second and the third send, the users, groups and members the first left,
// and answers the status research 45 documents for a repeat (SR-19; "Replay,
// concurrency and conflicts"). A natural operation promises the state, not
// the same status: a repeated create answers 409 and a repeated delete 404.
func TestAccSCIMReplay(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		for _, c := range scimReplayCases(w) {
			t.Run(c.name, func(t *testing.T) {
				for _, r := range c.run(t) {
					w.replay(t, r)
				}
			})
		}
	})
}

// TestAccSCIMPatchAppliesAllOrNothing: a PATCH whose second operation is
// refused stores nothing of its first, for a group and for a user, and the
// corrected request then succeeds (research 45, SR-57).
func TestAccSCIMPatchAppliesAllOrNothing(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		write := bearerAuth(w.tokens["w"])
		refused := func(what, path, ops, scimType string, users, groups []string) {
			t.Helper()
			before := scimStored(t, w.rt, users, groups)
			scimRefused(t, what, scimCall(t, w.h, http.MethodPatch, path, write, scimPatch(ops)), http.StatusBadRequest, scimType)
			if after := scimStored(t, w.rt, users, groups); after != before {
				t.Fatalf("%s changed the stored state:\n%s\nbefore it:\n%s", what, after, before)
			}
		}

		const group, a, b, ghost = "aon-group", "aon-a", "aon-b", "aon-ghost"
		w.newUsers(t, a, b)
		w.provisionGroup(t, group, a)
		add := `{"op":"add","path":"members","value":` + scimMembers(b) + `}`
		refused("a group PATCH whose second member names no user", scimGroupPath(group),
			add+`,{"op":"add","path":"members","value":`+scimMembers(ghost)+`}`, "invalidValue",
			[]string{a, b, ghost}, []string{group})
		w.memberSet(t, "after the refused PATCH", group, a)
		scimNoContent(t, "the corrected group PATCH", scimCall(t, w.h, http.MethodPatch, scimGroupPath(group), write, scimPatch(add)))
		w.memberSet(t, "after the corrected PATCH", group, a, b)

		const user = "aon-user"
		w.provisionUser(t, user)
		email := `{"op":"replace","path":"emails[type eq \"work\"].value","value":"all-or-none@scim.example"}`
		refused("a user PATCH whose second operation writes the read-only groups", scimUserPath(user),
			email+`,{"op":"add","path":"groups","value":[{"value":"`+group+`"}]}`, "mutability",
			[]string{user}, []string{group})
		if u := w.stored(t, user); u.Email != user+"@scim.example" {
			t.Fatalf("the refused PATCH stored the email %q", u.Email)
		}
		scimOK(t, w.h, http.MethodPatch, scimUserPath(user), write,
			scimPatch(email+`,{"op":"replace","path":"active","value":false}`), http.StatusOK)
		if u := w.stored(t, user); u.Email != "all-or-none@scim.example" || u.Status != accesstest.UserDisabled {
			t.Fatalf("the corrected PATCH stored %+v", u)
		}
	})
}

// TestAccSCIMRefusesIdempotencyKey: no SCIM operation declares the
// Idempotency-Key parameter, so each of the eight writes sent with one
// answers 400 and writes nothing (research 45, SR-59; decision 0043, "A key
// where none is accepted"). The same eight without the header then
// succeed, so it was the header that refused them.
func TestAccSCIMRefusesIdempotencyKey(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const newUser, newGroup, user, group, member = "ik-new-user", "ik-new-group", "ik-user", "ik-group", "ik-member"
		w.newUsers(t, member)
		w.provisionUser(t, user)
		w.provisionGroup(t, group)
		write, remove := bearerAuth(w.tokens["w"]), bearerAuth(w.tokens["d"])
		users, groups := []string{newUser, user, member}, []string{newGroup, group, "readers"}
		writes := []struct {
			method, path, body string
			creds              map[string]string
			want               int
		}{
			{http.MethodPost, scimUsers, scimUserBody(newUser, newUser+"@scim.example"), write, http.StatusCreated},
			{http.MethodPost, scimGroups, scimGroupBody(newGroup, member), write, http.StatusCreated},
			{http.MethodPut, scimUserPath(user), scimUserBody(user, "keyed@scim.example"), write, http.StatusOK},
			{http.MethodPut, scimGroupPath(group), scimGroupBody(group, member), write, http.StatusOK},
			{http.MethodPatch, scimUserPath(user), scimDeactivate, write, http.StatusOK},
			{
				http.MethodPatch, scimGroupPath(group),
				scimPatch(`{"op":"add","path":"members","value":` + scimMembers("admin") + `}`), write, http.StatusNoContent,
			},
			{http.MethodDelete, scimUserPath(user), "", remove, http.StatusNoContent},
			{http.MethodDelete, scimGroupPath(group), "", remove, http.StatusNoContent},
		}
		send := func(method, path, body string, creds map[string]string, key bool) *httptest.ResponseRecorder {
			t.Helper()
			headers := map[string]string{}
			for k, v := range creds {
				headers[k] = v
			}
			if body != "" {
				headers["Content-Type"] = "application/scim+json"
			}
			if key {
				headers["Idempotency-Key"] = `"scim-replay"`
			}
			return do(t, w.h, method, path, headers, body)
		}

		before := scimStored(t, w.rt, users, groups)
		for _, r := range writes {
			if rec := send(r.method, r.path, r.body, r.creds, true); rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s with Idempotency-Key answered %d, want 400: %s", r.method, r.path, rec.Code, rec.Body)
			}
			if after := scimStored(t, w.rt, users, groups); after != before {
				t.Fatalf("%s %s with Idempotency-Key changed the stored state:\n%s\nbefore it:\n%s", r.method, r.path, after, before)
			}
		}
		for _, r := range writes {
			if rec := send(r.method, r.path, r.body, r.creds, false); rec.Code != r.want {
				t.Fatalf("%s %s without the header answered %d, want %d: %s", r.method, r.path, rec.Code, r.want, rec.Body)
			}
		}
		if after := scimStored(t, w.rt, users, groups); after == before || !strings.Contains(after, `"user `+user+`": "absent"`) {
			t.Fatalf("the eight writes without the header left:\n%s", after)
		}
	})
}
