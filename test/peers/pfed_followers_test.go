package peers_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccPfedFollowersSQLite(t *testing.T) {
	t.Parallel()
	testPfedFollowers(t, peers.SQLite)
}

func TestAccPfedFollowersPostgres(t *testing.T) {
	t.Parallel()
	testPfedFollowers(t, peers.Postgres)
}

const stPfedJPD = "/pfed/api/v1/jpd"

// gridNames is what in's GET /grid/api/v1/jpds names each JPD, by ID.
func gridNames(t *testing.T, w *pairingWorld, in *peers.Instance) map[string]string {
	t.Helper()
	var list []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(w.expect(in, http.MethodGet, "/grid/api/v1/jpds", "", http.StatusOK, "")), &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, j := range list {
		out[j.ID] = j.Name
	}
	return out
}

// testPfedFollowers adds B to A as a follower through pfed (TOPO-02, #2008),
// which pairs the two for platform-federation with B's token: B is then a
// follower on A, in pfed and in Grid, and A is no follower on B. A replayed
// token is refused, as is a taken id, which leaves its token unspent; an
// update renews the trust with a fresh token and refuses an unreachable
// URL; and removing the follower ends the platform-federation trust on both
// sides while their federated-repo/* pairing stays.
func testPfedFollowers(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver})
	w := &pairingWorld{t: t, a: c.Instances[0], b: c.Instances[1]}
	bid := w.b.Identity(t).InstanceID
	follower := `{"id":"follower-b","url":"` + w.b.URL + `"}`
	add := func(id, tok string) string {
		return `{"id":"` + id + `","url":"` + w.b.URL + `/","pairing_token":"` + tok + `"}`
	}
	pfToken := func() string { return w.token(w.b, stAccess+"platform-federation") }

	first := pfToken()
	w.expect(w.a, http.MethodPost, stPfedJPD, add("follower-b", first), http.StatusCreated, follower)
	w.expect(w.a, http.MethodGet, stPfedJPD, "", http.StatusOK, "["+follower+"]")
	w.expect(w.a, http.MethodGet, stPfedJPD+"/follower-b", "", http.StatusOK, `{"url":"`+w.b.URL+`"}`)
	if name := gridNames(t, w, w.a)[bid]; name != "follower-b" {
		t.Fatalf("A's Grid names B %q", name)
	}
	// The pairing is mutual, but only A added a follower.
	w.expect(w.b, http.MethodGet, stPfedJPD, "", http.StatusOK, "[]")
	if a, b := w.pairings(w.a, "platform-federation"), w.pairings(w.b, "platform-federation"); a != baseURLs(w.b.URL) || b != baseURLs(w.a.URL) {
		t.Fatal("the follower is not paired for platform-federation on both sides")
	}

	w.expect(w.a, http.MethodPost, stPfedJPD, add("again", first), http.StatusBadRequest,
		`{"code":"BAD_REQUEST","message":"The pairing token was already used"}`)
	// A taken id is refused before B is called, so its token stays usable.
	unspent := pfToken()
	w.expect(w.a, http.MethodPost, stPfedJPD, add("follower-b", unspent), http.StatusConflict,
		`{"code":"CONFLICT","message":"A follower JPD with id follower-b already exists"}`)
	w.expect(w.a, http.MethodPost, stPfedJPD, add("other", pfToken()), http.StatusConflict,
		`{"code":"CONFLICT","message":"The instance is already a follower JPD under another id"}`)

	// Scheme validation and the failure to reach an HTTPS peer have distinct
	// public errors. Neither refusal spends the token used for the valid update.
	w.expect(w.a, http.MethodPut, stPfedJPD+"/follower-b",
		`{"url":"http://127.0.0.1:9/private?token=fixture","pairing_token":"`+unspent+`"}`, http.StatusBadRequest,
		`{"code":"BAD_REQUEST","message":"pair the instances using a verified HTTPS peer URL"}`)
	w.expect(w.a, http.MethodPut, stPfedJPD+"/follower-b",
		`{"url":"https://127.0.0.1:9","pairing_token":"`+unspent+`"}`, http.StatusBadRequest,
		`{"code":"BAD_REQUEST","message":"Error exchanging token due to network failure"}`)
	w.expect(w.a, http.MethodPut, stPfedJPD+"/follower-b",
		`{"url":"`+w.b.URL+`/artifactory/","pairing_token":"`+unspent+`"}`, http.StatusNoContent, "")
	w.expect(w.a, http.MethodGet, stPfedJPD+"/follower-b", "", http.StatusOK, `{"url":"`+w.b.URL+`"}`)
	w.expect(w.a, http.MethodPut, stPfedJPD+"/follower-b",
		`{"url":"`+w.b.URL+`","pairing_token":"`+unspent+`"}`, http.StatusBadRequest,
		`{"code":"BAD_REQUEST","message":"The pairing token was already used"}`)
	w.expect(w.a, http.MethodPut, stPfedJPD+"/nobody",
		`{"url":"`+w.b.URL+`","pairing_token":"`+pfToken()+`"}`, http.StatusNotFound,
		`{"code":"NOT_FOUND","message":"No follower JPD has id nobody"}`)

	// Removing the follower leaves the instances' other pairing intact.
	pair(t, w.b, w.a)
	w.expect(w.a, http.MethodDelete, stPfedJPD+"/follower-b", "", http.StatusNoContent, "")
	w.expect(w.a, http.MethodGet, stPfedJPD, "", http.StatusOK, "[]")
	w.expect(w.a, http.MethodDelete, stPfedJPD+"/follower-b", "", http.StatusNotFound,
		`{"code":"NOT_FOUND","message":"No follower JPD has id follower-b"}`)
	for _, in := range []*peers.Instance{w.a, w.b} {
		if got := w.pairings(in, "platform-federation"); got != "[]" {
			t.Fatalf("%s still pairs platform-federation: %s", in.Name, got)
		}
	}
	if a, b := w.pairings(w.a, "federated-repo/*"), w.pairings(w.b, "federated-repo/*"); a != baseURLs(w.b.URL) || b != baseURLs(w.a.URL) {
		t.Fatal("the federated-repo/* pairing went with the follower")
	}
	if name, ok := gridNames(t, w, w.a)[bid]; !ok || name != bid {
		t.Fatalf("A's Grid after the removal names B %q (listed %v)", name, ok)
	}

	// pfed's envelope for the callers it refuses.
	for _, anon := range []struct {
		method, path string
	}{{http.MethodGet, stPfedJPD}, {http.MethodDelete, stPfedJPD + "/follower-b"}} {
		if status, body := w.call(w.a, true, anon.method, anon.path, ""); status != http.StatusUnauthorized ||
			!strings.HasPrefix(body, `{"code":"UNAUTHORIZED"`) {
			t.Fatalf("anonymous %s %s: %d %s", anon.method, anon.path, status, body)
		}
	}
}
