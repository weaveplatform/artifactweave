package peers_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/test/clienttest"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccDistributionRemoteDeleteSQLite(t *testing.T) {
	t.Parallel()
	testDistributionRemoteDelete(t, peers.SQLite)
}

func TestAccDistributionRemoteDeletePostgres(t *testing.T) {
	t.Parallel()
	testDistributionRemoteDelete(t, peers.Postgres)
}

// deleteTracker is the part of a delete tracker read the scenario checks.
type deleteTracker struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Sites  []struct {
		Status       string `json:"status"`
		GeneralError string `json:"general_error"`
	} `json:"sites"`
}

// testDistributionRemoteDelete removes distributed versions from an edge
// with the pinned jf (DIST-06, #2100). jf ds rbdel --dry-run answers the
// selection; jf ds rbdel --delete-from-dist --sync removes the version's
// files from the edge, keeping the one another received version also
// lists, and returns once the source removed the version too and its
// distribution read answers 404. Without --delete-from-dist (on_success
// keep) the edge no longer serves the files and the source keeps the
// version. A delete queued while the edge is partitioned and then aborted
// reads Failed, and the source keeps the version and the edge its files
// once healed.
func testDistributionRemoteDelete(t *testing.T, driver peers.Driver) {
	if os.Getenv("ARTIFACTWEAVE_JF_BIN") == "" {
		if os.Getenv("CI") != "" || os.Getenv("ARTIFACTWEAVE_REQUIRE_DOCKER") == "1" {
			t.Fatal("required peer client prerequisite missing: ARTIFACTWEAVE_JF_BIN")
		}
		t.Skip("set ARTIFACTWEAVE_JF_BIN to the pinned jf to run this scenario")
	}
	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver,
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
	})
	src, edge := c.Instances[0], c.Instances[1]
	c.PairDistribution(0, 1)

	dir, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	jf := func(args ...string) (string, error) {
		t.Helper()
		cmd := clienttest.JF(t.Context(), dir, home, "", nil,
			append(args, "--url="+src.HTTPURL+"/distribution/", "--user=admin", "--password="+src.AdminPassword))
		out, err := cmd.CombinedOutput()
		text := strings.ReplaceAll(string(out), src.AdminPassword, "[redacted]")
		if err != nil {
			if _, refused := err.(*exec.ExitError); !refused {
				t.Fatalf("jf %v did not run: %v\n%s", args, err, text)
			}
		}
		return text, err
	}
	succeeds := func(args ...string) string {
		t.Helper()
		out, err := jf(args...)
		if err != nil {
			t.Fatalf("jf %v: %v\n%s", args, err, out)
		}
		return out
	}

	do(t, src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	for _, f := range []string{"a.bin", "b.bin"} {
		do(t, src, http.MethodPut, "/artifactory/libs/"+f, f+" content", http.StatusCreated)
	}
	key := newSigningKey(t, "dist secret")
	if r := reportOf(t, expect(t, src, http.MethodPost, pgpKeys,
		uploadBody(t, "dist", key, map[string]any{"propagate_to_edge_nodes": true}), http.StatusOK)); r.Report.Status != "SUCCESS" {
		t.Fatalf("key propagation: %+v", r)
	}
	// distribute creates name/version from pattern into target and
	// distributes it to the edge, returning once it completed.
	distribute := func(name, version, pattern, target string) {
		t.Helper()
		succeeds("ds", "rbc", name, version, pattern, "--target="+target, "--sign", "--passphrase=dist secret")
		succeeds("ds", "rbd", name, version, "--site=edge-pt", "--create-repo", "--sync", "--max-wait-minutes=3")
	}
	versionRead := func(name, version string) int {
		t.Helper()
		status, _ := src.Do(t, http.MethodGet, "/distribution/api/v1/release_bundle/"+name+"/"+version+"/distribution", "")
		return status
	}
	folderStatus := func(p string) int {
		t.Helper()
		status, _ := edge.Do(t, http.MethodGet, "/artifactory/api/storage/"+p, "")
		return status
	}
	latestDelete := func(name, version string) deleteTracker {
		t.Helper()
		var list []deleteTracker
		body := expect(t, src, http.MethodGet, "/distribution/api/v1/release_bundle/distribution", "", http.StatusOK)
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			t.Fatalf("trackers: %s", body)
		}
		var all []map[string]any
		_ = json.Unmarshal([]byte(body), &all)
		for i, tr := range list {
			if tr.Type == "delete_release_bundle_version" &&
				all[i]["release_bundle_name"] == name && all[i]["release_bundle_version"] == version {
				return tr
			}
		}
		t.Fatalf("no delete tracker of %s/%s in %s", name, version, body)
		return deleteTracker{}
	}

	// app/1 holds a.bin and b.bin; lib/1 places a.bin at the same path.
	distribute("app", "1", "libs/(*).bin", "dist/shared/{1}.bin")
	distribute("lib", "1", "libs/(a).bin", "dist/shared/{1}.bin")
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{edge}, "dist/shared/"+f, f+" content")
	}

	// A dry run selects the edge and changes nothing.
	succeeds("ds", "rbdel", "app", "1", "--site=edge-pt", "--dry-run", "--quiet")
	if versionRead("app", "1") != http.StatusOK {
		t.Fatal("a dry run removed the version")
	}

	// --delete-from-dist --sync: the edge removes b.bin and keeps a.bin,
	// which lib/1 lists, and the source's version goes, so the version's
	// distribution read answers 404 and jf returns.
	succeeds("ds", "rbdel", "app", "1", "--site=edge-pt", "--delete-from-dist", "--sync", "--max-wait-minutes=3", "--quiet")
	if got := versionRead("app", "1"); got != http.StatusNotFound {
		t.Fatalf("app/1's distribution read after the delete: %d", got)
	}
	expect(t, src, http.MethodGet, "/distribution/api/v1/release_bundle/app/1", "", http.StatusNotFound)
	if got := latestDelete("app", "1"); got.Status != "Completed" || len(got.Sites) != 1 || got.Sites[0].Status != "Completed" {
		t.Fatalf("app/1's delete tracker: %+v", got)
	}
	awaitFile(t, []*peers.Instance{edge}, "dist/shared/b.bin", "")
	awaitFile(t, []*peers.Instance{edge}, "dist/shared/a.bin", "a.bin content")
	if got := folderStatus("dist/shared"); got != http.StatusOK {
		t.Fatalf("dist/shared, which still holds a.bin, after the delete: %d", got)
	}
	// The cycle's module events (DIST-08), each committed with its write:
	// the source's version, tracker and per-edge events, and the edge's
	// own record, in order; the dry runs staged none.
	wantEvents(t, src, "app", "1",
		releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned,
		releasesapi.DistributionDistributeStarted, releasesapi.DestinationReceived, releasesapi.DistributionDistributeCompleted,
		releasesapi.DistributionDeleteStarted, releasesapi.DestinationDeleteStarted, releasesapi.DestinationDeleteCompleted,
		releasesapi.DistributionDeleteCompleted, releasesapi.ReleaseBundleDeleted)
	wantEvents(t, edge, "app", "1", releasesapi.ArtifactoryBundleReceived,
		releasesapi.ArtifactoryBundleDeleteStarted, releasesapi.ArtifactoryBundleDeleteCompleted)

	// on_success keep: the edge no longer serves the files, nor the
	// folders they leave empty, and the source keeps the version.
	distribute("keep", "1", "libs/(*).bin", "dist/keep/1/{1}.bin")
	awaitFile(t, []*peers.Instance{edge}, "dist/keep/1/a.bin", "a.bin content")
	succeeds("ds", "rbdel", "keep", "1", "--site=edge-pt", "--quiet")
	eventually(t, src, "keep/1's delete completed", func() (bool, string) {
		got := latestDelete("keep", "1")
		return got.Status == "Completed", got.Status
	})
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{edge}, "dist/keep/1/"+f, "")
	}
	for _, f := range []string{"dist/keep/1", "dist/keep"} {
		if got := folderStatus(f); got != http.StatusNotFound {
			t.Fatalf("%s, which the delete emptied: %d", f, got)
		}
	}
	if got := versionRead("keep", "1"); got != http.StatusOK {
		t.Fatalf("keep/1's distribution read: %d", got)
	}
	expect(t, src, http.MethodGet, "/distribution/api/v1/release_bundle/keep/1", "", http.StatusOK)

	// A delete with on_success delete queued while the edge is
	// partitioned, then aborted, reads Failed: the source keeps the
	// version, and the healed edge its files.
	distribute("part", "1", "libs/(*).bin", "dist/part/{1}.bin")
	awaitFile(t, []*peers.Instance{edge}, "dist/part/a.bin", "a.bin content")
	c.Partition(0, 1)
	expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/part/1/delete",
		`{"on_success":"delete","distribution_rules":[{"site_name":"edge-pt"}]}`, http.StatusAccepted)
	if got := latestDelete("part", "1"); got.Status != "In queue" {
		t.Fatalf("part/1's delete while partitioned: %+v", got)
	}
	expect(t, src, http.MethodPut, "/distribution/api/v1/distribution/part/1/abort", "", http.StatusAccepted)
	time.Sleep(2 * time.Second)
	c.Heal(0, 1)
	time.Sleep(3 * time.Second)
	if got := latestDelete("part", "1"); got.Status != "Failed" {
		t.Fatalf("part/1's aborted delete: %+v", got)
	}
	expect(t, src, http.MethodGet, "/distribution/api/v1/release_bundle/part/1", "", http.StatusOK)
	awaitFile(t, []*peers.Instance{edge}, "dist/part/b.bin", "b.bin content")
	// The aborted delete failed on the source, and the version stayed; the
	// edge, which never received the delete entry, records no delete.
	wantEvents(t, src, "part", "1",
		releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned,
		releasesapi.DistributionDistributeStarted, releasesapi.DestinationReceived, releasesapi.DistributionDistributeCompleted,
		releasesapi.DistributionDeleteStarted, releasesapi.DestinationDeleteStarted, releasesapi.DestinationDeleteFailed,
		releasesapi.DistributionDeleteFailed)
	wantEvents(t, edge, "part", "1", releasesapi.ArtifactoryBundleReceived)
}

// wantEvents checks the topics of in's module events naming name/version.
func wantEvents(t *testing.T, in *peers.Instance, name, version string, want ...string) {
	t.Helper()
	if got := in.BundleEvents(t, name, version); !slices.Equal(got, want) {
		t.Fatalf("%s/%s's events on %s: %v, want %v", name, version, in.Name, got, want)
	}
}
