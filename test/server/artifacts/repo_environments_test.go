package artifacts_test

import (
	"context"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// TestAccRepositoryEnvironments checks Artifactory's rule for a repository's
// environments on every write path (decision 0013): DEV by default in a
// project and none by default outside one, where only the global
// environments can be named, and an unknown name refused with nothing
// written.
func TestAccRepositoryEnvironments(t *testing.T) {
	ctx := context.Background()
	w := newRepoWorld(t)
	if err := w.db.Projects().Create(ctx, accesstest.Project{Key: "proj"}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []accesstest.Environment{{Name: "QA"}, {ProjectKey: "proj", Name: "stage"}} {
		if err := w.db.Projects().CreateEnvironment(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	w.create(repo.Config{
		Key: "kept", Class: repo.Local, ProjectKey: "proj", Environments: []string{"DEV"},
	})
	envs := func(key string) string {
		t.Helper()
		c, err := w.db.Repos().Get(ctx, key)
		if err != nil {
			return "missing"
		}
		return strings.Join(c.Environments, ",")
	}
	refused := func(name, method, path, body string) {
		t.Helper()
		rec := w.do(method, path, "admin", body)
		if rec.Code != 400 ||
			!strings.Contains(rec.Body.String(), "Undefined environment 'nope' in the project 'proj'") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	refused("create", "PUT", "/artifactory/api/repositories/proj-fresh",
		`{"rclass":"local","projectKey":"proj","environments":["nope"]}`)
	refused("update", "POST", "/artifactory/api/repositories/kept",
		`{"environments":["PROD","nope"]}`)
	refused("batch create", "PUT", "/artifactory/api/v2/repositories/batch",
		`[{"key":"proj-b1","rclass":"local"},`+
			`{"key":"proj-b2","rclass":"local","projectKey":"proj","environments":["nope"]}]`)
	refused("batch update", "POST", "/artifactory/api/v2/repositories/batch",
		`[{"key":"kept","description":"x"},{"key":"kept","environments":["nope"]}]`)
	for key, want := range map[string]string{"proj-fresh": "missing", "proj-b1": "missing", "kept": "DEV"} {
		if got := envs(key); got != want {
			t.Fatalf("%s: environments %s after refused writes, want %s", key, got, want)
		}
	}
	if c, _ := w.db.Repos().Get(ctx, "kept"); c.Description != "" {
		t.Fatalf("a refused batch updated a repository: %+v", c)
	}

	// Outside a project only a global environment is one, and the refusal
	// names the project "default".
	loose := func(name, method, path, body, environment string) {
		t.Helper()
		rec := w.do(method, path, "admin", body)
		want := "Undefined environment '" + environment + "' in the project 'default'"
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: %d %s, want 400 %s", name, rec.Code, rec.Body, want)
		}
	}
	loose("create with an unknown name", "PUT", "/artifactory/api/repositories/loose", `{"rclass":"local","environments":["nope"]}`, "nope")
	loose("create with a project's own", "PUT", "/artifactory/api/repositories/loose", `{"rclass":"local","environments":["proj-stage"]}`, "proj-stage")
	loose("create with an empty name", "PUT", "/artifactory/api/repositories/loose", `{"rclass":"local","environments":[""]}`, "")
	loose("batch create", "PUT", "/artifactory/api/v2/repositories/batch",
		`[{"key":"loose-b1","rclass":"local"},{"key":"loose-b2","rclass":"local","environments":["DEV","nope"]}]`, "nope")
	for _, key := range []string{"loose", "loose-b1", "loose-b2"} {
		if got := envs(key); got != "missing" {
			t.Fatalf("%s: environments %s after refused writes, want none stored", key, got)
		}
	}
	for _, step := range []struct{ method, path, body, key, want string }{
		{"PUT", "/artifactory/api/repositories/loose", `{"rclass":"local","environments":["PROD","qa","DEV"]}`, "loose", "PROD,QA,DEV"},
		// No list and an empty one store none: there is no DEV by default.
		{"PUT", "/artifactory/api/repositories/loose-none", `{"rclass":"local"}`, "loose-none", ""},
		{"PUT", "/artifactory/api/repositories/loose-empty", `{"rclass":"local","environments":[]}`, "loose-empty", ""},
		{"PUT", "/artifactory/api/repositories/loose-remote", `{"rclass":"remote","url":"https://up.example","environments":["PROD"]}`, "loose-remote", "PROD"},
		{"PUT", "/artifactory/api/repositories/loose-virtual", `{"rclass":"virtual","repositories":["loose"],"environments":["QA"]}`, "loose-virtual", "QA"},
		// An update without the member keeps the list, one with it replaces
		// it, and an empty one clears it.
		{"POST", "/artifactory/api/repositories/loose", `{"description":"kept"}`, "loose", "PROD,QA,DEV"},
		{"POST", "/artifactory/api/repositories/loose", `{"environments":["PROD"]}`, "loose", "PROD"},
		{"POST", "/artifactory/api/repositories/loose-empty", `{"environments":["DEV"]}`, "loose-empty", "DEV"},
		{"POST", "/artifactory/api/repositories/loose-empty", `{"environments":[]}`, "loose-empty", ""},
		{"POST", "/artifactory/api/v2/repositories/batch", `[{"key":"loose-none","environments":["qa"]}]`, "loose-none", "QA"},
	} {
		if rec := w.do(step.method, step.path, "admin", step.body); rec.Code/100 != 2 {
			t.Fatalf("%s %s %s: %d %s", step.method, step.path, step.body, rec.Code, rec.Body)
		}
		if got := envs(step.key); got != step.want {
			t.Fatalf("%s %s %s: environments %q, want %q", step.method, step.path, step.body, got, step.want)
		}
	}
	loose("update with an unknown name", "POST", "/artifactory/api/repositories/loose", `{"environments":["DEV","nope"]}`, "nope")
	loose("batch update", "POST", "/artifactory/api/v2/repositories/batch",
		`[{"key":"loose","description":"x"},{"key":"loose","environments":["proj-stage"]}]`, "proj-stage")
	if c, _ := w.db.Repos().Get(ctx, "loose"); strings.Join(c.Environments, ",") != "PROD" || c.Description != "kept" {
		t.Fatalf("a refused update changed a repository: %+v", c)
	}
	// The read shows what is stored.
	if rec := w.do("GET", "/artifactory/api/repositories/loose", "admin", ""); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"environments":["PROD"]`) {
		t.Fatalf("read of loose: %d %s", rec.Code, rec.Body)
	}

	for _, step := range []struct{ method, path, body string }{
		// In a project an empty list becomes DEV.
		{"PUT", "/artifactory/api/repositories/proj-fresh", `{"rclass":"local","projectKey":"proj"}`},
		// Built-in, global and the project's own, in any case.
		{
			"POST", "/artifactory/api/repositories/kept",
			`{"environments":["prod","qa","PROJ-STAGE"]}`,
		},
		{
			"PUT", "/artifactory/api/v2/repositories/batch",
			`[{"key":"proj-b1","rclass":"local","projectKey":"proj","environments":["Qa"]}]`,
		},
		{
			"POST", "/artifactory/api/v2/repositories/batch",
			`[{"key":"proj-b1","environments":["DEV","dev"]}]`,
		},
	} {
		if rec := w.do(step.method, step.path, "admin", step.body); rec.Code/100 != 2 {
			t.Fatalf("%s %s: %d %s", step.method, step.path, rec.Code, rec.Body)
		}
	}
	for key, want := range map[string]string{
		"proj-fresh": "DEV", "kept": "PROD,QA,proj-stage", "proj-b1": "DEV",
	} {
		if got := envs(key); got != want {
			t.Fatalf("%s: environments %q, want %q", key, got, want)
		}
	}
	// Leaving the project drops the project's own environments and keeps
	// the global ones.
	if rec := w.do("POST", "/artifactory/api/repositories/kept", "admin",
		`{"projectKey":""}`); rec.Code != 200 || envs("kept") != "PROD,QA" {
		t.Fatalf("leaving the project: %d %s, environments %q", rec.Code, rec.Body, envs("kept"))
	}
}
