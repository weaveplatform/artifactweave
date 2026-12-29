package artifacts_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// leadWorld is the production router over one store, with the repositories a
// test creates.
type leadWorld struct {
	t     *testing.T
	h     http.Handler
	db    harness.Store
	blobs blob.Store
}

func newLeadWorld(t *testing.T, db harness.Store) *leadWorld {
	t.Helper()
	cheapSeed(t, db)
	blobs := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	auth := storekit.Get[*authn.Authenticator](t)(authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash}))
	accessModule := storekit.Get[*access.Module](t)(access.New(access.Deps{Store: db, Authenticator: auth}))
	return &leadWorld{t: t, db: db, blobs: blobs, h: New(Config{
		Store: db, Blobs: blobs, Auth: auth, Access: accessModule.API(),
	})}
}

func (w *leadWorld) repo(c repo.Config) repo.Config {
	w.t.Helper()
	c = *repo.Defaults(&c)
	storekit.Must(w.t, w.db.Repos().Create(w.t.Context(), c))
	return c
}

// put uploads content to p, a repository key and path, as a client does.
func (w *leadWorld) put(p, content string) {
	w.t.Helper()
	wantStatus(w.t, do(w.t, w.h, http.MethodPut, "/artifactory/"+p, basic("admin", "pw"), content), http.StatusCreated)
}

func (w *leadWorld) items() *item.Service {
	return &item.Service{Store: w.db, Blobs: w.blobs, Formats: ecosystem.For}
}

// cache stores content at p in a remote's cache, as a download through it
// does.
func (w *leadWorld) cache(c repo.Config, p, content string) {
	w.t.Helper()
	storekit.Get[artmodel.Item](w.t)(w.items().Deploy(w.t.Context(), item.Deploy{
		Target: item.Target{Repo: c, Cached: true, Path: p}, Body: strings.NewReader(content),
	}))
}

// leadQuestion is the operation's body.
type leadQuestion struct {
	Type       string `json:"package_type"`
	Repository string `json:"package_repo_name"`
	Name       string `json:"package_name"`
	Version    string `json:"package_version"`
}

func (w *leadWorld) ask(as string, q leadQuestion) *httptest.ResponseRecorder {
	w.t.Helper()
	body := storekit.Get[[]byte](w.t)(json.Marshal(q))
	headers := basic(as, "pw")
	headers["Content-Type"] = "application/json"
	return do(w.t, w.h, http.MethodPost, "/artifactory/api/packagesSearch/leadFile", headers, string(body))
}

// wantLead asks as the user given and wants the lead, "<repo>:<path>", as
// the whole body.
func (w *leadWorld) wantLead(as string, q leadQuestion, want string) {
	w.t.Helper()
	rec := w.ask(as, q)
	if rec.Code != http.StatusOK || rec.Body.String() != want ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		w.t.Errorf("%s asking %+v: %d %s %q, want %q", as, q, rec.Code, rec.Header().Get("Content-Type"), rec.Body, want)
	}
}

func p23Wheel(t *testing.T) string {
	t.Helper()
	return string(zipBytes(t, map[string]string{
		"p23pkg/__init__.py":              "",
		"p23pkg-1.0.0.dist-info/METADATA": "Metadata-Version: 2.1\nName: p23pkg\nVersion: 1.0.0\n",
	}))
}

func p23Sdist(t *testing.T) string {
	t.Helper()
	return support.TarGz(t, map[string]string{
		"p23pkg-1.0.0/PKG-INFO": "Metadata-Version: 2.1\nName: p23pkg\nVersion: 1.0.0\n",
	})
}

func p23Composer(t *testing.T, version string) string {
	t.Helper()
	return string(zipBytes(t, map[string]string{"composer.json": `{"name":"p23/p23pkg","version":"` + version + `"}`}))
}

// TestAccLeadFileCaptured: each package type with a lead captured from 7.x
// answers that lead, and the types captured without a package in a client's
// layout answer the archive that was uploaded (research 46, "Package lead
// files"). A name in another spelling finds the package only where the type's
// own client takes both for one: PyPI and NuGet [I].
func TestAccLeadFileCaptured(t *testing.T) {
	type upload struct{ path, content string }
	const image = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`
	cases := []struct {
		packageType     string
		terraform       repo.TerraformType
		uploads         []upload
		name, version   string
		want            string
		missing         string   // a name that finds nothing
		spellings       []string // other names of the same package
		missingVersions []string
	}{
		{
			packageType: "npm", name: "p23pkg", version: "1.0.0", missing: "P23Pkg",
			uploads: []upload{{"p23pkg/-/p23pkg-1.0.0.tgz", string(npmTarballOf("p23pkg", "1.0.0"))}},
			want:    "p23pkg/-/p23pkg-1.0.0.tgz",
		},
		{
			packageType: "maven", name: "com.p23:p23pkg", version: "1.0.0",
			uploads: []upload{
				{"com/p23/p23pkg/1.0.0/p23pkg-1.0.0.jar", "jar"},
				{"com/p23/p23pkg/1.0.0/p23pkg-1.0.0.pom", "<project><modelVersion>4.0.0</modelVersion>" +
					"<groupId>com.p23</groupId><artifactId>p23pkg</artifactId><version>1.0.0</version></project>"},
			},
			want: "com/p23/p23pkg/1.0.0/p23pkg-1.0.0.pom", missing: "p23pkg",
		},
		{
			packageType: "go", name: "example.com/p23pkg", version: "v1.0.0",
			uploads: []upload{
				{"example.com/p23pkg/@v/v1.0.0.info", `{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`},
				{"example.com/p23pkg/@v/v1.0.0.mod", "module example.com/p23pkg\n"},
			},
			want: "example.com/p23pkg/@v/v1.0.0.mod", missingVersions: []string{"1.0.0"},
		},
		{
			packageType: "docker", name: "p23img", version: "1.0",
			uploads: []upload{{"p23img/1.0/manifest.json", registryManifest("one platform")}},
			want:    "p23img/1.0/manifest.json",
		},
		{
			packageType: "docker", name: "p23img", version: "2.0",
			uploads: []upload{{"p23img/2.0/list.manifest.json", image}},
			want:    "p23img/2.0/list.manifest.json",
		},
		{
			packageType: "terraform", terraform: repo.TerraformModule, name: "p23/p23pkg/aws", version: "1.0.0",
			uploads: []upload{{"p23/p23pkg/aws/1.0.0.zip", string(zipBytes(t, map[string]string{"main.tf": ""}))}},
			want:    "p23/p23pkg/aws/1.0.0.zip", missing: "p23pkg",
		},
		{
			packageType: "swift", name: "p23.p23pkg", version: "1.0.0",
			uploads: []upload{{"p23/p23pkg/p23pkg-1.0.0.zip", string(zipBytes(t, map[string]string{
				"Package.swift": "// swift-tools-version: 6.0\nimport PackageDescription\nlet package = Package(name: \"p23pkg\")\n",
			}))}},
			want: "p23/p23pkg/p23pkg-1.0.0.zip", missing: "p23/p23pkg",
		},
		{
			packageType: "skills", name: "p23pkg", version: "1.0.0",
			uploads: []upload{{"p23pkg/1.0.0/p23pkg-1.0.0.zip", string(zipBytes(t, map[string]string{
				"SKILL.md": "---\nname: p23pkg\ndescription: A skill.\n---\n",
			}))}},
			want: "p23pkg/1.0.0/p23pkg-1.0.0.zip",
		},
		{
			packageType: "agentplugins", name: "p23pkg", version: "1.0.0",
			uploads: []upload{{"p23pkg/1.0.0/p23pkg-1.0.0.zip", string(zipBytes(t, map[string]string{
				".claude-plugin/plugin.json": `{"name":"p23pkg"}`,
			}))}},
			want: "p23pkg/1.0.0/p23pkg-1.0.0.zip",
		},
		{
			packageType: "generic", name: "p23pkg", version: "1.0.0",
			uploads: []upload{{"p23pkg/1.0.0/p23pkg.bin", "content"}},
			want:    "p23pkg/1.0.0/p23pkg.bin",
		},
		{
			packageType: "pypi", name: "p23-pkg", version: "1.0.0",
			uploads: []upload{{"p23-pkg/1.0.0/p23_pkg-1.0.0-py3-none-any.whl", string(zipBytes(t, map[string]string{
				"p23_pkg/__init__.py":              "",
				"p23_pkg-1.0.0.dist-info/METADATA": "Metadata-Version: 2.1\nName: P23_Pkg\nVersion: 1.0.0\n",
			}))}},
			want: "p23-pkg/1.0.0/p23_pkg-1.0.0-py3-none-any.whl", missing: "p23pkg",
			spellings: []string{"P23_Pkg", "p23.pkg", "P23-_-PKG"},
		},
		{
			packageType: "nuget", name: "p23.pkg", version: "1.0.0",
			uploads: []upload{{"P23.Pkg/P23.Pkg.1.0.0.nupkg", string(support.NuGetPackage("P23.Pkg", "1.0.0", ""))}},
			want:    "P23.Pkg/P23.Pkg.1.0.0.nupkg", missing: "p23-pkg",
			spellings: []string{"P23.Pkg", "P23.PKG"},
		},
		{
			packageType: "cargo", name: "p23pkg", version: "1.0.0",
			uploads: []upload{{"crates/p23pkg/p23pkg-1.0.0.crate", support.TarGz(t, map[string]string{
				"p23pkg-1.0.0/Cargo.toml": "[package]\nname = \"p23pkg\"\nversion = \"1.0.0\"\n",
			})}},
			want: "crates/p23pkg/p23pkg-1.0.0.crate", missing: "../crates/p23pkg",
		},
		{
			packageType: "helm", name: "p23pkg", version: "1.0.0",
			uploads: []upload{{"charts/p23pkg-1.0.0.tgz", string(helmChart("p23pkg", "1.0.0"))}},
			want:    "charts/p23pkg-1.0.0.tgz",
		},
		{
			packageType: "composer", name: "p23/p23pkg", version: "1.0.0",
			uploads: []upload{
				{"p23/p23pkg/another.zip", p23Composer(t, "0.9.0")},
				{"p23/p23pkg/archive.zip", p23Composer(t, "1.0.0")},
			},
			want: "p23/p23pkg/archive.zip", missing: "p23pkg",
		},
		{
			packageType: "bazelmodules", name: "p23pkg", version: "1.0.0",
			uploads: []upload{{"modules/p23pkg/1.0.0/MODULE.bazel", `module(name = "p23pkg", version = "1.0.0")` + "\n"}},
			want:    "modules/p23pkg/1.0.0/MODULE.bazel", missing: "../modules/p23pkg",
		},
	}
	overStores(t, func(t *testing.T, db harness.Store) {
		w := newLeadWorld(t, db)
		created := map[string]bool{}
		for _, tc := range cases {
			key := tc.packageType + "-local"
			if !created[key] {
				created[key] = true
				w.repo(repo.Config{
					Key: key, Class: repo.Local, PackageType: repo.PackageType(tc.packageType), TerraformType: tc.terraform,
				})
			}
			for _, u := range tc.uploads {
				w.put(key+"/"+u.path, u.content)
			}
			q := leadQuestion{strings.ToUpper(tc.packageType), key, tc.name, tc.version}
			w.wantLead("admin", q, key+":"+tc.want)
			for _, name := range tc.spellings {
				same := q
				same.Name = name
				w.wantLead("admin", same, key+":"+tc.want)
			}
			for _, v := range append([]string{"9.9.9"}, tc.missingVersions...) {
				miss := q
				miss.Version = v
				wantStatus(t, w.ask("admin", miss), http.StatusNotFound)
			}
			if tc.missing != "" {
				miss := q
				miss.Name = tc.missing
				wantStatus(t, w.ask("admin", miss), http.StatusNotFound)
			}
		}
	})
}

// TestAccLeadFileIsStable: a version with several files that could stand for
// it answers the same one on every call, and again once its package index is
// lost and rebuilt. Each version's files are uploaded in the reverse of the
// order that decides, so an answer that follows the upload or the row order
// fails.
func TestAccLeadFileIsStable(t *testing.T) {
	overStores(t, func(t *testing.T, db harness.Store) {
		w := newLeadWorld(t, db)
		pypi := w.repo(repo.Config{Key: "pypi-local", Class: repo.Local, PackageType: repo.PyPI})
		composer := w.repo(repo.Config{Key: "composer-local", Class: repo.Local, PackageType: repo.Composer})
		w.repo(repo.Config{Key: "generic-local", Class: repo.Local, PackageType: repo.Generic})
		w.put("pypi-local/p23pkg/1.0.0/p23pkg-1.0.0.tar.gz", p23Sdist(t))
		w.put("pypi-local/p23pkg/1.0.0/p23pkg-1.0.0-py3-none-any.whl", p23Wheel(t))
		w.put("composer-local/p23/p23pkg/z.zip", p23Composer(t, "1.0.0"))
		w.put("composer-local/p23/p23pkg/b.zip", p23Composer(t, "1.0.0"))
		// Bytewise, a capital goes before every small letter.
		w.put("generic-local/p23pkg/1.0.0/b.bin", "b")
		w.put("generic-local/p23pkg/1.0.0/a.bin", "a")
		w.put("generic-local/p23pkg/1.0.0/Z.bin", "z")
		python := leadQuestion{"PYPI", "pypi-local", "p23pkg", "1.0.0"}
		all := func() {
			t.Helper()
			for range 3 {
				w.wantLead("admin", python, "pypi-local:p23pkg/1.0.0/p23pkg-1.0.0-py3-none-any.whl")
				w.wantLead("admin", leadQuestion{"COMPOSER", "composer-local", "p23/p23pkg", "1.0.0"}, "composer-local:p23/p23pkg/b.zip")
				w.wantLead("admin", leadQuestion{"GENERIC", "generic-local", "p23pkg", "1.0.0"}, "generic-local:p23pkg/1.0.0/Z.bin")
			}
		}
		all()
		p := storekit.Get[artmodel.Package](t)(db.Packages().Find(t.Context(), "pypi-local", "p23pkg"))
		storekit.Must(t, db.Packages().Delete(t.Context(), p.ID))
		wantStatus(t, w.ask("admin", python), http.StatusNotFound)
		storekit.Must(t, w.items().Reindex(t.Context(), pypi))
		storekit.Must(t, w.items().Reindex(t.Context(), composer))
		all()
	})
}

// TestAccLeadFileHidesUnreadable: a lead the caller may not read answers the
// 404 of a package that does not exist, byte for byte, so no answer tells a
// caller of a package they may not read. A virtual repository passes over a
// member whose lead they may not read, and a remote answers from its cache
// alone.
func TestAccLeadFileHidesUnreadable(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the upstream was asked %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(upstream.Close)
	overStores(t, func(t *testing.T, db harness.Store) {
		w := newLeadWorld(t, db)
		for _, key := range []string{"first-local", "second-local"} {
			w.repo(repo.Config{Key: key, Class: repo.Local, PackageType: repo.NPM})
			w.put(key+"/p23pkg/-/p23pkg-1.0.0.tgz", string(npmTarballOf("p23pkg", "1.0.0")))
		}
		w.put("first-local/secret/-/secret-1.0.0.tgz", string(npmTarballOf("secret", "1.0.0")))
		w.repo(repo.Config{Key: "hidden-local", Class: repo.Local, PackageType: repo.Generic})
		w.put("hidden-local/p23pkg/1.0.0/p23pkg.bin", "content")
		far := w.repo(repo.Config{Key: "far", Class: repo.Remote, PackageType: repo.NPM, URL: upstream.URL})
		w.cache(far, "cached/-/cached-1.0.0.tgz", string(npmTarballOf("cached", "1.0.0")))
		w.repo(repo.Config{
			Key: "all", Class: repo.Virtual, PackageType: repo.NPM,
			Repositories: []string{"first-local", "second-local", "far"},
		})
		storekit.Must(t, db.Users().Create(t.Context(), accesstest.User{Name: "reader", PasswordHash: cheapHash}))
		// first-local is partly readable, so its packages are looked up and
		// the lead's own path decides; hidden-local is not readable at all.
		storekit.Must(t, db.Permissions().Create(t.Context(), accesstest.Permission{
			Name: "reader-reads",
			Resources: map[accessapi.ResourceType]accesstest.Resource{accessapi.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]accessapi.Actions{"reader": accessapi.ActionRead}},
				Targets: map[string]accesstest.Target{
					"first-local": {Include: []string{"open/**"}}, "second-local": {}, "far": {},
				},
			}},
		}))
		npm := func(repository, name, version string) leadQuestion {
			return leadQuestion{"NPM", repository, name, version}
		}
		const tarball = "p23pkg/-/p23pkg-1.0.0.tgz"

		// What the reader is refused is there: the administrator is answered.
		w.wantLead("admin", npm("first-local", "p23pkg", "1.0.0"), "first-local:"+tarball)
		w.wantLead("admin", npm("first-local", "secret", "1.0.0"), "first-local:secret/-/secret-1.0.0.tgz")
		w.wantLead("admin", leadQuestion{"GENERIC", "hidden-local", "p23pkg", "1.0.0"}, "hidden-local:p23pkg/1.0.0/p23pkg.bin")
		w.wantLead("admin", npm("all", "secret", "1.0.0"), "first-local:secret/-/secret-1.0.0.tgz")

		miss := w.ask("reader", npm("second-local", "p23pkg", "9.9.9"))
		if status, message := support.ArtifactoryError(t, miss); miss.Code != http.StatusNotFound ||
			status != http.StatusNotFound || message != "Not Found" {
			t.Fatalf("an unknown version: %d %s", miss.Code, miss.Body)
		}
		for name, q := range map[string]leadQuestion{
			"unknown package":                npm("second-local", "nothing", "1.0.0"),
			"unknown repository":             npm("nowhere", "p23pkg", "1.0.0"),
			"a local repository's cache":     npm("second-local-cache", "p23pkg", "1.0.0"),
			"wrong package type":             {"MAVEN", "second-local", "p23pkg", "1.0.0"},
			"type without a captured answer": {"BUILDINFO", "second-local", "p23pkg", "1.0.0"},
			"type nobody has":                {"NOSUCHTYPE", "second-local", "p23pkg", "1.0.0"},
			"unreadable lead":                npm("first-local", "p23pkg", "1.0.0"),
			"unreadable repository":          {"GENERIC", "hidden-local", "p23pkg", "1.0.0"},
			"unreadable, wrong type":         npm("hidden-local", "p23pkg", "1.0.0"),
			"unreadable through a virtual":   npm("all", "secret", "1.0.0"),
			"not cached":                     npm("far", "p23pkg", "1.0.0"),
		} {
			got := w.ask("reader", q)
			if got.Code != miss.Code || got.Body.String() != miss.Body.String() ||
				got.Header().Get("Content-Type") != miss.Header().Get("Content-Type") ||
				got.Header().Get("Content-Length") != miss.Header().Get("Content-Length") {
				t.Errorf("%s: %d %s, want the unknown version's %d %s", name, got.Code, got.Body, miss.Code, miss.Body)
			}
		}

		w.wantLead("admin", npm("all", "p23pkg", "1.0.0"), "first-local:"+tarball)
		w.wantLead("reader", npm("all", "p23pkg", "1.0.0"), "second-local:"+tarball)
		for _, repository := range []string{"far", "far-cache", "all"} {
			w.wantLead("reader", npm(repository, "cached", "1.0.0"), "far:cached/-/cached-1.0.0.tgz")
		}
	})
}

// TestAccLeadFileUnsupportedTypes: the eight types 7.x has no lead file for
// answer its 501, whatever the package and repository, and a body without a
// field answers 400.
func TestAccLeadFileUnsupportedTypes(t *testing.T) {
	overStores(t, func(t *testing.T, db harness.Store) {
		w := newLeadWorld(t, db)
		for _, packageType := range []string{
			"AIEDITOREXTENSIONS", "GITLFS", "IVY", "JETBRAINSPLUGINS", "NIMMODEL", "P2", "PUB", "VCS",
		} {
			rec := w.ask("admin", leadQuestion{packageType, "nowhere", "p23pkg", "1.0.0"})
			status, message := support.ArtifactoryError(t, rec)
			if rec.Code != http.StatusNotImplemented || status != http.StatusNotImplemented || message != "Not Implemented" {
				t.Errorf("%s: %d %s", packageType, rec.Code, rec.Body)
			}
		}
		for _, q := range []leadQuestion{
			{"", "r", "p", "1"}, {"NPM", "", "p", "1"}, {"NPM", "r", "", "1"}, {"NPM", "r", "p", ""},
		} {
			wantStatus(t, w.ask("admin", q), http.StatusBadRequest)
		}
	})
}
