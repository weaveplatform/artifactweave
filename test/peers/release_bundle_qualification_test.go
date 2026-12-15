package peers_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
	"github.com/weaveplatform/artifactweave/test/clienttest"
	"github.com/weaveplatform/artifactweave/test/peers"
)

const (
	qualificationBundles    = "/distribution/api/v1/release_bundle"
	qualificationRetention  = "/artifactory/api/v1/bundle/retention"
	qualificationPassphrase = "qualification fixture"
)

func TestAccReleaseBundleDistributionSQLite(t *testing.T) {
	t.Parallel()
	testReleaseBundleDistribution(t, peers.SQLite)
}

func TestAccReleaseBundleDistributionPostgres(t *testing.T) {
	t.Parallel()
	testReleaseBundleDistribution(t, peers.Postgres)
}

// bundleReply holds the response fields the CLI consumes without printing.
type bundleReply struct {
	code   int
	digest string
	body   []byte
}

type bundleQualification struct {
	src, selected, excluded *peers.Instance
	cliURL, dir, home, spec string
	mu                      sync.Mutex
	replies                 map[string]bundleReply
}

func newBundleQualification(t *testing.T, driver peers.Driver) *bundleQualification {
	t.Helper()
	cluster := peers.Start(t, peers.Options{
		Instances: 3, Driver: driver, InstanceTest: "TestAccDistributionDistributeInstance",
		Distribution: func(i int) map[string]any {
			switch i {
			case 1:
				return edgeSettings("Lisbon")
			case 2:
				return map[string]any{"edge_role": true, "site_name": "edge-ca", "city_name": "Toronto", "country_code": "ca"}
			default:
				return nil
			}
		},
	})
	cluster.PairDistribution(0, 1)
	cluster.PairDistribution(0, 2)
	q := &bundleQualification{
		src: cluster.Instances[0], selected: cluster.Instances[1], excluded: cluster.Instances[2],
		dir: t.TempDir(), home: t.TempDir(), replies: map[string]bundleReply{},
	}
	q.spec = q.write(
		t,
		"bundle.json",
		`{"files":[{"aql":{"items.find":{"repo":"libs","name":{"$match":"*.bin"}}},"pathMapping":{"input":"libs/(.*)","output":"dist/content/$1"},"targetProps":"qualification=p15"}]}`,
	)
	if err := os.Mkdir(filepath.Join(q.home, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(q.src.HTTPURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = q.observe
	listener := httptest.NewServer(proxy)
	t.Cleanup(listener.Close)
	q.cliURL = listener.URL + "/distribution/"
	return q
}

func (q *bundleQualification) observe(resp *http.Response) error {
	path := resp.Request.URL.Path
	if !strings.HasPrefix(path, qualificationBundles) ||
		(resp.Request.Method != http.MethodPost && resp.Request.Method != http.MethodPut) {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read CLI response: %w", err)
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(strings.NewReader(string(body)))
	q.mu.Lock()
	q.replies[resp.Request.Method+" "+path] = bundleReply{
		code: resp.StatusCode, digest: resp.Header.Get("X-Checksum-Sha256"), body: body,
	}
	q.mu.Unlock()
	return nil
}

func (q *bundleQualification) reply(t *testing.T, method, path string, want int) bundleReply {
	t.Helper()
	q.mu.Lock()
	got := q.replies[method+" "+path]
	q.mu.Unlock()
	if got.code != want {
		t.Fatalf("%s %s returned %d to jf, want %d", method, path, got.code, want)
	}
	return got
}

func (q *bundleQualification) write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(q.dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (q *bundleQualification) jf(t *testing.T, in *peers.Instance, base string, args ...string) (string, error) {
	t.Helper()
	cmd := clienttest.JF(t.Context(), q.dir, q.home, "", nil,
		append(args, "--url="+base, "--user="+peers.AdminUser, "--password="+in.AdminPassword))
	out, err := cmd.CombinedOutput()
	return strings.ReplaceAll(string(out), in.AdminPassword, "[redacted]"), err
}

func (q *bundleQualification) ds(t *testing.T, args ...string) {
	t.Helper()
	if out, err := q.jf(t, q.src, q.cliURL, append([]string{"ds"}, args...)...); err != nil {
		t.Fatalf("jf ds %s: %v\n%s", args[0], err, out)
	}
}

func (q *bundleQualification) refuses(t *testing.T, text string, args ...string) {
	t.Helper()
	if out, err := q.jf(t, q.src, q.cliURL, append([]string{"ds"}, args...)...); err == nil || !strings.Contains(out, text) {
		t.Fatalf("jf ds %s: expected refusal %q, got %v\n%s", args[0], text, err, out)
	}
}

func (q *bundleQualification) createSigned(t *testing.T, name, version, target string) {
	t.Helper()
	q.ds(t, "rbc", name, version, "libs/(*).bin", "--target="+target,
		"--sign", "--passphrase="+qualificationPassphrase)
}

func testReleaseBundleDistribution(t *testing.T, driver peers.Driver) {
	t.Helper()
	if os.Getenv("ARTIFACTWEAVE_JF_BIN") == "" {
		if os.Getenv("CI") != "" || os.Getenv("ARTIFACTWEAVE_REQUIRE_DOCKER") == "1" {
			t.Fatal("required peer client prerequisite missing: ARTIFACTWEAVE_JF_BIN")
		}
		t.Skip("set ARTIFACTWEAVE_JF_BIN to the pinned jf to run this scenario")
	}
	q := newBundleQualification(t, driver)
	for _, sub := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"jf_creates_updates_and_signs_a_bundle", q.createUpdateSign},
		{"jf_distributes_to_an_edge_chosen_by_rules", q.distribute},
		{"manifest_altered_in_transit_fails_on_the_edge", q.rejectTampered},
		{"jf_deletes_the_bundle_from_edge_and_source", q.delete},
		{"edge_refuses_writes_outside_edge_uploads", q.edgeRestrictions},
		{"retention_removes_expired_versions_and_honours_keep_marks", q.retention},
		{"retained_operations_answer_501_in_the_distribution_envelope", q.retainedOperations},
	} {
		if !t.Run(sub.name, sub.run) {
			return
		}
	}
}

func (q *bundleQualification) createUpdateSign(t *testing.T) {
	const version = qualificationBundles + "/app/1"
	key := newSigningKey(t, qualificationPassphrase)
	got := reportOf(t, expect(t, q.src, http.MethodPost, pgpKeys,
		uploadBody(t, "qualification", key, map[string]any{"propagate_to_edge_nodes": true}), http.StatusOK))
	if got.Report.Status != "SUCCESS" {
		t.Fatalf("propagate the signing key: %+v", got)
	}
	do(t, q.src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	for _, f := range []string{"a.bin", "b.bin"} {
		do(t, q.src, http.MethodPut, "/artifactory/libs/"+f, f+" qualification", http.StatusCreated)
	}

	q.ds(t, "rbc", "app", "dry", "--spec="+q.spec, "--dry-run")
	q.reply(t, http.MethodPost, qualificationBundles, http.StatusOK)
	do(t, q.src, http.MethodGet, qualificationBundles+"/app/dry", "", http.StatusNotFound)
	q.ds(t, "rbc", "app", "1", "--spec="+q.spec)
	q.reply(t, http.MethodPost, qualificationBundles, http.StatusCreated)
	q.refuses(t, "409", "rbc", "app", "1", "--spec="+q.spec)
	q.reply(t, http.MethodPost, qualificationBundles, http.StatusConflict)

	notes := q.write(t, "notes.md", "Qualified release")
	update := []string{
		"rbu", "app", "1", "--spec=" + q.spec, "--desc=Qualification",
		"--release-notes-path=" + notes, "--release-notes-syntax=markdown",
	}
	q.ds(t, update...)
	updated := q.reply(t, http.MethodPut, version, http.StatusOK)
	var view struct {
		Description  string
		ReleaseNotes struct{ Content string } `json:"release_notes"`
	}
	if err := json.Unmarshal(updated.body, &view); err != nil || view.Description != "Qualification" || view.ReleaseNotes.Content != "Qualified release" {
		t.Fatalf("update was not persisted: %s", updated.body)
	}

	q.ds(t, "rbs", "app", "1", "--repo=release-bundles", "--passphrase="+qualificationPassphrase)
	sign := q.reply(t, http.MethodPost, version+"/sign", http.StatusOK)
	q.checkSigned(t, sign, "app", "1")
	q.refuses(t, "400", update...)
	q.reply(t, http.MethodPut, version, http.StatusBadRequest)

	q.ds(t, "rbc", "app", "2", "--spec="+q.spec, "--sign", "--repo=release-bundles", "--passphrase="+qualificationPassphrase)
	q.checkSigned(t, q.reply(t, http.MethodPost, qualificationBundles, http.StatusCreated), "app", "2")
}

func (q *bundleQualification) checkSigned(t *testing.T, reply bundleReply, name, version string) {
	t.Helper()
	type versionView struct {
		State, Status string
		Artifacts     []signing.ManifestArtifact
	}
	var signed versionView
	if err := json.Unmarshal(reply.body, &signed); err != nil || signed.State != "SIGNED" || signed.Status != "SIGNED" {
		t.Fatalf("jf did not receive a signed version: %s", reply.body)
	}
	path := qualificationBundles + "/" + name + "/" + version
	var stored versionView
	eventually(t, q.src, name+"/"+version+" stored", func() (bool, string) {
		body := expect(t, q.src, http.MethodGet, path, "", http.StatusOK)
		if err := json.Unmarshal([]byte(body), &stored); err != nil {
			t.Fatal(err)
		}
		return stored.State == "STORED" && stored.Status == "STORED", body
	})
	if len(stored.Artifacts) != 2 {
		t.Fatalf("stored artifacts: %+v", stored.Artifacts)
	}
	for i, f := range []string{"a.bin", "b.bin"} {
		a := stored.Artifacts[i]
		sum := sha256.Sum256([]byte(f + " qualification"))
		if a.SourceRepoPath != "libs/"+f || a.TargetRepoPath != "dist/content/"+f ||
			a.Checksum != hex.EncodeToString(sum[:]) || len(a.Props) != 1 || a.Props[0].Key != "qualification" ||
			len(a.Props[0].Values) != 1 || a.Props[0].Values[0] != "p15" {
			t.Fatalf("stored artifact %s: %+v", f, a)
		}
		got := sha256Of(t, q.src, "release-bundles/"+name+"/"+version+"/"+a.TargetRepoPath)
		if got != a.Checksum {
			t.Fatalf("stored %s checksum %s, want %s", f, got, a.Checksum)
		}
	}
	manifest := expect(t, q.src, http.MethodGet, "/artifactory/release-bundles/"+name+"/"+version+"/"+bundlev1.ManifestFile, "", http.StatusOK)
	if want := signing.Digest([]byte(manifest)); reply.digest != want {
		t.Fatalf("jf saw manifest digest %q, want %q", reply.digest, want)
	}
}

func (q *bundleQualification) distribute(t *testing.T) {
	q.ds(t, "rbd", "app", "1", "--site=edge-pt", "--city=Lisbon", "--country-codes=pt", "--create-repo", "--sync", "--max-wait-minutes=3")
	got := q.tracker(t, "app", "1")
	if got.Status != "Completed" || len(got.Sites) != 1 || got.Sites[0].Status != "Completed" ||
		len(got.EdgeNodes) != 1 || got.EdgeNodes[0].Status != "Completed" {
		t.Fatalf("distribution tracker: %+v", got)
	}
	for _, site := range []struct {
		instance *peers.Instance
		requests float64
	}{{q.src, 1}, {q.selected, 0}} {
		body := expect(t, site.instance, http.MethodGet, "/distribution/api/v1/metrics", "", http.StatusOK)
		families := observetest.Parse(t, body)
		if got, ok := families.Value("jfds_total_number_of_distribution_requests_total", nil); !ok || got != site.requests {
			t.Errorf("%s: distribution requests = %v (present %t), want %v", site.instance.Name, got, ok, site.requests)
		}
	}

	for _, f := range []string{"a.bin", "b.bin"} {
		path := "dist/content/" + f
		awaitFile(t, []*peers.Instance{q.selected}, path, f+" qualification")
		if got := sha256Of(t, q.selected, path); got != sha256Of(t, q.src, "libs/"+f) {
			t.Fatalf("edge checksum for %s: %s", f, got)
		}
		awaitFile(t, []*peers.Instance{q.excluded}, path, "")
	}
	q.createSigned(t, "kept-content", "1", "dist/kept/{1}.bin")
	q.ds(t, "rbd", "kept-content", "1", "--site=edge-pt", "--sync", "--max-wait-minutes=3")
}

func (q *bundleQualification) tracker(t *testing.T, name, version string) trackerStatus {
	t.Helper()
	listed := latestTracker(t, q.src, name, version)
	body := expect(t, q.src, http.MethodGet,
		qualificationBundles+"/"+name+"/"+version+"/distribution/"+listed.ID.String(), "", http.StatusOK)
	var detail trackerStatus
	if err := json.Unmarshal([]byte(body), &detail); err != nil || detail.ID != listed.ID || detail.Status != listed.Status {
		t.Fatalf("tracker detail does not match list entry %+v: %s", listed, body)
	}
	return detail
}

func (q *bundleQualification) rejectTampered(t *testing.T) {
	q.createSigned(t, tampered, "1", "dist/tampered/{1}.bin")
	q.refuses(t, releasesapi.GeneralSignature, "rbd", tampered, "1", "--site=edge-pt", "--sync", "--max-wait-minutes=3")
	got := q.tracker(t, tampered, "1")
	if got.Status != "Failed" || len(got.Sites) != 1 || got.Sites[0].GeneralError != releasesapi.GeneralSignature ||
		len(got.EdgeNodes) != 1 || got.EdgeNodes[0].Status != "Failed" {
		t.Fatalf("tampered distribution tracker: %+v", got)
	}
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{q.selected}, "dist/tampered/"+f, "")
	}
	do(t, q.selected, http.MethodGet, "/artifactory/api/release/bundles/target/"+tampered+"/1", "", http.StatusNotFound)
	wantEvents(t, q.src, tampered, "1", releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned,
		releasesapi.DistributionDistributeStarted, releasesapi.DistributionDistributeFailed)
}

func (q *bundleQualification) delete(t *testing.T) {
	q.ds(t, "rbdel", "app", "1", "--site=edge-pt", "--delete-from-dist", "--sync", "--quiet", "--max-wait-minutes=3")
	for _, f := range []string{"a.bin", "b.bin"} {
		awaitFile(t, []*peers.Instance{q.selected}, "dist/content/"+f, "")
	}
	do(t, q.src, http.MethodGet, qualificationBundles+"/app/1", "", http.StatusNotFound)
	do(t, q.src, http.MethodGet, qualificationBundles+"/app/1/distribution", "", http.StatusNotFound)
}

func (q *bundleQualification) edgeRestrictions(t *testing.T) {
	upload := q.write(t, "edge.txt", "edge upload")
	rtURL := q.selected.HTTPURL + "/artifactory/"
	if out, err := q.jf(t, q.selected, rtURL, "rt", "upload", upload, "dist/", "--flat=true", "--retries=0"); err == nil || !strings.Contains(out, "403") {
		t.Fatalf("upload to ordinary edge repository: %v\n%s", err, out)
	}
	if out, err := q.jf(t, q.selected, rtURL, "rt", "upload", upload, artifactsapi.EdgeUploadsRepository+"/", "--flat=true"); err != nil {
		t.Fatalf("upload to edge uploads: %v\n%s", err, out)
	}
	awaitFile(t, []*peers.Instance{q.selected}, artifactsapi.EdgeUploadsRepository+"/edge.txt", "edge upload")
	prefix := "/artifactory/api/repositories/"
	do(t, q.selected, http.MethodDelete, prefix+artifactsapi.EdgeUploadsRepository, "", http.StatusForbidden)
	for _, c := range []struct{ key, body, message string }{
		{"federated", `{"rclass":"federated","packageType":"generic"}`, "Federation is not allowed in this Artifactory instance"},
		{"plain", remoteBody(q.src, "libs", false), "Only smart remote repositories are supported with Artifactory Edge license"},
	} {
		body := expect(t, q.selected, http.MethodPut, prefix+c.key, c.body, http.StatusBadRequest)
		if !strings.Contains(body, c.message) {
			t.Fatalf("create %s: %s", c.key, body)
		}
	}
	do(t, q.selected, http.MethodPut, "/artifactory/api/replications/dist", replicationBody(q.src, "libs"), http.StatusBadRequest)
	do(t, q.selected, http.MethodPut, prefix+"smart", remoteBody(q.src, "libs", true), http.StatusOK)
	awaitFile(t, []*peers.Instance{q.selected}, "smart/a.bin", "a.bin qualification")
	awaitFile(t, []*peers.Instance{q.selected}, "dist/kept/a.bin", "a.bin qualification")
}

func (q *bundleQualification) retention(t *testing.T) {
	const base = qualificationRetention
	do(t, q.src, http.MethodGet, base+"/audit", "", http.StatusMethodNotAllowed)
	for _, version := range []string{"1", "2", "3"} {
		q.createSigned(t, "retention", version, "dist/retention/"+version+"/{1}.bin")
	}
	do(t, q.src, http.MethodPost, base+"/config/enable", `{"enable":true}`, http.StatusOK)
	do(t, q.src, http.MethodPost, base+"/keep", `{"keep":[{"bundle_name":"retention","bundle_version":"1"}]}`, http.StatusOK)
	do(t, q.src, http.MethodPost, base+"/config",
		`{"num_of_versions_to_keep_per_release_bundle":1,"max_deletions_per_background_run":1,"automatic":true,"cron_pattern":"0/1 * * * * ?"}`, http.StatusOK)
	eventually(t, q.src, "old unmarked release bundle deleted", func() (bool, string) {
		status, body := q.src.Do(t, http.MethodGet, qualificationBundles+"/retention/2", "")
		return status == http.StatusNotFound, body
	})
	for _, version := range []string{"1", "3"} {
		do(t, q.src, http.MethodGet, qualificationBundles+"/retention/"+version, "", http.StatusOK)
	}
	body := expect(t, q.src, http.MethodGet, base+"/audit", "", http.StatusOK)
	var audit struct {
		Items []struct {
			Name      string `json:"bundle_name"`
			Version   string `json:"bundle_version"`
			Operation string
		}
	}
	if err := json.Unmarshal([]byte(body), &audit); err != nil {
		t.Fatal(err)
	}
	operations := map[string]string{}
	for _, a := range audit.Items {
		if a.Name == "retention" {
			operations[a.Version] = a.Operation
		}
	}
	if operations["1"] != "KEEP" || operations["2"] != "DELETE" || operations["3"] != "" {
		t.Fatalf("retention audit: %s", body)
	}
	do(t, q.src, http.MethodPost, base+"/config/enable", `{"enable":false}`, http.StatusOK)
	do(t, q.src, http.MethodGet, base+"/audit", "", http.StatusMethodNotAllowed)
}

func (q *bundleQualification) retainedOperations(t *testing.T) {
	for _, route := range []string{
		"POST /v1/release_bundle/app/2/trigger_xray_scan",
		"GET /v1/system/support/bundles",
		"POST /v1/system/support/bundle",
		"GET /v1/system/support/bundle/example",
		"PUT /v1/system/support/bundle/example",
		"DELETE /v1/system/support/bundle/example",
		"GET /v1/system/support/bundle/example/archive",
		"GET /v2/distribution/key/example",
		"POST /v2/distribution/key/propagate/example",
		"POST /v2/distribution/distribute/app/2",
		"POST /v2/distribution/remote_delete/app/2",
		"PUT /v2/distribution/abort/app/2",
		"GET /v2/distribution/trackers/app/2",
		"GET /v2/distribution/trackers/app/2/1",
		"PUT /v2/distribution/trackers/app/2/1/priority",
	} {
		method, path, _ := strings.Cut(route, " ")
		body := expect(t, q.src, method, "/distribution/api"+path, "{}", http.StatusNotImplemented)
		var got struct {
			Status  int `json:"status_code"`
			Message string
			Errors  []struct {
				Status  int
				Message string
			}
		}
		decoder := json.NewDecoder(strings.NewReader(body))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&got); err != nil || got.Status != http.StatusNotImplemented ||
			got.Message != "not implemented by artifactweave yet" || len(got.Errors) != 1 ||
			got.Errors[0].Status != got.Status || got.Errors[0].Message != got.Message {
			t.Fatalf("%s: incorrect Distribution error response %s", route, body)
		}
	}
	body := expect(t, q.src, http.MethodGet, qualificationBundles+"/app/2/distribution", "", http.StatusOK)
	var trackers []trackerStatus
	if err := json.Unmarshal([]byte(body), &trackers); err != nil || len(trackers) != 0 {
		t.Fatalf("retained operation opened a v1 tracker: %s", body)
	}
}
