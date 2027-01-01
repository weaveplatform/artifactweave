package conan_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// conan remove through a virtual repository deletes from its default
// deployment repository and from no other member, and answers 400 when
// there is none, as captured on JFrog 7.184.0. The client fails on any
// status but 200.
func TestAccConanRemoveThroughVirtual(t *testing.T) {
	w := newItemWorld(t, false)
	for _, c := range []repo.Config{
		{Key: "conan-other", Class: repo.Local, PackageType: repo.Conan},
		{Key: "conan-local", Class: repo.Local, PackageType: repo.Conan},
		{Key: "conan-virt", Class: repo.Virtual, PackageType: repo.Conan, Repositories: []string{"conan-other", "conan-local"}},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const recipe = "/v2/conans/hello/1.0/_/_/revisions/abc"
	const api = "/artifactory/api/conan/"
	for _, key := range []string{"conan-other", "conan-local"} {
		for _, f := range [][2]string{
			{"/files/conanfile.py", "recipe"},
			{"/files/conanmanifest.txt", fmt.Sprintf("1\nconanfile.py: %s\n", md5Hex("recipe"))},
		} {
			if rec := w.do("PUT", api+key+recipe+f[0], "admin", f[1]); rec.Code != http.StatusCreated {
				t.Fatalf("PUT %s%s: %d %s", key, f[0], rec.Code, rec.Body)
			}
		}
	}

	rec := w.do("DELETE", api+"conan-virt"+recipe, "admin", "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(),
		"without default local deployment repository configured") {
		t.Fatalf("remove without a deployment repository: %d %s", rec.Code, rec.Body)
	}
	c, err := w.db.Repos().Get(t.Context(), "conan-virt")
	if err != nil {
		t.Fatal(err)
	}
	c.DefaultDeploymentRepo = "conan-local"
	if err := w.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if rec := w.do("DELETE", api+"conan-virt"+recipe, "admin", ""); rec.Code != http.StatusOK {
		t.Fatalf("remove through the virtual: %d %s", rec.Code, rec.Body)
	}
	for key, want := range map[string]int{"conan-local": 404, "conan-other": 200} {
		if rec := w.do("GET", api+key+recipe+"/files/conanfile.py", "admin", ""); rec.Code != want {
			t.Errorf("%s after the remove: %d, want %d", key, rec.Code, want)
		}
	}
}
