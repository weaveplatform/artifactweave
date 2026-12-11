package peers_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/test/peers"
)

// maintStuckAfter is the stuck threshold the scenario's instances run with,
// in place of production's hour.
const maintStuckAfter = 2 * time.Second

// TestAccDistributionMaintenanceInstance is the production runtime with the
// stuck threshold shortened through the test seam
// (RuntimeOptions.DistributionStuckAfter).
func TestAccDistributionMaintenanceInstance(t *testing.T) {
	peers.RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		opts.DistributionStuckAfter = maintStuckAfter
		rt, err := app.OpenRuntime(ctx, cfg, log, opts)
		if err != nil {
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

func TestAccDistributionMaintenanceSQLite(t *testing.T) {
	t.Parallel()
	testDistributionMaintenance(t, peers.SQLite)
}

func TestAccDistributionMaintenancePostgres(t *testing.T) {
	t.Parallel()
	testDistributionMaintenance(t, peers.Postgres)
}

// stuckEntry is a stuck_distributions entry.
type stuckEntry struct {
	ID     int64  `json:"distributionTrackerId"`
	Name   string `json:"bundleName"`
	Schema string `json:"releaseBundlesSchema"`
	Status string `json:"status"`
}

// testDistributionMaintenance drives dynamic distribution and the
// maintenance operations over two instances (DIST-07, #2101). A dynamic
// distribution creates, signs and distributes a version in one call and
// the edge places its files; one whose rules select no edge, or whose
// queries resolve no artifact, answers 400 and creates nothing. A job queued while the edge is partitioned is
// listed as stuck once past the threshold; UNLOCK_STUCK's dry run changes
// nothing, its run fails the job with "Unlocked by maintenance", and the
// token does not run twice. distributeByLastDays redistributes the
// completed dynamic version and not the unlocked one. STOP_ALL ends a job
// queued while partitioned as aborted.
func testDistributionMaintenance(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver, InstanceTest: "TestAccDistributionMaintenanceInstance",
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
	})
	src, edge := c.Instances[0], c.Instances[1]
	c.PairDistribution(0, 1)

	do(t, src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	for _, f := range []string{"a.bin", "b.bin"} {
		do(t, src, http.MethodPut, "/artifactory/libs/"+f, f+" content", http.StatusCreated)
	}
	key := newSigningKey(t, "dist secret")
	if r := reportOf(t, expect(t, src, http.MethodPost, pgpKeys,
		uploadBody(t, "dist", key, map[string]any{"propagate_to_edge_nodes": true}), http.StatusOK)); r.Report.Status != "SUCCESS" {
		t.Fatalf("key propagation: %+v", r)
	}
	// A dynamic distribution has no auto_create_missing_repositories, so
	// the edge holds the target repository.
	do(t, edge, http.MethodPut, "/artifactory/api/repositories/dist", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	signed := http.Header{"X-Gpg-Passphrase": {"dist secret"}, "Content-Type": {"application/json"}}
	query := func(target string) string {
		return `{"aql":"items.find({\"repo\":\"libs\"})","mappings":[{"input":"libs/(.*)","output":"dist/` + target + `/$1"}]}`
	}
	const (
		versions    = "/distribution/api/v1/release_bundle"
		maintenance = "/distribution/api/v1/maintenance"
	)

	// Dynamic distribution: 202 with the tracker and the generated version,
	// whose files the edge places, and whose tracker completes.
	status, _, out := src.DoHeader(t, http.MethodPost, "/distribution/api/v1/dynamic/distribute",
		`{"distribution_rules":[{"site_name":"edge-pt"}],"spec":{"queries":[`+query("dyn")+`]}}`, signed)
	var dyn struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if status != http.StatusAccepted || json.Unmarshal([]byte(out), &dyn) != nil || dyn.ID <= 0 || dyn.Name == "" || dyn.Version == "" {
		t.Fatalf("dynamic distribution: %d %s", status, out)
	}
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{edge}, "dist/dyn/"+f, f+" content")
	}
	eventually(t, src, dyn.Name+" completed", func() (bool, string) {
		got := latestTracker(t, src, dyn.Name, dyn.Version)
		return got.Status == "Completed", got.Status
	})
	countVersions := func() int {
		t.Helper()
		var list []json.RawMessage
		if err := json.Unmarshal([]byte(expect(t, src, http.MethodGet, versions, "", http.StatusOK)), &list); err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	before := countVersions()
	status, _, out = src.DoHeader(t, http.MethodPost, "/distribution/api/v1/dynamic/distribute",
		`{"distribution_rules":[{"site_name":"nowhere"}],"spec":{"queries":[`+query("none")+`]}}`, signed)
	if status != http.StatusBadRequest || !strings.Contains(out, "The distribution rules select no edge") || countVersions() != before {
		t.Fatalf("a dynamic distribution to no edge: %d %s", status, out)
	}
	status, _, out = src.DoHeader(t, http.MethodPost, "/distribution/api/v1/dynamic/distribute",
		`{"distribution_rules":[{"site_name":"edge-pt"}],"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs\",\"name\":\"none\"})"}]}}`, signed)
	if status != http.StatusBadRequest || countVersions() != before {
		t.Fatalf("a dynamic distribution resolving no artifact: %d %s", status, out)
	}

	// A job queued while the edge is partitioned is stuck past the
	// threshold.
	status, _, out = src.DoHeader(t, http.MethodPost, versions,
		`{"name":"app","version":"1","sign_immediately":true,"spec":{"queries":[`+query("app")+`]}}`, signed)
	if status != http.StatusCreated {
		t.Fatalf("create app/1: %d %s", status, out)
	}
	c.Partition(0, 1)
	var queued struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/app/1",
		`{"distribution_rules":[{"site_name":"edge-pt"}]}`, http.StatusAccepted)), &queued); err != nil {
		t.Fatal(err)
	}
	stuck := func() []stuckEntry {
		t.Helper()
		var list []stuckEntry
		if err := json.Unmarshal([]byte(expect(t, src, http.MethodGet, maintenance+"/stuck_distributions", "", http.StatusOK)), &list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	eventually(t, src, "app/1 stuck", func() (bool, string) {
		list := stuck()
		ok := len(list) == 1 && list[0].ID == queued.ID && list[0].Name == "app" && list[0].Schema == "RBV1" && list[0].Status == "QUEUED"
		return ok, fmtJSON(list)
	})

	token := func(action string) string {
		t.Helper()
		var got struct {
			Token string `json:"token"`
		}
		out := expect(t, src, http.MethodGet, maintenance+"/generate_token/"+action, "", http.StatusOK)
		if err := json.Unmarshal([]byte(out), &got); err != nil || got.Token == "" {
			t.Fatalf("a %s token: %v", action, err)
		}
		return got.Token
	}
	execute := func(action, query, tok string, want int) string {
		t.Helper()
		status, _, out := src.DoHeader(t, http.MethodPost, maintenance+"/execute/"+action+query, tok,
			http.Header{"Content-Type": {"text/plain"}})
		if status != want {
			t.Fatalf("execute %s%s: %d %s, want %d", action, query, status, out, want)
		}
		return out
	}
	if out := execute("UNLOCK_STUCK", "", token("UNLOCK_STUCK"), http.StatusAccepted); !strings.Contains(out, `"unlocked":false`) {
		t.Fatalf("dry run: %s", out)
	}
	if got := latestTracker(t, src, "app", "1"); got.Status != "In queue" {
		t.Fatalf("app/1 after the dry run: %+v", got)
	}
	unlock := token("UNLOCK_STUCK")
	if out := execute("UNLOCK_STUCK", "?dryRun=false", unlock, http.StatusAccepted); !strings.Contains(out, `"unlocked":true`) {
		t.Fatalf("unlock: %s", out)
	}
	execute("UNLOCK_STUCK", "?dryRun=false", unlock, http.StatusBadRequest)
	unlocked := func() {
		t.Helper()
		got := latestTracker(t, src, "app", "1")
		if got.Status != "Failed" || got.Sites[0].GeneralError != "Unlocked by maintenance" {
			t.Fatalf("app/1 unlocked: %+v", got)
		}
	}
	unlocked()
	if list := stuck(); len(list) != 0 {
		t.Fatalf("stuck after the unlock: %+v", list)
	}
	// The pause lets a push the source began before the unlock fail while
	// the edge is still cut off; one that reached the edge after the heal
	// would deliver what it read, as a push in flight at any abort does
	// (the DIST-05 distribute scenario pauses for the same reason).
	time.Sleep(2 * time.Second)
	c.Heal(0, 1)
	// The edge reports the job once the healed stream reaches it; the
	// source's record of the unlock stands, and the withdrawn entries
	// place nothing.
	time.Sleep(3 * time.Second)
	unlocked()
	absent(t, []*peers.Instance{edge}, "dist/app/a.bin")

	// distributeByLastDays redistributes the completed dynamic version, not
	// the unlocked one; a window over 7 days and an unknown edge answer 400.
	today := time.Now().UTC().Format(time.DateOnly)
	var redistributed struct {
		Total     int      `json:"totalTriggered"`
		Triggered []string `json:"triggered"`
	}
	if err := json.Unmarshal([]byte(expect(t, src, http.MethodPost, maintenance+"/distributeByLastDays",
		`{"date":"`+today+`","lastNumberOfDays":2,"edgeName":"edge-pt"}`, http.StatusOK)), &redistributed); err != nil ||
		redistributed.Total != 1 || len(redistributed.Triggered) != 1 ||
		redistributed.Triggered[0] != "release-bundles/"+dyn.Name+"/"+dyn.Version {
		t.Fatalf("redistributed %+v, %v", redistributed, err)
	}
	eventually(t, src, dyn.Name+" redistributed", func() (bool, string) {
		got := latestTracker(t, src, dyn.Name, dyn.Version)
		return got.Status == "Completed" && got.ID.String() != "" && got.ID.String() != strconv.FormatInt(dyn.ID, 10), got.Status
	})
	expect(t, src, http.MethodPost, maintenance+"/distributeByLastDays",
		`{"date":"`+today+`","lastNumberOfDays":8,"edgeName":"edge-pt"}`, http.StatusBadRequest)
	expect(t, src, http.MethodPost, maintenance+"/distributeByLastDays",
		`{"date":"`+today+`","lastNumberOfDays":1,"edgeName":"edge-fr"}`, http.StatusBadRequest)

	// STOP_ALL ends a job queued while the edge is partitioned as aborted.
	c.Partition(0, 1)
	expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/app/1", `{"distribution_rules":[{"site_name":"edge-pt"}]}`, http.StatusAccepted)
	out = execute("STOP_ALL", "?dryRun=false", token("STOP_ALL"), http.StatusAccepted)
	if !strings.Contains(out, `"tasksQueueFlushed":true`) || !strings.Contains(out, `"affectedTrackers":1`) ||
		!strings.Contains(out, `"affectedEdgeTrackers":1`) {
		t.Fatalf("stop all: %s", out)
	}
	if got := latestTracker(t, src, "app", "1"); got.Status != "Failed" || got.Sites[0].GeneralError != "Distribution aborted" {
		t.Fatalf("app/1 stopped: %+v", got)
	}
	c.Heal(0, 1)
}

func fmtJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
