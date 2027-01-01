package artifacts_test

import (
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestAccMoveRepositoryRootNeedsNoAdministrator: a user with every action on
// both repositories moves the whole content of one into the other, as
// captured on JFrog 7.184.0, although the same user may not delete the root
// (TestAccDeleteRepositoryRootIsForAdministrators). One without Delete on the
// source moves nothing.
func TestAccMoveRepositoryRootNeedsNoAdministrator(t *testing.T) {
	w := newItemWorld(t, false)
	all := api.ActionRead | api.ActionWrite | api.ActionDelete | api.ActionAnnotate | api.ActionManage
	grants := map[string]api.Actions{"mover": all, "copier": all &^ api.ActionDelete}
	for name := range grants {
		if err := w.db.Users().Create(t.Context(), accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "root-moves",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: grants},
			Targets: map[string]accesstest.Target{
				"libs-local": {Include: []string{"**"}}, "other-local": {Include: []string{"**"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for target, root := range map[string]string{"in": "libs-local", "in2": "libs-local/"} {
		// The source holds these two files alone.
		wantStatus(t, w.do(http.MethodDelete, "/artifactory/libs-local/", "admin", ""), http.StatusNoContent)
		w.put("/artifactory/libs-local/a/1.txt", "1")
		w.put("/artifactory/libs-local/b/2.txt", "2")
		move := "/artifactory/api/move/" + root + "?to=/other-local/" + target

		wantStatus(t, w.do(http.MethodPost, move, "copier", ""), http.StatusForbidden)
		if !w.hasItem("libs-local", "a/1.txt") || w.hasItem("other-local", target+"/a/1.txt") {
			t.Fatal("a refused move moved an item")
		}

		rec := w.do(http.MethodPost, move, "mover", "")
		wantStatus(t, rec, http.StatusOK)
		want := "moving libs-local: to other-local:" + target +
			" completed successfully, 2 artifacts and 3 folders were moved"
		if m := report(t, rec.Body.Bytes()); len(m) != 1 || m[0]["level"] != "INFO" || m[0]["message"] != want {
			t.Fatalf("report %v, want %q", m, want)
		}
		for _, p := range []string{"a/1.txt", "b/2.txt"} {
			if w.hasItem("libs-local", p) || !w.hasItem("other-local", target+"/"+p) {
				t.Errorf("%s was not moved", p)
			}
		}
	}
	wantStatus(t, w.do(http.MethodGet, "/artifactory/api/repositories/libs-local", "admin", ""), http.StatusOK)
}
