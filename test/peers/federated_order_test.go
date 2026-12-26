package peers_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccFederatedLateConfigurationSQLite(t *testing.T) {
	t.Parallel()
	testFederatedLateConfiguration(t, peers.SQLite)
}

func TestAccFederatedLateConfigurationPostgres(t *testing.T) {
	t.Parallel()
	testFederatedLateConfiguration(t, peers.Postgres)
}

// testFederatedLateConfiguration is testFederatedAdoptedConfiguration as it
// was first written for #2710, before it had to wait for D's runs to end:
// the cut is lifted while a run of D's that read D's own change may still
// be retrying against it. That change is older than the one A makes and
// acknowledges meanwhile, and delivered late it used to replace it (#2711,
// 4 of 6 runs). A now declines it by its stamp.
func testFederatedLateConfiguration(t *testing.T, driver peers.Driver) {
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

	// A cannot tell D of its next change, so D keeps the configuration it
	// adopted, in which A is enabled, for as long as the scenario needs.
	c.Cut(0, 2)
	do(t, a, http.MethodPost, "/artifactory/api/repositories/fed", membersBody(all, "fed", a), http.StatusOK)
	awaitFederationState(t, a, "fed", "DISABLED")

	// D reaches A again, with no wait for its runs to end first. Whatever
	// they deliver is older than what A holds.
	c.Restore(2, 0)
	c.Restore(2, 1)
	keys := []string{a.Identity(t).InstanceID + "/fed", b.Identity(t).InstanceID + "/fed"}
	for _, key := range keys {
		eventually(t, d, "no configSync left for "+key, func() (bool, string) {
			return !d.Queued(t, federated.ConfigSyncKind, key), "queued"
		})
	}
	if state := federationState(t, a, "fed"); state != "DISABLED" {
		t.Fatalf("%s's acknowledged change was undone by a configuration %s delivered late: state %s", a.Name, d.Name, state)
	}
	if r, _ := readRepo(t, a, "fed"); r.Description == "drifted member" {
		t.Fatalf("%s took %s's older change: %+v", a.Name, d.Name, r)
	}
	// A's own item for D is the one that carries the change, once it can.
	c.Restore(0, 2)
	for _, in := range []*peers.Instance{b, d} {
		await(t, in, "fed", a.Name+" disabled", func(r federatedRepo) bool {
			for _, m := range r.Members {
				if m.URL == member(a, "fed") {
					return !m.Enabled && r.Description != "drifted member"
				}
			}
			return false
		})
	}
	awaitFederationState(t, a, "fed", "DISABLED")
}

func TestAccFederatedConcurrentConfigurationSQLite(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"lower origin delivered first", "higher origin delivered first"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			testFederatedConcurrentConfiguration(t, peers.SQLite, first == "higher origin delivered first")
		})
	}
}

func TestAccFederatedConcurrentConfigurationPostgres(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"lower origin delivered first", "higher origin delivered first"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			testFederatedConcurrentConfiguration(t, peers.Postgres, first == "higher origin delivered first")
		})
	}
}

// testFederatedConcurrentConfiguration has two members change one
// repository's configuration while neither can reach the other (#2711). Both
// changes reach the same counter, so the one whose member's instance id
// sorts higher is the newer on every member. The partition heals one
// direction at a time, so the scenario decides which change is delivered
// first: every member must end on the same configuration either way.
func testFederatedConcurrentConfiguration(t *testing.T, driver peers.Driver, winnerFirst bool) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver})
	all := c.Instances
	pair(t, all[0], all[1])
	pair(t, all[0], all[2])
	pair(t, all[1], all[2])
	federate(t, all, "fed", "generic")

	// The two that change it are the first and the last; the middle one
	// hears from both in whatever order they reach it.
	loser, winner := 0, 2
	if all[loser].Identity(t).InstanceID > all[winner].Identity(t).InstanceID {
		loser, winner = winner, loser
	}
	c.Partition(0, 2)
	for _, i := range []int{loser, winner} {
		in := all[i]
		do(t, in, http.MethodPost, "/artifactory/api/repositories/fed", `{"description":"changed on `+in.Name+`"}`, http.StatusOK)
		await(t, in, "fed", "its own change", func(r federatedRepo) bool { return r.Description == "changed on "+in.Name })
	}
	wins := "changed on " + all[winner].Name

	first, second := loser, winner
	if winnerFirst {
		first, second = winner, loser
	}
	for _, from := range []int{first, second} {
		to := loser + winner - from
		c.Restore(from, to)
		key := all[to].Identity(t).InstanceID + "/fed"
		eventually(t, all[from], "its configuration delivered to "+all[to].Name, func() (bool, string) {
			return !all[from].Queued(t, federated.ConfigSyncKind, key), "queued"
		})
		// The newer change is kept where it was made, whichever of the two
		// deliveries this was.
		if r, _ := readRepo(t, all[winner], "fed"); r.Description != wins {
			t.Fatalf("%s lost its newer change after %s delivered: %+v", all[winner].Name, all[from].Name, r)
		}
	}
	for _, in := range all {
		await(t, in, "fed", "the newer change", func(r federatedRepo) bool { return r.Description == wins })
	}
	// Nothing is still on its way that could change it again.
	for _, in := range all {
		for _, other := range all {
			if in == other {
				continue
			}
			key := other.Identity(t).InstanceID + "/fed"
			eventually(t, in, "no configSync left for "+other.Name, func() (bool, string) {
				return !in.Queued(t, federated.ConfigSyncKind, key), "queued"
			})
		}
	}
	for _, in := range all {
		if r, _ := readRepo(t, in, "fed"); r.Description != wins {
			t.Fatalf("%s ended on %+v, want %q", in.Name, r, wins)
		}
	}
}
