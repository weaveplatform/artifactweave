package peers_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/test/peers"
)

// TestAccPeerClone is every `instance clone` process's entry point
// (peers.CloneTest); in this process it returns at once.
func TestAccPeerClone(t *testing.T) { peers.RunClone(t) }

func TestAccFederatedCloneSQLite(t *testing.T) {
	t.Parallel()
	testFederatedClone(t, peers.SQLite)
}

func TestAccFederatedClonePostgres(t *testing.T) {
	t.Parallel()
	testFederatedClone(t, peers.Postgres)
}

const (
	cloneColdPath  = "cold/archive/c.bin"
	cloneColdBytes = "cold clone bytes"
)

// testFederatedClone restores a backup of A, federated with P, as an
// independent clone (CLONE-01) while A runs on: the clone refuses to be
// prepared from the wrong instance or while the database is in use, then
// takes its own identity and namespace, serves A's content and its archive,
// and holds none of A's trust. A and P stay as they were, and the clone
// pairs with P afresh as a peer of its own.
func testFederatedClone(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver, ColdStorage: true})
	a, p := c.Instances[0], c.Instances[1]
	pair(t, a, p)
	federate(t, c.Instances, "fed", "generic")
	files := []string{"before-1", "before-2"}
	for _, key := range files {
		uploadRestoredFile(t, a, key)
	}
	for _, key := range files {
		expectRestoredFile(t, c.Instances, key)
	}
	archiveOnA(t, a)
	// A stored urlBase is the original's address, which the clone must not
	// keep.
	if status, _, body := a.DoHeader(t, http.MethodPatch, "/artifactory/api/system/configuration", "urlBase: "+a.URL+"\n",
		http.Header{"Content-Type": {"application/yaml"}}); status != http.StatusOK {
		t.Fatalf("store urlBase on %s: %d %s", a.Name, status, body)
	}
	original, peer := a.Identity(t), p.Identity(t).InstanceID

	backup := c.Backup(0)
	c.Restart(0)
	clone := c.RestoreClone(0, backup)
	refusedClone(t, clone, driver, app.CloneOptions{From: peer, BaseURL: clone.URL},
		"--from "+peer+" is not this database's instance id "+original.InstanceID)
	refusedClone(t, clone, driver, app.CloneOptions{From: original.InstanceID},
		"the copy stores urlBase, the original's address: give the clone its own with --base-url")
	release := clone.HoldLease(t, "clone-check")
	refusedClone(t, clone, driver, app.CloneOptions{From: original.InstanceID, BaseURL: clone.URL},
		"the database is in use (lease clone-check is held by another-process")
	release()
	if out, err := clone.Clone(t, app.CloneOptions{From: original.InstanceID, BaseURL: clone.URL, DryRun: true}); err != nil ||
		!strings.Contains(out, "dry run; nothing was changed") || !strings.Contains(out, "  peers: 1\n") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if got := clone.Identity(t); got.InstanceID != original.InstanceID || got.ClonedFrom != "" {
		t.Fatalf("the dry run changed the identity: %+v", got)
	}
	out, err := clone.Clone(t, app.CloneOptions{From: original.InstanceID, BaseURL: clone.URL})
	if err != nil || !strings.Contains(out, "as a clone of "+original.InstanceID) {
		t.Fatalf("instance clone: %v\n%s", err, out)
	}
	if again, err := clone.Clone(t, app.CloneOptions{From: original.InstanceID, BaseURL: clone.URL}); err != nil ||
		!strings.Contains(again, "this copy was already prepared as ") {
		t.Fatalf("second run: %v\n%s", err, again)
	}
	c.StartRestored(clone)
	id := clone.Identity(t)
	t.Logf("%s cloned %s as %s", clone.Name, original.InstanceID, id.InstanceID)
	if log, err := os.ReadFile(clone.LogPath()); err != nil ||
		!bytes.Contains(log, []byte("instance "+id.InstanceID+" was prepared as a clone of "+original.InstanceID)) {
		t.Fatalf("the clone's first start did not announce it (%v)", err)
	}

	// Its own identity and namespace, A's content and archive, no trust.
	if got := strings.TrimSpace(expect(t, clone, http.MethodGet, "/artifactory/api/system/service_id", "", http.StatusOK)); got != id.InstanceID ||
		got == original.InstanceID {
		t.Fatalf("clone service_id %s, original %s", got, original.InstanceID)
	}
	var ns struct {
		ID string `json:"jfrogColdStorageNamespaceId"`
	}
	if body := expect(t, clone, http.MethodGet, "/artifactory/api/retention/namespace", "", http.StatusOK); json.Unmarshal([]byte(body), &ns) != nil ||
		ns.ID != id.NamespaceID || ns.ID == original.NamespaceID {
		t.Fatalf("clone namespace %s, original %s", body, original.NamespaceID)
	}
	for _, key := range files {
		expectRestoredFile(t, []*peers.Instance{clone}, key)
	}
	if got := expect(t, clone, http.MethodGet, stPairings+"federated-repo/*", "", http.StatusOK); strings.TrimSpace(got) != "[]" {
		t.Fatalf("clone pairings: %s", got)
	}
	if r, ok := readRepo(t, clone, "fed"); !ok || len(r.Members) != 1 {
		t.Fatalf("clone's federated repository: %+v", r)
	}
	if _, ok := clone.Peer(t, peer); ok {
		t.Fatal("the clone kept the original's peer")
	}
	do(t, clone, http.MethodPost, "/artifactory/api/retention/restore",
		`{"restoreType":"ARTIFACT_RESTORE","restoreToOriginal":true,"itemsToRestore":["`+cloneColdPath+`"]}`, http.StatusAccepted)
	awaitFile(t, []*peers.Instance{clone}, cloneColdPath, cloneColdBytes)

	// A and P carry on as before.
	expectMirrorStatus(t, a, p, "SYNC", "HEALTHY")
	expectMirrorStatus(t, p, a, "SYNC", "HEALTHY")
	uploadRestoredFile(t, a, "after-clone")
	expectRestoredFile(t, []*peers.Instance{a, p}, "after-clone")
	if _, ok := file(t, clone, "fed/after-clone"); ok {
		t.Fatal("the clone received the original's new file")
	}
	if _, ok := p.Peer(t, id.InstanceID); ok {
		t.Fatal("the peer knows the clone before it paired")
	}
	if got := expect(t, p, http.MethodGet, stPairings+"federated-repo/*", "", http.StatusOK); strings.TrimSpace(got) != baseURLs(a.URL) {
		t.Fatalf("peer pairings before the clone paired: %s", got)
	}
	if r, ok := readRepo(t, p, "fed"); !ok || len(r.Members) != 2 || strings.Contains(strings.Join(r.urls(), " "), clone.URL) {
		t.Fatalf("peer's federated repository after the clone: %+v", r)
	}
	expectNoDivergence(t, a, p)

	// The clone pairs with P under its own identity, beside A.
	c.Stop(1)
	c.Reach(1)
	c.Restart(1)
	pair(t, clone, p)
	if got := expect(t, p, http.MethodGet, stPairings+"federated-repo/*", "", http.StatusOK); !strings.Contains(got, a.URL) ||
		!strings.Contains(got, clone.URL) {
		t.Fatalf("peer pairings after the clone paired: %s", got)
	}
	if _, ok := p.Peer(t, id.InstanceID); !ok {
		t.Fatal("the peer has no record of the clone")
	}
	federate(t, []*peers.Instance{clone, p}, "fed-clone", "generic")
	do(t, clone, http.MethodPut, "/artifactory/fed-clone/from-clone", "from-clone", http.StatusCreated)
	do(t, p, http.MethodPut, "/artifactory/fed-clone/from-peer", "from-peer", http.StatusCreated)
	awaitFile(t, []*peers.Instance{clone, p}, "fed-clone/from-clone", "from-clone")
	awaitFile(t, []*peers.Instance{clone, p}, "fed-clone/from-peer", "from-peer")
	uploadRestoredFile(t, a, "after-pairing")
	expectRestoredFile(t, []*peers.Instance{a, p}, "after-pairing")
	expectMirrorStatus(t, p, a, "SYNC", "HEALTHY")
	expectNoDivergence(t, a, p, clone)
}

// archiveOnA moves one file of a local repository to A's cold tier.
func archiveOnA(t *testing.T, a *peers.Instance) {
	t.Helper()
	do(t, a, http.MethodPut, "/artifactory/api/repositories/cold", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	do(t, a, http.MethodPut, "/artifactory/"+cloneColdPath, cloneColdBytes, http.StatusCreated)
	const policy = "/artifactory/api/retention/archive/policies/clone-cold"
	do(t, a, http.MethodPost, policy, `{"key":"clone-cold","enabled":true,"skipTrashcan":true,"cronExp":"0 0 0 1 1 ? 2099",`+
		`"aqlQuery":"items.find({\"repo\":\"cold\",\"path\":\"archive\",\"name\":\"c.bin\"})"}`, http.StatusCreated)
	do(t, a, http.MethodPost, policy+"/trigger", "", http.StatusAccepted)
	awaitFile(t, []*peers.Instance{a}, cloneColdPath, "")
}

// refusedClone runs a clone that must be refused with want and checks the
// copy is unchanged: byte for byte on SQLite, and by its identity on both.
func refusedClone(t *testing.T, clone *peers.Instance, driver peers.Driver, o app.CloneOptions, want string) {
	t.Helper()
	clone.CloseStore()
	before := databaseDigest(t, clone, driver)
	out, err := clone.Clone(t, o)
	if err == nil || !strings.Contains(out, want) {
		t.Fatalf("instance clone %+v: %v, want %q\n%s", o, err, want, out)
	}
	if after := databaseDigest(t, clone, driver); after != before {
		t.Fatalf("a refused clone changed the database: %s -> %s", before, after)
	}
	if got := clone.Identity(t); got.ClonedFrom != "" {
		t.Fatalf("a refused clone changed the identity: %+v", got)
	}
	clone.CloseStore()
}

// databaseDigest is the SHA-256 of the SQLite database file, or empty for
// PostgreSQL, where the identity check stands alone.
func databaseDigest(t *testing.T, in *peers.Instance, driver peers.Driver) string {
	t.Helper()
	if driver != peers.SQLite {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(in.DataDir, "artifactweave.db"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// expectNoDivergence checks that no instance logged a diverged stream.
func expectNoDivergence(t *testing.T, all ...*peers.Instance) {
	t.Helper()
	for _, in := range all {
		data, err := os.ReadFile(in.LogPath())
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(data) {
			if bytes.Contains(line, []byte("level=WARN")) && bytes.Contains(line, []byte("diverged")) {
				t.Fatalf("%s logged a divergence: %s", in.Name, line)
			}
		}
	}
}
