package peers_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	relmodel "github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccDistributionStreamLostSQLite(t *testing.T) {
	t.Parallel()
	testDistributionStreamLost(t, peers.SQLite)
}

func TestAccDistributionStreamLostPostgres(t *testing.T) {
	t.Parallel()
	testDistributionStreamLost(t, peers.Postgres)
}

// testDistributionStreamLost loses a stream mid-job (#2136): the edge has
// staged the manifest and one artifact, whose content it fetched and
// holds, when it is partitioned from its source. The source prunes what
// the edge never acknowledged at the retention window and fails the job as
// lost. The edge, its stream idle for that window, fails the job too,
// which clears its staging and releases its hold, and once its status has
// gone unanswered for another window it forgets the stream. Garbage
// collection then takes the content the job had fetched. Before #2136 the
// edge kept the staging, the hold and the registration for ever, so the
// content was never collected.
func testDistributionStreamLost(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver, Retention: time.Minute, GCGrace: time.Second,
		InstanceTest: "TestAccDistributionStreamInstance",
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
	})
	src, edge := c.Instances[0], c.Instances[1]
	edgeID := edge.Identity(t).InstanceID
	c.PairDistribution(0, 1)
	key := newSigningKey(t, "lost secret")
	trust, err := json.Marshal(map[string]string{"alias": "dist", "public_key": key.public})
	if err != nil {
		t.Fatal(err)
	}
	do(t, edge, http.MethodPost, trustedKeys, string(trust), http.StatusCreated)
	do(t, src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	files := map[string]string{"a.bin": "staged then lost", "b.bin": "never reaches the edge"}
	for f, content := range files {
		do(t, src, http.MethodPut, "/artifactory/libs/"+f, content, http.StatusCreated)
	}
	j := &distJob{t: t, src: src, key: key, tracker: 2001, name: "lost", version: "1", files: files, edge: edgeID}
	j.open(releasesapi.PriorityMedium)
	entries := j.manifest()
	j.append(releasesapi.EntryArtifact, entries[0])
	staged := sha256Of(t, src, "libs/a.bin")
	eventually(t, edge, "the first artifact's content held", func() (bool, string) {
		var held bool
		distControl(t, edge, http.MethodGet, "/blob?sha256="+staged, nil, &held)
		_, acked := j.progress()
		return held && acked >= 2, fmt.Sprint(held, acked)
	})

	// The rest goes while the edge is cut off, so the source never
	// delivers it.
	c.Partition(0, 1)
	j.append(releasesapi.EntryArtifact, entries[1])
	j.append(releasesapi.EntryComplete, releasesapi.CompleteEntry{
		V: 1, ArtifactCount: len(entries), ManifestSHA256: j.manifestSHA,
	})
	var lost []distStatus
	eventuallyPast(t, src, time.Minute, "the lost job's status", func() (bool, string) {
		lost = statusesOf(t, src, j.stream)
		return len(lost) > 0, fmt.Sprint(lost)
	})
	if s := lost[0].Status; s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralLost {
		t.Fatalf("the source's status of the lost job: %+v", s)
	}
	time.Sleep(2 * time.Second)
	c.Heal(0, 1)

	// The edge fails the job, then forgets its stream.
	for _, in := range []*peers.Instance{src, edge} {
		eventuallyPast(t, in, 2*time.Minute, "no distribution stream", func() (bool, string) {
			var got distStreams
			distControl(t, in, http.MethodGet, "/streams", nil, &got)
			return len(got.Jobs) == 0 && len(got.Cursors) == 0, fmt.Sprintf("%+v", got)
		})
	}
	var kept []relmodel.ReceivedJob
	distControl(t, edge, http.MethodGet, "/received", nil, &kept)
	if len(kept) != 0 {
		t.Fatalf("the edge keeps %+v", kept)
	}
	absent(t, []*peers.Instance{edge}, "dist/"+j.target("a.bin"))
	if got := statusesOf(t, src, j.stream); len(got) != 1 {
		t.Fatalf("statuses of %s: %+v", j.stream, got)
	}

	// Nothing holds the content any more: garbage collection takes it.
	eventually(t, edge, "the lost job's content collected", func() (bool, string) {
		status, body := edge.Do(t, http.MethodPost, "/artifactory/api/system/storage/gc", "{}")
		var held bool
		distControl(t, edge, http.MethodGet, "/blob?sha256="+staged, nil, &held)
		return !held, fmt.Sprint(status, " ", body)
	})
}

// eventuallyPast is eventually for a condition that first needs window to
// pass, a retention window or two, on top of syncWait.
func eventuallyPast(t testing.TB, in *peers.Instance, window time.Duration, what string, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(window + syncWait)
	for {
		ok, last := cond()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never had %s: last %s", in.Name, what, last)
		}
		time.Sleep(time.Second)
	}
}
