package peers_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccAccessFederationAPISQLite(t *testing.T) {
	t.Parallel()
	testAccessFederationAPI(t, peers.SQLite)
}

func TestAccAccessFederationAPIPostgres(t *testing.T) {
	t.Parallel()
	testAccessFederationAPI(t, peers.Postgres)
}

const accessFeds = "/access/api/v1/system/federation"

// testAccessFederationAPI drives Access Federation (#2007) through its
// REST operations alone, across two instances paired for
// access-federation: A validates and registers B by its Access URL, and
// users, groups, permissions, tokens and projects made on A arrive on B; a
// full broadcast answers 304 once B is current, and starts (204 or 202) for a
// target paused by a partition, which then has what it missed; and
// force_override, given at registration and never answered, makes the
// registration's broadcast replace B's own entity of the same name.
func testAccessFederationAPI(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver, PeerProbeInterval: probeInterval})
	w := &accessWorld{t: t, c: c, a: c.Instances[0], b: c.Instances[1]}
	bURL := w.b.URL + "/access"
	bID := w.b.Identity(t).InstanceID

	// Before pairing, B is no peer of A's.
	w.must(w.a, http.MethodPost, accessFeds+"/validate_server", `{"url":"`+bURL+`"}`, http.StatusBadRequest)
	w.must(w.a, http.MethodPost, accessFeds, `{"name":"b","url":"`+bURL+`"}`, http.StatusBadRequest)
	pw := &pairingWorld{t: t, a: w.a, b: w.b}
	pw.expect(w.b, http.MethodPut, stPairing+"access-federation", tokenBody(pw.token(w.a, stAccess+"access-federation")),
		http.StatusOK, `{"message":"Trust with service access-federation was established successfully"}`)
	w.must(w.a, http.MethodPost, accessFeds+"/validate_server", `{"url":"`+bURL+`"}`, http.StatusNoContent)

	// B's own group, which A's of the same name conflicts with.
	w.must(w.b, http.MethodPost, "/access/api/v2/groups", `{"name":"shared","description":"B's"}`, http.StatusCreated)

	registered := w.must(w.a, http.MethodPost, accessFeds, `{"name":"b","url":"`+bURL+`",`+
		`"entities":["users","groups","permissions","tokens","projects","environments"]}`, http.StatusCreated)
	if !strings.Contains(registered, `"url":"`+bURL+`"`) || strings.Contains(registered, "force_override") {
		t.Fatalf("registered: %s", registered)
	}
	w.must(w.a, http.MethodPost, accessFeds, `{"name":"b","url":"`+bURL+`"}`, http.StatusConflict)

	w.must(w.a, http.MethodPost, "/access/api/v2/users",
		`{"username":"ana","email":"ana@example.com","password":"Ana-pass-1"}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v2/groups", `{"name":"dev-team","members":["ana"]}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v2/groups", `{"name":"shared","description":"A's"}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, permissionsV2+"p1",
		`{"name":"p1","repo":{"repositories":["ANY LOCAL"],"actions":{"groups":{"dev-team":["read"]}}}}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v1/projects", `{"project_key":"fedp","display_name":"Federated"}`, http.StatusCreated)
	tok := w.mint()
	for _, p := range []string{
		"/access/api/v2/users/ana", "/access/api/v2/groups/dev-team", permissionsV2 + "p1", "/access/api/v1/projects/fedp",
	} {
		w.await(w.b, p, http.StatusOK)
	}
	eventually(t, w.b, "A's token authenticating", func() (bool, string) {
		got := bearer(t, w.b, tok)
		return got == http.StatusOK, http.StatusText(got)
	})
	if _, body := w.b.Do(t, http.MethodGet, "/access/api/v2/groups/shared", ""); !strings.Contains(body, "B's") {
		t.Errorf("B's shared group replaced without force_override: %s", body)
	}
	broadcast := func() int {
		got, _ := w.a.Do(t, http.MethodPut, accessFeds+"/b/full_broadcast", "")
		return got
	}
	eventually(t, w.a, "a full broadcast answering current", func() (bool, string) {
		got := broadcast()
		return got == http.StatusNotModified, http.StatusText(got)
	})

	// The name and url are fixed; the rest can change.
	w.must(w.a, http.MethodPatch, accessFeds+"/b", `{"url":"`+w.a.URL+`/access"}`, http.StatusBadRequest)
	patched := w.must(w.a, http.MethodPatch, accessFeds+"/b", `{"name":"b","url":"`+bURL+`","permission_filters":{"exclude_patterns":["p9*"]}}`,
		http.StatusOK)
	if !strings.Contains(patched, `"exclude_patterns":["p9*"]`) {
		t.Errorf("patched: %s", patched)
	}
	eventually(t, w.a, "the new selection's broadcast sent", func() (bool, string) {
		got := broadcast()
		return got == http.StatusNotModified, http.StatusText(got)
	})

	// B cut off beyond the stale window is paused; a full broadcast asks
	// it at once (204) and it gets what it missed.
	targets := w.a.AccessFederation(t)
	paused := func() bool {
		tg, err := targets.Get(t.Context(), "b")
		if err != nil {
			t.Fatal(err)
		}
		return tg.Paused()
	}
	c.Partition(0, 1)
	awaitPeer(t, w.a, bID, "OFFLINE", hasStatus(model.PeerOffline))
	w.must(w.a, http.MethodPost, "/access/api/v2/groups", `{"name":"late"}`, http.StatusCreated)
	eventually(t, w.a, "target b paused", func() (bool, string) { return paused(), "active" })
	c.Heal(0, 1)
	awaitPeer(t, w.a, bID, "ONLINE", hasStatus(model.PeerOnline))
	// 204 when this request asks B; 202 when the engine's own resync after
	// the heal got there first and delivery is still in flight, which the
	// scenario cannot order. Either way B ends with what it missed.
	if got := broadcast(); got != http.StatusNoContent && got != http.StatusAccepted {
		t.Fatalf("full broadcast to the paused target: %d, want 204 or 202", got)
	}
	w.await(w.b, "/access/api/v2/groups/late", http.StatusOK)
	eventually(t, w.a, "target b resumed", func() (bool, string) { return !paused(), "paused" })

	// force_override is set at registration: B registered again with it
	// takes A's shared group in that registration's broadcast.
	w.must(w.a, http.MethodDelete, accessFeds+"/b", "", http.StatusNoContent)
	w.must(w.a, http.MethodGet, accessFeds+"/b", "", http.StatusNotFound)
	again := w.must(w.a, http.MethodPost, accessFeds, `{"name":"b","url":"`+bURL+`","force_override":true}`, http.StatusCreated)
	if strings.Contains(again, "force_override") || !strings.Contains(again, `"entities":["users","groups","permissions","tokens"]`) {
		t.Errorf("registered again: %s", again)
	}
	eventually(t, w.b, "A's shared group by force_override", func() (bool, string) {
		_, body := w.b.Do(t, http.MethodGet, "/access/api/v2/groups/shared", "")
		return strings.Contains(body, "A's"), body
	})
	if got := w.must(w.a, http.MethodGet, accessFeds, "", http.StatusOK); strings.Contains(got, "force_override") ||
		!strings.Contains(got, `"name":"b"`) {
		t.Errorf("listed: %s", got)
	}
}
