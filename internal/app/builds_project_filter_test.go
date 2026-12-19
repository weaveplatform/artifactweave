package app

import (
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestAccBuildsProjectQueryParameter lists the builds and the runs of a
// project-owned build through `project`, the name Artifactory reads on both
// operations. JFrog's All Builds and Build Runs pages name the parameter
// `projectKey` in their tables, but their own sample requests and the JFrog
// clients send `project` (DV-220), so this pins the name a documentation
// refresh must not move.
func TestAccBuildsProjectQueryParameter(t *testing.T) {
	const (
		builds  = "/artifactory/api/build"
		project = "bldq"
	)
	h := statusFixture(t, false)
	admin := basic("admin", "pw")
	mustStatus(t, do(t, h, http.MethodPost, "/access/api/v1/projects", jsonAs(admin),
		`{"project_key":"`+project+`","display_name":"Build filter"}`), http.StatusCreated, "create project")
	mustStatus(t, do(t, h, http.MethodPut, builds+"?project="+project, jsonAs(admin),
		buildDoc("bldq-app", "7", testStarted)), http.StatusNoContent, "publish to the project")

	names := func(path string) []any {
		t.Helper()
		rec := do(t, h, http.MethodGet, path, admin, "")
		mustStatus(t, rec, http.StatusOK, path)
		var uris []any
		list, _ := decode(t, rec.Body.String()).(map[string]any)
		for _, key := range []string{"builds", "buildsNumbers"} {
			entries, _ := list[key].([]any)
			for _, e := range entries {
				uris = append(uris, e.(map[string]any)["uri"])
			}
		}
		return uris
	}

	// Only the project's build: none of the default project's st-* builds.
	if diff := cmp.Diff([]any{"/bldq-app"}, names(builds+"?project="+project)); diff != "" {
		t.Errorf("builds of the project (-want +got):\n%s", diff)
	}
	for _, uri := range names(builds) {
		if uri == "/bldq-app" {
			t.Errorf("the default project lists the project's build")
		}
	}
	if diff := cmp.Diff([]any{"/7"}, names(builds+"/bldq-app?project="+project)); diff != "" {
		t.Errorf("runs of the project's build (-want +got):\n%s", diff)
	}
	// The default project has no build of that name.
	mustStatus(t, do(t, h, http.MethodGet, builds+"/bldq-app", admin, ""),
		http.StatusNotFound, "runs outside the project")
}
