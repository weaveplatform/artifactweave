package access_test

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const lifecycleURL = "/access/api/v2/lifecycle"

// TestAccLifecycle drives the two lifecycle operations through the router
// (research 47, "Stages and lifecycle"), on SQLite and PostgreSQL.
func TestAccLifecycle(t *testing.T) {
	for _, c := range []struct {
		name  string
		check func(*testing.T, *stageWorld)
	}{
		{"Default", lifecycleDefault},
		{"Patch", lifecyclePatch},
		{"Errors", lifecycleErrors},
		{"StageInUse", lifecycleStageInUse},
		{"UsedInLifecycles", lifecycleUsedIn},
		{"TerraformPatchBody", lifecycleTerraformPatchBody},
		{"ProjectDeleted", lifecycleProjectDeleted},
		{"Authorisation", lifecycleAuthorisation},
	} {
		t.Run(c.name, func(t *testing.T) {
			projectRepositorySQL(t, func(t *testing.T, db harness.Store) {
				t.Helper()
				c.check(t, newStageWorld(t, db))
			})
		})
	}
}

// lifecycleBody is the whole answer for the lifecycle of project, "" for the
// global one, whose promote stages are "name scope" in promote.
func lifecycleBody(project string, promote ...string) string {
	var stages []string
	for _, stage := range promote {
		name, scope, _ := strings.Cut(stage, " ")
		stages = append(stages, `{"name":"`+name+`","scope":"`+scope+`"}`)
	}
	key := ""
	if project != "" {
		key = `"project_key":"` + project + `",`
	}
	return `{"categories":[{"category":"promote","stages":[` + strings.Join(stages, ",") + `]},` +
		`{"category":"release","stages":[{"name":"PROD","scope":"global"}]}],` + key + `"release_stage":"PROD"}`
}

func (w *stageWorld) lifecycleIs(what string, rec *httptest.ResponseRecorder, project string, promote ...string) {
	w.t.Helper()
	want := lifecycleBody(project, promote...)
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		w.t.Fatalf("%s: lifecycle %s, want %s", what, got, want)
	}
}

// createStages makes the global stage QA and alpha's alpha-QA.
func (w *stageWorld) createStages() {
	w.t.Helper()
	w.admin("POST", stagesURL, `{"name":"QA"}`, 201)
	w.admin("POST", stagesURL, `{"name":"alpha-QA","project_key":"alpha"}`, 201)
}

func lifecycleDefault(t *testing.T, w *stageWorld) {
	t.Helper()
	w.lifecycleIs("global", w.admin("GET", lifecycleURL, "", 200), "", "DEV global")
	w.lifecycleIs("trailing slash", w.admin("GET", lifecycleURL+"/", "", 200), "", "DEV global")
	w.lifecycleIs("project", w.admin("GET", lifecycleURL+"?project_key=alpha", "", 200), "alpha", "DEV global")
}

func lifecyclePatch(t *testing.T, w *stageWorld) {
	t.Helper()
	w.createStages()
	for _, c := range []struct {
		project, body string
		promote       []string
	}{
		{"alpha", `{"promote_stages":["DEV","alpha-QA"]}`, []string{"DEV global", "alpha-QA project"}},
		// The order given, any case, and the stage's own spelling back.
		{"alpha", `{"promote_stages":["ALPHA-qa","qa","dev"]}`, []string{"alpha-QA project", "QA global", "DEV global"}},
		{"alpha", `{"promote_stages":["DEV"]}`, []string{"DEV global"}},
		{"alpha", `{"promote_stages":[]}`, nil},
		{"", `{"promote_stages":["QA","DEV"],"release_stage":"PROD"}`, []string{"QA global", "DEV global"}},
		{"", `{"promote_stages":[],"release_stage":""}`, nil},
	} {
		url := lifecycleURL
		if c.project != "" {
			url += "?project_key=" + c.project
		}
		w.lifecycleIs("patch "+c.body, w.admin("PATCH", url, c.body, 200), c.project, c.promote...)
		w.lifecycleIs("read after "+c.body, w.admin("GET", url, "", 200), c.project, c.promote...)
	}
	w.lifecycleIs("beta, never set", w.admin("GET", lifecycleURL+"?project_key=beta", "", 200), "beta", "DEV global")
	w.lifecycleIs("a patch with a trailing slash",
		w.admin("PATCH", lifecycleURL+"/?project_key=beta", `{"promote_stages":["QA"]}`, 200), "beta", "QA global")
}

func lifecycleErrors(t *testing.T, w *stageWorld) {
	t.Helper()
	w.createStages()
	w.admin("POST", stagesURL, `{"name":"SANDBOX","category":"none"}`, 201)
	w.admin("PATCH", lifecycleURL, `{"promote_stages":["QA"]}`, 200)
	w.admin("PATCH", lifecycleURL+"?project_key=alpha", `{"promote_stages":["alpha-QA","DEV"]}`, 200)

	const badRequest, missing = "BAD_REQUEST", "NOT_FOUND"
	const alpha, beta = "?project_key=alpha", "?project_key=beta"
	for _, c := range []struct {
		query, body   string
		status        int
		code, message string
	}{
		{alpha, `{"promote_stages":["DEV","NOPE"]}`, 404, missing, "Could not find stage `NOPE`"},
		{beta, `{"promote_stages":["alpha-QA"]}`, 404, missing, "Could not find stage `alpha-QA`"},
		{"", `{"promote_stages":["DEV","alpha-QA"]}`, 404, missing, "Could not find stage `alpha-QA`"},
		{alpha, `{"promote_stages":["DEV","PROD"]}`, 400, badRequest, "Can not assign stage `PROD` with type `release` to lifecycle category `promote`"},
		{"", `{"promote_stages":["SANDBOX"]}`, 400, badRequest, "Can not assign stage `SANDBOX` with type `none` to lifecycle category `promote`"},
		{alpha, `{"promote_stages":["DEV","alpha-QA","dev"]}`, 400, badRequest, "Stages for category PROMOTE must be unique"},
		{alpha, `{"promote_stages":["DEV"],"release_stage":"QA"}`, 400, badRequest, "Release stage `QA` can not be assigned; the release stage is `PROD`"},
		{"", `{}`, 400, badRequest, unreadable},
		{"", `{"promote_stages":null}`, 400, badRequest, unreadable},
		{"", `["DEV"]`, 400, badRequest, unreadable},
		{alpha, `{"promote_stages":`, 400, badRequest, unreadable},
		{"?project_key=nope", `{"promote_stages":["DEV"]}`, 404, missing, "Could not find project `nope`"},
	} {
		w.refusedAt("PATCH", lifecycleURL+c.query, c.body, c.status, c.code, c.message)
	}
	w.refusedAt("GET", lifecycleURL+"?project_key=nope", "", 404, missing, "Could not find project `nope`")

	w.lifecycleIs("global after the refusals", w.admin("GET", lifecycleURL, "", 200), "", "QA global")
	w.lifecycleIs("alpha after the refusals", w.admin("GET", lifecycleURL+alpha, "", 200), "alpha", "alpha-QA project", "DEV global")
	w.lifecycleIs("beta after the refusals", w.admin("GET", lifecycleURL+beta, "", 200), "beta", "DEV global")
}

// lifecycleStageInUse checks a global stage that a project's lifecycle names,
// one the global lifecycle names, and a project's own.
func lifecycleStageInUse(t *testing.T, w *stageWorld) {
	t.Helper()
	w.createStages()
	const alpha = "?project_key=alpha"
	for _, c := range []struct{ name, query, v1, lifecycle, to string }{
		{"QA", "", v1Envs, lifecycleURL + alpha, "UAT"},
		{"UAT", "", v1Envs, lifecycleURL, "QA"},
		{"alpha-QA", alpha, "/access/api/v1/projects/alpha/environments", lifecycleURL + alpha, "alpha-UAT"},
	} {
		w.admin("PATCH", c.lifecycle, `{"promote_stages":["DEV","`+c.name+`"]}`, 200)
		rename := `{"new_name":"` + c.to + `"}`
		held := "Stage `" + c.name + "` is used in lifecycles and can not be modified"
		w.refused("PATCH", "/"+c.name+c.query, `{"category":"none"}`, 409, "CONFLICT", held)
		w.refused("POST", "/"+c.name+"/rename"+c.query, rename, 409, "CONFLICT", held)
		w.refused("DELETE", "/"+c.name+c.query, "", 409, "CONFLICT", held)
		v1Held := `environment "` + c.name + `" is used in a lifecycle: in use`
		w.refusedAt("POST", c.v1+"/"+c.name+"/rename", rename, 400, "BAD_REQUEST", v1Held)
		w.refusedAt("DELETE", c.v1+"/"+c.name, "", 400, "BAD_REQUEST", v1Held)
		if got := w.get("/" + c.name + c.query); got.Category != "promote" {
			t.Fatalf("a refused change reached %+v", got)
		}

		w.admin("PATCH", c.lifecycle, `{"promote_stages":["DEV"]}`, 200)
		w.admin("PATCH", stagesURL+"/"+c.name+c.query, `{"category":"none"}`, 200)
		w.admin("PATCH", stagesURL+"/"+c.name+c.query, `{"category":"promote"}`, 200)
		w.admin("POST", stagesURL+"/"+c.name+"/rename"+c.query, rename, 200)
	}
	w.admin("DELETE", stagesURL+"/QA", "", 204)
	w.admin("DELETE", "/access/api/v1/projects/alpha/environments/alpha-UAT", "", 204)
}

func lifecycleUsedIn(t *testing.T, w *stageWorld) {
	t.Helper()
	w.createStages()
	w.admin("PATCH", lifecycleURL, `{"promote_stages":["QA"]}`, 200)
	w.admin("PATCH", lifecycleURL+"?project_key=alpha", `{"promote_stages":["QA","alpha-QA"]}`, 200)
	check := func(query string, want map[string][]string) {
		t.Helper()
		for _, stage := range w.list(query) {
			if stage.Used == nil || !slices.Equal(stage.Used, want[stage.Name]) {
				t.Errorf("in list %q %s is used in %v, want %v", query, stage.Name, stage.Used, want[stage.Name])
			}
			if one := w.get("/" + stage.Name + query); !slices.Equal(one.Used, stage.Used) {
				t.Errorf("%s read with %q is used in %v, and listed in %v", stage.Name, query, one.Used, stage.Used)
			}
		}
	}
	alpha, beta := []string{"alpha"}, []string{"beta"}
	check("?project_key=alpha", map[string][]string{"PROD": alpha, "QA": alpha, "alpha-QA": alpha})
	// beta has the default lifecycle, which nothing stores.
	check("?project_key=beta", map[string][]string{"DEV": beta, "PROD": beta})
	// Without a project every one is named, and the global lifecycle has no key.
	check("", map[string][]string{"DEV": beta, "PROD": {"alpha", "beta"}, "QA": alpha})
}

// lifecycleTerraformPatchBody sends what terraform-provider-platform's
// resource_lifecycle.go does: the request with its project_key beside the
// query's, with a release_stage only when the user set one.
func lifecycleTerraformPatchBody(t *testing.T, w *stageWorld) {
	t.Helper()
	w.createStages()
	const url = lifecycleURL + "?project_key=alpha"
	for _, body := range []string{
		`{"promote_stages":["DEV","alpha-QA"]}`,
		`{"project_key":"alpha","release_stage":"PROD","promote_stages":["DEV","alpha-QA"]}`,
		`{"project_key":"beta","release_stage":"","categories":[{"category":"promote","stages":[{"name":"QA","scope":"global"}]}],` +
			`"promote_stages":["DEV","alpha-QA"]}`,
	} {
		w.admin("PATCH", url, `{"promote_stages":["DEV"]}`, 200)
		w.lifecycleIs("patch "+body, w.admin("PATCH", url, body, 200), "alpha", "DEV global", "alpha-QA project")
		w.lifecycleIs("read", w.admin("GET", url, "", 200), "alpha", "DEV global", "alpha-QA project")
	}
	w.lifecycleIs("beta, named by a body", w.admin("GET", lifecycleURL+"?project_key=beta", "", 200), "beta", "DEV global")
}

func lifecycleProjectDeleted(t *testing.T, w *stageWorld) {
	t.Helper()
	w.createStages()
	w.admin("PATCH", lifecycleURL+"?project_key=beta", `{"promote_stages":["QA"]}`, 200)
	w.admin("DELETE", "/access/api/v1/projects/beta", "", 204)
	// QA is free again, and a project created under the key starts anew. The
	// deleted project's build-info repository outlives it and holds its name.
	w.admin("DELETE", stagesURL+"/QA", "", 204)
	w.admin("DELETE", "/artifactory/api/repositories/beta-build-info", "", 200)
	w.admin("POST", "/access/api/v1/projects", `{"project_key":"beta","display_name":"Beta"}`, 201)
	w.lifecycleIs("beta created again", w.admin("GET", lifecycleURL+"?project_key=beta", "", 200), "beta", "DEV global")
}

func lifecycleAuthorisation(t *testing.T, w *stageWorld) {
	t.Helper()
	const body = `{"promote_stages":[]}`
	for _, c := range []struct {
		as, query string
		want      int
	}{
		{"", "", 401},
		{"", "?project_key=alpha", 401},
		{"ann", "", 403},
		{"ann", "?project_key=alpha", 403},
		{"owner", "", 403},
		{"owner", "?project_key=beta", 403},
		{"owner", "?project_key=alpha", 200},
	} {
		w.request(c.as, "GET", lifecycleURL+c.query, "", c.want)
		w.request(c.as, "PATCH", lifecycleURL+c.query, body, c.want)
	}
	w.lifecycleIs("global", w.admin("GET", lifecycleURL, "", 200), "", "DEV global")
	w.lifecycleIs("beta", w.admin("GET", lifecycleURL+"?project_key=beta", "", 200), "beta", "DEV global")
	w.lifecycleIs("alpha", w.admin("GET", lifecycleURL+"?project_key=alpha", "", 200), "alpha")
}
