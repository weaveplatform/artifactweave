package releases_test

import (
	"crypto/sha1" //nolint:gosec // build-info's own checksum
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	// buildInfo is the default project's build-info repository.
	buildInfo = "artifactory-build-info"
	// vendorJSON is the content type a client publishes a build with.
	vendorJSON = "application/vnd.org.jfrog.artifactory+json"
)

func sha1Hex(content string) string {
	h := sha1.Sum([]byte(content)) //nolint:gosec // build-info's own checksum
	return hex.EncodeToString(h[:])
}

// runAt is when the n-th run of a test's build started, an hour apart.
func runAt(n int) time.Time {
	return time.Date(2026, 12, 30, 10+n, 0, 0, 0, time.UTC)
}

// entry is an artifact's name, or a dependency's id, with its content.
type entry struct{ name, content string }

// buildDocument is the build-info document of one run: one module with the
// artifacts and dependencies given.
func buildDocument(name, number string, started time.Time, artifacts, dependencies []entry) string {
	list := func(key string, entries []entry) []map[string]string {
		out := make([]map[string]string, 0, len(entries))
		for _, e := range entries {
			out = append(out, map[string]string{key: e.name, "sha1": sha1Hex(e.content)})
		}
		return out
	}
	// Marshal cannot fail: the document holds strings, lists and maps.
	b, _ := json.Marshal(map[string]any{
		"name": name, "number": number, "started": started.Format("2006-01-02T15:04:05.000-0700"),
		"modules": []map[string]any{{"id": "m", "artifacts": list("name", artifacts), "dependencies": list("id", dependencies)}},
	})
	return string(b)
}

// publish publishes a build-info document as the administrator, to the
// project when one is given, and returns the repository, the path and the
// SHA-256 of the stored document.
func (w *world) publish(project, name, number string, started time.Time, artifacts, dependencies []entry) (repository, path, sha256 string) {
	w.t.Helper()
	target, repository := "/artifactory/api/build", buildInfo
	if project != "" {
		target, repository = target+"?project="+project, project+"-build-info"
	}
	w.must(w.send(http.MethodPut, target, "admin", buildDocument(name, number, started, artifacts, dependencies), "Content-Type", vendorJSON),
		http.StatusNoContent)
	path = artifactsapi.BuildDocumentPath(name, number, started)
	it, err := w.store.Items().Get(w.t.Context(), repository, false, path)
	if err != nil {
		w.t.Fatalf("the document of %s/%s: %v", name, number, err)
	}
	return repository, path, it.Actual.SHA256
}

// fromBuilds, fromBundles and fromPackages are the bodies of a create of
// name/version from one source of that type.
func fromBuilds(name, version string, builds ...map[string]any) string {
	return createBody(name, version, "builds", map[string]any{"builds": builds})
}

func fromBundles(name, version string, sources ...map[string]any) string {
	return createBody(name, version, "release_bundles", map[string]any{"release_bundles": sources})
}

func fromPackages(name, version string, packages ...map[string]any) string {
	return createBody(name, version, "packages", map[string]any{"packages": packages})
}

func build(name, number string) map[string]any {
	return map[string]any{"build_name": name, "build_number": number}
}

func bundle(name, version string) map[string]any {
	return map[string]any{"release_bundle_name": name, "release_bundle_version": version}
}

func pkg(repository, packageType, name, version string) map[string]any {
	return map[string]any{"repository_key": repository, "package_type": packageType, "package_name": name, "package_version": version}
}

// with returns entry with one more member.
func with(entry map[string]any, member string, value any) map[string]any {
	out := map[string]any{member: value}
	for k, v := range entry {
		out[k] = v
	}
	return out
}

// rows is the file rows of the version k, in subject order.
func (w *world) rows(k model.VersionKey) []model.VersionFile {
	w.t.Helper()
	list, _, err := w.rel.VersionFiles().List(w.t.Context(), k, port.Window{Limit: 1000})
	if err != nil {
		w.t.Fatal(err)
	}
	return list
}

// listed is rows as "<source repository>/<path> <source ids>".
func listed(rows []model.VersionFile) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s/%s %v", r.SourceRepository, r.Path, r.SourceIDs))
	}
	return out
}

// kept is the path of every file in the folder of the version k, relative
// to the folder, in order.
func (w *world) kept(k model.VersionKey) []string {
	w.t.Helper()
	out := []string{}
	for _, e := range w.tree(k.Repository) {
		p, _, _ := strings.Cut(e, " ")
		if rest, ok := strings.CutPrefix(p, k.Folder()+"/"); ok {
			out = append(out, rest)
		}
	}
	return out
}

// ensureRepository creates the repository c unless it exists.
func (w *world) ensureRepository(c repo.Config) {
	w.t.Helper()
	_, err := w.store.Repos().Get(w.t.Context(), c.Key)
	if err == nil {
		return
	}
	if !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatal(err)
	}
	if err := w.store.Repos().Create(w.t.Context(), *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
}

// project creates the project key with its build-info repository.
func (w *world) project(key string) {
	w.t.Helper()
	w.must(w.send(http.MethodPost, "/access/api/v1/projects", "admin", `{"project_key":"`+key+`","display_name":"`+key+`"}`), http.StatusCreated)
	w.ensureRepository(repo.Config{Key: key + "-build-info", Class: repo.Local, PackageType: repo.BuildInfo, ProjectKey: key})
}

// TestAccBundleV2FromBuild: a build source makes a version of the run's
// artifacts, with the run recorded in a BUILDS source under the SHA-256 of
// its stored document and the document copied to
// builds/<repository>/<name>/<number>-<started millis>.json. The latest
// run of a number is taken unless build_started names another, in the
// build-info form or in epoch milliseconds; include_dependencies adds the
// dependencies; the queue's copy stores the document as the request's
// does.
func TestAccBundleV2FromBuild(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.bin;build.name=app;build.number=1", "first run")
		w.put("libs-local/app/b.bin;build.name=app;build.number=1", "second run")
		w.put("libs-local/deps/d.bin", "dependency")
		_, firstPath, firstSHA := w.publish("", "app", "1", runAt(0), []entry{{"a.bin", "first run"}}, []entry{{"dep", "dependency"}})
		_, secondPath, secondSHA := w.publish("", "app", "1", runAt(1), []entry{{"b.bin", "second run"}}, nil)
		if firstPath == secondPath || firstSHA == secondSHA || firstSHA == "" {
			t.Fatalf("the two runs are stored at %s (%s) and %s (%s)", firstPath, firstSHA, secondPath, secondSHA)
		}

		latest := global("app", "latest")
		w.created("the latest run", w.create("admin", "async=false", fromBuilds("app", "latest", build("app", "1"))), http.StatusCreated, latest)
		w.wantState("the latest run", latest, "COMPLETED")
		if got, want := listed(w.rows(latest)), []string{"libs-local/app/b.bin [1]"}; !slices.Equal(got, want) {
			t.Fatalf("the latest run's files are %q, want %q", got, want)
		}
		document := "builds/" + buildInfo + "/" + secondPath
		if got, want := w.kept(latest), []string{"artifacts/generic/app/b.bin", document, model.ManifestName}; !slices.Equal(got, want) {
			t.Fatalf("the latest run's version keeps %q, want %q", got, want)
		}
		if got := sum(w.stored(storing, latest.Folder()+"/"+document)); got != secondSHA {
			t.Fatalf("the copied document has SHA-256 %s, want the stored document's %s", got, secondSHA)
		}
		sources := w.statement(latest).Predicate.Sources
		if len(sources) != 1 || sources[0].ID != 1 || sources[0].Type != bundlev2.SourceBuilds || len(sources[0].Builds) != 1 {
			t.Fatalf("the sources are %+v", sources)
		}
		if b := sources[0].Builds[0]; b.Name != "app" || b.Number != "1" || b.Repository != buildInfo || b.SHA256 != secondSHA ||
			!b.Started.Equal(runAt(1)) {
			t.Fatalf("the build source is %+v", b)
		}

		// The first run, by its start in the build-info form, with its
		// dependencies, copied by the queue.
		first := global("app", "first")
		named := with(with(build("app", "1"), "build_started", runAt(0).Format("2006-01-02T15:04:05.000-0700")), "include_dependencies", true)
		w.created("the first run", w.create("admin", "", fromBuilds("app", "first", named)), http.StatusOK, first)
		w.wantState("before the copy", first, "STARTED")
		if got := w.kept(first); !slices.Equal(got, []string{model.ManifestName}) {
			t.Fatalf("before the copy the version keeps %q", got)
		}
		w.drain()
		w.wantState("after the copy", first, "COMPLETED")
		if got, want := listed(w.rows(first)), []string{"libs-local/app/a.bin [1]", "libs-local/deps/d.bin [1]"}; !slices.Equal(got, want) {
			t.Fatalf("the first run's files are %q, want %q", got, want)
		}
		want := []string{"artifacts/generic/app/a.bin", "artifacts/generic/deps/d.bin", "builds/" + buildInfo + "/" + firstPath, model.ManifestName}
		if got := w.kept(first); !slices.Equal(got, want) {
			t.Fatalf("the first run's version keeps %q, want %q", got, want)
		}
		if b := w.statement(first).Predicate.Sources[0].Builds[0]; b.SHA256 != firstSHA || !b.Started.Equal(runAt(0)) {
			t.Fatalf("the build source is %+v", b)
		}

		// The same run by its start in milliseconds, without dependencies.
		millis := global("app", "millis")
		named = with(build("app", "1"), "build_started", strconv.FormatInt(runAt(0).UnixMilli(), 10))
		w.created("by milliseconds", w.create("admin", "async=false", fromBuilds("app", "millis", named)), http.StatusCreated, millis)
		if got, want := listed(w.rows(millis)), []string{"libs-local/app/a.bin [1]"}; !slices.Equal(got, want) {
			t.Fatalf("the run by milliseconds has %q, want %q", got, want)
		}
		// A start that no run of the number has.
		none := with(build("app", "1"), "build_started", strconv.FormatInt(runAt(5).UnixMilli(), 10))
		w.refused("a start of no run", w.create("admin", "dry_run=true", fromBuilds("app", "none", none)), http.StatusNotFound,
			"Build not found, name: app, number: 1, repository: artifactory-build-info, started: "+runAt(5).UTC().Format("2006-01-02T15:04:05.000-0700"))
	})
}

// TestAccBundleV2FromBuildOfProject: with ?project= and no
// build_repository the project's build-info repository is read. A global
// bundle that names <project>-build-info takes that project's build and
// records that repository; build_repository wins over ?project=. A caller
// without Read on the build there, a key that is no build-info repository
// and a project without the build get the 404 of an unknown build, which
// names the repository read.
func TestAccBundleV2FromBuildOfProject(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.project("alpha")
		w.put("libs-local/svc/s.bin;build.name=svc;build.number=7", "service")
		w.put("libs-local/app/a.bin;build.name=app;build.number=1", "application")
		repository, path, sha := w.publish("alpha", "svc", "7", runAt(0), []entry{{"s.bin", "service"}}, nil)
		w.publish("", "app", "1", runAt(0), []entry{{"a.bin", "application"}}, nil)
		if repository != "alpha-build-info" {
			t.Fatalf("the project's build is stored in %s", repository)
		}
		there := with(build("svc", "7"), "build_repository", "alpha-build-info")

		named := global("svc", "named")
		w.created("naming the repository", w.create("admin", "async=false", fromBuilds("svc", "named", there)), http.StatusCreated, named)
		if got, want := w.kept(named), []string{"artifacts/generic/svc/s.bin", "builds/alpha-build-info/" + path, model.ManifestName}; !slices.Equal(got, want) {
			t.Fatalf("the version keeps %q, want %q", got, want)
		}
		if b := w.statement(named).Predicate.Sources[0].Builds[0]; b.Repository != "alpha-build-info" || b.SHA256 != sha {
			t.Fatalf("the build source is %+v", b)
		}

		inAlpha := model.VersionKey{Repository: "alpha-" + storing, Name: "svc", Version: "scoped"}
		w.created("in the project", w.create("admin", "project=alpha&async=false", fromBuilds("svc", "scoped", build("svc", "7"))),
			http.StatusCreated, inAlpha)
		if got, want := listed(w.rows(inAlpha)), []string{"libs-local/svc/s.bin [1]"}; !slices.Equal(got, want) {
			t.Fatalf("the project's version has %q, want %q", got, want)
		}
		over := model.VersionKey{Repository: "alpha-" + storing, Name: "app", Version: "over"}
		w.created("the repository over the project", w.create("admin", "project=alpha&async=false",
			fromBuilds("app", "over", with(build("app", "1"), "build_repository", buildInfo))), http.StatusCreated, over)
		if b := w.statement(over).Predicate.Sources[0].Builds[0]; b.Repository != buildInfo {
			t.Fatalf("the build source is %+v", b)
		}

		// releaser reads libs-local and no build; then the project's builds.
		// The text names the repository the request reads, as captured.
		unknown := func(repository string) string {
			return "Build not found, name: svc, number: 7, repository: " + repository + ", started: null"
		}
		w.refused("without Read on the build", w.create("releaser", "dry_run=true", fromBuilds("svc", "x", there)), http.StatusNotFound, unknown("alpha-build-info"))
		w.grant("releaser-builds", accessapi.ResourceBuild, "alpha-build-info", "**", "releaser", accessapi.ActionRead)
		w.created("with Read on the build", w.create("releaser", "async=false", fromBuilds("svc", "read", there)), http.StatusCreated,
			global("svc", "read"))
		for name, c := range map[string]struct{ repository, body string }{
			"the default project, which has no such build": {buildInfo, fromBuilds("svc", "x", build("svc", "7"))},
			"a key that is no build-info repository":       {"libs-local", fromBuilds("svc", "x", with(build("svc", "7"), "build_repository", "libs-local"))},
			"a key of no repository":                       {"beta-build-info", fromBuilds("svc", "x", with(build("svc", "7"), "build_repository", "beta-build-info"))},
			"the default project by a second name":         {"default-build-info", fromBuilds("svc", "x", with(build("svc", "7"), "build_repository", "default-build-info"))},
		} {
			w.refused(name, w.create("admin", "dry_run=true", c.body), http.StatusNotFound, unknown(c.repository))
		}
	})
}

// TestAccBundleV2FromBuildRefusals: an unknown build, a build the caller
// cannot read and a build with an artifact found nowhere each answer 404
// and leave a FAILED version with that text; a start in neither form and
// an entry without its name or number are 400 and leave nothing.
func TestAccBundleV2FromBuildRefusals(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.bin;build.name=app;build.number=1", "artifact")
		w.publish("", "app", "1", runAt(0), []entry{{"a.bin", "artifact"}}, nil)
		w.publish("", "holes", "1", runAt(0), []entry{{"gone.bin", "never deployed"}}, []entry{{"lost", "never stored"}})
		for _, c := range []struct {
			name, user, version, body string
			status                    int
			text                      string
			failed                    bool
		}{
			{"an unknown build", "admin", "unknown", fromBuilds("rb", "unknown", build("nope", "1")), 404, "Build not found, name: nope, number: 1, repository: artifactory-build-info, started: null", true},
			{"a build the caller cannot read", "releaser", "unread", fromBuilds("rb", "unread", build("app", "1")), 404, "Build not found, name: app, number: 1, repository: artifactory-build-info, started: null", true},
			{
				"an artifact found nowhere", "admin", "holes", fromBuilds("rb", "holes", build("holes", "1")), 404,
				"Release Bundle source artifact not found: holes/1:gone.bin", true,
			},
			{"no build", "admin", "empty", fromBuilds("rb", "empty"), 404, "Source artifacts not found", true},
			{
				"a start in neither form", "admin", "started", fromBuilds("rb", "started", with(build("app", "1"), "build_started", "yesterday")), 400,
				"Bad request: [`Invalid 'build_started': yesterday`]", false,
			},
			{"no build number", "admin", "number", fromBuilds("rb", "number", map[string]any{"build_name": "app"}), 400, "Bad request: [`The 'build_number' must be non-null`]", false},
			{"no build name", "admin", "name", fromBuilds("rb", "name", map[string]any{"build_number": "1"}), 400, "Bad request: [`The 'build_name' must be non-null`]", false},
		} {
			k := global("rb", c.version)
			w.refused(c.name, w.create(c.user, "", c.body), c.status, c.text)
			switch {
			case c.failed:
				w.wantState(c.name, k, "FAILED", c.text)
			default:
				w.must(w.status("admin", k.Name, k.Version, ""), http.StatusNotFound)
			}
		}
		// Every entry found as no file is named when fail_fast is off.
		w.refusedEach("without fail_fast", w.create("admin", "fail_fast=false&dry_run=true",
			fromBuilds("rb", "all", with(build("holes", "1"), "include_dependencies", true))),
			answer{404, "Release Bundle source artifact not found: holes/1:gone.bin"},
			answer{404, "Release Bundle source artifact not found: holes/1:lost"})
		if got := w.tree(storing); len(got) != 0 {
			t.Fatalf("the refused creates stored %q", got)
		}
	})
}

// deleteVersion removes the version k and its folder through the ports,
// as the delete operation of a later ticket will.
func (w *world) deleteVersion(k model.VersionKey) {
	w.t.Helper()
	if err := w.artifacts.BundleItems.DeleteFolder(w.t.Context(), k.Repository, k.Folder()); err != nil {
		w.t.Fatal(err)
	}
	if err := w.rel.Versions().Delete(w.t.Context(), k); err != nil {
		w.t.Fatal(err)
	}
}

// TestAccBundleV2FromBundles: a bundle made from two bundles lists the
// first one's files and then the second's, each with the source repository
// its bundle recorded, and holds them after both source bundles and every
// original file are deleted. A source bundle of a project is named by
// project_key or, as jf sends it, project. A version that does not exist,
// one that is not COMPLETED and one the caller may not read are the same
// 404.
func TestAccBundleV2FromBundles(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.project("alpha")
		w.put("libs-local/app/a.txt", "alpha")
		w.put("other-local/web/b.txt", "beta")
		w.put("libs-local/svc/c.txt", "gamma")
		one, two := global("one", "1.0.0"), global("two", "1.0.0")
		three := model.VersionKey{Repository: "alpha-" + storing, Name: "three", Version: "1.0.0"}
		w.created("the first source", w.create("admin", "async=false", fromArtifacts("one", "1.0.0", named("other-local/web/b.txt")...)), http.StatusCreated, one)
		w.created("the second source", w.create("admin", "async=false", fromArtifacts("two", "1.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated, two)
		w.created("the project's source", w.create("admin", "project=alpha&async=false",
			fromArtifacts("three", "1.0.0", named("libs-local/svc/c.txt")...)), http.StatusCreated, three)
		// A version whose copy has not run.
		w.created("a version still copying", w.create("admin", "", fromArtifacts("slow", "1.0.0", named("libs-local/app/a.txt")...)), http.StatusOK,
			global("slow", "1.0.0"))

		// narrow may create and read the bundle all, and no other.
		if err := st.Users().Create(t.Context(), accesstest.User{Name: "narrow", PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
		w.grant("narrow-bundles", accessapi.ResourceReleaseBundle, storing, "all/**", "narrow", accessapi.ActionRead|accessapi.ActionWrite)
		const notFound = "Input source not found: "
		for _, c := range []struct {
			name, user string
			source     map[string]any
			text       string
		}{
			{"an unknown version", "admin", bundle("one", "9"), notFound + storing + "/one/9"},
			{"a version that is not complete", "admin", bundle("slow", "1.0.0"), notFound + storing + "/slow/1.0.0"},
			{"a version the caller may not read", "narrow", bundle("one", "1.0.0"), notFound + storing + "/one/1.0.0"},
			{"a version of another project", "admin", with(bundle("one", "1.0.0"), "project_key", "alpha"), notFound + "alpha-" + storing + "/one/1.0.0"},
		} {
			w.refused(c.name, w.create(c.user, "dry_run=true", fromBundles("all", "x", c.source)), http.StatusNotFound, c.text)
		}

		all := global("all", "1.0.0")
		w.created("from three bundles", w.create("admin", "async=false", fromBundles("all", "1.0.0",
			bundle("one", "1.0.0"), bundle("two", "1.0.0"), with(bundle("three", "1.0.0"), "project_key", "alpha"))), http.StatusCreated, all)
		files := []string{"other-local/web/b.txt [1]", "libs-local/app/a.txt [1]", "libs-local/svc/c.txt [1]"}
		if got := listed(w.rows(all)); !slices.Equal(got, files) {
			t.Fatalf("the version's files are %q, want %q", got, files)
		}
		statement := w.statement(all)
		wantSources := []bundlev2.SourceBundle{
			{Name: "one", Version: "1.0.0", RepositoryKey: storing},
			{Name: "two", Version: "1.0.0", RepositoryKey: storing},
			{Name: "three", Version: "1.0.0", RepositoryKey: "alpha-" + storing},
		}
		if s := statement.Predicate.Sources; len(s) != 1 || s[0].Type != bundlev2.SourceReleaseBundles || !slices.Equal(s[0].ReleaseBundles, wantSources) {
			t.Fatalf("the sources are %+v", s)
		}
		byClient := global("client", "1.0.0")
		w.created("with the client's member", w.create("admin", "async=false",
			fromBundles("client", "1.0.0", with(bundle("three", "1.0.0"), "project", "alpha"))), http.StatusCreated, byClient)

		// Two bundles that recorded one file before and after it changed.
		w.put("libs-local/cfg/d.txt", "before")
		w.created("before the change", w.create("admin", "async=false", fromArtifacts("before", "1.0.0", named("libs-local/cfg/d.txt")...)),
			http.StatusCreated, global("before", "1.0.0"))
		w.put("libs-local/cfg/d.txt", "after")
		w.created("after the change", w.create("admin", "async=false", fromArtifacts("after", "1.0.0", named("libs-local/cfg/d.txt")...)),
			http.StatusCreated, global("after", "1.0.0"))
		both := fromBundles("both", "1.0.0", bundle("before", "1.0.0"), bundle("after", "1.0.0"))
		w.refused("two contents of one file, manual", w.create("admin", "dry_run=true&conflict_resolution=manual", both), http.StatusBadRequest,
			"Conflicting source artifacts: multiple source repositories for the same package type and path: libs-local/cfg/d.txt vs libs-local/cfg/d.txt")
		w.created("two contents of one file", w.create("admin", "async=false", both), http.StatusCreated, global("both", "1.0.0"))
		w.holds("two contents of one file", global("both", "1.0.0"), map[string]string{"cfg/d.txt": "after"})

		// The source bundles and every original file go.
		for _, k := range []model.VersionKey{one, two, three} {
			w.deleteVersion(k)
		}
		for _, p := range []string{"libs-local/app/a.txt", "other-local/web/b.txt", "libs-local/svc/c.txt"} {
			w.remove(p)
		}
		w.holds("after the sources went", all, map[string]string{"web/b.txt": "beta", "app/a.txt": "alpha", "svc/c.txt": "gamma"})
		w.holds("after the sources went", byClient, map[string]string{"svc/c.txt": "gamma"})
		w.wantState("after the sources went", all, "COMPLETED")
		if got := subjects(w.statement(all)); !slices.Equal(got, subjects(statement)) || len(got) != 3 ||
			got[0] != "artifacts/generic/web/b.txt other-local "+sum("beta") {
			t.Fatalf("the statement lists %q", got)
		}
		// A bundle made from the bundle that outlived its sources.
		again := global("again", "1.0.0")
		w.created("from the bundle of bundles", w.create("admin", "async=false", fromBundles("again", "1.0.0", bundle("all", "1.0.0"))), http.StatusCreated, again)
		w.holds("from the bundle of bundles", again, map[string]string{"web/b.txt": "beta", "app/a.txt": "alpha", "svc/c.txt": "gamma"})
		if got := listed(w.rows(again)); !slices.Equal(got, files) {
			t.Fatalf("its files are %q, want %q", got, files)
		}
	})
}

// packageWorld adds an npm, a Maven and a virtual npm repository, with the
// package lib 1.0.0 published to the first and org.acme:lib 1.0 deployed to
// the second.
func packageWorld(t *testing.T, st harness.Store) *world {
	t.Helper()
	w := newWorld(t, st)
	w.ensureRepository(repo.Config{Key: "npm-local", Class: repo.Local, PackageType: repo.NPM})
	w.ensureRepository(repo.Config{Key: "maven-local", Class: repo.Local, PackageType: repo.Maven})
	// Ivy has no lead file (research 46, "Package lead files").
	w.ensureRepository(repo.Config{Key: "ivy-local", Class: repo.Local, PackageType: repo.Ivy})
	w.ensureRepository(repo.Config{Key: "npm-virtual", Class: repo.Virtual, PackageType: repo.NPM, Repositories: []string{"npm-local"}})
	w.must(w.send(http.MethodPut, "/artifactory/api/npm/npm-local/lib", "admin", support.NPMPublishBody("lib", "1.0.0")), http.StatusCreated)
	w.put("maven-local/org/acme/lib/1.0/lib-1.0.jar", "jar")
	w.put("maven-local/org/acme/lib/1.0/lib-1.0.pom", `<project><modelVersion>4.0.0</modelVersion><groupId>org.acme</groupId>`+
		`<artifactId>lib</artifactId><version>1.0</version></project>`)
	return w
}

// TestAccBundleV2FromPackage: a package source holds every file the
// package index links to the version, in an npm and a Maven repository and
// through a virtual one, and each stored row carries the package's name
// and version. A wrong package_type, an unknown version, a file of the
// package the caller may not read, a type without a lead file and an entry
// without a member are refused, each with its text.
func TestAccBundleV2FromPackage(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := packageWorld(t, st)
		const tarball = "lib/-/lib-1.0.0.tgz"
		check := func(step string, k model.VersionKey, repository, packageType, name, version string, paths ...string) {
			t.Helper()
			rows := w.rows(k)
			var got []string
			for _, r := range rows {
				if r.SourceRepository != repository || r.PackageType != packageType || r.PackageName != name || r.PackageVersion != version ||
					!slices.Equal(r.SourceIDs, []int{1}) {
					t.Fatalf("%s: the row is %+v", step, r)
				}
				got = append(got, r.Path)
			}
			for _, p := range paths {
				if !slices.Contains(got, p) {
					t.Fatalf("%s: the version's files are %q, without %s", step, got, p)
				}
			}
			// Every file the index links, and each of them stored.
			index := w.artifacts.PackageIndex
			versions, err := index.VersionsOfFile(t.Context(), repository, paths[0])
			if err != nil || len(versions) != 1 {
				t.Fatalf("%s: the versions of %s are %+v, %v", step, paths[0], versions, err)
			}
			current, err := index.Version(t.Context(), versions[0], 0)
			if err != nil {
				t.Fatal(err)
			}
			linked, _, err := index.Files(t.Context(), current, nil, kernel.Page{Limit: kernel.MaxLimit})
			if err != nil || len(linked) != len(rows) {
				t.Fatalf("%s: the index links %d files (%v) and the version has %q", step, len(linked), err, got)
			}
			want := []string{model.ManifestName}
			for _, p := range got {
				want = append(want, "artifacts/"+packageType+"/"+p)
			}
			slices.Sort(want)
			if kept := w.kept(k); !slices.Equal(kept, want) {
				t.Fatalf("%s: the version keeps %q, want %q", step, kept, want)
			}
		}

		direct := global("npm", "1.0.0")
		w.created("an npm package", w.create("admin", "async=false", fromPackages("npm", "1.0.0", pkg("npm-local", "npm", "lib", "1.0.0"))),
			http.StatusCreated, direct)
		check("an npm package", direct, "npm-local", "npm", "lib", "1.0.0", tarball)
		if got := w.stored(storing, direct.Folder()+"/artifacts/npm/"+tarball); got != string(support.NPMTarballOf("lib", "1.0.0")) {
			t.Fatal("the stored tarball is not the published one")
		}
		source := w.statement(direct).Predicate.Sources[0]
		if source.Type != bundlev2.SourcePackages || !slices.Equal(source.Packages, []bundlev2.SourcePackage{
			{Name: "lib", Version: "1.0.0", Type: "npm", RepositoryKey: "npm-local"},
		}) {
			t.Fatalf("the source is %+v", source)
		}

		through := global("npm", "virtual")
		w.created("through a virtual repository", w.create("admin", "async=false",
			fromPackages("npm", "virtual", pkg("npm-virtual", "npm", "lib", "1.0.0"))), http.StatusCreated, through)
		check("through a virtual repository", through, "npm-local", "npm", "lib", "1.0.0", tarball)
		if p := w.statement(through).Predicate.Sources[0].Packages[0]; p.RepositoryKey != "npm-virtual" {
			t.Fatalf("the source names %+v", p)
		}

		maven := global("maven", "1.0")
		w.created("a Maven package", w.create("admin", "async=false",
			fromPackages("maven", "1.0", pkg("maven-local", "maven", "org.acme:lib", "1.0"))), http.StatusCreated, maven)
		check("a Maven package", maven, "maven-local", "maven", "org.acme:lib", "1.0", "org/acme/lib/1.0/lib-1.0.pom", "org/acme/lib/1.0/lib-1.0.jar")

		// onlyPom reads the package's pom and not its jar.
		if err := st.Users().Create(t.Context(), accesstest.User{Name: "onlypom", PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
		w.grant("onlypom-bundles", accessapi.ResourceReleaseBundle, storing, "**", "onlypom", accessapi.ActionRead|accessapi.ActionWrite)
		w.grant("onlypom-reads", accessapi.ResourceArtifact, "maven-local", "**/*.pom", "onlypom", accessapi.ActionRead)
		for _, c := range []struct {
			name, user string
			entry      map[string]any
			status     int
			text       string
		}{
			{"an unknown version", "admin", pkg("npm-local", "npm", "lib", "9.9.9"), 404, "Release Bundle source package not found: npm-local:lib/9.9.9"},
			{"an unknown repository", "admin", pkg("nowhere", "npm", "lib", "1.0.0"), 404, "Release Bundle source package not found: nowhere:lib/1.0.0"},
			{
				"a file the caller may not read", "onlypom", pkg("maven-local", "maven", "org.acme:lib", "1.0"), 404,
				"Release Bundle source package not found: maven-local:org.acme:lib/1.0",
			},
			{
				"a wrong package type", "admin", pkg("npm-local", "maven", "lib", "1.0.0"), 400,
				"Invalid source package: npm-local:lib/1.0.0; repository package type is npm",
			},
			{
				"a type without a lead file", "admin", pkg("ivy-local", "ivy", "lib", "1.0.0"), 400,
				"Invalid source package: ivy-local:lib/1.0.0; package type ivy cannot be a source",
			},
			{"no package name", "admin", map[string]any{"repository_key": "npm-local", "package_type": "npm", "package_version": "1.0.0"}, 400, "Bad request: [`The 'package_name' must be non-null`]"},
			{"no package version", "admin", map[string]any{"repository_key": "npm-local", "package_type": "npm", "package_name": "lib"}, 400, "Bad request: [`The 'package_version' must be non-null`]"},
			{"no package type", "admin", map[string]any{"repository_key": "npm-local", "package_name": "lib", "package_version": "1.0.0"}, 400, "Bad request: [`The 'package_type' must be non-null`]"},
			{"no repository", "admin", map[string]any{"package_type": "npm", "package_name": "lib", "package_version": "1.0.0"}, 400, "Bad request: [`The 'repository_key' must be non-null`]"},
		} {
			w.refused(c.name, w.create(c.user, "dry_run=true", fromPackages("refused", "1", c.entry)), c.status, c.text)
		}
	})
}

// TestAccBundleV2SourcesMixed: a request's sources list with all five
// types makes one version whose sources are numbered 1 to 5 in the list's
// order, and a file two sources supply is one file of both. A path two
// sources supply from two repositories follows decision 78: automatic
// keeps the file created later, where it was named, and manual refuses
// with both named.
func TestAccBundleV2SourcesMixed(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := packageWorld(t, st)
		w.put("other-local/app/b.txt", "older")
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/base/c.txt", "gamma")
		w.put("libs-local/bin/a.bin;build.name=app;build.number=1", "artifact")
		w.publish("", "app", "1", runAt(0), []entry{{"a.bin", "artifact"}}, nil)
		w.created("the source bundle", w.create("admin", "async=false", fromArtifacts("base", "1.0.0", named("libs-local/base/c.txt", "libs-local/app/a.txt")...)),
			http.StatusCreated, global("base", "1.0.0"))
		// Created after other-local's file of the same path, so that the
		// order does not rest on two writes in one millisecond.
		time.Sleep(50 * time.Millisecond)
		w.put("libs-local/app/b.txt", "newer")

		const query = `items.find({"repo":"libs-local","path":"app"}).sort({"$asc":["name"]})`
		sources := func(more ...map[string]any) []map[string]any {
			return append([]map[string]any{
				{"source_type": "artifacts", "artifacts": []map[string]string{{"path": "libs-local/app/a.txt"}}},
				{"source_type": "aql", "aql": query},
				{"source_type": "builds", "builds": []map[string]any{build("app", "1")}},
				{"source_type": "packages", "packages": []map[string]any{pkg("npm-virtual", "npm", "lib", "1.0.0")}},
				{"source_type": "release_bundles", "release_bundles": []map[string]any{bundle("base", "1.0.0")}},
			}, more...)
		}
		body := func(version string, list []map[string]any) string {
			b, _ := json.Marshal(map[string]any{"release_bundle_name": "mixed", "release_bundle_version": version, "sources": list})
			return string(b)
		}

		mixed := global("mixed", "1.0.0")
		w.created("five sources", w.create("admin", "async=false", body("1.0.0", sources())), http.StatusCreated, mixed)
		got := listed(w.rows(mixed))
		want := []string{
			"libs-local/app/a.txt [1 2 5]", "libs-local/app/b.txt [2]", "libs-local/bin/a.bin [3]",
			"npm-local/lib/-/lib-1.0.0.tgz [4]", "libs-local/base/c.txt [5]",
		}
		// The package may hold more than its tarball; the rest is as listed.
		got = slices.DeleteFunc(got, func(row string) bool { return strings.HasPrefix(row, "npm-local/") && !strings.Contains(row, ".tgz") })
		if !slices.Equal(got, want) {
			t.Fatalf("the version's files are %q, want %q", got, want)
		}
		statement := w.statement(mixed)
		var types []string
		for i, s := range statement.Predicate.Sources {
			if s.ID != i+1 {
				t.Fatalf("source %d has id %d", i+1, s.ID)
			}
			types = append(types, s.Type)
		}
		if want := []string{
			bundlev2.SourceArtifacts, bundlev2.SourceAQL, bundlev2.SourceBuilds, bundlev2.SourcePackages, bundlev2.SourceReleaseBundles,
		}; !slices.Equal(types, want) {
			t.Fatalf("the sources are %q, want %q", types, want)
		}
		if got := w.kept(mixed); !slices.Contains(got, "builds/"+buildInfo+"/"+artifactsapi.BuildDocumentPath("app", "1", runAt(0))) {
			t.Fatalf("the version keeps %q, without the build's document", got)
		}

		// other-local's b.txt, named by a sixth source, has the path of
		// libs-local's, which the query supplied.
		colliding := sources(map[string]any{"source_type": "artifacts", "artifacts": []map[string]string{{"path": "other-local/app/b.txt"}}})
		automatic := global("mixed", "automatic")
		w.created("a collision, automatic", w.create("admin", "async=false", body("automatic", colliding)), http.StatusCreated, automatic)
		if got := listed(w.rows(automatic)); !slices.Contains(got, "libs-local/app/b.txt [2]") ||
			slices.ContainsFunc(got, func(row string) bool { return strings.HasPrefix(row, "other-local/") }) {
			t.Fatalf("automatic resolution kept %q", got)
		}
		if got := w.stored(storing, automatic.Folder()+"/artifacts/generic/app/b.txt"); got != "newer" {
			t.Fatalf("automatic resolution stored %q", got)
		}
		w.refused("a collision, manual", w.create("admin", "conflict_resolution=manual&dry_run=true", body("manual", colliding)), http.StatusBadRequest,
			"Conflicting source artifacts: multiple source repositories for the same package type and path: libs-local/app/b.txt vs other-local/app/b.txt")
	})
}

// imageWorld adds a Docker repository with, deployed as files, a Docker
// image under the tag 1, an OCI image under the tag 2, and a list under
// the tag multi that names two platform images stored by digest.
type imageWorld struct {
	*world
	// docker, oci and list are the manifests; layers maps each to the
	// files it links, in the manifest's order.
	docker, oci, list string
	layers            map[string][]string
}

const (
	dockerManifestType = "application/vnd.docker.distribution.manifest.v2+json"
	ociManifestType    = "application/vnd.oci.image.manifest.v1+json"
	ociIndexType       = "application/vnd.oci.image.index.v1+json"
)

func descriptor(mediaType, content string) string {
	return fmt.Sprintf(`{"mediaType":%q,"digest":"sha256:%s","size":%d}`, mediaType, sum(content), len(content))
}

// image deploys an image manifest of mediaType with one config and one
// layer into folder of the image img, with the media type as the registry
// stores it, and returns the manifest's body and the files it links.
func (w *world) image(folder, mediaType, note string) (body string, linked []string) {
	w.t.Helper()
	config, layer := `{"architecture":"amd64","os":"linux","note":"`+note+`"}`, "layer of "+note
	configType, layerType := "application/vnd.oci.image.config.v1+json", "application/vnd.oci.image.layer.v1.tar+gzip"
	if mediaType == dockerManifestType {
		configType, layerType = "application/vnd.docker.container.image.v1+json", "application/vnd.docker.image.rootfs.diff.tar.gzip"
	}
	body = `{"schemaVersion":2,"mediaType":"` + mediaType + `","config":` + descriptor(configType, config) +
		`,"layers":[` + descriptor(layerType, layer) + `]}`
	dir := "docker-local/img/" + folder + "/"
	linked = []string{"img/" + folder + "/sha256__" + sum(config), "img/" + folder + "/sha256__" + sum(layer)}
	w.put(dir+"sha256__"+sum(config), config)
	w.put(dir+"sha256__"+sum(layer), layer)
	w.put(dir+"manifest.json", body)
	w.mediaType(dir+"manifest.json", mediaType)
	return body, linked
}

// mediaType sets the property a registry push stores a manifest's media
// type in.
func (w *world) mediaType(p, mediaType string) {
	w.t.Helper()
	w.must(w.send(http.MethodPut, "/artifactory/api/storage/"+p+"?properties=docker.manifest.type="+url.QueryEscape(mediaType), "admin", ""),
		http.StatusNoContent)
}

func newImageWorld(t *testing.T, st harness.Store) *imageWorld {
	t.Helper()
	w := &imageWorld{world: newWorld(t, st), layers: map[string][]string{}}
	w.ensureRepository(repo.Config{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker})
	w.docker, w.oci, w.list = "img/1/manifest.json", "img/2/manifest.json", "img/multi/list.manifest.json"
	_, w.layers[w.docker] = w.image("1", dockerManifestType, "docker")
	_, w.layers[w.oci] = w.image("2", ociManifestType, "oci")
	var platforms []string
	for _, arch := range []string{"amd64", "arm64"} {
		config, layer := `{"architecture":"amd64","os":"linux","note":"`+arch+`"}`, "layer of "+arch
		body := `{"schemaVersion":2,"mediaType":"` + ociManifestType + `","config":` + descriptor("application/vnd.oci.image.config.v1+json", config) +
			`,"layers":[` + descriptor("application/vnd.oci.image.layer.v1.tar+gzip", layer) + `]}`
		folder := "sha256:" + sum(body)
		dir := "docker-local/img/" + folder + "/"
		w.put(dir+"sha256__"+sum(config), config)
		w.put(dir+"sha256__"+sum(layer), layer)
		w.put(dir+"manifest.json", body)
		w.mediaType(dir+"manifest.json", ociManifestType)
		w.layers[w.list] = append(w.layers[w.list], "img/"+folder+"/manifest.json", "img/"+folder+"/sha256__"+sum(config), "img/"+folder+"/sha256__"+sum(layer))
		platforms = append(platforms, descriptor(ociManifestType, body))
	}
	index := `{"schemaVersion":2,"mediaType":"` + ociIndexType + `","manifests":[` + strings.Join(platforms, ",") + `]}`
	w.put("docker-local/"+w.list, index)
	w.mediaType("docker-local/"+w.list, ociIndexType)
	return w
}

// TestAccBundleV2ManifestResolution: a Docker tag's manifest.json brings
// its config and layers, and a list.manifest.json every platform image
// with its own. skip_docker_manifest_resolution leaves every named manifest
// alone, Docker or OCI: at the top level beside source_type, and on an item
// of sources, where a top-level one is ignored.
// skip_oci_manifest_resolution does nothing. The stored layers are the source's, byte for byte. A
// layer that is gone fails the source by its path.
func TestAccBundleV2ManifestResolution(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newImageWorld(t, st)
		all := func(manifests ...string) []string {
			var out []string
			for _, m := range manifests {
				out = append(out, "docker-local/"+m+" [1]")
				for _, l := range w.layers[m] {
					out = append(out, "docker-local/"+l+" [1]")
				}
			}
			return out
		}
		alone := func(manifests ...string) []string {
			out := make([]string, 0, len(manifests))
			for _, m := range manifests {
				out = append(out, "docker-local/"+m+" [1]")
			}
			return out
		}
		paths := named("docker-local/"+w.docker, "docker-local/"+w.oci, "docker-local/"+w.list)
		item := func(more map[string]any) map[string]any {
			entry := map[string]any{"source_type": "artifacts", "artifacts": []map[string]string{
				{"path": "docker-local/" + w.docker}, {"path": "docker-local/" + w.oci}, {"path": "docker-local/" + w.list},
			}}
			for k, v := range more {
				entry[k] = v
			}
			return entry
		}
		listOf := func(version string, top map[string]any, entry map[string]any) string {
			doc := map[string]any{"release_bundle_name": "img", "release_bundle_version": version, "sources": []map[string]any{entry}}
			for k, v := range top {
				doc[k] = v
			}
			b, _ := json.Marshal(doc)
			return string(b)
		}
		single := func(version string, top map[string]any) string {
			var doc map[string]any
			if err := json.Unmarshal([]byte(fromArtifacts("img", version, paths...)), &doc); err != nil {
				t.Fatal(err)
			}
			for k, v := range top {
				doc[k] = v
			}
			b, _ := json.Marshal(doc)
			return string(b)
		}
		const skipDocker, skipOCI = "skip_docker_manifest_resolution", "skip_oci_manifest_resolution"
		for _, c := range []struct {
			version, body string
			want          []string
		}{
			{"default", single("default", nil), all(w.docker, w.oci, w.list)},
			{"top-docker", single("top-docker", map[string]any{skipDocker: true}), alone(w.docker, w.oci, w.list)},
			{"top-oci", single("top-oci", map[string]any{skipOCI: true}), all(w.docker, w.oci, w.list)},
			{"item-docker", listOf("item-docker", nil, item(map[string]any{skipDocker: true})), alone(w.docker, w.oci, w.list)},
			{"item-oci", listOf("item-oci", nil, item(map[string]any{skipOCI: true})), all(w.docker, w.oci, w.list)},
			{"top-over-list", listOf("top-over-list", map[string]any{skipDocker: true}, item(nil)), all(w.docker, w.oci, w.list)},
			{
				"item-over-top", listOf("item-over-top", map[string]any{skipDocker: false}, item(map[string]any{skipDocker: true})),
				alone(w.docker, w.oci, w.list),
			},
		} {
			k := global("img", c.version)
			w.created(c.version, w.create("admin", "async=false", c.body), http.StatusCreated, k)
			if got := listed(w.rows(k)); !slices.Equal(got, c.want) {
				t.Fatalf("%s: the version's files are %q, want %q", c.version, got, c.want)
			}
		}

		// The stored image is the source's: each layer under its digest.
		k := global("img", "default")
		for _, r := range w.rows(k) {
			if r.PackageType != "docker" {
				t.Fatalf("the row is %+v", r)
			}
			stored := w.stored(storing, k.Folder()+"/artifacts/docker/"+r.Path)
			if sum(stored) != r.SHA256 {
				t.Fatalf("%s is stored with SHA-256 %s, want %s", r.Path, sum(stored), r.SHA256)
			}
			if name := r.Path[strings.LastIndex(r.Path, "/")+1:]; strings.HasPrefix(name, "sha256__") && name != "sha256__"+r.SHA256 {
				t.Fatalf("the layer %s holds content of digest %s", r.Path, r.SHA256)
			}
		}

		gone := w.layers[w.oci][1]
		w.remove("docker-local/" + gone)
		w.refused("a layer that is gone", w.create("admin", "", single("holed", nil)), http.StatusNotFound,
			"Release Bundle source artifact not found: docker-local:"+gone)
		w.wantState("a layer that is gone", global("img", "holed"), "FAILED", "Release Bundle source artifact not found: docker-local:"+gone)
		w.created("without the manifest's files", w.create("admin", "async=false", single("skipped", map[string]any{skipDocker: true})),
			http.StatusCreated, global("img", "skipped"))
	})
}

// TestAccBundleV2ClientBodies: the bodies jf release-bundle-create sends
// for --build-name, --source-type-builds, --source-type-release-bundles
// with --project, and a spec with a package entry are accepted as sent.
func TestAccBundleV2ClientBodies(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := packageWorld(t, st)
		w.project("alpha")
		w.put("libs-local/bin/a.bin;build.name=b;build.number=1", "artifact")
		w.put("libs-local/deps/d.bin", "dependency")
		w.publish("", "b", "1", runAt(0), []entry{{"a.bin", "artifact"}}, []entry{{"dep", "dependency"}})
		w.created("the source bundle", w.create("admin", "project=alpha&async=false", fromArtifacts("other", "1", named("libs-local/bin/a.bin")...)),
			http.StatusCreated, model.VersionKey{Repository: "alpha-" + storing, Name: "other", Version: "1"})
		for _, c := range []struct {
			file, version string
			want          []string
		}{
			{"jf-build-name.json", "1", []string{"libs-local/bin/a.bin [1]"}},
			{"jf-source-type-builds.json", "2", []string{"libs-local/bin/a.bin [1]", "libs-local/deps/d.bin [1]"}},
			{"jf-source-type-release-bundles.json", "3", []string{"libs-local/bin/a.bin [1]"}},
			{"jf-spec-package.json", "4", []string{"npm-local/lib/-/lib-1.0.0.tgz [1]"}},
		} {
			body, err := os.ReadFile(filepath.Join("testdata", c.file))
			if err != nil {
				t.Fatal(err)
			}
			k := global("rb", c.version)
			// jf sends async=false for --sync and expects 201.
			w.created(c.file, w.create("admin", "async=false", strings.TrimSpace(string(body))), http.StatusCreated, k)
			w.wantState(c.file, k, "COMPLETED")
			got := slices.DeleteFunc(listed(w.rows(k)), func(row string) bool { return strings.HasPrefix(row, "npm-local/") && !strings.Contains(row, ".tgz") })
			if !slices.Equal(got, c.want) {
				t.Fatalf("%s: the version's files are %q, want %q", c.file, got, c.want)
			}
		}
	})
}
