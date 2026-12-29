package app

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// The lead file of a package version (#2770, EVD-02). A caller who may not
// read the lead gets the 404 of a package that does not exist, never a 403,
// which would tell them that it does.

const stLeadFile = "POST /artifactory/api/packagesSearch/leadFile"

// leadFileBody asks for the lead of name version in a repository.
func leadFileBody(packageType, repository, name, version string) string {
	return `{"package_type":"` + packageType + `","package_repo_name":"` + repository +
		`","package_name":"` + name + `","package_version":"` + version + `"}`
}

var leadFileStatusPart = statusPart{
	generated: map[string]bool{stLeadFile: true},
	rows: func() []statusCase {
		const path = "/artifactory/api/packagesSearch/leadFile"
		stored := leadFileBody("GENERIC", "libs-local", "lead", "1.0")
		return []statusCase{
			{stLeadFile, path, "admin", stored, 200},
			{stLeadFile, path, "admin", leadFileBody("GENERIC", "virt", "lead", "1.0"), 200},
			{stLeadFile, path, "admin", leadFileBody("GENERIC", "libs-local", "lead", "2.0"), 404},
			{stLeadFile, path, "admin", leadFileBody("GENERIC", "missing", "lead", "1.0"), 404},
			{stLeadFile, path, "admin", leadFileBody("NPM", "libs-local", "lead", "1.0"), 404},
			{stLeadFile, path, "admin", leadFileBody("BUILDINFO", "libs-local", "lead", "1.0"), 404},
			{stLeadFile, path, "admin", leadFileBody("GITLFS", "libs-local", "lead", "1.0"), 501},
			{stLeadFile, path, "admin", leadFileBody("GENERIC", "libs-local", "lead", ""), 400},
			{stLeadFile, path, "admin", "{}", 400},
			{stLeadFile, path, "user", stored, 404},
			{stLeadFile, path, "user-token", stored, 404},
			{stLeadFile, path, "anonymous", stored, 404},
			{stLeadFile, path, "", stored, 401},
			{stLeadFile, path, "forged", stored, 401},
		}
	},
	seed: func(t *testing.T, db *inmem.Store, blobs blob.Store) {
		t.Helper()
		libs, err := db.Repos().Get(t.Context(), "libs-local")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&item.Service{Store: db, Blobs: blobs, Formats: ecosystem.For}).Deploy(t.Context(), item.Deploy{
			Target: item.Target{Repo: libs, Path: "lead/1.0/app.bin"}, Body: strings.NewReader("lead"),
		}); err != nil {
			t.Fatal(err)
		}
	},
}

var leadFileMatrixPart = matrixPart{
	rows: func() []matrixRow {
		return []matrixRow{
			at(stLeadFile, leadFileBody("GENERIC", "libs-local", "work", "lead-{p}"),
				propertiesRefusal(holds("libs-local", "work/lead/app.bin", api.ActionRead)), 200).
				seeding(deployed("work/lead-{p}/app.bin")),
		}
	},
}
