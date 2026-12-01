package peers_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccFederatedTopologyMembersSQLite(t *testing.T) {
	t.Parallel()
	testFederatedTopologyMembers(t, peers.SQLite)
}

func TestAccFederatedTopologyMembersPostgres(t *testing.T) {
	t.Parallel()
	testFederatedTopologyMembers(t, peers.Postgres)
}

// testFederatedTopologyMembers links a federated repository on A to a Grid
// topology of A and B (#2012), with C paired to both but not a site: the
// repository's members are exactly the sites, and content converges across
// them and not to C. Adding C as a site makes it a member that receives
// the repository and its changes; removing B drops it, so B receives
// nothing more. A link to no topology is refused.
func testFederatedTopologyMembers(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver, PeerProbeInterval: probeInterval})
	a, b, cc := c.Instances[0], c.Instances[1], c.Instances[2]
	aID, bID, cID := a.Identity(t).InstanceID, b.Identity(t).InstanceID, cc.Identity(t).InstanceID
	pair(t, a, b)
	pair(t, a, cc)
	pair(t, b, cc)
	site := func(id string) string { return `{"site_name":"` + id + `"}` }
	sites := func(ids ...string) string {
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			out = append(out, site(id))
		}
		return strings.Join(out, ",")
	}
	changeTopology(t, a, http.MethodPost, "/grid/api/v1/topology", `{"name":"Members","sites":[`+sites(aID, bID)+`]}`,
		http.StatusCreated, aID, bID)

	if status, body := a.Do(t, http.MethodPut, "/artifactory/api/repositories/fed-nowhere",
		`{"rclass":"federated","packageType":"generic","gridTopologyId":"nowhere"}`); status != http.StatusBadRequest ||
		!strings.Contains(body, "Grid topology 'nowhere' does not exist") {
		t.Fatalf("unknown topology: %d %s", status, body)
	}

	// The members are the sites; the list the request sends is replaced.
	create := `{"rclass":"federated","packageType":"generic","gridTopologyId":"members",` +
		`"members":[{"url":"` + member(cc, "fed") + `","enabled":true}]}`
	if status, body := a.Do(t, http.MethodPut, "/artifactory/api/repositories/fed", create); status != http.StatusOK {
		t.Fatalf("create on %s: %d %s", a.Name, status, body)
	}
	exactly := func(ins ...*peers.Instance) func(federatedRepo) bool {
		want := make([]string, 0, len(ins))
		for _, in := range ins {
			want = append(want, member(in, "fed"))
		}
		slices.Sort(want)
		return func(r federatedRepo) bool { return slices.Equal(r.urls(), want) }
	}
	for _, in := range []*peers.Instance{a, b} {
		await(t, in, "fed", "the sites A and B as members", exactly(a, b))
	}
	// Each instance is its own Grid, so B's copy holds no link to A's
	// topology.
	if status, body := b.Do(t, http.MethodGet, "/artifactory/api/repositories/fed", ""); status != http.StatusOK ||
		strings.Contains(body, "gridTopologyId") {
		t.Fatalf("B's copy: %d %s", status, body)
	}
	do(t, a, http.MethodPut, "/artifactory/fed/one.txt", "one", http.StatusCreated)
	do(t, b, http.MethodPut, "/artifactory/fed/two.txt", "two", http.StatusCreated)
	awaitFile(t, []*peers.Instance{a, b}, "fed/one.txt", "one")
	awaitFile(t, []*peers.Instance{a, b}, "fed/two.txt", "two")
	if _, found := readRepo(t, cc, "fed"); found {
		t.Fatal("C, no site, received the repository")
	}

	// C joins the topology and so the federation.
	changeTopology(t, a, http.MethodPatch, "/grid/api/v1/topology/members", `{"sites":[`+sites(aID, bID, cID)+`]}`,
		http.StatusOK, aID, bID, cID)
	all := []*peers.Instance{a, b, cc}
	for _, in := range all {
		await(t, in, "fed", "the three sites as members", exactly(a, b, cc))
	}
	do(t, cc, http.MethodPut, "/artifactory/fed/three.txt", "three", http.StatusCreated)
	do(t, a, http.MethodPut, "/artifactory/fed/four.txt", "four", http.StatusCreated)
	awaitFile(t, all, "fed/three.txt", "three")
	awaitFile(t, all, "fed/four.txt", "four")

	// B leaves the topology and so the federation. An unforced removal
	// needs B answering too, so B is live alongside the remaining sites.
	changeTopology(t, a, http.MethodPatch, "/grid/api/v1/topology/members", `{"sites":[`+sites(aID, cID)+`]}`,
		http.StatusOK, aID, bID, cID)
	for _, in := range []*peers.Instance{a, cc} {
		await(t, in, "fed", "the sites A and C as members", exactly(a, cc))
	}
	do(t, a, http.MethodPut, "/artifactory/fed/five.txt", "five", http.StatusCreated)
	awaitFile(t, []*peers.Instance{a, cc}, "fed/five.txt", "five")
	absent(t, []*peers.Instance{b}, "fed/five.txt")
}
