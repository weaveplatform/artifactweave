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

func TestAccGridJPDsSQLite(t *testing.T) {
	t.Parallel()
	testGridJPDs(t, peers.SQLite)
}

func TestAccGridJPDsPostgres(t *testing.T) {
	t.Parallel()
	testGridJPDs(t, peers.Postgres)
}

// jpdStatus is what GET /grid/api/v1/jpds says of each JPD, by ID.
type jpdStatus struct {
	code  string
	local bool
}

func gridJPDs(t *testing.T, in *peers.Instance) map[string]jpdStatus {
	t.Helper()
	status, body := in.Do(t, http.MethodGet, "/grid/api/v1/jpds", "")
	var list []struct {
		ID     string `json:"id"`
		Local  bool   `json:"local"`
		Status struct {
			Code string `json:"code"`
		} `json:"status"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil {
		t.Fatalf("GET /grid/api/v1/jpds on %s: %d %s", in.Name, status, body)
	}
	out := map[string]jpdStatus{}
	for _, j := range list {
		out[j.ID] = jpdStatus{code: j.Status.Code, local: j.Local}
	}
	return out
}

// awaitJPDs polls in's JPD list until it is exactly want.
func awaitJPDs(t *testing.T, in *peers.Instance, what string, want map[string]jpdStatus) {
	t.Helper()
	deadline := time.Now().Add(livenessWait)
	for {
		got := gridJPDs(t, in)
		if maps.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s's JPDs never showed %s: got %v, want %v", in.Name, what, got, want)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// testGridJPDs pairs A with B and with C, each reading its peers' status
// every second, and follows A's Grid JPD list (#2005): A itself, local,
// and both peers ONLINE; B OFFLINE across a partition while C stays
// ONLINE; B ONLINE once healed; C UNAUTHORIZED while A holds a key C does
// not sign with, and ONLINE once it is restored.
func testGridJPDs(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver, PeerProbeInterval: probeInterval})
	a, b, cc := c.Instances[0], c.Instances[1], c.Instances[2]
	aID, bID, cID := a.Identity(t), b.Identity(t), cc.Identity(t)
	pair(t, a, b)
	pair(t, a, cc)

	all := func(bCode, cCode string) map[string]jpdStatus {
		return map[string]jpdStatus{
			aID.InstanceID: {code: "ONLINE", local: true},
			bID.InstanceID: {code: bCode}, cID.InstanceID: {code: cCode},
		}
	}
	awaitJPDs(t, a, "every JPD ONLINE", all("ONLINE", "ONLINE"))

	c.Partition(0, 1)
	awaitJPDs(t, a, "B OFFLINE across a partition", all("OFFLINE", "ONLINE"))
	c.Heal(0, 1)
	awaitJPDs(t, a, "B ONLINE once healed", all("ONLINE", "ONLINE"))

	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a.SetPeerKey(t, cID.InstanceID, other)
	awaitJPDs(t, a, "C UNAUTHORIZED for answers that do not verify", all("ONLINE", "UNAUTHORIZED"))
	a.SetPeerKey(t, cID.InstanceID, cID.PublicKey)
	awaitJPDs(t, a, "C ONLINE with the key restored", all("ONLINE", "ONLINE"))

	// B is paired with A alone: it lists A and itself.
	awaitJPDs(t, b, "itself and A", map[string]jpdStatus{
		bID.InstanceID: {code: "ONLINE", local: true}, aID.InstanceID: {code: "ONLINE"},
	})
}
