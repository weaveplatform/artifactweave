package maven_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// A repository with the deployer snapshot behaviour lists the versions
// deployed to it, so a client resolves latest, release and a range without
// metadata of its own; a snapshot folder's metadata stays the client's
// (captured on JFrog 7.184.0).
func TestAccMavenDeployerListsVersions(t *testing.T) {
	w := newItemWorld(t, false, derivedWork(t))
	c := *repo.Defaults(&repo.Config{
		Key: "mvn-deployer", Class: repo.Local, PackageType: repo.Maven,
		SnapshotVersionBehavior: repo.Deployer,
	})
	if err := w.db.Repos().Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	dir := "/artifactory/mvn-deployer/com/acme/app/"
	for _, p := range []string{
		"1.0/app-1.0.pom", "1.1/app-1.1.pom", "1.2-SNAPSHOT/app-1.2-20270101.010101-1.pom",
	} {
		wantStatus(t, w.do("PUT", dir+p, "admin", "<project/>"), http.StatusCreated)
	}
	list := func(want ...string) {
		t.Helper()
		rec := w.do("GET", dir+"maven-metadata.xml", "reader", "")
		wantStatus(t, rec, http.StatusOK)
		for _, s := range want {
			if !strings.Contains(rec.Body.String(), s) {
				t.Errorf("no %s in\n%s", s, rec.Body)
			}
		}
	}
	list("<latest>1.2-SNAPSHOT</latest>", "<release>1.1</release>", "<version>1.0</version>")
	wantStatus(t, w.do("GET", dir+"1.2-SNAPSHOT/maven-metadata.xml", "reader", ""), http.StatusNotFound)

	// A client's own file stands until a version changes, also when it
	// follows a POM whose work has not run.
	wantStatus(t, w.do("PUT", dir+"1.1.1/app-1.1.1.pom", "admin", "<project/>"), http.StatusCreated)
	wantStatus(t, w.do("PUT", dir+"maven-metadata.xml", "admin", "<metadata/>"), http.StatusCreated)
	if got := w.do("GET", dir+"maven-metadata.xml", "reader", "").Body.String(); got != "<metadata/>" {
		t.Errorf("the client's metadata: %s", got)
	}
	wantStatus(t, w.do("DELETE", dir+"1.1.1", "admin", ""), http.StatusNoContent)
	list("<release>1.1</release>")
	wantStatus(t, w.do("DELETE", dir+"1.1", "admin", ""), http.StatusNoContent)
	list("<latest>1.2-SNAPSHOT</latest>", "<release>1.0</release>")
	wantStatus(t, w.do("GET", dir+"1.2-SNAPSHOT/maven-metadata.xml", "reader", ""), http.StatusNotFound)
}
