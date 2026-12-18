package debian_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/debian"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// TestAccDebianStoresADebugPackageUnindexedWithoutDdebSupported (#1373): a
// .ddeb deployed with its coordinates to a local or federated repository
// answers 201 and is stored whatever ddebSupported says, where with the
// setting unset or false it answered 400 "Debian debug packages are
// disabled" and stored nothing. JFrog names the setting "Enable indexing
// with debug symbols (.ddeb)", and before 7.24.1 added it 7.x stored a
// .ddeb it could not index (RTFACT-18780); 7.x's answer with it off is [I]
// (#216). Without the setting the .ddeb keeps only the properties it was
// deployed with and the rebuilt Packages index leaves it out; with it on
// it gets deb.name and deb.version and is listed beside the .deb.
func TestAccDebianStoresADebugPackageUnindexedWithoutDdebSupported(t *testing.T) {
	const (
		coords   = ";deb.distribution=stable;deb.component=main;deb.architecture=amd64"
		debPath  = "pool/main/a/alpha/alpha_1.0_amd64.deb"
		ddebPath = "pool/main/b/beta/beta-dbgsym_1.0_amd64.ddeb"
	)
	deb := repopath.Read(t, "internal/artifacts/ecosystem/debian/testdata/alpha_1.0_amd64_0.deb")
	ddeb := repopath.Read(t, "internal/artifacts/ecosystem/debian/testdata/beta_1.0_amd64_0.deb")
	w := harness.NewRemoteWorld(t)
	off, on := false, true
	repos := []struct {
		config  repo.Config
		indexed bool
	}{
		{repo.Config{Key: "deb-local", Class: repo.Local}, false},
		{repo.Config{Key: "deb-local-off", Class: repo.Local, DdebSupported: &off}, false},
		{repo.Config{Key: "deb-local-on", Class: repo.Local, DdebSupported: &on}, true},
		{repo.Config{Key: "deb-fed", Class: repo.Federated}, false},
		{repo.Config{Key: "deb-fed-off", Class: repo.Federated, DdebSupported: &off}, false},
		{repo.Config{Key: "deb-fed-on", Class: repo.Federated, DdebSupported: &on}, true},
	}
	items := &item.Service{Store: w.Runtime.Store, Blobs: w.Runtime.Blobs, Formats: ecosystem.For}
	for _, tc := range repos {
		c := tc.config
		c.PackageType = repo.Debian
		if err := w.Runtime.Store.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
		key := c.Key
		harness.WantStatus(t,
			w.Request(http.MethodPut, "/artifactory/"+key+"/"+debPath+coords, "admin", string(deb)),
			http.StatusCreated)
		r := w.Request(http.MethodPut, "/artifactory/"+key+"/"+ddebPath+coords, "admin", string(ddeb))
		if r.Code != http.StatusCreated ||
			!strings.Contains(r.Body.String(), `"path":"/`+ddebPath+`"`) {
			t.Errorf("%s deploy of the .ddeb answered %d %s, want 201", key, r.Code, r.Body)
		}
		if r := w.Request(http.MethodGet, "/artifactory/"+key+"/"+ddebPath, "admin", ""); r.Code != http.StatusOK ||
			r.Body.String() != string(ddeb) {
			t.Errorf("%s GET of the .ddeb answered %d, want 200 and its bytes", key, r.Code)
		}
		want := `{"properties":{"deb.architecture":["amd64"],"deb.component":["main"],` +
			`"deb.distribution":["stable"]`
		if tc.indexed {
			want += `,"deb.name":["beta"],"deb.version":["1.0"]`
		}
		want += `},"uri":"http://example.com/artifactory/api/storage/` + key + `/` + ddebPath + `"}`
		r = w.Request(http.MethodGet, "/artifactory/api/storage/"+key+"/"+ddebPath+"?properties", "admin", "")
		if got := strings.TrimSpace(r.Body.String()); r.Code != http.StatusOK || got != want {
			t.Errorf("%s properties of the .ddeb answered %d %s, want %s", key, r.Code, got, want)
		}
		if err := (debian.Handler{}).Work(t.Context(), items.Env(),
			work.WorkItem{Kind: debian.KindIndex, Key: key}); err != nil {
			t.Fatal(err)
		}
		r = w.Request(http.MethodGet, "/artifactory/"+key+"/dists/stable/main/binary-amd64/Packages", "admin", "")
		index := r.Body.String()
		if r.Code != http.StatusOK || !strings.Contains(index, "Filename: "+debPath+"\n") {
			t.Fatalf("%s Packages answered %d %q, want the .deb listed", key, r.Code, index)
		}
		if listed := strings.Contains(index, "Filename: "+ddebPath+"\n"); listed != tc.indexed {
			t.Errorf("%s Packages lists the .ddeb: %v, want %v: %q", key, listed, tc.indexed, index)
		}
	}
}
