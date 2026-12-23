package peers_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccFederatedAdoptedConfigurationSQLite(t *testing.T) {
	t.Parallel()
	testFederatedAdoptedConfiguration(t, peers.SQLite)
}

func TestAccFederatedAdoptedConfigurationPostgres(t *testing.T) {
	t.Parallel()
	testFederatedAdoptedConfiguration(t, peers.Postgres)
}

// testFederatedAdoptedConfiguration holds the interleaving that failed
// TestAccFederatedMonitoring by chance: D changes its configuration while it
// cannot reach A or B, takes A's configuration from a configSync, and A then
// makes and acknowledges a change of its own. D's configSync to A, still
// queued for the change D no longer holds, must not send A's earlier
// configuration back over the newer one.
func testFederatedAdoptedConfiguration(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver})
	all := c.Instances
	a, b, d := all[0], all[1], all[2]
	pair(t, a, b)
	pair(t, a, d)
	pair(t, b, d)
	federate(t, all, "fed", "generic")
	const base = "/artifactory/api/federation/"

	c.Cut(2, 0)
	c.Cut(2, 1)
	do(t, d, http.MethodPost, "/artifactory/api/repositories/fed", `{"description":"drifted member"}`, http.StatusOK)
	await(t, d, "fed", "its own change", func(r federatedRepo) bool { return r.Description == "drifted member" })
	do(t, a, http.MethodPost, base+"configSync/fed", "", http.StatusOK)
	eventually(t, a, "configuration repaired", func() (bool, string) {
		status, body := a.Do(t, http.MethodGet, base+"inconsistentRepos", "")
		var keys []string
		return status == http.StatusOK && json.Unmarshal([]byte(body), &keys) == nil && len(keys) == 0, body
	})

	// D's first runs read its own change and are still retrying against the
	// cut. That change is D's to send whenever it gets through, which is a
	// different matter from sending A's configuration back, so the scenario
	// lets those runs end before D can reach anyone.
	keys := []string{a.Identity(t).InstanceID + "/fed", b.Identity(t).InstanceID + "/fed"}
	for _, key := range keys {
		eventually(t, d, "no configSync run in flight for "+key, func() (bool, string) {
			return d.BetweenRuns(t, federated.ConfigSyncKind, key), "running"
		})
	}

	// A cannot tell D of its next change, so D keeps the configuration it
	// adopted, in which A is enabled, for as long as the scenario needs.
	c.Cut(0, 2)
	do(t, a, http.MethodPost, "/artifactory/api/repositories/fed", membersBody(all, "fed", a), http.StatusOK)
	awaitFederationState(t, a, "fed", "DISABLED")

	// D reaches A again. Its item for A ends either way, so its absence is
	// an event to wait on: delivered, it would have enabled A again before
	// it ended; superseded, it ends with nothing sent.
	c.Restore(2, 0)
	c.Restore(2, 1)
	for _, key := range keys {
		eventually(t, d, "no configSync left for "+key, func() (bool, string) {
			return !d.Queued(t, federated.ConfigSyncKind, key), "queued"
		})
	}
	if state := federationState(t, a, "fed"); state != "DISABLED" {
		t.Fatalf("%s's acknowledged change was undone by %s's adopted configuration: state %s", a.Name, d.Name, state)
	}
	// A's own item for D is the one that carries the change, once it can.
	c.Restore(0, 2)
	await(t, d, "fed", a.Name+" disabled", func(r federatedRepo) bool {
		for _, m := range r.Members {
			if m.URL == member(a, "fed") {
				return !m.Enabled
			}
		}
		return false
	})
	awaitFederationState(t, a, "fed", "DISABLED")
}
