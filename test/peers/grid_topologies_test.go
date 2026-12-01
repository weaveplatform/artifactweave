package peers_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccGridTopologySitesSQLite(t *testing.T) {
	t.Parallel()
	testGridTopologySites(t, peers.SQLite)
}

func TestAccGridTopologySitesPostgres(t *testing.T) {
	t.Parallel()
	testGridTopologySites(t, peers.Postgres)
}

// gridSites does a Grid topology request on in and answers each site's
// status by JPD ID.
func gridSites(t *testing.T, in *peers.Instance, method, path, body string, want int) map[string]string {
	t.Helper()
	status, out := topologyRequest(t, in, method, path, body)
	return topologySites(t, in, method, path, status, out, want)
}

func topologyRequest(t *testing.T, in *peers.Instance, method, path, body string) (int, string) {
	t.Helper()
	status, _, out := in.DoHeader(t, method, path, body, http.Header{"Content-Type": {"application/json"}})
	return status, out
}

// changeTopology does a Grid topology create or update on in once its JPD
// list shows every site in live ONLINE, and answers each site's status by
// JPD ID.
//
// Validation refuses a site whose JPD reads OFFLINE (TOPO-04, as 7.x), and
// the harness's stale window is two probe intervals, two seconds, so on a
// loaded runner a reachable site can lapse to OFFLINE between the wait and
// the request (#2046). Only that refusal is retried, within livenessWait:
// one whose every detail names a site in live as OFFLINE, or as
// Disconnected, which is how the same lapse reads for a site being
// removed. Any other refusal is the answer, so a scenario that expects a
// partitioned site's refusal still gets it at once.
func changeTopology(t *testing.T, in *peers.Instance, method, path, body string, want int, live ...string) map[string]string {
	t.Helper()
	deadline := time.Now().Add(livenessWait)
	for {
		awaitOnline(t, in, live...)
		status, out := topologyRequest(t, in, method, path, body)
		if status == http.StatusBadRequest && lapsed(out, live) && time.Now().Before(deadline) {
			t.Logf("%s %s on %s refused a live site that lapsed, retrying: %s", method, path, in.Name, out)
			continue
		}
		return topologySites(t, in, method, path, status, out, want)
	}
}

// lapsed reports whether a topology refusal is only that sites in live
// read OFFLINE or Disconnected.
func lapsed(out string, live []string) bool {
	var refusal struct {
		Message string `json:"message"`
		Details []struct {
			TargetSite string `json:"target_site"`
			Status     string `json:"status"`
		} `json:"details"`
	}
	if json.Unmarshal([]byte(out), &refusal) != nil || refusal.Message != "Topology validation failed" || len(refusal.Details) == 0 {
		return false
	}
	for _, d := range refusal.Details {
		if !slices.Contains(live, d.TargetSite) || d.Status != "OFFLINE" && d.Status != "Disconnected" {
			return false
		}
	}
	return true
}

// awaitOnline polls in's JPD list until each of ids reads ONLINE.
func awaitOnline(t *testing.T, in *peers.Instance, ids ...string) {
	t.Helper()
	deadline := time.Now().Add(livenessWait)
	for {
		got := gridJPDs(t, in)
		offline := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return got[id].code == "ONLINE" })
		if len(offline) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s's JPDs never showed %v ONLINE: got %v", in.Name, offline, got)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// topologySites decodes a topology answer into each site's status by JPD
// ID, failing unless the request answered want.
func topologySites(t *testing.T, in *peers.Instance, method, path string, status int, out string, want int) map[string]string {
	t.Helper()
	var topology struct {
		Sites []struct {
			JPDID  string `json:"jpd_id"`
			Status string `json:"status"`
		} `json:"sites"`
	}
	if status != want || json.Unmarshal([]byte(out), &topology) != nil {
		t.Fatalf("%s %s on %s: %d %s, want %d", method, path, in.Name, status, out, want)
	}
	sites := map[string]string{}
	for _, s := range topology.Sites {
		sites[s.JPDID] = s.Status
	}
	return sites
}

// awaitSites polls A's topology until its sites show want.
func awaitSites(t *testing.T, in *peers.Instance, what string, want map[string]string) {
	t.Helper()
	deadline := time.Now().Add(livenessWait)
	for {
		got := gridSites(t, in, http.MethodGet, "/grid/api/v1/topology/sites", "", http.StatusOK)
		if maps.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s's topology never showed %s: got %v, want %v", in.Name, what, got, want)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// testGridTopologySites pairs A with B and with C, each reading its peers'
// status every second, and follows the sites of a Grid topology on A
// (#2010): Connected once created; B Disconnected across a partition and
// Connected once healed; C Disconnected while A holds a key C does not
// sign with; B's removal refused while it is disconnected, kept as Pending
// Removal when forced, and completed by the next update once B answers.
func testGridTopologySites(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver, PeerProbeInterval: probeInterval})
	a, b, cc := c.Instances[0], c.Instances[1], c.Instances[2]
	aID, bID, cID := a.Identity(t).InstanceID, b.Identity(t).InstanceID, cc.Identity(t).InstanceID
	pair(t, a, b)
	pair(t, a, cc)
	all := func(bStatus, cStatus string) map[string]string {
		return map[string]string{aID: "Connected", bID: bStatus, cID: cStatus}
	}
	// Create validates that every site is ONLINE, so it waits for the
	// first status reads.
	site := func(id string) string { return `{"site_name":"` + id + `"}` }
	created := changeTopology(t, a, http.MethodPost, "/grid/api/v1/topology",
		`{"name":"Sites","sites":[`+site(aID)+`,`+site(bID)+`,`+site(cID)+`]}`, http.StatusCreated, aID, bID, cID)
	if !maps.Equal(created, all("Connected", "Connected")) {
		t.Fatalf("created %v", created)
	}

	c.Partition(0, 1)
	awaitSites(t, a, "B Disconnected across a partition", all("Disconnected", "Connected"))
	c.Heal(0, 1)
	awaitSites(t, a, "B Connected once healed", all("Connected", "Connected"))

	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a.SetPeerKey(t, cID, other)
	awaitSites(t, a, "C Disconnected for answers that do not verify", all("Connected", "Disconnected"))
	a.SetPeerKey(t, cID, cc.Identity(t).PublicKey)
	awaitSites(t, a, "C Connected with the key restored", all("Connected", "Connected"))

	without := `{"sites":[` + site(aID) + `,` + site(cID) + `]}`
	c.Partition(0, 1)
	awaitSites(t, a, "B Disconnected again", all("Disconnected", "Connected"))
	// B, partitioned, is not live, so its Disconnected refusal is the
	// answer at once; C must still read ONLINE for either update to
	// validate.
	changeTopology(t, a, http.MethodPatch, "/grid/api/v1/topology/sites", without, http.StatusBadRequest, cID)
	pending := changeTopology(t, a, http.MethodPatch, "/grid/api/v1/topology/sites?force=true", without, http.StatusOK, cID)
	if !maps.Equal(pending, all("Pending Removal", "Connected")) {
		t.Fatalf("forced removal %v", pending)
	}
	c.Heal(0, 1)
	awaitJPDs(t, a, "B ONLINE again", map[string]jpdStatus{
		aID: {code: "ONLINE", local: true}, bID: {code: "ONLINE"}, cID: {code: "ONLINE"},
	})
	awaitSites(t, a, "B still pending until an update", all("Pending Removal", "Connected"))
	// The update completes the removal only if B reads answering when it
	// lands; one that lands in a lapse of B's liveness (#2046) keeps B
	// pending without a refusal, so it is sent again once B reads ONLINE.
	var removed map[string]string
	for deadline := time.Now().Add(livenessWait); ; {
		awaitOnline(t, a, bID)
		removed = gridSites(t, a, http.MethodPatch, "/grid/api/v1/topology/sites", `{"description":"two sites"}`, http.StatusOK)
		if removed[bID] != "Pending Removal" || time.Now().After(deadline) {
			break
		}
		t.Logf("B still pending after an update that found it lapsed, retrying: %v", removed)
	}
	if !maps.Equal(removed, map[string]string{aID: "Connected", cID: "Connected"}) {
		t.Fatalf("after the retried removal %v", removed)
	}
	if status, body := a.Do(t, http.MethodDelete, "/grid/api/v1/topology/sites", ""); status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", status, body)
	}
}
