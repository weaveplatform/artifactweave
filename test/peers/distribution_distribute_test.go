package peers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
	"github.com/weaveplatform/artifactweave/test/clienttest"
	"github.com/weaveplatform/artifactweave/test/peers"
)

// tampered prefixes the bundle names whose manifest the source's transport
// alters in transit.
const tampered = "tampered"

// tamperingTransport changes an artifact checksum in the manifest of a
// bundle named tampered* after signing. The peer transport still signs
// the resulting batch, so the edge reaches bundle verification.
type tamperingTransport struct {
	releasesapi.DistributionTransport
}

func (t tamperingTransport) Append(ctx context.Context, stream string, e releasesapi.Entry) error {
	if e.Type == releasesapi.EntryManifest {
		var m releasesapi.ManifestEntry
		if err := releasesapi.Decode(e, &m); err != nil {
			return err //nolint:wrapcheck // the test seam passes the transport's refusal through
		}
		if strings.HasPrefix(m.Name, tampered) {
			var manifest signing.Manifest
			if err := json.Unmarshal(m.Manifest, &manifest); err != nil {
				return fmt.Errorf("decode the signed fixture manifest: %w", err)
			}
			if len(manifest.Artifacts) == 0 {
				return fmt.Errorf("the signed fixture manifest has no artifacts")
			}
			manifest.Artifacts[0].Checksum = strings.Repeat("0", 64)
			var err error
			m.Manifest, err = json.Marshal(manifest)
			if err != nil {
				return fmt.Errorf("encode the changed fixture manifest: %w", err)
			}
			altered, err := releasesapi.NewEntry(releasesapi.EntryManifest, m)
			if err != nil {
				return err //nolint:wrapcheck // as above
			}
			e.Payload = altered.Payload
		}
	}
	return t.DistributionTransport.Append(ctx, stream, e) //nolint:wrapcheck // as above
}

// TestAccDistributionDistributeInstance is the production runtime with the
// tampering transport reached through the test seam
// (RuntimeOptions.DistributionTransport); releases' own distribution is
// the status sink.
func TestAccDistributionDistributeInstance(t *testing.T) {
	peers.RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		rt, err := app.OpenRuntime(ctx, cfg, log, app.RuntimeOptions{
			PeerRootCAs: opts.PeerRootCAs,
			DistributionTransport: func(t releasesapi.DistributionTransport) releasesapi.DistributionTransport {
				return tamperingTransport{t}
			},
		})
		if err != nil {
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

func TestAccDistributionDistributeSQLite(t *testing.T) {
	t.Parallel()
	testDistributionDistribute(t, peers.SQLite)
}

func TestAccDistributionDistributePostgres(t *testing.T) {
	t.Parallel()
	testDistributionDistribute(t, peers.Postgres)
}

// trackerStatus is the part of a tracker read the scenario checks.
type trackerStatus struct {
	ID       json.Number `json:"distribution_id"`
	Status   string      `json:"status"`
	Priority string      `json:"priority"`
	Sites    []struct {
		Status       string      `json:"status"`
		GeneralError string      `json:"general_error"`
		Distributed  json.Number `json:"distributed_files"`
	} `json:"sites"`
	EdgeNodes []struct {
		Status   string `json:"status"`
		Priority string `json:"priority"`
	} `json:"edge_nodes"`
}

// latestTracker is the newest tracker of name/version on in.
func latestTracker(t *testing.T, in *peers.Instance, name, version string) trackerStatus {
	t.Helper()
	var list []trackerStatus
	body := expect(t, in, http.MethodGet, "/distribution/api/v1/release_bundle/"+name+"/"+version+"/distribution", "", http.StatusOK)
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list) == 0 {
		t.Fatalf("trackers of %s/%s on %s: %s", name, version, in.Name, body)
	}
	return list[0]
}

// testDistributionDistribute distributes signed bundles from two sources
// to one edge with the pinned jf (DIST-05, #2099). jf ds rbd --dry-run
// answers the selection, and --sync polls the tracker until it reads
// Completed, with the files placed on the edge. The two sources' tracker
// ids differ, where counting would give both the first id and the edge
// would refuse the second source's stream. A manifest altered in transit
// fails on the edge, and jf ds rbd --sync fails with the verification
// error. Jobs queued while the edge is partitioned read In queue at their
// rules' priorities and complete once it is healed; one aborted while
// partitioned reads Failed with "Distribution aborted" and stays so.
func testDistributionDistribute(t *testing.T, driver peers.Driver) {
	if os.Getenv("ARTIFACTWEAVE_JF_BIN") == "" {
		if os.Getenv("CI") != "" || os.Getenv("ARTIFACTWEAVE_REQUIRE_DOCKER") == "1" {
			t.Fatal("required peer client prerequisite missing: ARTIFACTWEAVE_JF_BIN")
		}
		t.Skip("set ARTIFACTWEAVE_JF_BIN to the pinned jf to run this scenario")
	}
	c := peers.Start(t, peers.Options{
		Instances: 3, Driver: driver, InstanceTest: "TestAccDistributionDistributeInstance",
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
	})
	src, edge, other := c.Instances[0], c.Instances[1], c.Instances[2]
	c.PairDistribution(0, 1)
	c.PairDistribution(2, 1)

	dir, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	jf := func(in *peers.Instance, args ...string) (string, error) {
		t.Helper()
		cmd := clienttest.JF(t.Context(), dir, home, "", nil,
			append(args, "--url="+in.HTTPURL+"/distribution/", "--user=admin", "--password="+in.AdminPassword))
		out, err := cmd.CombinedOutput()
		text := strings.ReplaceAll(string(out), in.AdminPassword, "[redacted]")
		if err != nil {
			if _, refused := err.(*exec.ExitError); !refused {
				t.Fatalf("jf %v did not run: %v\n%s", args, err, text)
			}
		}
		return text, err
	}
	succeeds := func(in *peers.Instance, args ...string) string {
		t.Helper()
		out, err := jf(in, args...)
		if err != nil {
			t.Fatalf("jf %v on %s: %v\n%s", args, in.Name, err, out)
		}
		return out
	}

	// Each source holds files and signs with its own key, propagated to
	// the edge.
	for i, in := range []*peers.Instance{src, other} {
		do(t, in, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
		for _, f := range []string{"a.bin", "b.bin"} {
			do(t, in, http.MethodPut, "/artifactory/libs/"+f, fmt.Sprintf("%s from source %d", f, i), http.StatusCreated)
		}
		key := newSigningKey(t, "dist secret")
		r := reportOf(t, expect(t, in, http.MethodPost, pgpKeys,
			uploadBody(t, fmt.Sprintf("dist-%d", i), key, map[string]any{"propagate_to_edge_nodes": true}), http.StatusOK))
		if r.Report.Status != "SUCCESS" {
			t.Fatalf("key propagation from %s: %+v", in.Name, r)
		}
	}
	create := func(in *peers.Instance, name, version string) {
		t.Helper()
		succeeds(in, "ds", "rbc", name, version, "libs/(*).bin", "--target=dist/"+name+"/"+version+"/{1}.bin",
			"--sign", "--passphrase=dist secret")
	}
	distribute := func(in *peers.Instance, name, version string) (string, error) {
		t.Helper()
		return jf(in, "ds", "rbd", name, version, "--site=edge-pt", "--create-repo", "--sync", "--max-wait-minutes=3")
	}

	// A dry run selects the edge and distributes nothing; a site no edge
	// has is refused.
	create(src, "app", "1")
	succeeds(src, "ds", "rbd", "app", "1", "--site=edge-pt", "--dry-run")
	if out, err := jf(src, "ds", "rbd", "app", "1", "--site=nowhere", "--dry-run"); err == nil ||
		!strings.Contains(out, "The distribution rules select no edge") {
		t.Fatalf("a site no edge has: %v\n%s", err, out)
	}
	expect(t, src, http.MethodGet, "/distribution/api/v1/release_bundle/app/1/distribution", "", http.StatusOK)

	// jf ds rbd --sync returns once the tracker reads Completed.
	if out, err := distribute(src, "app", "1"); err != nil {
		t.Fatalf("distribute app/1: %v\n%s", err, out)
	}
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{edge}, "dist/app/1/"+f, f+" from source 0")
	}
	first := latestTracker(t, src, "app", "1")
	if first.Status != "Completed" || len(first.Sites) != 1 || first.Sites[0].Status != "Completed" || first.Sites[0].Distributed != "2" {
		t.Fatalf("app/1's tracker: %+v", first)
	}

	// The other source's tracker id differs, and its job completes on the
	// same edge.
	create(other, "lib", "1")
	if out, err := distribute(other, "lib", "1"); err != nil {
		t.Fatalf("distribute lib/1: %v\n%s", err, out)
	}
	awaitFile(t, []*peers.Instance{edge}, "dist/lib/1/a.bin", "a.bin from source 1")
	if second := latestTracker(t, other, "lib", "1"); second.Status != "Completed" || second.ID == first.ID {
		t.Fatalf("lib/1's tracker %+v beside app/1's %s", second, first.ID)
	}

	// A manifest altered in transit fails verification on the edge.
	create(src, tampered, "1")
	out, err := distribute(src, tampered, "1")
	if err == nil || !strings.Contains(out, releasesapi.GeneralSignature) {
		t.Fatalf("distribute the tampered version: %v\n%s", err, out)
	}
	if got := latestTracker(t, src, tampered, "1"); got.Status != "Failed" || got.Sites[0].GeneralError != releasesapi.GeneralSignature {
		t.Fatalf("the tampered version's tracker: %+v", got)
	}
	awaitFile(t, []*peers.Instance{edge}, "dist/"+tampered+"/1/a.bin", "")
	// The source's tracker failed; neither side recorded it received.
	wantEvents(t, src, tampered, "1", releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned,
		releasesapi.DistributionDistributeStarted, releasesapi.DistributionDistributeFailed)
	wantEvents(t, edge, tampered, "1")

	// Two jobs queued while the edge is partitioned read In queue, each
	// edge at its rule's priority over the request's base priority, and
	// complete once the edge is healed.
	create(src, "app", "2")
	create(src, "app", "3")
	c.Partition(0, 1)
	queue := func(version, rule string) string {
		t.Helper()
		body := expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/app/"+version,
			`{"priority":"medium","auto_create_missing_repositories":true,`+
				`"distribution_rules":[{"site_name":"edge-pt","priority":"`+rule+`"}]}`,
			http.StatusAccepted)
		var created struct {
			ID json.Number `json:"id"`
		}
		if err := json.Unmarshal([]byte(body), &created); err != nil || created.ID == "" {
			t.Fatalf("distribute app/%s: %s", version, body)
		}
		var queued trackerStatus
		tracker := "/distribution/api/v1/release_bundle/app/" + version + "/distribution/" + created.ID.String()
		if err := json.Unmarshal([]byte(expect(t, src, http.MethodGet, tracker, "", http.StatusOK)), &queued); err != nil ||
			queued.Status != "In queue" || queued.Priority != "medium" || len(queued.EdgeNodes) != 1 ||
			queued.EdgeNodes[0].Priority != rule || queued.EdgeNodes[0].Status != "In queue" {
			t.Fatalf("app/%s queued: %v %+v", version, err, queued)
		}
		return tracker
	}
	queue("2", "low")
	queue("3", "high")
	c.Heal(0, 1)
	for _, version := range []string{"2", "3"} {
		awaitFile(t, []*peers.Instance{edge}, "dist/app/"+version+"/a.bin", "a.bin from source 0")
		eventually(t, src, "app/"+version+" completed", func() (bool, string) {
			got := latestTracker(t, src, "app", version)
			return got.Status == "Completed", got.Status
		})
	}

	// Queued while the edge is partitioned, then aborted: 202 with the
	// edge, then 204 with nothing active. The job reads Failed with
	// "Distribution aborted" at once and stays so once the edge is healed.
	// The abort withdraws the entries the edge never received (#2144), so
	// the healed edge places nothing.
	create(src, "app", "4")
	c.Partition(0, 1)
	expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/app/4",
		`{"auto_create_missing_repositories":true,"distribution_rules":[{"site_name":"edge-pt"}]}`, http.StatusAccepted)
	if got := latestTracker(t, src, "app", "4"); got.Status != "In queue" {
		t.Fatalf("app/4 queued: %+v", got)
	}
	if body := expect(t, src, http.MethodPut, "/distribution/api/v1/distribution/app/4/abort", "", http.StatusAccepted); !strings.Contains(body, `"name":"edge-pt"`) {
		t.Fatalf("abort: %s", body)
	}
	expect(t, src, http.MethodPut, "/distribution/api/v1/distribution/app/4/abort", "", http.StatusNoContent)
	aborted := func() {
		t.Helper()
		got := latestTracker(t, src, "app", "4")
		if got.Status != "Failed" || got.Sites[0].Status != "Failed" || got.Sites[0].GeneralError != releasesapi.GeneralAborted {
			t.Fatalf("aborted: %+v", got)
		}
	}
	aborted()
	// The pause lets a push the source began before the abort fail while
	// the edge is still cut off; one that reached the edge after the heal
	// would deliver what it read, as a push in flight at any abort does.
	time.Sleep(2 * time.Second)
	c.Heal(0, 1)
	// The edge reports the job once the healed stream reaches it; the
	// source's record of the abort stands.
	time.Sleep(3 * time.Second)
	aborted()
	absent(t, []*peers.Instance{edge}, "dist/app/4/a.bin")
}
