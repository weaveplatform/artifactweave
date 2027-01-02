package access_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func projectRequest(t *testing.T, h http.Handler, method, path, as, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	headers := basic(as, "pw")
	if body != "" {
		headers["Content-Type"] = "application/json"
	}
	rec := do(t, h, method, "/access/api/v1/projects"+path, headers, body)
	wantStatus(t, rec, status)
	return rec
}

func TestAccProjectRoleProjectPages(t *testing.T) {
	h, db := seededHandler(t)
	if err := db.Users().Create(t.Context(), accesstest.User{Name: "member", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"alpha", "beta", "unused"} {
		projectRequest(t, h, "POST", "", "admin", `{"project_key":"`+key+`","display_name":"`+key+`"}`, 201)
	}
	for _, key := range []string{"alpha", "beta"} {
		projectRequest(t, h, "PUT", "/"+key+"/users/member", "admin", `{"roles":["Viewer"]}`, 200)
	}
	headers := basic("admin", "pw")
	const base = "/access/api/v2/projects?role_name=Viewer&limit=1"
	read := func(path string, key string, hasNext bool) string {
		t.Helper()
		rec := do(t, h, "GET", path, headers, "")
		wantStatus(t, rec, 200)
		body := decodeObject(t, rec.Body.String())
		projects, ok := body["projects"].([]any)
		if !ok || len(projects) != 1 || projects[0].(map[string]any)["projectKey"] != key {
			t.Fatalf("project page: %s", rec.Body)
		}
		next, _ := body["cursor"].(string)
		if (next != "") != hasNext {
			t.Fatalf("unexpected cursor: %s", rec.Body)
		}
		return next
	}
	next := read(base, "alpha", true)
	read(base+"&cursor="+url.QueryEscape(next), "beta", false)
	nextDesc := read(base+"&descending_order=true", "beta", true)
	read(base+"&descending_order=true&cursor="+url.QueryEscape(nextDesc), "alpha", false)
	for _, path := range []string{
		base + "&cursor=invalid!",
		base + "&descending_order=true&cursor=" + url.QueryEscape(next),
		"/access/api/v2/projects?role_name=Developer&cursor=" + url.QueryEscape(next),
		"/access/api/v2/projects?role_name=Viewer&limit=0",
	} {
		wantStatus(t, do(t, h, "GET", path, headers, ""), 400)
	}
	wantStatus(t, do(t, h, "GET", "/access/api/v2/projects?role_name=missing", headers, ""), 404)
	wantStatus(t, do(t, h, "GET", base, basic("member", "pw"), ""), 403)
}

func TestAccProjectLifecycleAndEnvironmentBodies(t *testing.T) {
	h, db := seededHandler(t)
	ctx := t.Context()
	projectRequest(t, h, "POST", "", "admin", `{"project_key":"Bad","display_name":"Bad"}`, 400)
	if _, err := db.Repos().Get(ctx, "Bad-build-info"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("invalid project allocated a repository: %v", err)
	}
	rec := projectRequest(t, h, "POST", "", "admin", `{"project_key":"demo","display_name":"Demo"}`, 201)
	created := decodeObject(t, rec.Body.String())
	if created["project_key"] != "demo" || created["storage_quota_bytes"] != float64(-1) {
		t.Fatalf("create body: %s", rec.Body)
	}
	projectRequest(t, h, "POST", "", "admin", `{"project_key":"demo","display_name":"Another"}`, 409)
	build, err := db.Repos().Get(ctx, "demo-build-info")
	if err != nil || build.ProjectKey != "demo" {
		t.Fatalf("server-owned build-info repository: %+v %v", build, err)
	}
	projectRequest(t, h, "GET", "/demo", "admin", "", 200)
	rec = projectRequest(t, h, "PUT", "/demo", "admin", `{"project_key":"renamed","display_name":"Renamed display","description":"updated"}`, 200)
	updated := decodeObject(t, rec.Body.String())
	if updated["project_key"] != "demo" || updated["display_name"] != "Renamed display" || strings.Contains(rec.Body.String(), "created_at") {
		t.Fatalf("update leaked storage state or renamed the key: %s", rec.Body)
	}
	projectRequest(t, h, "GET", "/renamed", "admin", "", 404)
	projectRequest(t, h, "POST", "/demo/environments", "admin", `{"name":"demo-qa"}`, 201)
	projectRequest(t, h, "POST", "/demo/environments", "admin", `{"name":"demo-QA"}`, 409)
	projectRequest(t, h, "POST", "/demo/environments/demo-qa/rename", "admin", `{"new_name":"demo-stage"}`, 200)
	rec = projectRequest(t, h, "GET", "/demo/environments", "admin", "", 200)
	if !strings.Contains(rec.Body.String(), `"name":"demo-stage"`) || strings.Contains(rec.Body.String(), `"DEV"`) {
		t.Fatalf("project environments: %s", rec.Body)
	}
	projectRequest(t, h, "DELETE", "/demo/environments/demo-stage", "admin", "", 204)
	projectRequest(t, h, "DELETE", "/demo/environments/DEV", "admin", "", 404)
	projectRequest(t, h, "DELETE", "/demo", "admin", "", 204)
	projectRequest(t, h, "GET", "/demo", "admin", "", 404)
	build, err = db.Repos().Get(ctx, "demo-build-info")
	if err != nil || build.ProjectKey != "" || len(build.Environments) != 0 {
		t.Fatalf("project deletion did not retain and unassign build-info: %+v %v", build, err)
	}
}

func TestAccProjectRoleAndMemberBodies(t *testing.T) {
	h, db := seededHandler(t)
	ctx := t.Context()
	if err := db.Users().Create(ctx, accesstest.User{Name: "member", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	if err := db.Groups().Create(ctx, accesstest.Group{Name: "team"}); err != nil {
		t.Fatal(err)
	}
	projectRequest(t, h, "POST", "", "admin", `{"project_key":"demo","display_name":"Demo"}`, 201)
	rec := projectRequest(t, h, "GET", "/demo/roles/Project%20Admin", "admin", "", 200)
	if decodeObject(t, rec.Body.String())["type"] != "PREDEFINED" {
		t.Fatalf("project admin storage type escaped onto the wire: %s", rec.Body)
	}
	projectRequest(t, h, "GET", "/demo/roles", "admin", "", 200)
	role := `{"name":"ci","type":"CUSTOM","actions":["READ_REPOSITORY","READ_REPOSITORY"],"environments":["dev"]}`
	rec = projectRequest(t, h, "POST", "/demo/roles", "admin", role, 201)
	if strings.Contains(rec.Body.String(), "project_key") || !strings.Contains(rec.Body.String(), `"environments":["DEV"]`) {
		t.Fatalf("role was not canonicalized/projected: %s", rec.Body)
	}
	projectRequest(t, h, "POST", "/demo/roles", "admin", role, 400)
	projectRequest(t, h, "PUT", "/demo/roles/ci", "admin", `{"type":"CUSTOM","description":"updated","actions":["READ_BUILD"],"environments":["DEV"]}`, 200)
	projectRequest(t, h, "PUT", "/demo/roles/Project%20Admin", "admin", `{"type":"CUSTOM"}`, 400)
	projectRequest(t, h, "DELETE", "/demo/roles/Developer", "admin", "", 400)
	projectRequest(t, h, "PUT", "/demo/users/MEMBER", "admin", `{"roles":["ci"]}`, 200)
	projectRequest(t, h, "PUT", "/demo/groups/team", "admin", `{"roles":["ci"]}`, 200)
	for _, path := range []string{"/demo/users/member", "/demo/groups/team", "/demo/roles/ci"} {
		rec = projectRequest(t, h, "GET", path, "admin", "", 200)
		for _, private := range []string{"project_key", "created_at", "revision", "principal_type"} {
			if strings.Contains(rec.Body.String(), private) {
				t.Fatalf("%s leaked %s: %s", path, private, rec.Body)
			}
		}
	}
	for _, path := range []string{"/demo/users", "/demo/groups"} {
		rec = projectRequest(t, h, "GET", path, "admin", "", 200)
		if _, ok := decodeObject(t, rec.Body.String())["members"].([]any); !ok {
			t.Fatalf("member list lost its envelope: %s", rec.Body)
		}
	}
	projectRequest(t, h, "PUT", "/demo/users/member", "admin", `{"roles":[]}`, 400)
	projectRequest(t, h, "PUT", "/demo/users/missing", "admin", `{"roles":["ci"]}`, 404)
	projectRequest(t, h, "DELETE", "/demo/roles/ci", "admin", "", 204)
	projectRequest(t, h, "GET", "/demo/users/member", "admin", "", 404)
	projectRequest(t, h, "GET", "/demo/groups/team", "admin", "", 404)
	projectRequest(t, h, "POST", "/demo/roles", "admin", role, 201)
	projectRequest(t, h, "GET", "/demo/users/member", "admin", "", 404)
	projectRequest(t, h, "PUT", "/demo/users/member", "admin", `{"roles":["ci"]}`, 200)
	projectRequest(t, h, "PUT", "/demo/groups/team", "admin", `{"roles":["ci"]}`, 200)
	projectRequest(t, h, "DELETE", "/demo/users/member", "admin", "", 204)
	projectRequest(t, h, "DELETE", "/demo/groups/team", "admin", "", 204)
}

// TestAccProjectDeletionRefusedWhileItHoldsRepositories: a project that
// repositories belong to is not deleted, with the answer captured on JFrog
// 7.184.0, and nothing of it changes: its settings, members and environments,
// and the repositories' owner, environments and shares. Once they are detached
// it is deleted, and they keep their shares and files. The build-info and
// release bundle repositories the server keeps for the project, and a
// repository another project shares with it, never stand in the way; a release
// bundle repository under another key does.
func TestAccProjectDeletionRefusedWhileItHoldsRepositories(t *testing.T) {
	h := statusFixture(t, false)
	admin := basic("admin", "pw")
	body := func(path string) string {
		t.Helper()
		rec := do(t, h, "GET", path, admin, "")
		wantStatus(t, rec, 200)
		return rec.Body.String()
	}
	repository := func(key, class, packageType string) {
		t.Helper()
		wantStatus(t, do(t, h, "PUT", "/artifactory/api/repositories/"+key, jsonHeaders(admin),
			`{"rclass":"`+class+`","packageType":"`+packageType+`","projectKey":"held","environments":["held-qa","PROD"]}`), 200)
	}
	for _, key := range []string{"held", "other", "builds"} {
		projectRequest(t, h, "POST", "", "admin", `{"project_key":"`+key+`","display_name":"`+key+`"}`, 201)
	}
	projectRequest(t, h, "PUT", "/held/users/user", "admin", `{"roles":["Viewer"]}`, 200)
	projectRequest(t, h, "POST", "/held/environments", "admin", `{"name":"held-qa"}`, 201)
	repository("held-local", "local", "generic")
	// Under the key the server gives the project's own.
	repository("held-release-bundles-v2", "local", "releasebundles")
	projectRequest(t, h, "PUT", "/_/share/repositories/held-local/other?readOnly=true", "admin", "", 204)
	const contents = "retained project content"
	const file = "/artifactory/held-local/kept.txt"
	wantStatus(t, do(t, h, "PUT", file, admin, contents), 201)

	state := []string{
		"/access/api/v1/projects/held", "/access/api/v1/projects/held/users", "/access/api/v1/projects/held/environments",
		"/access/api/v1/projects/_/repositories/held-local", "/artifactory/api/repositories/held-local",
		"/artifactory/api/repositories/held-build-info", "/artifactory/api/repositories/held-release-bundles-v2",
	}
	refused := func(keys string) {
		t.Helper()
		before := make([]string, len(state))
		for i, path := range state {
			before[i] = body(path)
		}
		rec := projectRequest(t, h, "DELETE", "/held", "admin", "", 400)
		want := `{"errors":[{"code":"BAD_REQUEST","message":"Project containing resources can't be removed: [` + keys + `]"}]}`
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("refusal: %s, want %s", got, want)
		}
		for i, path := range state {
			if after := body(path); after != before[i] {
				t.Errorf("the refused deletion changed %s:\n%s\n%s", path, before[i], after)
			}
		}
	}
	refused("repo/held-local")
	// Whatever their class and package type, in alphabetical order.
	repository("held-signed", "local", "releasebundles")
	repository("held-federated", "federated", "generic")
	repository("held-a-virtual", "virtual", "generic")
	refused("repo/held-a-virtual, repo/held-federated, repo/held-local, repo/held-signed")
	for _, key := range []string{"held-a-virtual", "held-federated", "held-signed"} {
		projectRequest(t, h, "DELETE", "/_/attach/repositories/"+key, "admin", "", 204)
	}
	refused("repo/held-local")

	projectRequest(t, h, "DELETE", "/_/attach/repositories/held-local", "admin", "", 204)
	projectRequest(t, h, "DELETE", "/held", "admin", "", 204)
	projectRequest(t, h, "GET", "/held", "admin", "", 404)
	if got := body(file); got != contents {
		t.Fatalf("project deletion changed repository bytes: %q", got)
	}
	if key, _ := decodeObject(t, body("/artifactory/api/repositories/held-local"))["projectKey"].(string); key != "" {
		t.Fatalf("retained repository is still assigned to %q", key)
	}
	shares, _ := decodeObject(t, body("/access/api/v1/projects/_/repositories/held-local"))["shared_with_projects"].([]any)
	if len(shares) != 1 || shares[0] != "other" {
		t.Fatalf("the repository's shares after the deletion: %v", shares)
	}

	// Repositories shared with other do not belong to it.
	projectRequest(t, h, "DELETE", "/other", "admin", "", 204)
	// builds holds a build, which stays in the repository it was published to.
	wantStatus(t, do(t, h, "PUT", "/artifactory/api/build?project=builds", jsonHeaders(admin),
		`{"name":"demo","number":"1","started":"2026-11-20T00:00:00.000+0000","modules":[]}`), 204)
	const listing = "/artifactory/api/storage/builds-build-info?list&deep=1"
	if got := body(listing); !strings.Contains(got, "/demo/1-") {
		t.Fatalf("the build is not in the project's repository: %s", got)
	}
	projectRequest(t, h, "DELETE", "/builds", "admin", "", 204)
	if got := body(listing); !strings.Contains(got, "/demo/1-") {
		t.Fatalf("the project's deletion lost the build: %s", got)
	}
}
