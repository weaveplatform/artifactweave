package access_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// TestAccSCIMProvisioningEndToEnd is the integrated scenario of the SCIM
// epic: one token scoped system:identities:r,w,d crosses discovery, the
// filter engine, users and groups on one server. Each write is first sent
// by a token scoped system:identities:r and without credentials, against
// the state the real write is about to change, and is refused; when the
// scenario is over the read token repeats every write once more.
func TestAccSCIMProvisioningEndToEnd(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		minted := decodeObject(t, ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin,
			`{"username":"dev","scope":"system:identities:r,w,d","expires_in":3600}`, http.StatusOK))
		secret, _ := minted["access_token"].(string)
		if secret == "" {
			t.Fatalf("no access token: %v", minted)
		}
		all, readOnly := bearerAuth(secret), bearerAuth(w.tokens["r"])
		const (
			user      = scimUsers + "/scim-epic"
			group     = scimGroups + "/scim-epic-team"
			lookup    = scimUsers + `?filter=userName%20eq%20%22scim-epic%22`
			lookupCap = scimUsers + `?filter=userName%20eq%20%22SCIM-EPIC%22`
		)

		type sent struct{ method, path, body string }
		var writes []sent
		// write sends one write of the scenario: refused for the read token
		// and for nobody, then made by the full token.
		write := func(method, path, body string, want int) *struct{ body map[string]any } {
			t.Helper()
			scimRefused(t, method+" "+path+" as the read token", scimCall(t, w.h, method, path, readOnly, body), http.StatusForbidden, "")
			scimRefused(t, method+" "+path+" without credentials", scimCall(t, w.h, method, path, nil, body), http.StatusUnauthorized, "")
			writes = append(writes, sent{method, path, body})
			rec := scimCall(t, w.h, method, path, all, body)
			if rec.Code != want {
				t.Fatalf("%s %s: %d, want %d: %s", method, path, rec.Code, want, rec.Body)
			}
			out := &struct{ body map[string]any }{}
			if rec.Body.Len() > 0 {
				out.body = decodeObject(t, rec.Body.String())
			}
			return out
		}
		total := func(path string) (float64, []string) {
			t.Helper()
			list := scimOK(t, w.h, http.MethodGet, path, all, "", http.StatusOK)
			n, _ := list["totalResults"].(float64)
			return n, scimNames(t, list)
		}

		// 1. Discovery.
		config := scimOK(t, w.h, http.MethodGet, scimBase+"/ServiceProviderConfig", all, "", http.StatusOK)
		if patch, _ := config["patch"].(map[string]any); patch["supported"] != true {
			t.Errorf("ServiceProviderConfig: %v", config)
		}
		types := scimOK(t, w.h, http.MethodGet, scimBase+"/ResourceTypes", all, "", http.StatusOK)
		if types["totalResults"] != float64(2) {
			t.Errorf("ResourceTypes: %v", types)
		}
		// The schema list is plain JSON (research 45 SR-03).
		schemas := decodeObject(t, ldapCall(t, w.h, http.MethodGet, scimBase+"/Schemas", all, "", http.StatusOK))
		if n, _ := schemas["totalResults"].(float64); n < 2 {
			t.Errorf("Schemas: %v", schemas)
		}

		// 2. The lookup an identity provider makes before it creates.
		if n, names := total(lookup); n != 0 || len(names) != 0 {
			t.Fatalf("before the create the lookup finds %v (%v)", names, n)
		}
		created := write(http.MethodPost, scimUsers, scimUserBody("scim-epic", "scim-epic@example.com"), http.StatusCreated).body
		if created["id"] != "scim-epic" || created["active"] != true {
			t.Errorf("created user: %v", created)
		}
		if n, names := total(lookupCap); n != 1 || !reflect.DeepEqual(names, []string{"scim-epic"}) {
			t.Fatalf("the lookup in upper case finds %v (%v)", names, n)
		}

		// 3. A group, and the user added to it.
		write(http.MethodPost, scimGroups, scimGroupBody("scim-epic-team"), http.StatusCreated)
		write(http.MethodPatch, group, scimPatch(`{"op":"add","path":"members","value":`+scimMembers("scim-epic")+`}`), http.StatusNoContent)
		groups, _ := scimOK(t, w.h, http.MethodGet, user, all, "", http.StatusOK)["groups"].([]any)
		found := false
		for _, g := range groups {
			m, _ := g.(map[string]any)
			found = found || m["value"] == "scim-epic-team"
		}
		if !found {
			t.Fatalf("the user's groups are %v, want scim-epic-team among them", groups)
		}

		// 4. The members replaced with nobody, the user deactivated, both deleted.
		replaced := write(http.MethodPut, group, scimGroupBody("scim-epic-team"), http.StatusOK).body
		if _, has := replaced["members"]; has {
			t.Errorf("the emptied group still has members: %v", replaced)
		}
		w.members(t, "the empty replace", "scim-epic-team")
		for _, g := range w.stored(t, "scim-epic").Groups {
			if g == "scim-epic-team" {
				t.Error("the user is still in the emptied group")
			}
		}
		write(http.MethodPatch, user, scimDeactivate, http.StatusOK)
		if got := scimOK(t, w.h, http.MethodGet, user, all, "", http.StatusOK); got["active"] != false {
			t.Errorf("after active: false the user reads %v", got)
		}
		write(http.MethodDelete, user, "", http.StatusNoContent)
		write(http.MethodDelete, group, "", http.StatusNoContent)
		w.absent(t, "scim-epic")
		w.noGroup(t, "scim-epic-team")

		// 5. The read token repeats every write, and nobody repeats one.
		if len(writes) != 7 {
			t.Fatalf("the scenario made %d writes, want 7", len(writes))
		}
		for _, s := range writes {
			what := s.method + " " + strings.TrimPrefix(s.path, scimBase)
			scimRefused(t, what+", repeated by the read token", scimCall(t, w.h, s.method, s.path, readOnly, s.body), http.StatusForbidden, "")
		}
		scimRefused(t, "no credentials", scimCall(t, w.h, http.MethodPost, scimUsers, nil, scimUserBody("scim-epic", "e@example.com")),
			http.StatusUnauthorized, "")
		w.absent(t, "scim-epic")
		w.noGroup(t, "scim-epic-team")
		// The read token still reads.
		if n, _ := total(lookup); n != 0 {
			t.Errorf("after the deletes the lookup finds %v", n)
		}
		scimOK(t, w.h, http.MethodGet, scimGroups, readOnly, "", http.StatusOK)
	})
}
