package peers_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccDistributionResetSQLite(t *testing.T) {
	t.Parallel()
	testDistributionReset(t, peers.SQLite, unlockStuck)
}

func TestAccDistributionResetPostgres(t *testing.T) {
	t.Parallel()
	testDistributionReset(t, peers.Postgres, unlockStuck)
}

func TestAccDistributionResetStopAllSQLite(t *testing.T) {
	t.Parallel()
	testDistributionReset(t, peers.SQLite, stopAll)
}

func TestAccDistributionResetStopAllPostgres(t *testing.T) {
	t.Parallel()
	testDistributionReset(t, peers.Postgres, stopAll)
}

// The maintenance actions that end a diverged job.
const (
	unlockStuck = "UNLOCK_STUCK"
	stopAll     = "STOP_ALL"
)

// resetTracker is the part of a tracker read the reset scenario checks.
type resetTracker struct {
	ID     json.Number `json:"distribution_id"`
	Status string      `json:"status"`
	Sites  []struct {
		Status       string `json:"status"`
		GeneralError string `json:"general_error"`
		Target       struct {
			Name string `json:"name"`
		} `json:"target_artifactory"`
	} `json:"sites"`
}

// site is the tracker's status and general error on the edge named.
func (r resetTracker) site(name string) (string, string) {
	for _, s := range r.Sites {
		if s.Target.Name == name {
			return s.Status, s.GeneralError
		}
	}
	return "", ""
}

func trackerByID(t *testing.T, in *peers.Instance, name, version string, id int64) resetTracker {
	t.Helper()
	var list []resetTracker
	body := expect(t, in, http.MethodGet, "/distribution/api/v1/release_bundle/"+name+"/"+version+"/distribution", "", http.StatusOK)
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("trackers of %s/%s: %v %s", name, version, err, body)
	}
	for _, r := range list {
		if r.ID.String() == strconv.FormatInt(id, 10) {
			return r
		}
	}
	t.Fatalf("no tracker %d of %s/%s: %s", id, name, version, body)
	return resetTracker{}
}

// manifestDigest is the signed manifest's SHA-256 as in answers it.
func manifestDigest(t *testing.T, in *peers.Instance, name, version string) string {
	t.Helper()
	status, h, body := in.DoHeader(t, http.MethodHead, "/distribution/api/v1/release_bundle/"+name+"/"+version, "", nil)
	if status != http.StatusOK || h.Get("X-Checksum-Sha256") == "" {
		t.Fatalf("manifest digest of %s/%s on %s: %d %s", name, version, in.Name, status, body)
	}
	return h.Get("X-Checksum-Sha256")
}

// testDistributionReset recovers a distribution whose stream diverged
// when its source was restored from backup (DIST-RESET-01, #2414). app/1
// goes to two edges: Paris completes it, while Lisbon, unable to reach the
// source, holds every entry and waits for the content. The source's
// backup is taken then. The job to Lisbon is aborted afterwards, which
// Lisbon applies and reports, so the source restored from the backup holds
// the job In progress with nothing more to send and Lisbon never reporting
// again. The restored source finds the stream diverged, and the tracker
// is listed as stuck at once, though the stuck threshold is an hour.
// Paris keeps receiving: app/2 completes there. A refused unlock and a dry
// run change nothing and leave the token to run; the unlock fails only
// Lisbon's job, with "Distribution stream diverged", and forgets its
// stream; Paris's job stays Completed. STOP_ALL, run instead, aborts
// Lisbon's job and forgets its stream too, sending no abort. Redistributing
// app/1 to Lisbon is an ordinary distribution: it completes with the same
// signed manifest, and Lisbon serves the files. Before #2414 the tracker
// was not listed and UNLOCK_STUCK left it as it was, and STOP_ALL kept the
// stream with an abort it could not deliver, until it was lost after two
// retention windows.
func testDistributionReset(t *testing.T, driver peers.Driver, action string) {
	c := peers.Start(t, peers.Options{
		Instances: 3, Driver: driver,
		Distribution: func(i int) map[string]any {
			switch i {
			case 1:
				return edgeSettings("Lisbon")
			case 2:
				return map[string]any{"edge_role": true, "site_name": "edge-fr", "city_name": "Paris", "country_code": "fr"}
			}
			return nil
		},
	})
	src, lisbon, paris := c.Instances[0], c.Instances[1], c.Instances[2]
	c.PairDistribution(0, 1)
	c.PairDistribution(0, 2)
	lisbonID := lisbon.Identity(t).InstanceID

	do(t, src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	for _, f := range []string{"a.bin", "b.bin"} {
		do(t, src, http.MethodPut, "/artifactory/libs/"+f, f+" content", http.StatusCreated)
	}
	key := newSigningKey(t, "reset secret")
	if r := reportOf(t, expect(t, src, http.MethodPost, pgpKeys,
		uploadBody(t, "dist", key, map[string]any{"propagate_to_edge_nodes": true}), http.StatusOK)); r.Report.Status != "SUCCESS" {
		t.Fatalf("key propagation: %+v", r)
	}
	signed := http.Header{"X-Gpg-Passphrase": {"reset secret"}, "Content-Type": {"application/json"}}
	for _, v := range []string{"1", "2"} {
		status, _, out := src.DoHeader(t, http.MethodPost, "/distribution/api/v1/release_bundle",
			`{"name":"app","version":"`+v+`","sign_immediately":true,"spec":{"queries":[`+
				`{"aql":"items.find({\"repo\":\"libs\"})","mappings":[{"input":"libs/(.*)","output":"dist/app/`+v+`/$1"}]}]}}`, signed)
		if status != http.StatusCreated {
			t.Fatalf("create app/%s: %d %s", v, status, out)
		}
	}
	digest := manifestDigest(t, src, "app", "1")
	distribute := func(version, rules string) int64 {
		t.Helper()
		var res struct {
			ID int64 `json:"id"`
		}
		body := expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/app/"+version,
			`{"auto_create_missing_repositories":true,"distribution_rules":[`+rules+`]}`, http.StatusAccepted)
		if err := json.Unmarshal([]byte(body), &res); err != nil || res.ID == 0 {
			t.Fatalf("distribute app/%s: %v %s", version, err, body)
		}
		return res.ID
	}

	// Lisbon receives app/1's entries but cannot fetch their content.
	c.Cut(1, 0)
	first := distribute("1", `{"site_name":"edge-pt"},{"site_name":"edge-fr"}`)
	stream := fmt.Sprintf("distribution:%d:%s", first, lisbonID)
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{paris}, "dist/app/1/"+f, f+" content")
	}
	eventually(t, src, "app/1 delivered to Paris and sent whole to Lisbon", func() (bool, string) {
		r := trackerByID(t, src, "app", "1", first)
		fr, _ := r.site("edge-fr")
		pt, _ := r.site("edge-pt")
		head := src.StreamHead(t, stream).LastSeq
		acked := src.StreamCursor(t, lisbonID, stream).AckedSeq
		return fr == "Completed" && pt == "In progress" && head > 0 && acked == head,
			fmt.Sprintf("Paris %s, Lisbon %s, acknowledged %d of %d", fr, pt, acked, head)
	})
	backup := c.Backup(0)
	c.Restart(0)

	// Since the backup the job to Lisbon was aborted; Lisbon applied the
	// abort and the source took its status.
	if body := expect(t, src, http.MethodPut, "/distribution/api/v1/distribution/app/1/abort", "", http.StatusAccepted); !strings.Contains(body, `"edge-pt"`) {
		t.Fatalf("abort: %s", body)
	}
	head := src.StreamHead(t, stream).LastSeq
	eventually(t, lisbon, "the abort applied", func() (bool, string) {
		m := lisbon.AppliedMarker(t, src.Identity(t).InstanceID, stream)
		return m.LastSeq == head, fmt.Sprint(m.LastSeq)
	})
	c.Restore(1, 0)
	eventually(t, lisbon, "Lisbon's status acknowledged", func() (bool, string) {
		cur := lisbon.StreamCursor(t, src.Identity(t).InstanceID, stream)
		return cur.AckedSeq == 1, fmt.Sprint(cur.AckedSeq)
	})
	at := lisbon.AppliedMarker(t, src.Identity(t).InstanceID, stream)

	// The source restored from the backup finds the stream diverged. Lisbon
	// cannot reach it until both sides have marked that, so the restored
	// source's own push finds it first, as the unit cases order it
	// (restoredFinished): a push from Lisbon that came first would be the
	// next entry to a source that lags, and its abort status would reach
	// the job the backup holds open. Once diverged the source refuses
	// Lisbon's entries on the stream: Lisbon's check of its status
	// position, cut off here, retries after the restore below and would
	// otherwise hand the source that abort by a full sync, before or after
	// "refused" depending on its backoff (#2580,
	// TestUnitRestoredSourceRefusesLateStatus).
	c.Cut(1, 0)
	c.Rewind(0, backup)
	c.Restart(0)
	srcID := src.Identity(t).InstanceID
	sender := fmt.Sprintf("stream %s has diverged from peer %s: the peer holds entry %d (%s) of stream id %s, "+
		"which this instance never sent; this stream cannot be resynchronised", stream, lisbonID, at.LastSeq, at.LastID, at.StreamID)
	expectRestoreWarning(t, src, sender)
	expectRestoreWarning(t, lisbon, fmt.Sprintf("stream %s from peer %s has diverged: this instance applied entry %d (%s) of stream id %s, "+
		"which the peer does not hold; this stream cannot be resynchronised", stream, srcID, at.LastSeq, at.LastID, at.StreamID))
	if cur := src.StreamCursor(t, lisbonID, stream); cur.LastError != sender || cur.DivergedAt.IsZero() {
		t.Fatalf("restored source's cursor %+v", cur)
	}
	c.Restore(1, 0)
	restored := func(when string) {
		t.Helper()
		r := trackerByID(t, src, "app", "1", first)
		pt, ptErr := r.site("edge-pt")
		fr, _ := r.site("edge-fr")
		if r.Status != "In progress" || pt != "In progress" || ptErr != "" || fr != "Completed" ||
			!src.KnowsDistributionStream(t, lisbonID, stream) {
			t.Fatalf("%s: app/1's tracker %+v", when, r)
		}
	}
	restored("restored")

	const maintenance = "/distribution/api/v1/maintenance"
	stuck := func() []stuckEntry {
		t.Helper()
		var list []stuckEntry
		if err := json.Unmarshal([]byte(expect(t, src, http.MethodGet, maintenance+"/stuck_distributions", "", http.StatusOK)), &list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	if list := stuck(); len(list) != 1 || list[0].ID != first || list[0].Status != "IN_PROGRESS" {
		t.Fatalf("stuck %s", fmtJSON(list))
	}

	// Paris keeps receiving: app/2 completes there.
	second := distribute("2", `{"site_name":"edge-fr"}`)
	awaitFile(t, []*peers.Instance{paris}, "dist/app/2/a.bin", "a.bin content")
	eventually(t, src, "app/2 completed", func() (bool, string) {
		r := trackerByID(t, src, "app", "2", second)
		return r.Status == "Completed", r.Status
	})

	token := func() string {
		t.Helper()
		var got struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal([]byte(expect(t, src, http.MethodGet, maintenance+"/generate_token/"+action, "", http.StatusOK)), &got); err != nil || got.Token == "" {
			t.Fatalf("a token: %v", err)
		}
		return got.Token
	}
	execute := func(query, tok string, want int) string {
		t.Helper()
		status, _, out := src.DoHeader(t, http.MethodPost, maintenance+"/execute/"+action+query, tok,
			http.Header{"Content-Type": {"text/plain"}})
		if status != want {
			t.Fatalf("execute %s%s: %d %s, want %d", action, query, status, out, want)
		}
		return out
	}
	// Refused: anonymous, and a token that is not one. The token sent
	// anonymously is not spent.
	tok := token()
	if status, out := src.DoAs(t, "", "", http.MethodPost, maintenance+"/execute/"+action+"?dryRun=false", tok); status != http.StatusUnauthorized {
		t.Fatalf("anonymous %s: %d %s", action, status, out)
	}
	execute("?dryRun=false", "not a token", http.StatusBadRequest)
	restored("refused")
	// A dry run reports the tracker and changes nothing.
	dry, run, general := `"unlocked":false`, `"unlocked":true`, distribution.GeneralDiverged
	if action == stopAll {
		dry, run, general = `"tasksQueueFlushed":false`, `"tasksQueueFlushed":true`, model.GeneralAborted
	}
	if out := execute("", tok, http.StatusAccepted); !strings.Contains(out, dry) ||
		(action == unlockStuck && !strings.Contains(out, `"distributionTrackerId":`+strconv.FormatInt(first, 10))) ||
		(action == stopAll && !strings.Contains(out, `"affectedTrackers":1`)) {
		t.Fatalf("dry run: %s", out)
	}
	restored("dry run")

	tok = token()
	if out := execute("?dryRun=false", tok, http.StatusAccepted); !strings.Contains(out, run) {
		t.Fatalf("%s: %s", action, out)
	}
	execute("?dryRun=false", tok, http.StatusBadRequest)
	r := trackerByID(t, src, "app", "1", first)
	if pt, ptErr := r.site("edge-pt"); r.Status != "Failed" || pt != "Failed" || ptErr != general {
		t.Fatalf("after %s: %+v", action, r)
	}
	if fr, _ := r.site("edge-fr"); fr != "Completed" {
		t.Fatalf("Paris's job after %s: %+v", action, r)
	}
	if src.KnowsDistributionStream(t, lisbonID, stream) {
		t.Fatalf("the source kept %s", stream)
	}
	if list := stuck(); len(list) != 0 {
		t.Fatalf("stuck after %s: %s", action, fmtJSON(list))
	}
	absent(t, []*peers.Instance{lisbon}, "dist/app/1/a.bin")

	// Redistributing app/1 to Lisbon is an ordinary distribution of the
	// same signed manifest.
	again := distribute("1", `{"site_name":"edge-pt"}`)
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{lisbon}, "dist/app/1/"+f, f+" content")
	}
	eventually(t, src, "app/1 redistributed to Lisbon", func() (bool, string) {
		r := trackerByID(t, src, "app", "1", again)
		return r.Status == "Completed", r.Status
	})
	for _, in := range []*peers.Instance{src, lisbon, paris} {
		if got := manifestDigest(t, in, "app", "1"); got != digest {
			t.Fatalf("app/1's manifest on %s is %s, the source signed %s", in.Name, got, digest)
		}
	}
	t.Logf("signed manifest %s before and after the recovery, on the source and both edges", digest)
}
