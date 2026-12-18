package app

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

func projectRepositoryMatrix() []matrixRow {
	const base = "/access/api/v1/projects/_"
	const attach = base + "/attach/repositories/{repoName}"
	const share = base + "/share/repositories/{repoName}"
	seed := func(t *testing.T, f *matrixFixture, principal string) {
		t.Helper()
		if err := f.db.Projects().Create(t.Context(), accesstest.Project{Key: "target-" + principal, DisplayName: "Target " + principal}); err != nil {
			t.Fatal(err)
		}
		if err := f.db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{Key: "binding-" + principal, Class: repo.Local, PackageType: repo.Generic})); err != nil {
			t.Fatal(err)
		}
	}
	return []matrixRow{
		row("GET "+base+"/repositories/{repoName}", base+"/repositories/binding-{p}", "", administrators, 200).seeding(seed),
		row("PUT "+attach+"/{targetProjectKey}", base+"/attach/repositories/binding-{p}/target-{p}", "", administrators, 204).seeding(seed),
		row("DELETE "+attach, base+"/attach/repositories/binding-{p}", "", administrators, 204).seeding(seed),
		row("PUT "+share, base+"/share/repositories/binding-{p}?readOnly=true", "", administrators, 204).seeding(seed),
		row("DELETE "+share, base+"/share/repositories/binding-{p}", "", administrators, 204).seeding(seed),
		row("PUT "+share+"/{targetProjectKey}", base+"/share/repositories/binding-{p}/target-{p}?readOnly=true", "", administrators, 204).seeding(seed),
		row("DELETE "+share+"/{targetProjectKey}", base+"/share/repositories/binding-{p}/target-{p}", "", administrators, 204).seeding(seed),
		// The matrix has no project administrators, so only a platform
		// administrator may discover; projects_status_test.go has the rest.
		row("GET /artifactory/api/admin/projects/{projectKey}/connectableRepos",
			"/artifactory/api/admin/projects/target-{p}/connectableRepos", "", administrators, 200).seeding(seed),
		row("GET /artifactory/api/admin/repositories/{repoKey}/projectScopedConsumers",
			"/artifactory/api/admin/repositories/binding-{p}/projectScopedConsumers", "", administrators, 200).seeding(seed),
	}
}

func projectRepositoryStatusRows() []statusCase {
	const base = "/access/api/v1/projects/_"
	const target = "/access/api/v1/projects"
	const attach = base + "/attach/repositories/{repoName}"
	const share = base + "/share/repositories/{repoName}"
	return []statusCase{
		{"POST " + target, target, "admin", `{"project_key":"binding","display_name":"Binding status"}`, 201},
		{"GET " + base + "/repositories/{repoName}", base + "/repositories/libs-local", "admin", "", 200},
		{"GET " + base + "/repositories/{repoName}", base + "/repositories/absent-binding", "admin", "", 404},
		{"GET " + base + "/repositories/{repoName}", base + "/repositories/libs-local", "user", "", 403},
		{"GET " + base + "/repositories/{repoName}", base + "/repositories/libs-local", "", "", 401},
		{"PUT " + attach + "/{targetProjectKey}", base + "/attach/repositories/libs-local/binding", "admin", "", 204},
		{"PUT " + attach + "/{targetProjectKey}", base + "/attach/repositories/libs-local/proj", "admin", "", 400},
		{"PUT " + attach + "/{targetProjectKey}", base + "/attach/repositories/libs-local/missing-binding", "admin", "", 404},
		{"DELETE " + attach, base + "/attach/repositories/libs-local", "admin", "", 204},
		{"PUT " + share + "/{targetProjectKey}", base + "/share/repositories/libs-local/binding?readOnly=true", "admin", "", 204},
		{"PUT " + share + "/{targetProjectKey}", base + "/share/repositories/libs-local/binding?mode=READ_ONLY", "admin", "", 409},
		{"PUT " + share + "/{targetProjectKey}", base + "/share/repositories/absent-binding/binding", "admin", "", 400},
		{"PUT " + share + "/{targetProjectKey}", base + "/share/repositories/libs-local/missing-binding", "admin", "", 404},
		{"PUT " + share + "/{targetProjectKey}", base + "/share/repositories/libs-local/binding?mode=READ_WRITE_PROXIED", "admin", "", 409},
		{"PUT " + share, base + "/share/repositories/absent-binding", "admin", "", 400},
		{"PUT " + share, base + "/share/repositories/libs-local?mode=READ_ONLY_PROXIED", "admin", "", 400},
		{"PUT " + share, base + "/share/repositories/libs-local?mode=READ_WRITE&readOnly=true", "admin", "", 400},
		{"PUT " + share, base + "/share/repositories/libs-local?readOnly=true", "admin", "", 204},
		{"PUT " + share, base + "/share/repositories/libs-local?mode=read_write", "admin", "", 400},
		{"DELETE " + share, base + "/share/repositories/libs-local", "admin", "", 204},
		{"DELETE " + share + "/{targetProjectKey}", base + "/share/repositories/libs-local/binding", "admin", "", 204},
	}
}
