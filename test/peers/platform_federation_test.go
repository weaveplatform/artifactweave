package peers_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccPlatformFederationSQLite(t *testing.T) {
	t.Parallel()
	testPlatformFederation(t, peers.SQLite)
}

func TestAccPlatformFederationPostgres(t *testing.T) {
	t.Parallel()
	testPlatformFederation(t, peers.Postgres)
}

// platform is the P14 qualification world: A the source and controller,
// B and C its followers, Access Federation targets and topology sites.
type platform struct {
	c          *peers.Cluster
	a, b, x    *peers.Instance
	aID, bID   string
	cID        string
	tok        issued
	federation string
}

// world is an accessWorld bound to the running subtest, whose t alone may
// stop it.
func (p *platform) world(t *testing.T) *accessWorld {
	return &accessWorld{t: t, c: p.c, a: p.a, b: p.b, x: p.x, aid: p.aID}
}

// resume asks a full broadcast of each named target A has paused. The
// harness's stale window is two probe intervals, so on a loaded runner A
// can pause a target it still reaches, and only a full broadcast resumes
// one (as testGridMonitoring); the scenario's own pause is asserted
// without it.
func (p *platform) resume(t *testing.T, names ...string) {
	t.Helper()
	w := p.world(t)
	for _, name := range names {
		if w.target(name).Paused() {
			t.Logf("A paused target %s it still reaches; resuming it with a full broadcast", name)
			if got, body := p.a.Do(t, http.MethodPut, accessFeds+"/"+name+"/full_broadcast", ""); got != http.StatusNoContent &&
				got != http.StatusAccepted && got != http.StatusNotModified {
				t.Fatalf("full broadcast to %s: %d %s", name, got, body)
			}
		}
	}
}

// arrives waits until in answers GET path with 200, resuming any target
// paused meanwhile.
func (p *platform) arrives(t *testing.T, in *peers.Instance, path string) {
	t.Helper()
	eventually(t, in, path, func() (bool, string) {
		p.resume(t, "b", "c")
		got := status(t, in, path)
		return got == http.StatusOK, http.StatusText(got)
	})
}

// createTopology creates the topology once every site reads ONLINE on A.
// Validation refuses a site whose JPD reads OFFLINE, and on a loaded
// runner a reachable site can lapse past the two-second stale window
// between the wait and the request (#2046), so only that refusal is
// retried, within livenessWait.
func createTopology(t *testing.T, in *peers.Instance, body string, sites map[string]jpdStatus) map[string]string {
	t.Helper()
	deadline := time.Now().Add(livenessWait)
	for {
		awaitJPDs(t, in, "every site ONLINE", sites)
		got, _, out := in.DoHeader(t, http.MethodPost, "/grid/api/v1/topology", body, http.Header{"Content-Type": {"application/json"}})
		if got == http.StatusBadRequest && strings.Contains(out, `"status":"OFFLINE"`) && time.Now().Before(deadline) {
			t.Logf("a site lapsed to OFFLINE before the create landed, retrying: %s", out)
			continue
		}
		var topology struct {
			Sites []struct {
				JPDID  string `json:"jpd_id"`
				Status string `json:"status"`
			} `json:"sites"`
		}
		if got != http.StatusCreated || json.Unmarshal([]byte(out), &topology) != nil {
			t.Fatalf("create topology on %s: %d %s", in.Name, got, out)
		}
		created := map[string]string{}
		for _, s := range topology.Sites {
			created[s.JPDID] = s.Status
		}
		return created
	}
}

// testPlatformFederation qualifies P14's exit criteria together on three
// instances, each step a named subtest that needs the steps before it: A
// adds B and C as pfed followers and federates them; Grid lists the three
// JPDs and a topology of them as sites; A registers B (every entity type)
// and C (users, groups and permissions, groups named dev* and no
// permission named secret-*) as Access Federation targets through the
// REST operations; a user, groups, permissions, a project, an environment
// and a token converge on B, C's filters keep out what they name, and A's
// token authenticates on B; Grid monitoring reports each entity's delivery
// per site; a repository linked to the topology has the three sites as
// members and converges; and C, cut off past the stale window, is
// reported OFFLINE, Disconnected and undelivered, stays paused once
// healed, and recovers through a full broadcast.
//
// Every wait is on observable state, never a fixed sleep: absence on C is
// asserted only once a later change of A's arrived there, since the access
// stream applies in order.
func testPlatformFederation(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver, PeerProbeInterval: probeInterval})
	p := &platform{c: c, a: c.Instances[0], b: c.Instances[1], x: c.Instances[2]}
	p.aID, p.bID, p.cID = p.a.Identity(t).InstanceID, p.b.Identity(t).InstanceID, p.x.Identity(t).InstanceID
	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, f) {
			t.FailNow()
		}
	}

	step("pfed_lists_followers_and_federations", p.pfed)
	step("grid_reports_jpds_and_topology_sites", p.grid)
	step("access_targets_register_through_the_api", p.register)
	step("every_entity_type_converges_on_targets", p.converge)
	step("filters_exclude_what_they_name", p.filters)
	step("federated_token_authenticates_on_target", p.token)
	step("monitoring_reports_each_entity_per_site", p.monitoring)
	step("topology_linked_repository_converges", p.repository)
	step("stale_target_recovers_through_full_broadcast", p.stale)
}

// pfed adds B and C to A as followers, which pairs each with A for
// platform-federation, and federates both; A's Grid names them by their
// follower ids. B and C also pair with A for access-federation, which
// Access Federation targets need, and the three pair for federated
// repositories.
func (p *platform) pfed(t *testing.T) {
	for _, f := range []struct {
		id string
		in *peers.Instance
	}{{"follower-b", p.b}, {"follower-c", p.x}} {
		pw := &pairingWorld{t: t, a: p.a, b: f.in}
		tok := pw.token(f.in, stAccess+"platform-federation")
		pw.expect(p.a, http.MethodPost, stPfedJPD, `{"id":"`+f.id+`","url":"`+f.in.URL+`","pairing_token":"`+tok+`"}`,
			http.StatusCreated, `{"id":"`+f.id+`","url":"`+f.in.URL+`"}`)
		pw.expect(f.in, http.MethodPut, stPairing+"access-federation", tokenBody(pw.token(p.a, stAccess+"access-federation")),
			http.StatusOK, `{"message":"Trust with service access-federation was established successfully"}`)
	}
	pair(t, p.a, p.b)
	pair(t, p.a, p.x)
	pair(t, p.b, p.x)

	pw := &pairingWorld{t: t, a: p.a, b: p.b}
	pw.expect(p.a, http.MethodGet, stPfedJPD, "", http.StatusOK,
		`[{"id":"follower-b","url":"`+p.b.URL+`"},{"id":"follower-c","url":"`+p.x.URL+`"}]`)
	created := pw.expect(p.a, http.MethodPost, stPfedFederations, `{"name":"platform","connection_groups":{"source-jpd":`+
		`{"target_jpd_ids":["follower-b","follower-c"]}},"entities":`+stPfedEntities+`}`, http.StatusCreated, "")
	var f struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(created), &f); err != nil || f.ID == "" {
		t.Fatalf("federation answer %s", created)
	}
	p.federation = f.ID
	pw.expect(p.a, http.MethodGet, stPfedFederations, "", http.StatusOK, `[{"id":"`+f.ID+`","name":"platform"}]`)
	if got := pw.expect(p.a, http.MethodGet, stPfedFederations+"/"+f.ID, "", http.StatusOK, ""); !strings.Contains(got,
		`"connection_groups":{"source-jpd":{"target_jpd_ids":["follower-b","follower-c"]}}`) {
		t.Fatalf("federation %s", got)
	}
	names := gridNames(t, pw, p.a)
	if names[p.bID] != "follower-b" || names[p.cID] != "follower-c" {
		t.Fatalf("A's Grid names its followers %v", names)
	}
}

// sites is every JPD ONLINE on A, A itself local.
func (p *platform) sites() map[string]jpdStatus {
	return map[string]jpdStatus{p.aID: {code: "ONLINE", local: true}, p.bID: {code: "ONLINE"}, p.cID: {code: "ONLINE"}}
}

func (p *platform) siteStatus(cStatus string) map[string]string {
	return map[string]string{p.aID: "Connected", p.bID: "Connected", p.cID: cStatus}
}

// grid creates the topology "Sites" of the three JPDs, all Connected.
func (p *platform) grid(t *testing.T) {
	site := func(id string) string { return `{"site_name":"` + id + `"}` }
	created := createTopology(t, p.a, `{"name":"Sites","sites":[`+site(p.aID)+`,`+site(p.bID)+`,`+site(p.cID)+`]}`, p.sites())
	if !maps.Equal(created, p.siteStatus("Connected")) {
		t.Fatalf("created %v", created)
	}
	awaitSites(t, p.a, "every site Connected", p.siteStatus("Connected"))
}

// register validates and registers B and C as A's targets.
func (p *platform) register(t *testing.T) {
	w := p.world(t)
	bURL, cURL := p.b.URL+"/access", p.x.URL+"/access"
	for _, u := range []string{bURL, cURL} {
		w.must(p.a, http.MethodPost, accessFeds+"/validate_server", `{"url":"`+u+`"}`, http.StatusNoContent)
	}
	w.must(p.a, http.MethodPost, accessFeds, `{"name":"b","url":"`+bURL+`",`+
		`"entities":["users","groups","permissions","tokens","projects","environments"]}`, http.StatusCreated)
	w.must(p.a, http.MethodPost, accessFeds, `{"name":"c","url":"`+cURL+`","entities":["users","groups","permissions"],`+
		`"group_filters":{"include_patterns":["dev*"]},"permission_filters":{"exclude_patterns":["secret-*"]}}`, http.StatusCreated)
	listed := w.must(p.a, http.MethodGet, accessFeds, "", http.StatusOK)
	for _, want := range []string{`"name":"b"`, `"name":"c"`, `"include_patterns":["dev*"]`, `"exclude_patterns":["secret-*"]`} {
		if !strings.Contains(listed, want) {
			t.Errorf("listed targets lack %s: %s", want, listed)
		}
	}
}

// converge creates one of each entity type on A, and each arrives on B.
func (p *platform) converge(t *testing.T) {
	w := p.world(t)
	w.must(p.a, http.MethodPost, "/access/api/v1/environments", `{"name":"STAGE"}`, http.StatusCreated)
	w.must(p.a, http.MethodPost, "/access/api/v2/users",
		`{"username":"ana","email":"ana@example.com","password":"Ana-pass-1"}`, http.StatusCreated)
	w.must(p.a, http.MethodPost, "/access/api/v2/groups", `{"name":"dev-team","members":["ana"]}`, http.StatusCreated)
	w.must(p.a, http.MethodPost, "/access/api/v2/groups", `{"name":"ops-team","members":["ana"]}`, http.StatusCreated)
	for _, name := range []string{"p1", "secret-p"} {
		w.must(p.a, http.MethodPost, permissionsV2+name,
			`{"name":"`+name+`","repo":{"repositories":["ANY LOCAL"],"actions":{"groups":{"dev-team":["read"]}}}}`, http.StatusCreated)
	}
	w.must(p.a, http.MethodPost, "/access/api/v1/projects", `{"project_key":"fedp","display_name":"Federated"}`, http.StatusCreated)
	p.tok = w.mint()
	// Created last: C, which selects it, has applied everything before
	// it once it holds it.
	w.must(p.a, http.MethodPost, "/access/api/v2/groups", `{"name":"dev-last"}`, http.StatusCreated)

	for _, path := range []string{
		"/access/api/v2/users/ana", "/access/api/v2/groups/dev-team", "/access/api/v2/groups/ops-team",
		permissionsV2 + "p1", permissionsV2 + "secret-p", "/access/api/v1/projects/fedp", "/access/api/v2/groups/dev-last",
	} {
		p.arrives(t, p.b, path)
	}
	eventually(t, p.b, "A's environment", func() (bool, string) {
		_, body := p.b.Do(t, http.MethodGet, "/access/api/v1/environments", "")
		return strings.Contains(body, `"STAGE"`), body
	})
	_, ana := p.b.Do(t, http.MethodGet, "/access/api/v2/users/ana", "")
	if !strings.Contains(ana, "dev-team") || !strings.Contains(ana, "ops-team") {
		t.Errorf("ana on B, which filters no group, carries the memberships %s", ana)
	}
}

// filters: C holds what passes its selection and filters, and nothing
// else.
func (p *platform) filters(t *testing.T) {
	for _, path := range []string{"/access/api/v2/users/ana", "/access/api/v2/groups/dev-team", permissionsV2 + "p1"} {
		p.arrives(t, p.x, path)
	}
	p.arrives(t, p.x, "/access/api/v2/groups/dev-last")
	_, ana := p.x.Do(t, http.MethodGet, "/access/api/v2/users/ana", "")
	if !strings.Contains(ana, "dev-team") || strings.Contains(ana, "ops-team") {
		t.Errorf("ana on C carries the memberships %s", ana)
	}
	for _, path := range []string{
		"/access/api/v2/groups/ops-team", permissionsV2 + "secret-p", "/access/api/v1/projects/fedp",
	} {
		if got := status(t, p.x, path); got != http.StatusNotFound {
			t.Errorf("%s on C: %d, want 404: filtered or not selected", path, got)
		}
	}
	if _, body := p.x.Do(t, http.MethodGet, "/access/api/v1/environments", ""); strings.Contains(body, `"STAGE"`) {
		t.Errorf("C, which selects no environments, holds A's: %s", body)
	}
	// Nothing applied was echoed back onto a target's own stream.
	for _, in := range []*peers.Instance{p.b, p.x} {
		if head := in.AccessStreamHead(t); head != 0 {
			t.Errorf("%s appended %d entries to its access stream", in.Name, head)
		}
	}
}

// token: A's token authenticates on A and on B, which selects tokens, and
// not on C, which does not.
func (p *platform) token(t *testing.T) {
	if got := bearer(t, p.a, p.tok); got != http.StatusOK {
		t.Fatalf("A's token on A: %d", got)
	}
	eventually(t, p.b, "A's token authenticating", func() (bool, string) {
		p.resume(t, "b")
		got := bearer(t, p.b, p.tok)
		return got == http.StatusOK, http.StatusText(got)
	})
	if got := bearer(t, p.x, p.tok); got != http.StatusUnauthorized {
		t.Errorf("A's token on C, which selects no tokens: %d", got)
	}
}

// monitoring: A reports each entity's delivery to the sites that receive
// it, and the summary counts what the list shows.
func (p *platform) monitoring(t *testing.T) {
	both := map[string]string{p.bID: "success", p.cID: "success"}
	onlyB := map[string]string{p.bID: "success"}
	for _, tc := range []struct {
		typ  string
		want map[string]map[string]string
	}{
		{"users", map[string]map[string]string{"ana": both}},
		{"groups", map[string]map[string]string{"dev-team": both, "dev-last": both, "ops-team": onlyB}},
		{"permissions", map[string]map[string]string{"p1": both, "secret-p": onlyB}},
		{"tokens", map[string]map[string]string{p.tok.ID: onlyB}},
		{"projects", map[string]map[string]string{"fedp": onlyB}},
		{"environments", map[string]map[string]string{"STAGE": onlyB}},
	} {
		eventually(t, p.a, tc.typ+" delivered", func() (bool, string) {
			p.resume(t, "b", "c")
			got, counts := monitored(t, p.a, tc.typ)
			for id, byTarget := range tc.want {
				if !maps.Equal(got[id], byTarget) {
					return false, jsonOf(got)
				}
			}
			return counts == [3]int64{0, 0, int64(len(got))}, jsonOf(got) + " counted " + jsonOf(counts)
		})
	}
}

// repository links a federated repository to the topology: its members
// are the three sites, and a file deployed on B reaches A and C.
func (p *platform) repository(t *testing.T) {
	if got, body := p.a.Do(t, http.MethodPut, "/artifactory/api/repositories/fed-platform",
		`{"rclass":"federated","packageType":"generic","gridTopologyId":"sites"}`); got != http.StatusOK {
		t.Fatalf("create on A: %d %s", got, body)
	}
	all := []*peers.Instance{p.a, p.b, p.x}
	want := []string{member(p.a, "fed-platform"), member(p.b, "fed-platform"), member(p.x, "fed-platform")}
	slices.Sort(want)
	for _, in := range all {
		await(t, in, "fed-platform", "the three sites as members", func(r federatedRepo) bool {
			return slices.Equal(r.urls(), want)
		})
	}
	do(t, p.b, http.MethodPut, "/artifactory/fed-platform/from-b.txt", "from b", http.StatusCreated)
	awaitFile(t, all, "fed-platform/from-b.txt", "from b")
}

// stale cuts C off from A past the stale window: Grid reports C OFFLINE
// and Disconnected and A's later change undelivered there, and A pauses
// target c. Healed, C reads ONLINE and Connected but stays paused without
// the change until a full broadcast, which delivers it and resumes c.
func (p *platform) stale(t *testing.T) {
	w := p.world(t)
	p.c.Partition(0, 2)
	cut := p.sites()
	cut[p.cID] = jpdStatus{code: "OFFLINE"}
	awaitJPDs(t, p.a, "C OFFLINE across the partition", cut)
	awaitSites(t, p.a, "C Disconnected across the partition", p.siteStatus("Disconnected"))
	w.must(p.a, http.MethodPost, "/access/api/v2/groups", `{"name":"dev-late"}`, http.StatusCreated)
	eventually(t, p.a, "target c paused", func() (bool, string) {
		return w.target("c").Paused(), "active"
	})
	eventually(t, p.a, "dev-late delivered to B, not to C", func() (bool, string) {
		p.resume(t, "b")
		got, counts := monitored(t, p.a, "groups")
		atC := got["dev-late"][p.cID]
		return got["dev-late"][p.bID] == "success" && (atC == "failure" || atC == "pending") && counts[2] == int64(len(got)-1),
			jsonOf(got) + " counted " + jsonOf(counts)
	})

	p.c.Heal(0, 2)
	awaitJPDs(t, p.a, "C ONLINE once healed", p.sites())
	awaitSites(t, p.a, "C Connected once healed", p.siteStatus("Connected"))
	if !w.target("c").Paused() {
		t.Fatal("target c resumed without a full broadcast")
	}
	if got := status(t, p.x, "/access/api/v2/groups/dev-late"); got != http.StatusNotFound {
		t.Fatalf("paused C received A's change: %d", got)
	}
	if got, body := p.a.Do(t, http.MethodPut, accessFeds+"/c/full_broadcast", ""); got != http.StatusNoContent && got != http.StatusAccepted {
		t.Fatalf("full broadcast to the paused target: %d %s, want 204 or 202", got, body)
	}
	// c stays paused until C has taken the snapshot the broadcast asked
	// for, so only b is resumed meanwhile; another broadcast to c would
	// ask C for another snapshot.
	eventually(t, p.x, "dev-late by the full broadcast", func() (bool, string) {
		p.resume(t, "b")
		got := status(t, p.x, "/access/api/v2/groups/dev-late")
		return got == http.StatusOK, http.StatusText(got)
	})
	eventually(t, p.a, "target c resumed", func() (bool, string) { return !w.target("c").Paused(), "paused" })
	eventually(t, p.a, "dev-late delivered to both", func() (bool, string) {
		p.resume(t, "b")
		got, counts := monitored(t, p.a, "groups")
		return maps.Equal(got["dev-late"], map[string]string{p.bID: "success", p.cID: "success"}) &&
			counts == [3]int64{0, 0, int64(len(got))}, jsonOf(got) + " counted " + jsonOf(counts)
	})
	// C current: no snapshot left to take, so a broadcast has nothing to
	// send.
	eventually(t, p.x, "C's snapshots of A's access stream taken", func() (bool, string) {
		return !p.x.Queued(t, streamsync.FullSyncKind, p.aID+" "+model.AccessStream), "queued"
	})
	eventually(t, p.a, "a full broadcast to c answering current", func() (bool, string) {
		got, _ := p.a.Do(t, http.MethodPut, accessFeds+"/c/full_broadcast", "")
		return got == http.StatusNotModified, http.StatusText(got)
	})
	// The federation and its followers outlived the partition.
	pw := &pairingWorld{t: t, a: p.a, b: p.x}
	if got := pw.expect(p.a, http.MethodGet, stPfedFederations+"/"+p.federation, "", http.StatusOK, ""); !strings.Contains(got,
		`"target_jpd_ids":["follower-b","follower-c"]`) {
		t.Fatalf("federation after the partition: %s", got)
	}
}
