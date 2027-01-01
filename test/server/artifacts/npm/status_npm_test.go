package npm_test

import (
	"bytes"
	"context" //nolint:gosec // npm's dist.shasum is SHA-1 by definition
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// npmRepos are npm's fixture repositories: npm-local, npm-remote and
// npm-virtual, and npm-releases, a local repository that does not handle
// snapshots.
var npmRepos = append(fixtureRepos("npm", repo.NPM), repo.Config{
	Key: "npm-releases", Class: repo.Local, PackageType: repo.NPM, HandleSnapshots: new(bool),
})

const (
	npmBase = "/artifactory/api/npm/"
	// npmReindex is the JFrog reindex operation, live since the npm format
	// rebuilds its index (#286).
	npmReindex = "POST " + npmBase + "{repoKey}/reindex"
	// The registry's reads (#287), routed by what follows the package's
	// name (decision 0034).
	npmPackument   = "GET " + npmBase + "{repoKey}/{package}"
	npmManifest    = "GET " + npmBase + "{repoKey}/{package}/{version}"
	npmTarball     = "GET " + npmBase + "{repoKey}/{package}/-/{tarball}"
	npmTarballHead = "HEAD " + npmBase + "{repoKey}/{package}/-/{tarball}"
	// The attestations of a version published with provenance (#2775).
	npmAttestations     = "GET " + npmBase + "{repoKey}/-/npm/v1/attestations/{package}@{version}"
	npmAttestationsHead = "HEAD " + npmBase + "{repoKey}/-/npm/v1/attestations/{package}@{version}"
	npmPing             = "GET " + npmBase + "{repoKey}/-/ping"
	npmWhoami           = "GET " + npmBase + "{repoKey}/-/whoami"
	// npmPublish is npm publish (#288).
	npmPublish = "PUT " + npmBase + "{repoKey}/{package}"
	// npmDeploy is the item routes' deploy, which jf npm publish uploads a
	// tarball with.
	npmDeploy = "PUT /artifactory/{repoKey}/{filePath}"
)

// npmStatusPart is npm's share of the status table, which its pull
// requests (#286–#294) fill in.
var npmStatusPart = statusPart{
	handwritten: map[string]bool{
		npmPackument: true, npmManifest: true, npmTarball: true, npmTarballHead: true,
		npmPing: true, npmWhoami: true, npmPublish: true,
		npmAttestations: true, npmAttestationsHead: true,
	},
	generated: map[string]bool{npmReindex: true},
	rows: func() []statusCase {
		local := npmBase + "npm-local/"
		releases := npmBase + "npm-releases/"
		deployed := "/artifactory/npm-releases/status-pkg/-/"
		tarball := local + "status-pkg/-/status-pkg-1.0.0.tgz"
		attestations := local + "-/npm/v1/attestations/"
		virtualAttestations := npmBase + "npm-virtual/-/npm/v1/attestations/"
		return []statusCase{
			{npmReindex, local + "reindex", "admin", "", 200},
			{npmReindex, local + "reindex", "user", "", 403},
			{npmReindex, local + "reindex", "anonymous", "", 401},
			{npmReindex, local + "reindex", "", "", 401},
			{npmReindex, npmBase + "missing/reindex", "admin", "", 404},
			{npmReindex, npmBase + "libs-local/reindex", "admin", "", 400},
			// Only local repositories have tarballs to index (decision 0034).
			{npmReindex, npmBase + "npm-remote/reindex", "admin", "", 400},
			{npmReindex, npmBase + "npm-virtual/reindex", "admin", "", 400},

			{npmPackument, local + "status-pkg", "admin", "", 200},
			{npmPackument, local + "@acme%2fscoped", "admin", "", 200},
			{npmPackument, local + "@acme/scoped", "admin", "", 200},
			// "reindex" is a package name to a GET; only POST is the operation.
			{npmPackument, local + "reindex", "admin", "", 404},
			{npmPackument, local + "absent", "admin", "", 404},
			{npmPackument, local + "status-pkg", "user", "", 403},
			{npmPackument, local + "absent", "user", "", 403},
			{npmPackument, local + "status-pkg", "anonymous", "", 401},
			{npmPackument, local + "status-pkg", "", "", 401},
			{npmPackument, npmBase + "missing/status-pkg", "admin", "", 404},
			{npmPackument, npmBase + "libs-local/status-pkg", "admin", "", 404},
			// This fixture mounts no remote source; its virtual reads npm-local.
			{npmPackument, npmBase + "npm-remote/status-pkg", "admin", "", 501},
			{npmPackument, npmBase + "npm-virtual/status-pkg", "admin", "", 200},
			{npmPackument, npmBase + "npm-virtual/status-pkg?write=true", "admin", "", 200},
			// These unsigned controls use the same npm read route. Virtual keys
			// now resolve real member Read before answering an empty union.
			{npmPackument, local + "-/npm/v1/keys", "admin", "", 404},
			{npmPackument, npmBase + "npm-virtual/-/npm/v1/keys", "admin", "", 404},
			{npmPackument, npmBase + "npm-virtual/-/npm/v1/keys", "user", "", 403},
			{npmPackument, npmBase + "npm-virtual/-/npm/v1/keys", "", "", 401},
			// npm's own operations under /-/ that no route serves yet.
			{npmPackument, local + "-/v1/login", "admin", "", 404},
			{npmPackument, local + "status-pkg/a/b", "admin", "", 404},

			{npmManifest, local + "status-pkg/1.0.0", "admin", "", 200},
			{npmManifest, local + "status-pkg/v1.0.0", "admin", "", 200},
			{npmManifest, local + "status-pkg/latest", "admin", "", 200},
			{npmManifest, local + "status-pkg/next", "admin", "", 200},
			{npmManifest, local + "@acme%2fscoped/1.0.0", "admin", "", 200},
			{npmManifest, local + "status-pkg/9.9.9", "admin", "", 404},
			{npmManifest, local + "status-pkg/nope", "admin", "", 404},
			{npmManifest, local + "status-pkg/1.0.0", "user", "", 403},
			{npmManifest, local + "status-pkg/1.0.0", "anonymous", "", 401},

			{npmTarball, tarball, "admin", "", 200},
			{npmTarball, local + "@acme%2fscoped/-/@acme%2fscoped-1.0.0.tgz", "admin", "", 200},
			{npmTarball, local + "@acme/scoped/-/@acme/scoped-1.0.0.tgz", "admin", "", 200},
			{npmTarball, local + "status-pkg/-/absent.tgz", "admin", "", 404},
			{npmTarball, tarball, "user", "", 403},
			{npmTarball, tarball, "anonymous", "", 401},
			{npmTarball, tarball, "", "", 401},
			{npmTarballHead, tarball, "admin", "", 200},
			{npmTarballHead, tarball, "user", "", 403},

			// status-pkg 1.0.0 and @acme/scoped were published with a bundle,
			// status-pkg 1.1.0 without; a refusal does not tell them apart.
			{npmAttestations, attestations + "status-pkg@1.0.0", "admin", "", 200},
			{npmAttestations, attestations + "@acme%2fscoped@1.0.0", "admin", "", 200},
			{npmAttestations, attestations + "@acme/scoped@1.0.0", "admin", "", 200},
			{npmAttestations, attestations + "status-pkg@1.1.0", "admin", "", 404},
			{npmAttestations, attestations + "status-pkg@9.9.9", "admin", "", 404},
			{npmAttestations, attestations + "status-pkg@latest", "admin", "", 404},
			{npmAttestations, attestations + "status-pkg", "admin", "", 404},
			{npmAttestations, attestations + "status-pkg@1.0.0", "user", "", 403},
			{npmAttestations, attestations + "status-pkg@1.1.0", "user", "", 403},
			{npmAttestations, attestations + "status-pkg@1.0.0", "anonymous", "", 401},
			{npmAttestations, attestations + "status-pkg@1.0.0", "", "", 401},
			{npmAttestations, npmBase + "missing/-/npm/v1/attestations/status-pkg@1.0.0", "admin", "", 404},
			{npmAttestations, npmBase + "libs-local/-/npm/v1/attestations/status-pkg@1.0.0", "admin", "", 404},
			{npmAttestations, npmBase + "npm-remote/-/npm/v1/attestations/status-pkg@1.0.0", "admin", "", 501},
			{npmAttestations, virtualAttestations + "status-pkg@1.0.0", "admin", "", 200},
			{npmAttestations, virtualAttestations + "status-pkg@1.1.0", "admin", "", 404},
			{npmAttestations, virtualAttestations + "status-pkg", "admin", "", 404},
			{npmAttestations, virtualAttestations + "status-pkg@1.0.0", "user", "", 403},
			{npmAttestations, virtualAttestations + "status-pkg@1.1.0", "user", "", 403},
			{npmAttestations, virtualAttestations + "status-pkg@1.0.0", "", "", 401},
			{npmAttestationsHead, attestations + "status-pkg@1.0.0", "admin", "", 200},
			{npmAttestationsHead, attestations + "status-pkg@1.1.0", "admin", "", 404},
			{npmAttestationsHead, attestations + "status-pkg@1.0.0", "user", "", 403},
			{npmAttestationsHead, virtualAttestations + "status-pkg@1.0.0", "admin", "", 200},

			{npmPing, local + "-/ping", "admin", "", 200},
			{npmPing, local + "-/ping", "user", "", 200},
			{npmPing, local + "-/ping", "anonymous", "", 200},
			{npmPing, local + "-/ping", "", "", 401},
			{npmPing, npmBase + "npm-remote/-/ping", "admin", "", 501},
			{npmPing, npmBase + "npm-virtual/-/ping", "admin", "", 200},
			{npmWhoami, npmBase + "npm-virtual/-/whoami", "admin", "", 200},
			{npmPublish, npmBase + "npm-virtual/status-virtual-pub", "admin", npmPublishBody("status-virtual-pub", "1.0.0"), 201},
			{npmPublish, npmBase + "npm-virtual/status-virtual-pub", "user", "{", 403},
			{npmPing, npmBase + "missing/-/ping", "admin", "", 404},
			{npmWhoami, local + "-/whoami", "admin", "", 200},
			{npmWhoami, local + "-/whoami", "user", "", 200},
			{npmWhoami, local + "-/whoami", "anonymous", "", 401},
			{npmWhoami, local + "-/whoami", "", "", 401},

			// 201, as 7.x answers a publish (RTFACT-24072, KB 000004147).
			{npmPublish, local + "status-new", "admin", npmPublishBody("status-new", "1.0.0"), 201},
			{npmPublish, local + "@acme%2fnew", "admin", npmPublishBody("@acme/new", "1.0.0"), 201},
			// npm-releases handles no snapshots, which npm takes no notice
			// of, as captured on JFrog 7.184.0.
			{
				npmPublish,
				releases + "status-new",
				"admin",
				npmPublishBody("status-new", "1.0.0"),
				201,
			},
			{
				npmPublish,
				releases + "status-new",
				"admin",
				npmPublishBody("status-new", "2.0.0-rc.1"),
				201,
			},
			{npmDeploy, deployed + "status-pkg-1.0.0.tgz", "admin", "x", 201},
			{npmDeploy, deployed + "status-pkg-1.0.0-rc.1.tgz", "admin", "x", 201},
			// A version is published once, for every caller (decision 0034).
			{npmPublish, local + "status-pkg", "admin", npmPublishBody("status-pkg", "1.0.0"), 403},
			{npmPublish, local + "status-pkg", "admin", npmPublishBody("other", "3.0.0"), 400},
			{npmPublish, local + "status-pkg", "user", npmPublishBody("status-pkg", "3.0.0"), 403},
			{
				npmPublish,
				local + "status-pkg",
				"anonymous",
				npmPublishBody("status-pkg", "3.0.0"),
				401,
			},
			{npmPublish, local + "status-pkg", "", npmPublishBody("status-pkg", "3.0.0"), 401},
			{
				npmPublish,
				npmBase + "missing/status-pkg",
				"admin",
				npmPublishBody("status-pkg", "3.0.0"),
				404,
			},
			{
				npmPublish,
				npmBase + "libs-local/status-pkg",
				"admin",
				npmPublishBody("status-pkg", "3.0.0"),
				404,
			},
			{
				npmPublish,
				npmBase + "npm-remote/status-pkg",
				"admin",
				npmPublishBody("status-pkg", "3.0.0"),
				501,
			},
			// A packument update, as npm deprecate sends it (#289), and an
			// unpublish's that names no versions to keep (#290).
			{npmPublish, local + "status-pkg", "admin", `{"name":"status-pkg","versions":{}}`, 200},
			{npmUnpublishVersions, local + "status-pkg/-rev/1-abc", "admin", "{}", 400},
		}
	},
	seed: func(t *testing.T, db harness.Store, blobs blob.Store) {
		t.Helper()
		items := &item.Service{Store: db, Blobs: blobs, Formats: ecosystem.For}
		next := model.Properties{npmfmt.PropDistTag: {"next"}}
		deployNPM(t, items, "npm-local", "status-pkg", "1.0.0", nil)
		deployNPM(t, items, "npm-local", "status-pkg", "1.1.0", nil)
		deployNPM(t, items, "npm-local", "status-pkg", "2.0.0-rc.1", next)
		deployNPM(t, items, "npm-local", "@acme/scoped", "1.0.0", nil)
		for _, name := range []string{"status-pkg", "@acme/scoped"} {
			deployNPMBundle(t, items, "npm-local", name, "1.0.0")
		}
	},
}

// deployNPM deploys the tarball of name at version to its canonical path
// in key, through items, so the npm format indexes it.
func deployNPM(
	t *testing.T,
	items *item.Service,
	key, name, version string,
	props model.Properties,
) {
	t.Helper()
	deployNPMFile(t, items, key, npmfmt.CanonicalPath(name, version), npmTarballOf(name, version), props)
}

// deployNPMBundle deploys a provenance bundle of name at version beside the
// tarball deployNPM stores.
func deployNPMBundle(t *testing.T, items *item.Service, key, name, version string) {
	t.Helper()
	bundle := npmBundle(name, version, npmTarballOf(name, version), "seeded")
	deployNPMFile(t, items, key, npmfmt.AttestationPath(name, version), []byte(bundle), nil)
}

func deployNPMFile(
	t *testing.T, items *item.Service, key, path string, body []byte, props model.Properties,
) {
	t.Helper()
	ctx := context.Background()
	c, err := items.Store.Repos().Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := items.Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: c, Path: path}, Body: bytes.NewReader(body), Properties: props,
	}); err != nil {
		t.Fatal(err)
	}
}

// npmTarballOf is a package tarball whose package.json gives name and
// version. Writes to a buffer cannot fail, so neither can this.
// npmPublishBody is the body npm publish sends for the tarball of name at
// version, with the dist facts npm computes for it.
func npmPublishBody(name, version string) string { return support.NPMPublishBody(name, version) }
func npmTarballOf(name, version string) []byte   { return support.NPMTarballOf(name, version) }
