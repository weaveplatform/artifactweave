package peers_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"maps"
	"net/http"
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
	header := http.Header{"Content-Type": {"application/json"}}
	status, _, out := in.DoHeader(t, method, path, body, header)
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
	awaitJPDs(t, a, "every JPD ONLINE", map[string]jpdStatus{
		aID: {code: "ONLINE", local: true}, bID: {code: "ONLINE"}, cID: {code: "ONLINE"},
	})
	site := func(id string) string { return `{"site_name":"` + id + `"}` }
	created := gridSites(t, a, http.MethodPost, "/grid/api/v1/topology",
		`{"name":"Sites","sites":[`+site(aID)+`,`+site(bID)+`,`+site(cID)+`]}`, http.StatusCreated)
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
	gridSites(t, a, http.MethodPatch, "/grid/api/v1/topology/sites", without, http.StatusBadRequest)
	pending := gridSites(t, a, http.MethodPatch, "/grid/api/v1/topology/sites?force=true", without, http.StatusOK)
	if !maps.Equal(pending, all("Pending Removal", "Connected")) {
		t.Fatalf("forced removal %v", pending)
	}
	c.Heal(0, 1)
	awaitJPDs(t, a, "B ONLINE again", map[string]jpdStatus{
		aID: {code: "ONLINE", local: true}, bID: {code: "ONLINE"}, cID: {code: "ONLINE"},
	})
	awaitSites(t, a, "B still pending until an update", all("Pending Removal", "Connected"))
	removed := gridSites(t, a, http.MethodPatch, "/grid/api/v1/topology/sites", `{"description":"two sites"}`, http.StatusOK)
	if !maps.Equal(removed, map[string]string{aID: "Connected", cID: "Connected"}) {
		t.Fatalf("after the retried removal %v", removed)
	}
	if status, body := a.Do(t, http.MethodDelete, "/grid/api/v1/topology/sites", ""); status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", status, body)
	}
}
