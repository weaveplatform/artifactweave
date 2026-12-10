package peers_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccDistributionEdgeRestrictionsSQLite(t *testing.T) {
	t.Parallel()
	testDistributionEdgeRestrictions(t, peers.SQLite)
}

func TestAccDistributionEdgeRestrictionsPostgres(t *testing.T) {
	t.Parallel()
	testDistributionEdgeRestrictions(t, peers.Postgres)
}

// remoteBody is a generic remote repository over key on in, smart or not.
func remoteBody(in *peers.Instance, key string, smart bool) string {
	return fmt.Sprintf(`{"rclass":"remote","packageType":"generic","url":%q,"username":%q,"password":%q,`+
		`"assumedOfflinePeriodSecs":0,"missedRetrievalCachePeriodSecs":0,"contentSynchronisation":{"enabled":%t}}`,
		in.HTTPURL+"/artifactory/"+key, peers.AdminUser, in.AdminPassword, smart)
}

// replicationBody is a push replication into key on in.
func replicationBody(in *peers.Instance, key string) string {
	return fmt.Sprintf(`{"url":%q,"username":%q,"password":%q,"enabled":true,"cronExp":"0 0 2 * * ?"}`,
		in.HTTPURL+"/artifactory/"+key, peers.AdminUser, in.AdminPassword)
}

// testDistributionEdgeRestrictions applies JFrog Edge's restrictions
// (DIST-02, #2094; decision 0023, "Edge role"). An instance that holds a
// remote that is not smart, a push replication and a federated repository
// restarts with distribution.edge_role on: it starts, keeps all three, and
// blocks each at use. It created artifactory-edge-uploads, which alone takes
// a client's upload and which it will not delete; every other local
// repository is read-only to clients, and the source's push replication into
// one lands nothing, while a release bundle's content is placed in any. It
// refuses a remote that is not smart and a federated repository on save
// (400), and a replication's save and run; a Smart Remote over the source
// caches what it reads.
func testDistributionEdgeRestrictions(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver, InstanceTest: "TestAccBundleItemsInstance"})
	src, edge := c.Instances[0], c.Instances[1]
	for _, in := range c.Instances {
		do(t, in, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	}
	do(t, src, http.MethodPut, "/artifactory/libs/a.txt", "from the source", http.StatusCreated)
	do(t, edge, http.MethodPut, "/artifactory/libs/old.txt", "before the role", http.StatusCreated)
	// What the instance holds before the role: none of it may stop the start.
	do(t, edge, http.MethodPut, "/artifactory/api/repositories/plain", remoteBody(src, "libs", false), http.StatusOK)
	do(t, edge, http.MethodPut, "/artifactory/api/repositories/fed", `{"rclass":"federated","packageType":"generic"}`, http.StatusOK)
	do(t, edge, http.MethodPut, "/artifactory/api/replications/libs", replicationBody(src, "libs"), http.StatusCreated)
	do(t, edge, http.MethodGet, "/artifactory/api/repositories/"+artifactsapi.EdgeUploadsRepository, "", http.StatusNotFound)

	c.Stop(1)
	edge.SetDistribution(t, edgeSettings("Lisbon"))
	c.Restart(1)

	// The start created the uploads repository: generic and local.
	body := expect(t, edge, http.MethodGet, "/artifactory/api/repositories/"+artifactsapi.EdgeUploadsRepository, "", http.StatusOK)
	var uploads struct {
		Rclass, PackageType string
	}
	if json.Unmarshal([]byte(body), &uploads) != nil || uploads.Rclass != "local" || uploads.PackageType != "generic" {
		t.Fatalf("the uploads repository: %s", body)
	}
	do(t, edge, http.MethodDelete, "/artifactory/api/repositories/"+artifactsapi.EdgeUploadsRepository, "", http.StatusForbidden)

	// Uploads land only in artifactory-edge-uploads; reads are untouched.
	do(t, edge, http.MethodPut, "/artifactory/"+artifactsapi.EdgeUploadsRepository+"/u.txt", "uploaded", http.StatusCreated)
	for _, key := range []string{"libs", "fed"} {
		do(t, edge, http.MethodPut, "/artifactory/"+key+"/new.txt", "refused", http.StatusForbidden)
	}
	do(t, edge, http.MethodDelete, "/artifactory/libs/old.txt", "", http.StatusForbidden)
	if got := expect(t, edge, http.MethodGet, "/artifactory/libs/old.txt", "", http.StatusOK); got != "before the role" {
		t.Fatalf("libs/old.txt reads %q", got)
	}

	// What predates the role is kept and blocked at use.
	do(t, edge, http.MethodGet, "/artifactory/api/repositories/plain", "", http.StatusOK)
	do(t, edge, http.MethodGet, "/artifactory/plain/a.txt", "", http.StatusForbidden)
	do(t, edge, http.MethodGet, "/artifactory/api/replications/libs", "", http.StatusOK)
	do(t, edge, http.MethodPost, "/artifactory/api/replication/execute/libs", "[]", http.StatusBadRequest)
	do(t, edge, http.MethodGet, "/artifactory/api/repositories/fed", "", http.StatusOK)

	// Saves the edge refuses.
	do(t, edge, http.MethodPut, "/artifactory/api/repositories/plain2", remoteBody(src, "libs", false), http.StatusBadRequest)
	do(t, edge, http.MethodPost, "/artifactory/api/repositories/plain", `{"description":"d"}`, http.StatusBadRequest)
	do(t, edge, http.MethodPut, "/artifactory/api/repositories/fed2", `{"rclass":"federated","packageType":"generic"}`, http.StatusBadRequest)
	do(t, edge, http.MethodPost, "/artifactory/api/replications/libs", `{"enabled":false}`, http.StatusBadRequest)

	// A Smart Remote over the source caches what it reads.
	do(t, edge, http.MethodPut, "/artifactory/api/repositories/smart", remoteBody(src, "libs", true), http.StatusOK)
	if got := expect(t, edge, http.MethodGet, "/artifactory/smart/a.txt", "", http.StatusOK); got != "from the source" {
		t.Fatalf("smart/a.txt reads %q", got)
	}
	do(t, edge, http.MethodGet, "/artifactory/api/storage/smart-cache/a.txt", "", http.StatusOK)

	// A release bundle's content is placed in an ordinary local repository.
	status, body := edge.Do(t, http.MethodGet, "/artifactory/api/storage/"+artifactsapi.EdgeUploadsRepository+"/u.txt", "")
	var info struct {
		Checksums struct{ Sha256 string } `json:"checksums"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &info) != nil || info.Checksums.Sha256 == "" {
		t.Fatalf("storage info of the upload: %d %s", status, body)
	}
	bundleControl(t, edge, "/put", artifactsapi.BundlePut{Repository: "libs", Path: "bundle/u.txt", SHA256: info.Checksums.Sha256})
	if got := expect(t, edge, http.MethodGet, "/artifactory/libs/bundle/u.txt", "", http.StatusOK); got != "uploaded" {
		t.Fatalf("libs/bundle/u.txt reads %q", got)
	}

	// The source's push replication into the edge lands nothing.
	do(t, src, http.MethodPut, "/artifactory/libs/pushed.txt", "pushed", http.StatusCreated)
	do(t, src, http.MethodPut, "/artifactory/api/replications/libs", replicationBody(edge, "libs"), http.StatusCreated)
	do(t, src, http.MethodPost, "/artifactory/api/replication/execute/libs", "[]", http.StatusAccepted)
	absent(t, []*peers.Instance{edge}, "libs/pushed.txt")
}
