package helmhttp_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// A remote member whose upstream refuses this server's credentials is
// passed over in the merged index, as 7.161.26's
// HttpRepo.shouldReturnUnfoundResource makes that answer an unfound
// resource (#2502): the local member's chart is still listed, and the
// upstream's 401 or 403 never reaches the virtual repository's caller.
func TestAccVirtualIndexPassesOverUpstreamRefusal(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newRemoteFixture(t)
			f.deploy("web-1.0.0.tgz", archive("web", "1.0.0"))
			if err := f.db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
				Key: "helm-virtual", Class: repo.Virtual, PackageType: repo.Helm,
				Repositories: []string{"remote", "charts"},
			})); err != nil {
				t.Fatal(err)
			}
			f.up.Set("/charts/index.yaml", fakeupstream.Resource{Status: status})
			r := httptest.NewRequest(http.MethodGet, "/artifactory/api/helm/helm-virtual/index.yaml", nil)
			r.Header.Set("X-User", "admin")
			rec := httptest.NewRecorder()
			f.h.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "web-1.0.0.tgz") {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
		})
	}
}
