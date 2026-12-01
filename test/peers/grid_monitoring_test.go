package peers_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccGridMonitoringSQLite(t *testing.T) {
	t.Parallel()
	testGridMonitoring(t, peers.SQLite)
}

func TestAccGridMonitoringPostgres(t *testing.T) {
	t.Parallel()
	testGridMonitoring(t, peers.Postgres)
}

const monitoringPath = "/grid/api/v1/topology/sites/monitoring/entities"

// monitoredUsers lists the users in's Grid monitoring reports, each with
// its status by target JPD id, and the summary's users counts.
func monitoredUsers(t *testing.T, in *peers.Instance) (map[string]map[string]string, [3]int64) {
	t.Helper()
	return monitored(t, in, "users")
}

// monitored lists the entities of type typ in's Grid monitoring reports,
// each with its status by target JPD id, and the summary's counts of that
// type: failure, in progress and success.
func monitored(t *testing.T, in *peers.Instance, typ string) (map[string]map[string]string, [3]int64) {
	t.Helper()
	status, body := in.Do(t, http.MethodGet, monitoringPath+"?entity_type="+typ, "")
	var page struct {
		Entities []struct {
			ID      string `json:"entity_id"`
			Targets []struct {
				Target string `json:"target_jpd_id"`
				Status string `json:"status"`
			} `json:"targets"`
		} `json:"entities"`
		Total int `json:"total_count"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil || page.Total != len(page.Entities) {
		t.Fatalf("monitoring list on %s: %d %s", in.Name, status, body)
	}
	out := map[string]map[string]string{}
	for _, e := range page.Entities {
		out[e.ID] = map[string]string{}
		for _, tg := range e.Targets {
			out[e.ID][tg.Target] = tg.Status
		}
	}
	status, body = in.Do(t, http.MethodGet, monitoringPath+"/summary", "")
	var summary struct {
		Types []struct {
			Type   string `json:"entity_type"`
			Counts struct {
				Failure    int64 `json:"failure"`
				InProgress int64 `json:"in_progress"`
				Success    int64 `json:"success"`
			} `json:"counts"`
		} `json:"entity_types"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &summary) != nil {
		t.Fatalf("monitoring summary on %s: %d %s", in.Name, status, body)
	}
	var counts [3]int64
	for _, c := range summary.Types {
		if c.Type == typ {
			counts = [3]int64{c.Counts.Failure, c.Counts.InProgress, c.Counts.Success}
		}
	}
	return out, counts
}

// testGridMonitoring follows Grid monitoring on a source, A, of a topology
// with two Access Federation targets (TOPO-05, #2011): a user's change is
// pending at B while B is inactive and moves to success once B is
// activated; at C, cut off from A, a later change fails, and it succeeds
// once C is reachable again (after the full broadcast a target paused in
// the meantime needs). The summary's users counts match the list
// throughout.
func testGridMonitoring(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver, PeerProbeInterval: probeInterval})
	a, b, x := c.Instances[0], c.Instances[1], c.Instances[2]
	aID, bID, cID := a.Identity(t).InstanceID, b.Identity(t).InstanceID, x.Identity(t).InstanceID
	for _, to := range []*peers.Instance{b, x} {
		pw := &pairingWorld{t: t, a: a, b: to}
		pw.expect(to, http.MethodPut, stPairing+"access-federation", tokenBody(pw.token(a, stAccess+"access-federation")),
			http.StatusOK, `{"message":"Trust with service access-federation was established successfully"}`)
	}
	awaitJPDs(t, a, "every JPD ONLINE", map[string]jpdStatus{
		aID: {code: "ONLINE", local: true}, bID: {code: "ONLINE"}, cID: {code: "ONLINE"},
	})
	site := func(id string) string { return `{"site_name":"` + id + `"}` }
	w := &accessWorld{t: t, c: c, a: a, b: b, x: x, aid: aID}
	w.must(a, http.MethodPost, "/grid/api/v1/topology",
		`{"name":"Sites","sites":[`+site(aID)+`,`+site(bID)+`,`+site(cID)+`]}`, http.StatusCreated)

	targets := a.AccessFederation(t)
	users := []model.FederatedEntity{model.EntityUsers}
	for _, tg := range []model.AccessFederationTarget{
		{Name: "b", PeerInstanceID: bID, Entities: users},
		{Name: "c", PeerInstanceID: cID, Active: true, Entities: users},
	} {
		if _, err := targets.Register(t.Context(), tg); err != nil {
			t.Fatalf("register %s: %v", tg.Name, err)
		}
	}
	// resume broadcasts to each named active target A has paused. On a slow
	// runner a request can outlast the stale window (two probe intervals),
	// so A may pause a reachable target too, and only a full broadcast
	// resumes it; its changes then stay pending rather than being sent.
	resume := func(names ...string) error {
		for _, name := range names {
			if tg := w.target(name); tg.Active && tg.Paused() {
				if _, err := targets.Broadcast(t.Context(), name); err != nil {
					return err
				}
			}
		}
		return nil
	}
	// await waits until A reports want for each listed user, and the
	// summary counts what the list shows.
	await := func(what string, want map[string]map[string]string) {
		t.Helper()
		eventually(t, a, what, func() (bool, string) {
			if err := resume("b", "c"); err != nil {
				return false, err.Error()
			}
			got, counts := monitoredUsers(t, a)
			var listed [3]int64
			for _, byTarget := range got {
				worst := 2
				for _, s := range byTarget {
					switch s {
					case "failure":
						worst = 0
					case "pending", "in_progress":
						worst = min(worst, 1)
					}
				}
				listed[worst]++
			}
			for id, byTarget := range want {
				if !maps.Equal(got[id], byTarget) {
					return false, jsonOf(got)
				}
			}
			return counts == listed, jsonOf(got) + " counted " + jsonOf(counts)
		})
	}

	w.must(a, http.MethodPost, "/access/api/v2/users",
		`{"username":"ana","email":"ana@example.com","password":"Ana-pass-1"}`, http.StatusCreated)
	await("ana pending at inactive B, delivered to C", map[string]map[string]string{
		"ana": {bID: "pending", cID: "success"},
	})
	w.await(x, "/access/api/v2/users/ana", http.StatusOK)

	tb := w.target("b")
	tb.Active = true
	if _, err := targets.Update(t.Context(), tb); err != nil {
		t.Fatal(err)
	}
	await("ana delivered to B once active", map[string]map[string]string{
		"ana": {bID: "success", cID: "success"},
	})
	w.await(b, "/access/api/v2/users/ana", http.StatusOK)

	// Bob's change is pushed to C at once and fails; should A first find C
	// silent beyond the stale window, C is paused instead and the change
	// stays pending. Either way it is not delivered.
	c.Partition(0, 2)
	w.must(a, http.MethodPost, "/access/api/v2/users",
		`{"username":"bob","email":"bob@example.com","password":"Bob-pass-1"}`, http.StatusCreated)
	eventually(t, a, "bob undelivered at C across the partition", func() (bool, string) {
		if err := resume("b"); err != nil {
			return false, err.Error()
		}
		got, counts := monitoredUsers(t, a)
		atC := got["bob"][cID]
		return got["bob"][bID] == "success" && (atC == "failure" || atC == "pending") &&
				counts[2] == 1 && counts[0]+counts[1] == 1,
			jsonOf(got) + " counted " + jsonOf(counts)
	})
	awaitPeer(t, a, cID, "OFFLINE", hasStatus(model.PeerOffline))
	if got, _ := monitoredUsers(t, a); got["bob"][cID] == "success" || got["ana"][cID] != "success" {
		t.Fatalf("C cut off: %s", jsonOf(got))
	}
	if got := status(t, x, "/access/api/v2/users/bob"); got != http.StatusNotFound {
		t.Fatalf("bob reached C across the partition: %d", got)
	}

	c.Heal(0, 2)
	awaitPeer(t, a, cID, "ONLINE", hasStatus(model.PeerOnline))
	eventually(t, a, "bob delivered to C once healed", func() (bool, string) {
		if err := resume("b", "c"); err != nil {
			return false, err.Error()
		}
		got, counts := monitoredUsers(t, a)
		return maps.Equal(got["bob"], map[string]string{bID: "success", cID: "success"}) && counts == [3]int64{0, 0, 2},
			jsonOf(got) + " counted " + jsonOf(counts)
	})
	w.await(x, "/access/api/v2/users/bob", http.StatusOK)
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v) //nolint:errchkjson // maps and arrays of strings and numbers
	return string(b)
}
