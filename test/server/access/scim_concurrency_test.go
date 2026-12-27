package access_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	// scimClients is how many clients a concurrency proof releases
	// together. The SCIM creates are expensive operations with 16 permits
	// for one principal and no queue, so more clients of one user would be
	// refused by admission and not by SCIM.
	scimClients = 8
	// scimRounds is how often each proof runs its body, on fresh names, so
	// an interleaving that fails one time in twenty is seen.
	scimRounds = 20
)

// scimRace is the assembled server behind a real listener, and one token
// per client: each client is its own connection and its own credential, as
// several provisioning workers are.
type scimRace struct {
	scimWorldT
	t   *testing.T
	srv *httptest.Server
	// write and remove hold a token scoped system:identities:w and one
	// scoped system:identities:d for each client.
	write, remove []string
}

func scimRaces(t *testing.T, run func(r *scimRace)) {
	t.Helper()
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		r := &scimRace{scimWorldT: w, t: t, srv: httptest.NewServer(w.h)}
		t.Cleanup(r.srv.Close)
		for range scimClients {
			r.write = append(r.write, r.token("system:identities:w"))
			r.remove = append(r.remove, r.token("system:identities:d"))
		}
		run(r)
	})
}

func (r *scimRace) token(scope string) string {
	r.t.Helper()
	minted := decodeObject(r.t, ldapCall(r.t, r.h, http.MethodPost, "/access/api/v1/tokens", r.admin,
		`{"username":"dev","scope":"`+scope+`","expires_in":3600}`, http.StatusOK))
	secret, _ := minted["access_token"].(string)
	if secret == "" {
		r.t.Fatalf("no token scoped %s: %v", scope, minted)
	}
	return secret
}

// scimShot is one client's request, and scimAnswer what it was answered.
type scimShot struct {
	method, path, body, token string
}

type scimAnswer struct {
	code int
	body string
}

// fire sends every shot at once: each client builds its request, waits at
// the barrier and is released with the others. An answer of 500 or above
// fails the test whatever the proof expects: no interleaving is a server
// error.
func (r *scimRace) fire(shots ...scimShot) []scimAnswer {
	r.t.Helper()
	answers := make([]scimAnswer, len(shots))
	failures := make([]error, len(shots))
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	for i, s := range shots {
		ready.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			req, err := http.NewRequestWithContext(r.t.Context(), s.method, r.srv.URL+s.path, strings.NewReader(s.body))
			if err == nil {
				req.Header.Set("Authorization", "Bearer "+s.token)
				if s.body != "" {
					req.Header.Set("Content-Type", "application/scim+json")
				}
			}
			ready.Done()
			<-start
			if err != nil {
				failures[i] = err
				return
			}
			resp, err := r.srv.Client().Do(req)
			if err != nil {
				failures[i] = err
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			answers[i], failures[i] = scimAnswer{code: resp.StatusCode, body: string(body)}, err
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
	if err := errors.Join(failures...); err != nil {
		r.t.Fatalf("a client could not finish its request: %v", err)
	}
	for i, a := range answers {
		if a.code >= http.StatusInternalServerError {
			r.t.Fatalf("%s %s answered %d: %s", shots[i].method, shots[i].path, a.code, a.body)
		}
	}
	return answers
}

// tally requires that the answers hold each status of want exactly that
// often and no other status.
func (r *scimRace) tally(what string, answers []scimAnswer, want map[int]int) {
	r.t.Helper()
	got := map[int]int{}
	for _, a := range answers {
		got[a.code]++
	}
	for code, n := range want {
		if n == 0 {
			delete(want, code)
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		r.t.Fatalf("%s: the answers by status are %v, want %v: %+v", what, got, want, answers)
	}
}

func addMember(name string) string {
	return scimPatch(`{"op":"add","path":"members","value":` + scimMembers(name) + `}`)
}

func removeMember(name string) string {
	return scimPatch(`{"op":"remove","path":"members[value eq \"` + name + `\"]"}`)
}

// TestAccSCIMConcurrentUserCreate: eight creates of one user name at once,
// half of them in another letter case, store one user: one answers 201 and
// seven 409 (research 45, SR-55; P22 owner decisions 41 and 47).
func TestAccSCIMConcurrentUserCreate(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		for round := range scimRounds {
			name := fmt.Sprintf("cu-%02d-user", round)
			shots := make([]scimShot, scimClients)
			for i := range shots {
				spelled := name
				if i%2 == 1 {
					spelled = strings.ToUpper(name)
				}
				shots[i] = scimShot{http.MethodPost, scimUsers, scimUserBody(spelled, fmt.Sprintf("%s-%d@scim.example", name, i)), r.write[i]}
			}
			r.tally(name, r.fire(shots...), map[int]int{http.StatusCreated: 1, http.StatusConflict: scimClients - 1})
			u := r.stored(t, name)
			if u.Realm != "internal" || !u.SignInPending || u.Status != accesstest.UserEnabled {
				t.Fatalf("%s is stored as %+v", name, u)
			}
			if n := scimSummaries(t, r.rt, name); n != 1 {
				t.Fatalf("the listing holds %d users named %s", n, name)
			}
			if _, err := r.rt.Store.Users().Get(t.Context(), strings.ToUpper(name)); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("a second user is stored under the other spelling of %s: %v", name, err)
			}
			if got := r.storedGroup(t, "readers").Members; countOf(got, name) != 1 {
				t.Fatalf("the auto-join group lists %s %d times", name, countOf(got, name))
			}
		}
	})
}

func countOf(list []string, name string) int {
	n := 0
	for _, v := range list {
		if v == name {
			n++
		}
	}
	return n
}

// TestAccSCIMConcurrentGroupCreate: eight creates of one group name store
// one group, one 201 and seven 409. Group names are exact, so creates of
// two names that differ only in letter case store two groups, one 201 for
// each: the control that the 409s above are for the same name.
func TestAccSCIMConcurrentGroupCreate(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		for round := range scimRounds {
			name := fmt.Sprintf("cg-%02d-group", round)
			shots := make([]scimShot, scimClients)
			for i := range shots {
				shots[i] = scimShot{http.MethodPost, scimGroups, scimGroupBody(name), r.write[i]}
			}
			r.tally(name, r.fire(shots...), map[int]int{http.StatusCreated: 1, http.StatusConflict: scimClients - 1})
			if g := r.storedGroup(t, name); g.Name != name || len(g.Members) != 0 {
				t.Fatalf("%s is stored as %+v", name, g)
			}

			upper, lower := fmt.Sprintf("Team-%02d", round), fmt.Sprintf("team-%02d", round)
			created := map[string]int{}
			for i := range shots {
				spelled := upper
				if i%2 == 1 {
					spelled = lower
				}
				shots[i] = scimShot{http.MethodPost, scimGroups, scimGroupBody(spelled), r.write[i]}
			}
			answers := r.fire(shots...)
			r.tally(upper+" and "+lower, answers, map[int]int{http.StatusCreated: 2, http.StatusConflict: scimClients - 2})
			for i, a := range answers {
				if a.code == http.StatusCreated {
					created[shots[i].body]++
				}
			}
			if len(created) != 2 {
				t.Fatalf("both creates that succeeded were of one spelling: %v", created)
			}
			for _, spelled := range []string{upper, lower} {
				if g := r.storedGroup(t, spelled); g.Name != spelled {
					t.Fatalf("%s is stored as %+v", spelled, g)
				}
			}
		}
	})
}

// TestAccSCIMConcurrentMemberAdds: eight clients each add another user to
// one group at once, one of them an administrator (P22 owner decision 49).
// None is lost: the group ends with its two members and the eight (research
// 45, SR-58). A member write that computed its list from a read made before
// the guard would lose one here.
func TestAccSCIMConcurrentMemberAdds(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		added := []string{"admin"}
		for i := 1; i < scimClients; i++ {
			added = append(added, fmt.Sprintf("ma-added-%d", i))
		}
		r.newUsers(t, append([]string{"ma-first", "ma-second"}, added[1:]...)...)
		for round := range scimRounds {
			group := fmt.Sprintf("ma-%02d", round)
			r.provisionGroup(t, group, "ma-first", "ma-second")
			shots := make([]scimShot, scimClients)
			for i, name := range added {
				shots[i] = scimShot{http.MethodPatch, scimGroupPath(group), addMember(name), r.write[i]}
			}
			r.tally(group, r.fire(shots...), map[int]int{http.StatusNoContent: scimClients})
			r.memberSet(t, "after eight concurrent adds", group, append([]string{"ma-first", "ma-second"}, added...)...)
		}
	})
}

// TestAccSCIMConcurrentSameMemberAdd: eight clients add the same user at
// once. All succeed and the user is a member once, from the group and from
// the user (research 45, SR-56).
func TestAccSCIMConcurrentSameMemberAdd(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		const member = "sm-member"
		r.newUsers(t, member)
		for round := range scimRounds {
			group := fmt.Sprintf("sm-%02d", round)
			r.provisionGroup(t, group)
			shots := make([]scimShot, scimClients)
			for i := range shots {
				shots[i] = scimShot{http.MethodPatch, scimGroupPath(group), addMember(member), r.write[i]}
			}
			r.tally(group, r.fire(shots...), map[int]int{http.StatusNoContent: scimClients})
			if got := r.storedGroup(t, group).Members; !slices.Equal(got, []string{member}) {
				t.Fatalf("the members of %s are %v", group, got)
			}
			if got := r.stored(t, member).Groups; countOf(got, group) != 1 {
				t.Fatalf("%s lists %s %d times: %v", member, group, countOf(got, group), got)
			}
		}
	})
}

// TestAccSCIMConcurrentAddAndRemove: four clients each remove one member
// and four each add a new one, at once. The group ends with exactly the
// four added.
func TestAccSCIMConcurrentAddAndRemove(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		var leaving, joining []string
		for i := 1; i <= scimClients/2; i++ {
			leaving = append(leaving, fmt.Sprintf("ar-r%d", i))
			joining = append(joining, fmt.Sprintf("ar-n%d", i))
		}
		r.newUsers(t, append(slices.Clone(leaving), joining...)...)
		for round := range scimRounds {
			group := fmt.Sprintf("ar-%02d", round)
			r.provisionGroup(t, group, leaving...)
			var shots []scimShot
			for i := range leaving {
				shots = append(shots,
					scimShot{http.MethodPatch, scimGroupPath(group), removeMember(leaving[i]), r.write[2*i]},
					scimShot{http.MethodPatch, scimGroupPath(group), addMember(joining[i]), r.write[2*i+1]})
			}
			r.tally(group, r.fire(shots...), map[int]int{http.StatusNoContent: scimClients})
			r.memberSet(t, "after four removes and four adds", group, joining...)
			for _, name := range leaving {
				if slices.Contains(r.stored(t, name).Groups, group) {
					t.Fatalf("%s still lists %s", name, group)
				}
			}
		}
	})
}

// TestAccSCIMConcurrentReplaceAndAdd: one client replaces the member list
// with [a, b] while another adds c. Both succeed, and the group ends as one
// of the two serial orders gives: [a, b] when the PUT came last, [a, b, c]
// when the PATCH did (P22 owner decision 42). Both are right; anything
// else, and any result without a or b, is a lost write.
func TestAccSCIMConcurrentReplaceAndAdd(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		const a, b, c, old = "ra-a", "ra-b", "ra-c", "ra-old"
		r.newUsers(t, a, b, c, old)
		for round := range scimRounds {
			group := fmt.Sprintf("ra-%02d", round)
			r.provisionGroup(t, group, a, old)
			answers := r.fire(
				scimShot{http.MethodPut, scimGroupPath(group), scimGroupBody(group, a, b), r.write[0]},
				scimShot{http.MethodPatch, scimGroupPath(group), addMember(c), r.write[1]})
			if answers[0].code != http.StatusOK || answers[1].code != http.StatusNoContent {
				t.Fatalf("%s: the PUT answered %d and the PATCH %d: %+v", group, answers[0].code, answers[1].code, answers)
			}
			got := slices.Clone(r.storedGroup(t, group).Members)
			slices.Sort(got)
			if !slices.Equal(got, []string{a, b}) && !slices.Equal(got, []string{a, b, c}) {
				t.Fatalf("the members of %s are %v, want [%s %s] or [%s %s %s]", group, got, a, b, a, b, c)
			}
		}
	})
}

// TestAccSCIMConcurrentCreateAndDelete: four creates and four deletes of
// one user name at once. Each answer is one a serial order gives, the user
// then exists once or not at all, as the answers say, and no membership is
// left of a user that does not exist.
func TestAccSCIMConcurrentCreateAndDelete(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		for round := range scimRounds {
			name := fmt.Sprintf("cd-%02d-user", round)
			var shots []scimShot
			for i := range scimClients / 2 {
				shots = append(shots,
					scimShot{http.MethodPost, scimUsers, scimUserBody(name, name+"@scim.example"), r.write[i]},
					scimShot{http.MethodDelete, scimUserPath(name), "", r.remove[i]})
			}
			created, deleted := 0, 0
			for i, a := range r.fire(shots...) {
				switch {
				case shots[i].method == http.MethodPost && a.code == http.StatusCreated:
					created++
				case shots[i].method == http.MethodDelete && a.code == http.StatusNoContent:
					deleted++
				case shots[i].method == http.MethodPost && a.code == http.StatusConflict:
				case shots[i].method == http.MethodDelete && a.code == http.StatusNotFound:
				default:
					t.Fatalf("%s %s answered %d: %s", shots[i].method, shots[i].path, a.code, a.body)
				}
			}
			_, err := r.rt.Store.Users().Get(t.Context(), name)
			exists := err == nil
			if err != nil && !errors.Is(err, kernel.ErrNotFound) {
				t.Fatal(err)
			}
			// A create succeeds only on no user and a delete only on one,
			// so in any serial order the creates lead the deletes by one
			// when the user is left and by none when it is not.
			if want := map[bool]int{true: 1, false: 0}[exists]; created-deleted != want || created == 0 {
				t.Fatalf("%s: %d creates and %d deletes succeeded and the user exists: %v", name, created, deleted, exists)
			}
			if n := scimSummaries(t, r.rt, name); n != map[bool]int{true: 1, false: 0}[exists] {
				t.Fatalf("the listing holds %d users named %s; the user exists: %v", n, name, exists)
			}
			if n := countOf(r.storedGroup(t, "readers").Members, name); n != map[bool]int{true: 1, false: 0}[exists] {
				t.Fatalf("the auto-join group lists %s %d times; the user exists: %v", name, n, exists)
			}
		}
	})
}

// tokensOf is how many stored tokens have a subject naming name.
func (r *scimRace) tokensOf(name string) int {
	r.t.Helper()
	n := 0
	page := kernel.Page{Limit: 500}
	for {
		toks, next, err := r.rt.Store.Tokens().List(r.t.Context(), accesstest.TokenFilter{}, page)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, tok := range toks {
			if i := strings.LastIndex(tok.Subject, "/users/"); i >= 0 && strings.EqualFold(tok.Subject[i+len("/users/"):], name) {
				n++
			}
		}
		if next == "" {
			return n
		}
		page.After = next
	}
}

// TestAccSCIMConcurrentDeactivate: eight clients deactivate one user that
// holds two tokens, at once. All succeed, the user is disabled and no token
// of the user is left (research 45, SR-41 and SR-58).
func TestAccSCIMConcurrentDeactivate(t *testing.T) {
	scimRaces(t, func(r *scimRace) {
		for round := range scimRounds {
			name := fmt.Sprintf("de-%02d-user", round)
			r.provisionUser(t, name)
			for range 2 {
				ldapCall(t, r.h, http.MethodPost, "/access/api/v1/tokens", r.admin,
					`{"username":"`+name+`","scope":"applied-permissions/user","expires_in":3600}`, http.StatusOK)
			}
			if n := r.tokensOf(name); n != 2 {
				t.Fatalf("%s holds %d tokens before the deactivation, want 2", name, n)
			}
			shots := make([]scimShot, scimClients)
			for i := range shots {
				shots[i] = scimShot{http.MethodPatch, scimUserPath(name), scimDeactivate, r.write[i]}
			}
			r.tally(name, r.fire(shots...), map[int]int{http.StatusOK: scimClients})
			if u := r.stored(t, name); u.Status != accesstest.UserDisabled {
				t.Fatalf("%s is %s after eight deactivations", name, u.Status)
			}
			if n := r.tokensOf(name); n != 0 {
				t.Fatalf("%s holds %d tokens after the deactivation", name, n)
			}
		}
	})
}
