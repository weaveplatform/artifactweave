package gems_test

import (
	"net/http"
	"testing"
)

// A yank through a virtual repository deletes the gem from its default
// deployment repository and from no other member, asks Delete there, and
// answers 400 when there is none, as captured on JFrog 7.184.0.
func TestAccVirtualYankDeletesFromTheDeploymentRepository(t *testing.T) {
	w := newWorld(t)
	const yank = "/artifactory/api/gems/gems-virtual/api/v1/gems/yank"
	form := []byte("gem_name=rake&version=12.3.1")
	for _, key := range []string{"gems-local", "gems-fed"} {
		status(t, w.do(http.MethodPost, "/artifactory/api/gems/"+key+"/api/v1/gems", "admin", w.gem),
			http.StatusOK)
	}
	holds := func(key string) bool {
		t.Helper()
		_, err := w.db.Items().Get(t.Context(), key, false, "gems/rake-12.3.1.gem")
		return err == nil
	}

	w.setMembers("gems-virtual", "", "gems-local", "gems-fed")
	wantError(t, w.do(http.MethodDelete, yank, "admin", form), http.StatusBadRequest, "Bad Request")
	w.setMembers("gems-virtual", "gems-local", "gems-local", "gems-fed")
	w.grantRead("pusher", "gems-local", "gems-virtual")
	status(t, w.do(http.MethodDelete, yank, "pusher", form), http.StatusForbidden)
	if !holds("gems-local") || !holds("gems-fed") {
		t.Fatal("a refused yank deleted a gem")
	}

	got := w.do(http.MethodDelete, yank, "admin", form)
	status(t, got, http.StatusOK)
	if got.Body.String() != "Successfully deleted gem: rake (12.3.1)\n" {
		t.Fatalf("yank answer %q", got.Body)
	}
	if holds("gems-local") || !holds("gems-fed") {
		t.Fatal("the yank must delete from the deployment repository alone")
	}
	status(t, w.do(http.MethodDelete, yank, "admin", form), http.StatusNotFound)
}
