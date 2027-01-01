package peers_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccAccessFederationSyncSQLite(t *testing.T) {
	t.Parallel()
	testAccessFederationSync(t, peers.SQLite)
}

func TestAccAccessFederationSyncPostgres(t *testing.T) {
	t.Parallel()
	testAccessFederationSync(t, peers.Postgres)
}

const permissionsV2 = "/artifactory/api/v2/security/permissions/"

// convergeProbeInterval is the access federation scenarios' probe interval
// until they narrow the stale window for its pause. A source pauses a
// target unseen for two intervals, and nothing but a full broadcast
// resumes it, so with the one-second probeInterval a single slow request
// on a loaded runner paused a reachable target before its first change
// arrived (#2328). An hour's interval puts the window, two hours, beyond
// any scenario's run; the first status read is an interval away, so the
// pairing's own last-seen time stands until then.
const convergeProbeInterval = time.Hour

// narrowStaleWindow restarts instance i with the one-second probeInterval,
// so a peer cut off from it turns OFFLINE and stale within seconds, and
// waits until it has read each of ids since, so none is silent when the
// scenario cuts it off. A source sends nothing to a target that is not
// behind, so no target can pause between the restart and those reads.
func narrowStaleWindow(t *testing.T, c *peers.Cluster, i int, ids ...string) {
	t.Helper()
	in := c.Instances[i]
	c.Stop(i)
	in.SetPeerProbeInterval(t, probeInterval)
	restarted := time.Now()
	c.Restart(i)
	for _, id := range ids {
		awaitPeer(t, in, id, "a read since the restart", seenSince(restarted))
	}
}

// accessWorld is a source, A, and two targets: B selecting every entity
// type, C only users and groups whose names start "dev".
type accessWorld struct {
	t       *testing.T
	c       *peers.Cluster
	a, b, x *peers.Instance
	aid     string
}

// must sends method path to in as its administrator and requires status.
func (w *accessWorld) must(in *peers.Instance, method, path, body string, status int) string {
	w.t.Helper()
	got, data := in.Do(w.t, method, path, body)
	if got != status {
		w.t.Fatalf("%s %s on %s: %d %s, want %d", method, path, in.Name, got, data, status)
	}
	return data
}

// status is the status in answers GET path with.
func status(t *testing.T, in *peers.Instance, path string) int {
	t.Helper()
	got, _ := in.Do(t, http.MethodGet, path, "")
	return got
}

// await waits until in answers GET path with want.
func (w *accessWorld) await(in *peers.Instance, path string, want int) {
	w.t.Helper()
	eventually(w.t, in, path+" answering "+http.StatusText(want), func() (bool, string) {
		got := status(w.t, in, path)
		return got == want, http.StatusText(got)
	})
}

// mint issues a token for the administrator through A's server, so the
// change reaches the access stream; the scenario's own store has no feed.
func (w *accessWorld) mint() issued {
	w.t.Helper()
	seed := issue(w.t, w.a)
	st, _, data := w.a.DoHeader(w.t, http.MethodPost, "/access/api/v1/tokens", `{"description":"federated"}`,
		http.Header{"Authorization": {"Bearer " + seed.Value}, "Content-Type": {"application/json"}})
	if st != http.StatusOK {
		w.t.Fatalf("A mints a token: %d", st)
	}
	var out struct {
		ID    string `json:"token_id"`
		Value string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(data), &out); err != nil || out.ID == "" {
		w.t.Fatal("A's token answer holds no token")
	}
	return issued(out)
}

func (w *accessWorld) target(name string) model.AccessFederationTarget {
	w.t.Helper()
	got, err := w.a.AccessFederation(w.t).Get(w.t.Context(), name)
	if err != nil {
		w.t.Fatal(err)
	}
	return got
}

// testAccessFederationSync runs the access stream (AFED-03, #2006) across
// three instances: the six entity types converge from the source to its
// targets, each its own selection; deletes and a token's revocation
// propagate; nothing is echoed; a target's own entities stay, a conflict
// is kept and reported until force_override replaces it; and a target cut
// off beyond the stale window is paused until a full broadcast.
func testAccessFederationSync(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 3, Driver: driver, PeerProbeInterval: convergeProbeInterval})
	w := &accessWorld{t: t, c: c, a: c.Instances[0], b: c.Instances[1], x: c.Instances[2]}
	w.aid = w.a.Identity(t).InstanceID
	for _, to := range []*peers.Instance{w.b, w.x} {
		pw := &pairingWorld{t: t, a: w.a, b: to}
		pw.expect(to, http.MethodPut, stPairing+"access-federation", tokenBody(pw.token(w.a, stAccess+"access-federation")),
			http.StatusOK, `{"message":"Trust with service access-federation was established successfully"}`)
	}

	// B's own group, and one of the same name as A's that differs.
	w.must(w.b, http.MethodPost, "/access/api/v2/groups", `{"name":"b-local","description":"B's"}`, http.StatusCreated)
	w.must(w.b, http.MethodPost, "/access/api/v2/groups", `{"name":"shared","description":"B's"}`, http.StatusCreated)

	targets := w.a.AccessFederation(t)
	for _, tg := range []model.AccessFederationTarget{
		{Name: "b", PeerInstanceID: w.b.Identity(t).InstanceID, Active: true, Entities: model.FederatedEntities()},
		{
			Name: "c", PeerInstanceID: w.x.Identity(t).InstanceID, Active: true,
			Entities:     []model.FederatedEntity{model.EntityUsers, model.EntityGroups},
			GroupFilters: model.PatternFilter{Include: []string{"dev*"}},
		},
	} {
		if _, err := targets.Register(t.Context(), tg); err != nil {
			t.Fatalf("register %s: %v", tg.Name, err)
		}
	}

	w.must(w.a, http.MethodPost, "/access/api/v1/environments", `{"name":"STAGE"}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v2/users",
		`{"username":"ana","email":"ana@example.com","password":"Ana-pass-1"}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v2/groups", `{"name":"dev-team","members":["ana"]}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v2/groups", `{"name":"ops-team","members":["ana"]}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v2/groups", `{"name":"shared","description":"A's"}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, permissionsV2+"p1",
		`{"name":"p1","repo":{"repositories":["ANY LOCAL"],"actions":{"groups":{"dev-team":["read"]}}}}`, http.StatusCreated)
	w.must(w.a, http.MethodPost, "/access/api/v1/projects", `{"project_key":"fedp","display_name":"Federated"}`, http.StatusCreated)
	tok := w.mint()

	// B selects every type.
	for _, p := range []string{
		"/access/api/v2/users/ana", "/access/api/v2/groups/dev-team", "/access/api/v2/groups/ops-team",
		permissionsV2 + "p1", "/access/api/v1/projects/fedp",
	} {
		w.await(w.b, p, http.StatusOK)
	}
	eventually(t, w.b, "A's environment", func() (bool, string) {
		_, body := w.b.Do(t, http.MethodGet, "/access/api/v1/environments", "")
		return strings.Contains(body, `"STAGE"`), body
	})
	eventually(t, w.b, "A's token authenticating", func() (bool, string) {
		got := bearer(t, w.b, tok)
		return got == http.StatusOK, http.StatusText(got)
	})

	// C selects users and groups named dev*: ana arrives with dev-team's
	// membership alone, and nothing else reaches it.
	w.await(w.x, "/access/api/v2/users/ana", http.StatusOK)
	w.await(w.x, "/access/api/v2/groups/dev-team", http.StatusOK)
	_, ana := w.x.Do(t, http.MethodGet, "/access/api/v2/users/ana", "")
	if !strings.Contains(ana, "dev-team") || strings.Contains(ana, "ops-team") {
		t.Fatalf("ana on C carries the memberships %s", ana)
	}
	for _, p := range []string{"/access/api/v2/groups/ops-team", permissionsV2 + "p1", "/access/api/v1/projects/fedp"} {
		if got := status(t, w.x, p); got != http.StatusNotFound {
			t.Errorf("%s on C: %d, want 404: not selected", p, got)
		}
	}
	if got := bearer(t, w.x, tok); got != http.StatusUnauthorized {
		t.Errorf("A's token on C, which selects no tokens: %d", got)
	}

	// Nothing applied was echoed back onto a target's own stream.
	for _, in := range []*peers.Instance{w.b, w.x} {
		if head := in.AccessStreamHead(t); head != 0 {
			t.Errorf("%s appended %d entries to its access stream", in.Name, head)
		}
	}

	// B keeps its own group, and its "shared", reporting the conflict.
	if _, body := w.b.Do(t, http.MethodGet, "/access/api/v2/groups/shared", ""); !strings.Contains(body, "B's") {
		t.Errorf("B's shared group was replaced without force_override: %s", body)
	}
	if got := status(t, w.b, "/access/api/v2/groups/b-local"); got != http.StatusOK {
		t.Errorf("B's own group: %d", got)
	}
	eventually(t, w.b, "the shared group's conflict reported", func() (bool, string) {
		for _, h := range w.b.HeldIdentityChanges(t, w.aid) {
			if h.Key == "shared" && h.Reason == model.HoldConflict {
				return true, ""
			}
		}
		return false, "none held"
	})
	// Every instance seeds Anything and Any Remote at its own time: equal
	// but for that, they are no conflict (#2048).
	for _, h := range w.b.HeldIdentityChanges(t, w.aid) {
		if h.Entity == "permissions" && (h.Key == "Anything" || h.Key == "Any Remote") {
			t.Errorf("B holds A's seeded permission %q (%s)", h.Key, h.Reason)
		}
	}

	// Deletes and the token's revocation propagate.
	w.must(w.a, http.MethodDelete, permissionsV2+"p1", "", http.StatusOK)
	w.must(w.a, http.MethodDelete, "/access/api/v1/tokens/"+tok.ID, "", http.StatusOK)
	w.await(w.b, permissionsV2+"p1", http.StatusNotFound)
	eventually(t, w.b, "A's revoked token refused", func() (bool, string) {
		got := bearer(t, w.b, tok)
		return got == http.StatusUnauthorized, http.StatusText(got)
	})

	// force_override: the next broadcast replaces B's shared group. The
	// built-in admin and anonymous users stay each instance's own: never
	// sent, never replaced, never reported as conflicts.
	b := w.target("b")
	b.ForceOverride = true
	if _, err := targets.Update(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	eventually(t, w.b, "A's shared group by force_override", func() (bool, string) {
		_, body := w.b.Do(t, http.MethodGet, "/access/api/v2/groups/shared", "")
		return strings.Contains(body, "A's"), body
	})
	if got := status(t, w.b, "/access/api/v2/groups/b-local"); got != http.StatusOK {
		t.Errorf("B's own group after force_override: %d", got)
	}
	if got, _ := w.b.DoAs(t, peers.AdminUser, w.b.AdminPassword, http.MethodGet, "/artifactory/api/security/users/admin", ""); got != http.StatusOK {
		t.Errorf("B's administrator signing in with B's password after force_override: %d", got)
	}
	for _, in := range []*peers.Instance{w.b, w.x} {
		for _, h := range in.HeldIdentityChanges(t, w.aid) {
			if h.Entity == "users" && (h.Key == "admin" || h.Key == "anonymous") {
				t.Errorf("%s holds A's built-in user %q (%s)", in.Name, h.Key, h.Reason)
			}
		}
	}

	// B cut off beyond the stale window is paused: what A changes meanwhile
	// waits for a full broadcast, which resumes it with A's state.
	narrowStaleWindow(t, c, 0, b.PeerInstanceID)
	c.Partition(0, 1)
	awaitPeer(t, w.a, b.PeerInstanceID, "OFFLINE", hasStatus(model.PeerOffline))
	w.must(w.a, http.MethodPost, "/access/api/v2/groups", `{"name":"late"}`, http.StatusCreated)
	eventually(t, w.a, "target b paused", func() (bool, string) {
		return w.target("b").Paused(), "active"
	})
	w.must(w.a, http.MethodDelete, "/access/api/v2/groups/ops-team", "", http.StatusNoContent)
	c.Heal(0, 1)
	awaitPeer(t, w.a, b.PeerInstanceID, "ONLINE", hasStatus(model.PeerOnline))
	if got := status(t, w.b, "/access/api/v2/groups/late"); got != http.StatusNotFound || !w.target("b").Paused() {
		t.Fatalf("B paused received A's change (%d) or resumed without a broadcast", got)
	}
	if out, err := targets.Broadcast(t.Context(), "b"); err != nil || out != accessfed.BroadcastQueued {
		t.Fatalf("full broadcast = %v, %v; want queued for A's server", out, err)
	}
	w.await(w.b, "/access/api/v2/groups/late", http.StatusOK)
	w.await(w.b, "/access/api/v2/groups/ops-team", http.StatusNotFound)
	eventually(t, w.a, "target b resumed", func() (bool, string) {
		return !w.target("b").Paused(), "paused"
	})
	eventually(t, w.a, "a broadcast answering current", func() (bool, string) {
		out, err := targets.Broadcast(t.Context(), "b")
		return err == nil && out == accessfed.BroadcastCurrent, ""
	})
}
