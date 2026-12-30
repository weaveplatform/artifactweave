package peers_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccFederatedArchiveStaysLocal(t *testing.T) {
	for _, driver := range []peers.Driver{peers.SQLite, peers.Postgres} {
		t.Run(string(driver), func(t *testing.T) { testFederatedArchiveStaysLocal(t, driver) })
	}
}

func testFederatedArchiveStaysLocal(t *testing.T, driver peers.Driver) {
	t.Helper()
	// The instance with the evidence control endpoint: no route stores an
	// evidence file about a Maven file with so little.
	cluster := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver, ColdStorage: true, InstanceTest: "TestAccEvidenceFilesInstance",
	})
	origin, peer := cluster.Instances[0], cluster.Instances[1]
	pair(t, origin, peer)
	const repository = "fed-archive"
	federate(t, cluster.Instances, repository, "maven")

	const base = repository + "/com/example/lib/"
	const version = base + "1.0/lib-1.0"
	const pom = `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId>` +
		`<artifactId>lib</artifactId><version>1.0</version></project>`
	const jar = "library version 1.0 bytes"
	do(t, origin, http.MethodPut, "/artifactory/"+version+".pom", pom, http.StatusCreated)
	do(t, origin, http.MethodPut, "/artifactory/"+version+".jar", jar, http.StatusCreated)
	awaitFile(t, cluster.Instances, version+".pom", pom)
	awaitFile(t, cluster.Instances, version+".jar", jar)
	// Evidence about the JAR, which the archive takes with it on the
	// member that archives and leaves on the other (#2781, LIFE-01a).
	const provenance = `{"provenance":"of the library"}`
	jarPath := strings.TrimPrefix(version+".jar", repository+"/")
	jarDigest := sha256.Sum256([]byte(jar))
	evidencePath := artifactsapi.EvidenceSubjectFolder(jarPath) + "/" + hex.EncodeToString(jarDigest[:]) + "/provenance-1.json"
	evidenceControl(t, origin, "/put", artifactsapi.EvidenceFile{
		Repository: repository, Path: evidencePath, Content: []byte(provenance),
		Properties: map[string][]string{artifactsapi.EvidenceSubjectProperty: {jarPath}}, CreatedBy: "evidence",
	})
	awaitFile(t, cluster.Instances, repository+"/"+evidencePath, provenance)

	const policy = "/artifactory/api/retention/archive/policies/local-version"
	const criteria = `{"key":"local-version","enabled":true,"skipTrashcan":true,` +
		`"cronExp":"0 0 0 1 1 ? 2099","packageRetention":true,` +
		`"packageSearchCriteriaForm":{"packageType":"maven","packageRepos":["fed-archive"],"version":"1.0"}}`
	do(t, origin, http.MethodPost, policy, criteria, http.StatusCreated)
	do(t, origin, http.MethodPost, policy+"/trigger", "", http.StatusAccepted)
	awaitFederatedArchive(t, origin)
	awaitFile(t, []*peers.Instance{origin}, version+".pom", "")
	awaitFile(t, []*peers.Instance{origin}, version+".jar", "")
	t.Run("evidence", func(t *testing.T) {
		// awaitFederatedArchive held the run to two files: the evidence
		// is in none of its counts.
		awaitFile(t, []*peers.Instance{origin}, repository+"/"+evidencePath, "")
		if got, ok := file(t, peer, repository+"/"+evidencePath); !ok || got != provenance {
			t.Fatalf("the peer did not keep the JAR's evidence: %q", got)
		}
		if got, ok := file(t, peer, version+".jar"); !ok || got != jar {
			t.Fatalf("the peer did not keep the JAR: %q", got)
		}
	})

	// A later deploy reaching the live peer establishes that the repository
	// stream kept delivering after the archive completed.
	const next = base + "2.0/lib-2.0.pom"
	nextPOM := strings.Replace(pom, "<version>1.0</version>", "<version>2.0</version>", 1)
	do(t, origin, http.MethodPut, "/artifactory/"+next, nextPOM, http.StatusCreated)
	awaitFile(t, cluster.Instances, next, nextPOM)
	if got, ok := file(t, peer, version+".pom"); !ok || got != pom {
		t.Fatalf("peer did not retain the version's POM: %q", got)
	}
	if got, ok := file(t, peer, version+".jar"); !ok || got != jar {
		t.Fatalf("peer did not retain the version's JAR: %q", got)
	}

	const metadata = "/artifactory/" + base + "maven-metadata.xml"
	eventually(t, peer, "both Maven versions indexed", func() (bool, string) {
		status, body := peer.Do(t, http.MethodGet, metadata, "")
		return status == http.StatusOK && strings.Contains(body, "<version>1.0</version>") &&
			strings.Contains(body, "<version>2.0</version>"), body
	})
	eventually(t, origin, "only the later Maven version indexed", func() (bool, string) {
		status, body := origin.Do(t, http.MethodGet, metadata, "")
		return status == http.StatusOK && !strings.Contains(body, "<version>1.0</version>") &&
			strings.Contains(body, "<version>2.0</version>"), body
	})
}

func awaitFederatedArchive(t *testing.T, source *peers.Instance) {
	t.Helper()
	const history = "/artifactory/api/retention/archive/executions?searchStr=local-version"
	eventually(t, source, "completed two-file archive", func() (bool, string) {
		body := expect(t, source, http.MethodGet, history, "", http.StatusOK)
		var rows []artgen.ArchiveExecutionStatus
		if err := json.Unmarshal([]byte(body), &rows); err != nil {
			t.Fatalf("decode archive history: %v", err)
		}
		if len(rows) == 0 {
			return false, body
		}
		if len(rows) != 1 || rows[0].State == nil {
			t.Fatalf("expected one archive execution with a state: %s", body)
		}
		switch *rows[0].State {
		case artgen.ArchiveExecutionStatusStatePENDING, artgen.ArchiveExecutionStatusStateINPROGRESS,
			artgen.ArchiveExecutionStatusStateINPROGRESSWITHERRORS:
			return false, body
		case artgen.ArchiveExecutionStatusStateCOMPLETE:
			if rows[0].CompletedNumberOfArtifacts != nil && *rows[0].CompletedNumberOfArtifacts == 2 {
				return true, body
			}
		}
		t.Fatalf("archive did not move exactly two files: %s", body)
		return false, body
	})
}
