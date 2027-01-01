package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	stagesURL   = "/access/api/v2/stages"
	v1Envs      = "/access/api/v1/environments"
	unreadable  = "Error occurred when parsing the json input"
	nameRule    = "Stage/Environment name must start with a letter and contain letters, digits and `-` character. name: "
	alphaPrefix = "Stage/Environment name must have project key as prefix : alpha name: "
)

// TestAccStages drives the stage operations through the router (research 47,
// "Stages and lifecycle"), on SQLite and PostgreSQL.
func TestAccStages(t *testing.T) {
	for _, c := range []struct {
		name  string
		check func(*testing.T, *stageWorld)
	}{
		{"CreateGlobal", stagesCreateGlobal},
		{"EnvironmentIsStage", stagesEnvironmentIsStage},
		{"ProjectStage", stagesProjectStage},
		{"List", stagesList},
		{"Update", stagesUpdate},
		{"Rename", stagesRename},
		{"Delete", stagesDelete},
		{"Errors", stagesErrors},
		{"Authorisation", stagesAuthorisation},
		{"TerraformCreateBody", stagesTerraformCreateBody},
		{"ZeroTimesReadAsSeedTime", stagesZeroTimes},
	} {
		t.Run(c.name, func(t *testing.T) {
			projectRepositorySQL(t, func(t *testing.T, db harness.Store) {
				t.Helper()
				c.check(t, newStageWorld(t, db))
			})
		})
	}
}

// stageWorld is the router over a seeded store with the projects alpha and
// beta, ann, who administers nothing, and owner, who administers alpha.
type stageWorld struct {
	t  *testing.T
	h  http.Handler
	db harness.Store
}

func newStageWorld(t *testing.T, db harness.Store) *stageWorld {
	t.Helper()
	support.Seed(t, db)
	for _, name := range []string{"ann", "owner"} {
		storekit.Must(t, db.Users().Create(t.Context(), accesstest.User{Name: name, PasswordHash: cheapHash}))
	}
	blobs, err := fs.New(t.TempDir())
	storekit.Must(t, err)
	auth, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash})
	storekit.Must(t, err)
	w := &stageWorld{
		t: t, db: db,
		h: harness.Router(Config{Store: db, Blobs: blobs, Auth: auth, BaseURL: "https://stages.invalid"}),
	}
	w.admin("POST", "/access/api/v1/projects", `{"project_key":"alpha","display_name":"Alpha"}`, 201)
	w.admin("POST", "/access/api/v1/projects", `{"project_key":"beta","display_name":"Beta"}`, 201)
	w.admin("PUT", "/access/api/v1/projects/alpha/users/owner", `{"roles":["Project Admin"]}`, 200)
	return w
}

// request sends body as the user as, or without credentials for "".
func (w *stageWorld) request(as, method, path, body string, want int) *httptest.ResponseRecorder {
	w.t.Helper()
	headers := map[string]string{}
	if as != "" {
		headers = support.Basic(as, "pw")
	}
	if body != "" {
		headers["Content-Type"] = "application/json"
	}
	rec := support.Do(w.t, w.h, method, path, headers, body)
	if rec.Code != want {
		w.t.Fatalf("%s %s %s as %q = %d %s, want %d", method, path, body, as, rec.Code, rec.Body, want)
	}
	return rec
}

func (w *stageWorld) admin(method, path, body string, want int) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.request("admin", method, path, body, want)
}

// repository creates a local repository of project in one environment.
func (w *stageWorld) repository(key, project, environment string) {
	w.t.Helper()
	w.admin("PUT", "/artifactory/api/repositories/"+key, fmt.Sprintf(
		`{"rclass":"local","packageType":"generic","projectKey":%q,"environments":[%q]}`, project, environment), 200)
}

type stageAnswer struct {
	Name         string   `json:"name"`
	Scope        string   `json:"scope"`
	Category     string   `json:"category"`
	ProjectKey   *string  `json:"project_key"`
	Repositories []string `json:"repositories"`
	Total        int      `json:"total_repository_count"`
	Used         []string `json:"used_in_lifecycles"`
	Created      int64    `json:"created"`
	Modified     int64    `json:"modified"`
}

func (w *stageWorld) stage(rec *httptest.ResponseRecorder) stageAnswer {
	w.t.Helper()
	var out stageAnswer
	storekit.Must(w.t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func (w *stageWorld) get(path string) stageAnswer {
	w.t.Helper()
	return w.stage(w.admin("GET", stagesURL+path, "", 200))
}

func (w *stageWorld) contains(rec *httptest.ResponseRecorder, want string) {
	w.t.Helper()
	if !strings.Contains(rec.Body.String(), want) {
		w.t.Fatalf("body %s, want it to contain %s", rec.Body, want)
	}
}

func stagesCreateGlobal(t *testing.T, w *stageWorld) {
	t.Helper()
	before := time.Now().UnixMilli()
	rec := w.admin("POST", stagesURL, `{"name":"QA"}`, 201)
	got := w.stage(rec)
	if got.Created != got.Modified || got.Created < before || got.Created > time.Now().UnixMilli() {
		t.Fatalf("created %d, modified %d, want one time since %d", got.Created, got.Modified, before)
	}
	// The whole body: both arrays are present and empty, and project_key is
	// absent, not null.
	want := fmt.Sprintf(`{"category":"promote","created":%d,"modified":%d,"name":"QA","repositories":[],`+
		`"scope":"global","total_repository_count":0,"used_in_lifecycles":[]}`, got.Created, got.Modified)
	if body := strings.TrimSpace(rec.Body.String()); body != want {
		t.Fatalf("created stage %s, want %s", body, want)
	}
	w.contains(w.admin("GET", v1Envs, "", 200), `{"name":"QA"}`)

	if none := w.stage(w.admin("POST", stagesURL, `{"name":"SANDBOX","category":"none"}`, 201)); none.Category != "none" ||
		none.Created != none.Modified {
		t.Fatalf("a none stage reads %+v", none)
	}
	// A name with a project's prefix is a global stage when no project is given.
	if global := w.stage(w.admin("POST", stagesURL, `{"name":"alpha-NONE"}`, 201)); global.Scope != "global" || global.ProjectKey != nil {
		t.Fatalf("alpha-NONE without a project reads %+v", global)
	}
}

func stagesEnvironmentIsStage(t *testing.T, w *stageWorld) {
	t.Helper()
	// An underscore: the environment operations take it and the stage create
	// does not, and the stage is still read, changed and deleted.
	w.admin("POST", v1Envs, `{"name":"UAT_1"}`, 201)
	got := w.get("/UAT_1")
	if got.Name != "UAT_1" || got.Category != "promote" || got.Scope != "global" || got.Created == 0 || got.Created != got.Modified {
		t.Fatalf("an environment reads as %+v", got)
	}
	w.admin("PATCH", stagesURL+"/UAT_1", `{"category":"none"}`, 200)
	w.admin("DELETE", stagesURL+"/UAT_1", "", 204)

	w.admin("POST", "/access/api/v1/projects/alpha/environments", `{"name":"alpha-UAT"}`, 201)
	if got := w.get("/alpha-UAT?project_key=alpha"); got.Category != "promote" || got.Scope != "project" || got.Created == 0 {
		t.Fatalf("a project environment reads as %+v", got)
	}
}

func stagesProjectStage(t *testing.T, w *stageWorld) {
	t.Helper()
	got := w.stage(w.admin("POST", stagesURL, `{"name":"alpha-QA","project_key":"alpha"}`, 201))
	if got.Name != "alpha-QA" || got.Scope != "project" || got.ProjectKey == nil || *got.ProjectKey != "alpha" || got.Category != "promote" {
		t.Fatalf("a project stage was created as %+v", got)
	}
	if read := w.get("/alpha-qa?project_key=alpha"); read.Name != "alpha-QA" || read.Created != got.Created {
		t.Fatalf("a project stage reads as %+v, created as %+v", read, got)
	}
	w.admin("GET", stagesURL+"/alpha-QA", "", 404)
	w.admin("GET", stagesURL+"/alpha-QA?project_key=beta", "", 404)
	// A global stage is visible to every project.
	if dev := w.get("/DEV?project_key=alpha"); dev.Scope != "global" || dev.ProjectKey != nil {
		t.Fatalf("DEV through a project reads %+v", dev)
	}
	for query, want := range map[string]bool{"": false, "?project_key=beta": false, "?project_key=alpha": true} {
		if listed := slices.Contains(stageNames(w.list(query)), "alpha-QA"); listed != want {
			t.Errorf("list %q holds alpha-QA: %v, want %v", query, listed, want)
		}
	}
	w.contains(w.admin("GET", "/access/api/v1/projects/alpha/environments", "", 200), `{"name":"alpha-QA"}`)
}

func (w *stageWorld) list(query string) []stageAnswer {
	w.t.Helper()
	var out []stageAnswer
	storekit.Must(w.t, json.Unmarshal(w.admin("GET", stagesURL+query, "", 200).Body.Bytes(), &out))
	return out
}

func stageNames(all []stageAnswer) []string {
	out := []string{}
	for _, s := range all {
		out = append(out, s.Name)
	}
	return out
}

func stagesList(t *testing.T, w *stageWorld) {
	t.Helper()
	w.admin("POST", stagesURL, `{"name":"QA","category":"none"}`, 201)
	w.admin("POST", stagesURL, `{"name":"alpha-QA","project_key":"alpha"}`, 201)
	w.repository("alpha-local", "alpha", "DEV")
	w.repository("alpha-tested", "alpha", "alpha-QA")
	w.repository("beta-local", "beta", "DEV")
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"", []string{"DEV", "PROD", "QA"}},
		{"/", []string{"DEV", "PROD", "QA"}},
		{"?project_key=alpha", []string{"DEV", "PROD", "QA", "alpha-QA"}},
		{"?project_key=beta", []string{"DEV", "PROD", "QA"}},
		{"?project_key=alpha&scope=project", []string{"alpha-QA"}},
		{"?project_key=alpha&scope=global", []string{"DEV", "PROD", "QA"}},
		{"?project_key=alpha&category=promote", []string{"DEV", "alpha-QA"}},
		{"?scope=global&category=release", []string{"PROD"}},
		{"?category=none", []string{"QA"}},
	} {
		if got := stageNames(w.list(c.query)); !slices.Equal(got, c.want) {
			t.Errorf("list %q = %v, want %v", c.query, got, c.want)
		}
	}
	for _, query := range []string{"?scope=project", "?category=code", "?project_key=beta&scope=project"} {
		if body := strings.TrimSpace(w.admin("GET", stagesURL+query, "", 200).Body.String()); body != "[]" {
			t.Errorf("list %q = %s, want []", query, body)
		}
	}
	// A project's build-info repository is in DEV beside the created ones.
	for query, want := range map[string][]string{
		"?project_key=alpha": {"alpha-build-info", "alpha-local"},
		"":                   {"alpha-build-info", "alpha-local", "beta-build-info", "beta-local"},
	} {
		if dev := w.list(query)[0]; !slices.Equal(dev.Repositories, want) || dev.Total != len(want) {
			t.Errorf("DEV in list %q has %d repositories %v, want %v", query, dev.Total, dev.Repositories, want)
		}
	}
	if own := w.get("/alpha-QA?project_key=alpha"); !slices.Equal(own.Repositories, []string{"alpha-tested"}) || own.Total != 1 {
		t.Errorf("alpha-QA has %d repositories %v, want alpha-tested", own.Total, own.Repositories)
	}
}

func stagesUpdate(t *testing.T, w *stageWorld) {
	t.Helper()
	for _, c := range []struct{ create, path string }{
		{`{"name":"QA"}`, "/QA"},
		{`{"name":"alpha-QA","project_key":"alpha"}`, "/alpha-QA?project_key=alpha"},
	} {
		created := w.stage(w.admin("POST", stagesURL, c.create, 201))
		changed := w.stage(w.admin("PATCH", stagesURL+c.path, `{"category":"none"}`, 200))
		if changed.Category != "none" || changed.Modified <= created.Modified ||
			changed.Created != created.Created || changed.Name != created.Name || changed.Scope != created.Scope {
			t.Fatalf("%s changed from %+v to %+v", c.path, created, changed)
		}
		if read := w.get(c.path); read.Category != "none" || read.Modified != changed.Modified || read.Created != created.Created {
			t.Fatalf("%s reads %+v after the change to %+v", c.path, read, changed)
		}
		// Nothing asked, nothing changed; the name of the path is no change.
		same := w.stage(w.admin("PATCH", stagesURL+c.path, `{"name":"`+created.Name+`"}`, 200))
		if same.Category != "none" || same.Modified != changed.Modified {
			t.Fatalf("%s changed by an update without a category: %+v", c.path, same)
		}
	}
}

func stagesRename(t *testing.T, w *stageWorld) {
	t.Helper()
	w.admin("POST", stagesURL, `{"name":"alpha-QA","project_key":"alpha"}`, 201)
	created := w.stage(w.admin("POST", stagesURL, `{"name":"QA","category":"none"}`, 201))
	w.repository("alpha-local", "alpha", "QA")
	w.repository("alpha-tested", "alpha", "alpha-QA")
	// A repository of no project holds a global stage too, and is renamed
	// with it.
	w.repository("loose-local", "", "QA")
	w.admin("POST", "/access/api/v1/roles",
		`{"name":"ci","type":"CUSTOM_GLOBAL","actions":["READ_REPOSITORY"],"environments":["QA"]}`, 201)
	w.admin("POST", "/access/api/v1/projects/alpha/roles",
		`{"name":"tester","type":"CUSTOM","environments":["alpha-QA"]}`, 201)

	if body := strings.TrimSpace(w.admin("POST", stagesURL+"/QA/rename", `{"new_name":"STAGING"}`, 200).Body.String()); body != `{"name":"STAGING"}` {
		t.Fatalf("rename answered %s", body)
	}
	w.admin("GET", stagesURL+"/QA", "", 404)
	renamed := w.get("/STAGING")
	if renamed.Category != "none" || renamed.Created != created.Created || renamed.Modified <= created.Modified ||
		!slices.Equal(renamed.Repositories, []string{"alpha-local", "loose-local"}) {
		t.Fatalf("renamed %+v to %+v", created, renamed)
	}
	w.contains(w.admin("GET", "/artifactory/api/repositories/alpha-local", "", 200), `"environments":["STAGING"]`)
	w.contains(w.admin("GET", "/artifactory/api/repositories/loose-local", "", 200), `"environments":["STAGING"]`)
	w.contains(w.admin("GET", "/access/api/v1/roles/ci", "", 200), `"environments":["STAGING"]`)

	if body := strings.TrimSpace(w.admin("POST", stagesURL+"/alpha-QA/rename?project_key=alpha", `{"new_name":"alpha-UAT"}`, 200).Body.String()); body != `{"name":"alpha-UAT"}` {
		t.Fatalf("project rename answered %s", body)
	}
	w.contains(w.admin("GET", "/artifactory/api/repositories/alpha-tested", "", 200), `"environments":["alpha-UAT"]`)
	w.contains(w.admin("GET", "/access/api/v1/projects/alpha/roles/tester", "", 200), `"environments":["alpha-UAT"]`)
}

func stagesDelete(t *testing.T, w *stageWorld) {
	t.Helper()
	w.admin("POST", stagesURL, `{"name":"QA"}`, 201)
	w.admin("POST", stagesURL, `{"name":"alpha-QA","project_key":"alpha"}`, 201)
	for _, path := range []string{"/QA", "/alpha-QA?project_key=alpha"} {
		if rec := w.admin("DELETE", stagesURL+path, "", 204); rec.Body.Len() != 0 {
			t.Fatalf("delete %s answered a body: %s", path, rec.Body)
		}
		w.admin("GET", stagesURL+path, "", 404)
	}
	if body := w.admin("GET", v1Envs, "", 200).Body.String(); strings.Contains(body, "QA") {
		t.Fatalf("a deleted stage is still an environment: %s", body)
	}

	// A project's role may name a global stage, and holds it as a global role
	// does, through the environment operation too.
	w.admin("POST", stagesURL, `{"name":"SHARED"}`, 201)
	w.admin("POST", "/access/api/v1/projects/alpha/roles",
		`{"name":"tester","type":"CUSTOM","environments":["SHARED"]}`, 201)
	w.refused("DELETE", "/SHARED", "", 409, "CONFLICT", "Stage `SHARED` is assigned to role `tester` and can not be deleted")
	w.refusedAt("DELETE", v1Envs+"/SHARED", "", 400, "BAD_REQUEST", `environment "SHARED" is assigned to role tester: in use`)
	w.admin("DELETE", "/access/api/v1/projects/alpha/roles/tester", "", 204)
	// A repository of no project holds it as well, until it lets go.
	w.repository("loose-local", "", "SHARED")
	w.refused("DELETE", "/SHARED", "", 409, "CONFLICT", "Stage `SHARED` is assigned to repository `loose-local` and can not be deleted")
	w.refusedAt("DELETE", v1Envs+"/SHARED", "", 400, "BAD_REQUEST", `environment "SHARED" is assigned to repository loose-local: in use`)
	w.admin("POST", "/artifactory/api/repositories/loose-local", `{"environments":[]}`, 200)
	w.admin("DELETE", stagesURL+"/SHARED", "", 204)
}

// refused checks the whole body of a refusal, envelope included.
func (w *stageWorld) refused(method, path, body string, status int, code, message string) {
	w.t.Helper()
	w.refusedAt(method, stagesURL+path, body, status, code, message)
}

func (w *stageWorld) refusedAt(method, path, body string, status int, code, message string) {
	w.t.Helper()
	rec := support.Do(w.t, w.h, method, path, stageHeaders(), body)
	text, err := json.Marshal(message)
	storekit.Must(w.t, err)
	want := fmt.Sprintf(`{"errors":[{"code":%q,"message":%s}]}`, code, text)
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != status || got != want {
		w.t.Errorf("%s %s %s = %d %s, want %d %s", method, path, body, rec.Code, got, status, want)
	}
}

func stageHeaders() map[string]string {
	headers := support.Basic("admin", "pw")
	headers["Content-Type"] = "application/json"
	return headers
}

func stagesErrors(t *testing.T, w *stageWorld) {
	t.Helper()
	for _, body := range []string{
		`{"name":"QA"}`, `{"name":"GATE"}`,
		`{"name":"alpha-QA","project_key":"alpha"}`, `{"name":"alpha-GATE","project_key":"alpha"}`,
	} {
		w.admin("POST", stagesURL, body, 201)
	}
	w.repository("alpha-local", "alpha", "QA")
	w.repository("alpha-tested", "alpha", "alpha-QA")
	w.admin("POST", "/access/api/v1/roles",
		`{"name":"ci","type":"CUSTOM_GLOBAL","actions":["READ_REPOSITORY"],"environments":["GATE"]}`, 201)
	w.admin("POST", "/access/api/v1/projects/alpha/roles",
		`{"name":"tester","type":"CUSTOM","environments":["alpha-GATE"]}`, 201)

	const badRequest, missing, conflict = "BAD_REQUEST", "NOT_FOUND", "CONFLICT"
	taken := func(name string) string {
		return "Could not insert/update stage/environment with name `" + name + "`; stage/environment with the same name already exists"
	}
	long := strings.Repeat("L", 33)
	for _, c := range []struct {
		method, path, body string
		status             int
		code, message      string
	}{
		// Name exists, in any scope and any case.
		{"POST", "", `{"name":"qa"}`, 409, conflict, taken("qa")},
		{"POST", "", `{"name":"DEV"}`, 409, conflict, taken("DEV")},
		{"POST", "", `{"name":"alpha-QA"}`, 409, conflict, taken("alpha-QA")},
		{"POST", "", `{"name":"alpha-qa","project_key":"alpha"}`, 409, conflict, taken("alpha-qa")},
		{"POST", "/QA/rename", `{"new_name":"PROD"}`, 409, conflict, taken("PROD")},
		{"POST", "/alpha-QA/rename?project_key=alpha", `{"new_name":"alpha-GATE"}`, 409, conflict, taken("alpha-GATE")},
		// Not a JSON object.
		{"POST", "", `[]`, 400, badRequest, unreadable},
		{"POST", "", `null`, 400, badRequest, unreadable},
		{"POST", "/", `{`, 400, badRequest, unreadable},
		{"PATCH", "/QA", `"none"`, 400, badRequest, unreadable},
		{"POST", "/QA/rename", `7`, 400, badRequest, unreadable},
		// Categories.
		{"POST", "", `{"name":"NEW","category":"PROMOTE"}`, 400, badRequest, unreadable},
		{"PATCH", "/QA", `{"category":"other"}`, 400, badRequest, unreadable},
		{"POST", "", `{"name":"NEW","category":"code"}`, 400, badRequest, "Stage category `code` is not enabled"},
		{"PATCH", "/QA", `{"category":"code"}`, 400, badRequest, "Stage category `code` is not enabled"},
		{"POST", "", `{"name":"NEW","category":"release"}`, 400, badRequest, "Stage category `release` is not enabled"},
		{"GET", "?scope=team", "", 400, badRequest, unreadable},
		{"GET", "?category=other", "", 400, badRequest, unreadable},
		// Names.
		{"POST", "", `{"name":"1QA"}`, 400, badRequest, nameRule + "1QA"},
		{"POST", "", `{"name":"Q_A"}`, 400, badRequest, nameRule + "Q_A"},
		{"POST", "", `{}`, 400, badRequest, nameRule},
		{"POST", "", `{"name":"` + long + `"}`, 400, badRequest, nameRule + long},
		{"POST", "/QA/rename", `{"new_name":"Q A"}`, 400, badRequest, nameRule + "Q A"},
		{"POST", "", `{"name":"NEW","project_key":"alpha"}`, 400, badRequest, alphaPrefix + "NEW"},
		{"POST", "", `{"name":"beta-QA","project_key":"alpha"}`, 400, badRequest, alphaPrefix + "beta-QA"},
		{"POST", "", `{"name":"alpha-","project_key":"alpha"}`, 400, badRequest, alphaPrefix + "alpha-"},
		{"POST", "/alpha-QA/rename?project_key=alpha", `{"new_name":"NEW"}`, 400, badRequest, alphaPrefix + "NEW"},
		{"PATCH", "/QA", `{"name":"OTHER","category":"none"}`, 400, badRequest, "Stage/Environment name can not be changed by an update. name: OTHER"},
		// Unknown stages, and a project's stage without its project.
		{"GET", "/NOPE", "", 404, missing, "Stage/Environment not found: NOPE"},
		{"PATCH", "/NOPE", `{"category":"none"}`, 404, missing, "Stage/Environment not found: NOPE"},
		{"POST", "/NOPE/rename", `{"new_name":"NEW"}`, 404, missing, "Stage/Environment not found: NOPE"},
		{"GET", "/alpha-QA", "", 404, missing, "Stage/Environment not found: alpha-QA"},
		{"PATCH", "/QA?project_key=alpha", `{"category":"none"}`, 404, missing, "Stage/Environment not found: QA"},
		{"DELETE", "/NOPE", "", 404, missing, "Could not delete stage/environment with name `NOPE`; stage/environment with the name does not exist"},
		{"DELETE", "/alpha-QA", "", 404, missing, "Could not delete stage/environment with name `alpha-QA`; stage/environment with the name does not exist"},
		// Unknown project.
		{"GET", "?project_key=nope", "", 404, missing, "Could not find project `nope`"},
		{"POST", "", `{"name":"nope-QA","project_key":"nope"}`, 404, missing, "Could not find project `nope`"},
		{"DELETE", "/nope-QA?project_key=nope", "", 404, missing, "Could not find project `nope`"},
		// Built in.
		{"PATCH", "/DEV", `{"category":"none"}`, 400, badRequest, "Stage `DEV` is built in and can not be modified"},
		{"POST", "/PROD/rename", `{"new_name":"LIVE"}`, 400, badRequest, "Stage `PROD` is built in and can not be modified"},
		{"DELETE", "/DEV?project_key=alpha", "", 400, badRequest, "Stage `DEV` is built in and can not be modified"},
		// In use.
		{"DELETE", "/QA", "", 409, conflict, "Stage `QA` is assigned to repository `alpha-local` and can not be deleted"},
		{"DELETE", "/GATE", "", 409, conflict, "Stage `GATE` is assigned to role `ci` and can not be deleted"},
		{"DELETE", "/alpha-QA?project_key=alpha", "", 409, conflict, "Stage `alpha-QA` is assigned to repository `alpha-tested` and can not be deleted"},
		{"DELETE", "/alpha-GATE?project_key=alpha", "", 409, conflict, "Stage `alpha-GATE` is assigned to role `tester` and can not be deleted"},
	} {
		w.refused(c.method, c.path, c.body, c.status, c.code, c.message)
	}

	// DEV, PROD, QA and GATE leave room for six; alpha has two of its ten.
	for n := range 6 {
		w.admin("POST", stagesURL, fmt.Sprintf(`{"name":"G%d"}`, n), 201)
	}
	w.refused("POST", "", `{"name":"G6"}`, 400, badRequest, "at most 10 global environments may exist")
	for n := range 8 {
		w.admin("POST", stagesURL, fmt.Sprintf(`{"name":"alpha-P%d","project_key":"alpha"}`, n), 201)
	}
	w.refused("POST", "", `{"name":"alpha-P8","project_key":"alpha"}`, 400, badRequest, "at most 10 project environments may exist")
}

func stagesAuthorisation(t *testing.T, w *stageWorld) {
	t.Helper()
	w.admin("POST", stagesURL, `{"name":"QA"}`, 201)
	w.admin("POST", stagesURL, `{"name":"beta-QA","project_key":"beta"}`, 201)
	w.admin("POST", stagesURL, `{"name":"alpha-SEEN","project_key":"alpha"}`, 201)

	type call struct{ method, path, body string }
	// The six operations on the stage name of a project, or a global one.
	six := func(name, project string) []call {
		query, member := "", ""
		if project != "" {
			query, member = "?project_key="+project, `,"project_key":"`+project+`"`
		}
		return []call{
			{"GET", query, ""},
			{"POST", "", `{"name":"` + name + `X"` + member + `}`},
			{"GET", "/" + name + query, ""},
			{"PATCH", "/" + name + query, `{"category":"none"}`},
			{"POST", "/" + name + "/rename" + query, `{"new_name":"` + name + `Y"}`},
			{"DELETE", "/" + name + query, ""},
		}
	}
	denied := func(as string, calls []call) {
		t.Helper()
		for _, c := range calls {
			rec := w.request(as, c.method, stagesURL+c.path, c.body, 403)
			if got := strings.TrimSpace(rec.Body.String()); got != `{"errors":[{"code":"FORBIDDEN","message":"Forbidden"}]}` {
				t.Errorf("%s %s as %s answered %s", c.method, c.path, as, got)
			}
		}
	}
	for _, calls := range [][]call{six("QA", ""), six("alpha-SEEN", "alpha")} {
		for _, c := range calls {
			w.request("", c.method, stagesURL+c.path, c.body, 401)
		}
		denied("ann", calls)
	}
	denied("owner", six("QA", ""))
	denied("owner", six("beta-QA", "beta"))

	// owner reads the global stages through alpha, and cannot change them.
	w.request("owner", "GET", stagesURL+"/QA?project_key=alpha", "", 200)
	w.request("owner", "PATCH", stagesURL+"/QA?project_key=alpha", `{"category":"none"}`, 404)
	w.request("owner", "POST", stagesURL+"/QA/rename?project_key=alpha", `{"new_name":"alpha-TAKEN"}`, 404)
	w.request("owner", "DELETE", stagesURL+"/QA?project_key=alpha", "", 404)
	for i, want := range []int{200, 201, 200, 200, 200} {
		c := six("alpha-SEEN", "alpha")[i]
		w.request("owner", c.method, stagesURL+c.path, c.body, want)
	}
	w.request("owner", "DELETE", stagesURL+"/alpha-SEENY?project_key=alpha", "", 204)
	if got := w.get("/QA"); got.Category != "promote" {
		t.Fatalf("a refused change reached the global stage: %+v", got)
	}
}

// stagesTerraformCreateBody sends what terraform-provider-platform's
// resource_lifecycle_stage.go does: its request type is its answer type, so
// the read-only members go along with their zero values.
func stagesTerraformCreateBody(t *testing.T, w *stageWorld) {
	t.Helper()
	for _, c := range []struct{ body, scope string }{
		{`{"name":"TF","scope":"global","category":"promote","created":0,"modified":0,"total_repository_count":0}`, "global"},
		{`{"name":"TF-EMPTY","scope":"","category":"none","project_key":"","created":0,"modified":0,"total_repository_count":0}`, "global"},
		{`{"name":"alpha-TF","scope":"project","category":"promote","project_key":"alpha","created":0,"modified":0,"total_repository_count":0}`, "project"},
	} {
		if got := w.stage(w.admin("POST", stagesURL, c.body, 201)); got.Scope != c.scope || got.Created == 0 || got.Modified != got.Created {
			t.Errorf("%s created %+v", c.body, got)
		}
	}
}

func stagesZeroTimes(t *testing.T, w *stageWorld) {
	t.Helper()
	storekit.Must(t, w.db.Projects().CreateEnvironment(t.Context(), accesstest.Environment{Name: "OLD"}))
	seeded, err := authn.SeededAt(t.Context(), w.db)
	storekit.Must(t, err)
	for _, name := range []string{"OLD", "DEV", "PROD"} {
		if got := w.get("/" + name); got.Created != seeded.UnixMilli() || got.Modified != seeded.UnixMilli() {
			t.Errorf("%s has times %d and %d, want the seed time %d", name, got.Created, got.Modified, seeded.UnixMilli())
		}
	}
	// A change dates the row and leaves the unknown creation time unknown.
	changed := w.stage(w.admin("PATCH", stagesURL+"/OLD", `{"category":"none"}`, 200))
	if changed.Created != seeded.UnixMilli() || changed.Modified <= seeded.UnixMilli() {
		t.Errorf("OLD changed to %+v, seeded at %d", changed, seeded.UnixMilli())
	}
}
