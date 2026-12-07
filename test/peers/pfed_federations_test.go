package peers_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccPfedFederationsSQLite(t *testing.T) {
	t.Parallel()
	testPfedFederations(t, peers.SQLite)
}

func TestAccPfedFederationsPostgres(t *testing.T) {
	t.Parallel()
	testPfedFederations(t, peers.Postgres)
}

const (
	stPfedFederations = "/pfed/api/v1/federations"
	stPfedEntities    = `[{"type":"catalog.customLabels"},{"type":"xray.curationCondition"},` +
		`{"type":"xray.curationPkgType"},{"type":"xray.curationPolicy"}]`
)

// testPfedFederations groups a real follower into platform federations
// (TOPO-03, #2009): A adds B as a follower and federates it; an id that
// names no follower, A itself on B included, is refused; B unpairing A, and
// later A removing B through pfed, each take B out of every federation
// that named it while the federations stay; and deleting a federation
// leaves its follower added.
func testPfedFederations(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver})
	w := &pairingWorld{t: t, a: c.Instances[0], b: c.Instances[1]}
	addB := func() {
		tok := w.token(w.b, stAccess+"platform-federation")
		w.expect(w.a, http.MethodPost, stPfedJPD, `{"id":"follower-b","url":"`+w.b.URL+`","pairing_token":"`+tok+`"}`,
			http.StatusCreated, "")
	}
	create := func(in *peers.Instance, name, targets string, status int, want string) string {
		t.Helper()
		body := `{"name":"` + name + `","connection_groups":{"source-jpd":{"target_jpd_ids":` + targets +
			`}},"entities":` + stPfedEntities + `}`
		return w.expect(in, http.MethodPost, stPfedFederations, body, status, want)
	}
	idOf := func(answer string) string {
		var f struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(answer), &f); err != nil || !strings.HasPrefix(f.ID, "fed-") {
			t.Fatalf("federation answer %s: %v", answer, err)
		}
		return f.ID
	}
	group := func(id, want string) {
		t.Helper()
		got := w.expect(w.a, http.MethodGet, stPfedFederations+"/"+id, "", http.StatusOK, "")
		if !strings.Contains(got, `"connection_groups":{"source-jpd":{"target_jpd_ids":`+want+`}}`) {
			t.Fatalf("federation %s: %s, want followers %s", id, got, want)
		}
	}

	addB()
	curation := idOf(create(w.a, "curation", `["follower-b"]`, http.StatusCreated, ""))
	w.expect(w.a, http.MethodGet, stPfedFederations, "", http.StatusOK, `[{"id":"`+curation+`","name":"curation"}]`)
	group(curation, `["follower-b"]`)
	create(w.a, "curation", `["follower-b"]`, http.StatusConflict,
		`{"code":"CONFLICT","message":"A federation named curation already exists"}`)
	create(w.a, "other", `["follower-c"]`, http.StatusBadRequest,
		`{"code":"BAD_REQUEST","message":"No follower JPD has id follower-c"}`)
	// B is paired with A for platform-federation too, but A is B's
	// controller, not its follower, so B can federate nobody.
	create(w.b, "reverse", `["`+w.a.Identity(t).InstanceID+`"]`, http.StatusBadRequest, "")
	w.expect(w.b, http.MethodGet, stPfedFederations, "", http.StatusOK, "[]")

	// B ending the trust takes it out of A's federation.
	w.expect(w.b, http.MethodDelete, stPairing+"platform-federation", `{"base_url":"`+w.a.URL+`"}`, http.StatusOK, "")
	w.expect(w.a, http.MethodGet, stPfedJPD, "", http.StatusOK, "[]")
	group(curation, `[]`)

	// So does A removing B through pfed.
	addB()
	second := idOf(create(w.a, "second", `["follower-b"]`, http.StatusCreated, ""))
	w.expect(w.a, http.MethodDelete, stPfedJPD+"/follower-b", "", http.StatusNoContent, "")
	group(second, `[]`)

	// Deleting a federation leaves its follower added.
	addB()
	third := idOf(create(w.a, "third", `["follower-b"]`, http.StatusCreated, ""))
	w.expect(w.a, http.MethodDelete, stPfedFederations+"/"+third, "", http.StatusNoContent, "")
	w.expect(w.a, http.MethodGet, stPfedFederations+"/"+third, "", http.StatusNotFound,
		`{"code":"NOT_FOUND","message":"No federation has id `+third+`"}`)
	w.expect(w.a, http.MethodGet, stPfedJPD, "", http.StatusOK, `[{"id":"follower-b","url":"`+w.b.URL+`"}]`)

	if status, body := w.call(w.a, true, http.MethodGet, stPfedFederations, ""); status != http.StatusUnauthorized ||
		!strings.HasPrefix(body, `{"code":"UNAUTHORIZED"`) {
		t.Fatalf("anonymous list: %d %s", status, body)
	}
}
