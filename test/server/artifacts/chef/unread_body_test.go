package chef_test

import (
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

func TestAccCookbookDeletesIgnoreRequestBody(t *testing.T) {
	w := newItemWorld(t, false)
	c := repo.Config{Key: "cookbooks", Class: repo.Local, PackageType: repo.Chef}
	if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, suffix string }{{"all", ""}, {"short", "/1_0_0"}, {"long", "/versions/1_0_0"}} {
		t.Run(tc.name, func(t *testing.T) {
			archive := cookbookArchive(t, tc.name, "1.0.0")
			path := "/artifactory/cookbooks/" + tc.name + "/" + tc.name + "-1.0.0.tar.gz"
			wantStatus(t, w.do(http.MethodPut, path, "admin", string(archive)), http.StatusCreated)
			endpoint := "/artifactory/api/chef/cookbooks/api/v1/cookbooks/" + tc.name + tc.suffix
			rec := support.DoWithBody(t, w.h, http.MethodDelete, endpoint, support.Basic("admin", "pw"), support.UnreadBody(t))
			wantStatus(t, rec, http.StatusOK)
			wantStatus(t, w.do(http.MethodGet, path, "admin", ""), http.StatusNotFound)
		})
	}
}
