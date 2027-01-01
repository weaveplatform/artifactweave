package bundlev2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// resolved is the files of a resolve as "<repository>/<path>" with the
// source ids of each, for a comparison that reads as the statement does.
func resolved(files []model.VersionFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, fmt.Sprintf("%s/%s %v", f.SourceRepository, f.Path, f.SourceIDs))
	}
	return out
}

var buildStartedAt = time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

// TestUnitBundleV2ResolveBuilds: a builds source asks for each run with the
// request's project, the entry's repository, start and dependencies, takes
// the run's files in order and records the run with the repository it was
// read from, the SHA-256 of its document and its start. A run that is not
// found, one with an entry found as no file, one with no file at all and
// one with a file of a repository that cannot be a source fail the source,
// each with its text; fail_fast stops at the first.
func TestUnitBundleV2ResolveBuilds(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	a, b := w.sources.files["libs-local/app/a.txt"], w.sources.files["libs-local/app/b.txt"]
	cached := source("up-cache", "c.txt", "sha-c", 1)
	cached.Class = repo.Remote
	w.sources.builds = map[string]artifactsapi.BundleBuild{
		"p1||app/1": {
			Repository: "p1-build-info", Path: "app/1-1.json", SHA256: "doc-1", Started: buildStartedAt,
			Files: []artifactsapi.BundleSource{b, a},
		},
		"p1|other-build-info|app/2": {
			Repository: "other-build-info", Path: "app/2-2.json", SHA256: "doc-2", Started: buildStartedAt.Add(time.Hour),
			Files: []artifactsapi.BundleSource{a},
		},
		"|artifactory-build-info|holes/1": {Repository: "artifactory-build-info", Missing: []string{"lib.jar", "sha1:dep"}},
		"||empty/1":                       {Repository: "artifactory-build-info"},
		"||cached/1":                      {Repository: "artifactory-build-info", Files: []artifactsapi.BundleSource{a, cached}},
	}
	w.sources.buildErrs = map[string]error{"||broken/1": errFault}
	build := func(repository, name, number string) SourceBuildRef {
		return SourceBuildRef{Repository: repository, Name: name, Number: number}
	}
	resolve := func(project string, failFast bool, refs ...SourceBuildRef) ([]model.VersionFile, []Source, error) {
		return w.svc.Resolve(ctx, SourceRequest{
			Key: bundleKey("1"), Project: project, FailFast: failFast, FirstID: 1,
			Items: []SourceItem{{Type: TypeBuilds, Builds: refs}},
		})
	}

	second := build("other-build-info", "app", "2")
	second.Started, second.Dependencies = buildStartedAt.Add(time.Hour), true
	files, sources, err := resolve("p1", true, build("", "app", "1"), second)
	must(t, err)
	if got := resolved(files); !slices.Equal(got, []string{"libs-local/app/b.txt [1]", "libs-local/app/a.txt [1]"}) {
		t.Fatalf("files %q", got)
	}
	want := []SourceBuild{
		{Name: "app", Number: "1", Repository: "p1-build-info", SHA256: "doc-1", Started: buildStartedAt},
		{Name: "app", Number: "2", Repository: "other-build-info", SHA256: "doc-2", Started: buildStartedAt.Add(time.Hour)},
	}
	if len(sources) != 1 || sources[0].Type != SourceBuilds || sources[0].ID != 1 || !slices.Equal(sources[0].Builds, want) {
		t.Fatalf("sources %+v", sources)
	}
	asked := []string{
		"p1||app/1 started=" + fmt.Sprint(time.Time{}.UnixMilli()) + " dependencies=false",
		"p1|other-build-info|app/2 started=" + fmt.Sprint(second.Started.UnixMilli()) + " dependencies=true",
	}
	if !slices.Equal(w.sources.asked, asked) {
		t.Fatalf("asked %q, want %q", w.sources.asked, asked)
	}

	const noBuild = "Build not found, name: app, number: 9, repository: artifactory-build-info, started: null"
	for name, c := range map[string]struct {
		failFast bool
		refs     []SourceBuildRef
		status   int
		text     string
	}{
		"no build":                   {true, nil, 404, "Source artifacts not found"},
		"an unknown build":           {true, []SourceBuildRef{build("", "app", "9")}, 404, noBuild},
		"a build of another project": {true, []SourceBuildRef{build("", "app", "2")}, 404, "Build not found, name: app, number: 2, repository: artifactory-build-info, started: null"},
		"an entry found as no file": {
			true,
			[]SourceBuildRef{build("artifactory-build-info", "holes", "1")},
			404,
			"Release Bundle source artifact not found: holes/1:lib.jar",
		},
		// A build that is not there ends the check and is answered alone.
		"an unknown build after other failures": {
			false, []SourceBuildRef{build("artifactory-build-info", "holes", "1"), build("", "app", "9"), build("", "empty", "1")}, 404, noBuild,
		},
		"a build without a file": {true, []SourceBuildRef{build("", "empty", "1")}, 404, "Source artifacts not found"},
		"a cached file": {
			true,
			[]SourceBuildRef{build("", "cached", "1")},
			400,
			"Invalid source artifact: up-cache/c.txt; only local and federated repositories can be a source",
		},
		"the first failure alone": {
			true, []SourceBuildRef{build("", "empty", "1"), build("artifactory-build-info", "holes", "1")}, 404, "Source artifacts not found",
		},
	} {
		_, _, err := resolve("", c.failFast, c.refs...)
		wantRefusal(t, name, err, c.status, c.text)
	}
	const (
		noJar = "Release Bundle source artifact not found: holes/1:lib.jar"
		noDep = "Release Bundle source artifact not found: holes/1:sha1:dep"
	)
	_, _, err = resolve("", false, build("artifactory-build-info", "holes", "1"), build("", "empty", "1"))
	wantFailures(t, "every entry found as no file", err, "[404] "+noJar+"; [404] "+noDep+"; [404] Source artifacts not found",
		entry{404, noJar}, entry{404, noDep}, entry{404, "Source artifacts not found"})
	// The repository a project implies, and a start that was named.
	_, _, err = resolve("p1", true, build("", "app", "9"))
	wantRefusal(t, "an unknown build of a project", err, 404, "Build not found, name: app, number: 9, repository: p1-build-info, started: null")
	_, _, err = resolve("default", true, SourceBuildRef{Repository: "other-build-info", Name: "app", Number: "9", Started: time.Date(2027, 1, 2, 3, 4, 5, 6e6, time.UTC)})
	wantRefusal(t, "an unknown run", err, 404,
		"Build not found, name: app, number: 9, repository: other-build-info, started: 2027-01-02T03:04:05.006+0000")
	_, _, err = resolve("default", true, build("", "app", "9"))
	wantRefusal(t, "an unknown build of the default project", err, 404, noBuild)
	_, _, err = resolve("", true, build("", "broken", "1"))
	wantFault(t, "a build read that fails", err)
}

// seedVersion records a version of status with files, as a create and its
// copy leave one.
func (w *createWorld) seedVersion(t *testing.T, k model.VersionKey, status model.VersionStatus, files ...model.VersionFile) {
	t.Helper()
	must(t, w.store.Store.Versions().Create(t.Context(), model.Version{
		Key: k, Origin: model.BundleSource, Status: status, KeyName: model.DefaultKeyName,
		Created: createdAt, Updated: createdAt, ArtifactCount: len(files),
	}))
	must(t, w.store.Store.VersionFiles().Add(t.Context(), k, files))
}

// TestUnitBundleV2ResolveBundles: a release bundles source takes the files
// each version recorded, in their order, with the source repository,
// checksum, size, properties and package that version recorded, and reads
// nothing of them again, a manifest's links included. A version that does
// not exist, one that is not COMPLETED and one the caller may not read get
// the same text.
func TestUnitBundleV2ResolveBundles(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	base := model.VersionKey{Repository: "p1-release-bundles-v2", Name: "base", Version: "1"}
	w.seedVersion(t, base, model.VersionCompleted,
		model.VersionFile{
			PackageType: "npm", Path: "lib/-/lib-1.0.0.tgz", SourceRepository: "npm-local", SHA256: "sha-lib", Size: 7,
			PackageName: "lib", PackageVersion: "1.0.0", Role: RoleStandalone, SourceIDs: []int{3}, Position: 0,
			Properties: []model.Property{{Key: "npm.name", Values: []string{"lib"}}},
		},
		model.VersionFile{
			PackageType: "docker", Path: "img/1/manifest.json", SourceRepository: "docker-local", SHA256: "sha-m", Size: 9,
			Role: RoleStandalone, SourceIDs: []int{1}, Position: 1,
			Properties: []model.Property{{Key: "docker.manifest.type", Values: []string{"application/vnd.docker.distribution.manifest.v2+json"}}},
		},
	)
	started := bundleKey("started")
	w.seedVersion(t, started, model.VersionStarted, model.VersionFile{
		PackageType: "generic", Path: "x.txt", SourceRepository: "libs-local", SHA256: "sha-x", Role: RoleStandalone, SourceIDs: []int{1},
	})
	w.seedVersion(t, bundleKey("hollow"), model.VersionCompleted)
	// A link read of a source bundle's manifest would fail the test.
	w.sources.linkedErrs = map[string]error{"docker-local/img/1/manifest.json": errFault}
	ref := func(k model.VersionKey) SourceBundleRef {
		return SourceBundleRef{Repository: k.Repository, Name: k.Name, Version: k.Version}
	}
	resolve := func(ctx context.Context, failFast bool, refs ...SourceBundleRef) ([]model.VersionFile, []Source, error) {
		return w.svc.Resolve(ctx, SourceRequest{
			Key: bundleKey("1"), FailFast: failFast, FirstID: 1,
			Items: []SourceItem{
				{Type: TypeArtifacts, Artifacts: []SourceArtifact{{Path: "libs-local/app/a.txt"}}},
				{Type: TypeReleaseBundles, ReleaseBundles: refs},
			},
		})
	}

	files, sources, err := resolve(ctx, true, ref(base), ref(bundleKey("hollow")))
	must(t, err)
	want := []string{"libs-local/app/a.txt [1]", "npm-local/lib/-/lib-1.0.0.tgz [2]", "docker-local/img/1/manifest.json [2]"}
	if got := resolved(files); !slices.Equal(got, want) {
		t.Fatalf("files %q, want %q", got, want)
	}
	lib := files[1]
	if lib.PackageType != "npm" || lib.SHA256 != "sha-lib" || lib.Size != 7 || lib.PackageName != "lib" || lib.PackageVersion != "1.0.0" ||
		lib.Position != 1 || len(lib.Properties) != 1 || lib.Properties[0].Key != "npm.name" || !slices.Equal(lib.Properties[0].Values, []string{"lib"}) {
		t.Fatalf("the file of the source version is %+v", lib)
	}
	bundles := []SourceBundle{
		{Name: "base", Version: "1", RepositoryKey: "p1-release-bundles-v2"},
		{Name: "app", Version: "hollow", RepositoryKey: model.DefaultRepository},
	}
	if len(sources) != 2 || sources[1].ID != 2 || sources[1].Type != SourceReleaseBundles || !slices.Equal(sources[1].ReleaseBundles, bundles) {
		t.Fatalf("sources %+v", sources)
	}

	// Two versions recorded one path of one repository with two contents.
	recorded := func(version, sha256 string) SourceBundleRef {
		k := bundleKey(version)
		w.seedVersion(t, k, model.VersionCompleted, model.VersionFile{
			PackageType: "generic", Path: "cfg.txt", SourceRepository: "libs-local", SHA256: sha256, Role: RoleStandalone, SourceIDs: []int{1},
		})
		return ref(k)
	}
	older, newer := recorded("older", "sha-old"), recorded("newer", "sha-new")
	for _, c := range []struct {
		refs []SourceBundleRef
		want string
	}{{[]SourceBundleRef{older, newer}, "sha-new"}, {[]SourceBundleRef{newer, older}, "sha-old"}} {
		files, _, err := resolve(ctx, true, c.refs...)
		if err != nil || len(files) != 2 || files[1].SHA256 != c.want {
			t.Fatalf("two contents of one path: %+v, %v, want the one named later, %s", files, err, c.want)
		}
	}
	_, _, err = w.svc.Resolve(ctx, SourceRequest{
		Key: bundleKey("1"), FailFast: true, Manual: true, FirstID: 1,
		Items: []SourceItem{{Type: TypeReleaseBundles, ReleaseBundles: []SourceBundleRef{older, newer}}},
	})
	wantRefusal(t, "two contents of one path, manual", err, http.StatusBadRequest,
		"Conflicting source artifacts: multiple source repositories for the same package type and path: libs-local/cfg.txt vs libs-local/cfg.txt")

	const notFound = "Input source not found: "
	_, _, err = resolve(ctx, true)
	wantRefusal(t, "no source version", err, http.StatusNotFound, "Source artifacts not found")
	_, _, err = resolve(ctx, true, ref(bundleKey("9")), ref(started))
	wantRefusal(t, "an unknown version", err, http.StatusNotFound, notFound+"release-bundles-v2/app/9")
	_, _, err = resolve(ctx, false, ref(bundleKey("9")), ref(started), ref(base))
	wantFailures(t, "a version that is not complete", err,
		"[404] "+notFound+"release-bundles-v2/app/9; [404] "+notFound+"release-bundles-v2/app/started",
		entry{404, notFound + "release-bundles-v2/app/9"}, entry{404, notFound + "release-bundles-v2/app/started"})

	// bob holds no permission on a release bundle.
	bob := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	_, _, err = resolve(bob, true, ref(base))
	wantRefusal(t, "a version the caller may not read", err, http.StatusNotFound, notFound+"p1-release-bundles-v2/base/1")
	_, _, err = resolve(t.Context(), true, ref(base))
	wantRefusal(t, "without a caller", err, http.StatusNotFound, notFound+"p1-release-bundles-v2/base/1")

	for _, method := range []string{"Get", "List"} {
		w.store.fail = map[string]int{method: everyCall}
		_, _, err = resolve(ctx, true, ref(base))
		wantFault(t, method, err)
	}
}

// TestUnitBundleV2ResolvePackages: a packages source takes every file of
// each package version, with the name and version the index spells them
// by, and records the package as the request named it. A wrong package
// type names the repository's; a type without a lead file, a package that
// is not found and one in a repository that cannot be a source are
// refused, each with its text.
func TestUnitBundleV2ResolvePackages(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	npm := func(repository, path, sha string) artifactsapi.BundleSource {
		f := source(repository, path, sha, 1)
		f.PackageType = repo.NPM
		return f
	}
	cached := npm("npm-cache", "lib/-/lib-3.0.0.tgz", "sha-3")
	cached.Class = repo.Remote
	w.sources.packages = map[string]artifactsapi.BundlePackage{
		"npm-local:Lib/1.0.0": {Name: "lib", Version: "1.0.0", Files: []artifactsapi.BundleSource{
			npm("npm-local", "lib/-/lib-1.0.0.tgz", "sha-1"), npm("npm-local", ".npm/lib/package.json", "sha-j"),
		}},
		"npm-local:empty/1.0.0": {Name: "empty", Version: "1.0.0"},
		"npm-remote:lib/3.0.0":  {Name: "lib", Version: "3.0.0", Files: []artifactsapi.BundleSource{cached}},
		"npm-local:other/2.0.0": {Name: "other", Version: "2.0.0", Files: []artifactsapi.BundleSource{npm("npm-local", "other/-/other-2.0.0.tgz", "sha-o")}},
	}
	w.sources.packageErrs = map[string]error{
		"ivy-local:lib/1.0.0":    fmt.Errorf("%w: %w", kernel.ErrInvalid, artifactsapi.ErrNoLeadFile),
		"npm-local:broken/1.0.0": errFault,
	}
	pkg := func(repository, packageType, name, version string) SourcePackageRef {
		return SourcePackageRef{Repository: repository, Type: packageType, Name: name, Version: version}
	}
	resolve := func(failFast bool, refs ...SourcePackageRef) ([]model.VersionFile, []Source, error) {
		return w.svc.Resolve(ctx, SourceRequest{
			Key: bundleKey("1"), FailFast: failFast, FirstID: 1, Items: []SourceItem{{Type: TypePackages, Packages: refs}},
		})
	}

	files, sources, err := resolve(true, pkg("npm-local", "npm", "Lib", "1.0.0"), pkg("npm-local", "npm", "other", "2.0.0"))
	must(t, err)
	want := []string{"npm-local/lib/-/lib-1.0.0.tgz [1]", "npm-local/.npm/lib/package.json [1]", "npm-local/other/-/other-2.0.0.tgz [1]"}
	if got := resolved(files); !slices.Equal(got, want) {
		t.Fatalf("files %q, want %q", got, want)
	}
	if files[0].PackageName != "lib" || files[1].PackageName != "lib" || files[1].PackageVersion != "1.0.0" ||
		files[2].PackageName != "other" || files[2].PackageVersion != "2.0.0" || files[0].PackageType != "npm" {
		t.Fatalf("files %+v", files)
	}
	packages := []SourcePackage{
		{Name: "Lib", Version: "1.0.0", Type: "npm", RepositoryKey: "npm-local"},
		{Name: "other", Version: "2.0.0", Type: "npm", RepositoryKey: "npm-local"},
	}
	if len(sources) != 1 || sources[0].Type != SourcePackages || !slices.Equal(sources[0].Packages, packages) {
		t.Fatalf("sources %+v", sources)
	}

	for name, c := range map[string]struct {
		failFast bool
		refs     []SourcePackageRef
		status   int
		text     string
	}{
		"no package": {true, nil, 404, "Source artifacts not found"},
		"the wrong package type": {
			true,
			[]SourcePackageRef{pkg("npm-local", "maven", "Lib", "1.0.0")},
			400,
			"Invalid source package: npm-local:Lib/1.0.0; repository package type is npm",
		},
		"a type without a lead file": {
			true,
			[]SourcePackageRef{pkg("ivy-local", "ivy", "lib", "1.0.0")},
			400,
			"Invalid source package: ivy-local:lib/1.0.0; package type ivy cannot be a source",
		},
		"an unknown package": {
			true, []SourcePackageRef{pkg("npm-local", "npm", "lib", "9.9.9")}, 404, "Release Bundle source package not found: npm-local:lib/9.9.9",
		},
		"a package without a file": {
			true, []SourcePackageRef{pkg("npm-local", "npm", "empty", "1.0.0")}, 404, "Release Bundle source package not found: npm-local:empty/1.0.0",
		},
		"a cached package": {
			true,
			[]SourcePackageRef{pkg("npm-remote", "npm", "lib", "3.0.0")},
			400,
			"Invalid source artifact: npm-cache/lib/-/lib-3.0.0.tgz; only local and federated repositories can be a source",
		},
		"the first failure alone": {
			true,
			[]SourcePackageRef{pkg("npm-local", "npm", "lib", "9.9.9"), pkg("npm-local", "npm", "lib", "8.8.8")},
			404,
			"Release Bundle source package not found: npm-local:lib/9.9.9",
		},
	} {
		_, _, err := resolve(c.failFast, c.refs...)
		wantRefusal(t, name, err, c.status, c.text)
	}
	const noPackage = "Release Bundle source package not found: npm-local:lib/"
	_, _, err = resolve(false, pkg("npm-local", "npm", "lib", "9.9.9"), pkg("npm-local", "npm", "lib", "8.8.8"))
	wantFailures(t, "every failure", err, "[404] "+noPackage+"9.9.9; [404] "+noPackage+"8.8.8",
		entry{404, noPackage + "9.9.9"}, entry{404, noPackage + "8.8.8"})
	_, _, err = resolve(true, pkg("npm-local", "npm", "broken", "1.0.0"))
	wantFault(t, "a package read that fails", err)

	// A file named by an artifacts source and found again in a package is
	// one file, of both sources, with the package's name.
	w.sources.files["npm-local/lib/-/lib-1.0.0.tgz"] = npm("npm-local", "lib/-/lib-1.0.0.tgz", "sha-1")
	files, _, err = w.svc.Resolve(ctx, SourceRequest{Key: bundleKey("1"), FirstID: 1, Items: []SourceItem{
		{Type: TypeArtifacts, Artifacts: []SourceArtifact{{Path: "npm-local/lib/-/lib-1.0.0.tgz"}}},
		{Type: TypePackages, Packages: []SourcePackageRef{pkg("npm-local", "npm", "Lib", "1.0.0")}},
	}})
	must(t, err)
	if got := resolved(files); !slices.Equal(got, []string{"npm-local/lib/-/lib-1.0.0.tgz [1 2]", "npm-local/.npm/lib/package.json [2]"}) ||
		files[0].PackageName != "lib" || files[0].PackageVersion != "1.0.0" {
		t.Fatalf("files %q (%+v)", got, files[0])
	}
}

// manifest is a manifest file of a registry repository of packageType,
// stored with mediaType, "" for none.
func manifest(repository, path string, packageType repo.PackageType, mediaType string) artifactsapi.BundleSource {
	f := source(repository, path, "sha-"+path, 1)
	f.PackageType = packageType
	if mediaType != "" {
		f.Properties = map[string][]string{"docker.manifest.type": {mediaType}}
	}
	return f
}

// TestUnitBundleV2ResolveManifests: a registry manifest of any source
// brings the files it links, right after it, with the manifest's source
// id. The item's skip flag turns that off for
// every manifest, whatever its media type, and does nothing to a source of
// packages. A linked file that is missing fails the
// source by its path, one in a repository that cannot be a source by its
// name, and a layer named too is one file.
func TestUnitBundleV2ResolveManifests(t *testing.T) {
	const dockerType, ociType = "application/vnd.docker.distribution.manifest.v2+json", "application/vnd.oci.image.manifest.v1+json"
	w := newCreateWorld(t)
	ctx := caller(t)
	layer := func(repository, path string) artifactsapi.BundleSource {
		f := source(repository, path, "sha-"+path, 1)
		f.PackageType = repo.Docker
		return f
	}
	docker := manifest("docker-local", "img/1/manifest.json", repo.Docker, dockerType)
	oci := manifest("docker-local", "img/2/manifest.json", repo.Docker, ociType)
	bare := manifest("oci-local", "img/3/manifest.json", repo.OCI, "")
	holed := manifest("docker-local", "img/4/manifest.json", repo.Docker, dockerType)
	broken := manifest("docker-local", "img/5/manifest.json", repo.Docker, dockerType)
	remote := manifest("docker-local", "img/6/manifest.json", repo.Docker, dockerType)
	cached := layer("docker-cache", "img/6/sha256__c")
	cached.Class = repo.Remote
	for _, m := range []artifactsapi.BundleSource{docker, oci, bare, holed, broken, remote} {
		w.sources.files[m.Repository+"/"+m.Path] = m
	}
	w.sources.files["docker-local/img/1/sha256__a"] = layer("docker-local", "img/1/sha256__a")
	w.sources.linked = map[string][]artifactsapi.BundleSource{
		"docker-local/img/1/manifest.json": {layer("docker-local", "img/1/sha256__a"), layer("docker-local", "img/1/sha256__b")},
		"docker-local/img/2/manifest.json": {layer("docker-local", "img/2/sha256__a")},
		"oci-local/img/3/manifest.json":    {layer("oci-local", "img/3/sha256__a")},
		"docker-local/img/6/manifest.json": {cached},
	}
	w.sources.linkedErrs = map[string]error{
		"docker-local/img/4/manifest.json": &artifactsapi.MissingLinkedFileError{Repository: "docker-local", Path: "img/4/sha256__gone"},
		"docker-local/img/5/manifest.json": errFault,
	}
	item := func(skip bool, paths ...string) SourceItem {
		it := artifacts("1", paths...).Items[0]
		it.SkipManifestResolution = skip
		return it
	}
	all := []string{"docker-local/img/1/manifest.json", "docker-local/img/2/manifest.json", "oci-local/img/3/manifest.json"}
	const (
		m1, m2, m3 = "docker-local/img/1/manifest.json [1]", "docker-local/img/2/manifest.json [1]", "oci-local/img/3/manifest.json [1]"
		l1a, l1b   = "docker-local/img/1/sha256__a [1]", "docker-local/img/1/sha256__b [1]"
		l2, l3     = "docker-local/img/2/sha256__a [1]", "oci-local/img/3/sha256__a [1]"
	)
	w.sources.packages = map[string]artifactsapi.BundlePackage{
		"docker-local:img/1": {Name: "img", Version: "1", Files: []artifactsapi.BundleSource{docker}},
	}
	image := SourceItem{
		Type: TypePackages, SkipManifestResolution: true,
		Packages: []SourcePackageRef{{Repository: "docker-local", Type: "docker", Name: "img", Version: "1"}},
	}
	for name, c := range map[string]struct {
		item SourceItem
		want []string
	}{
		"by default":        {item(false, all...), []string{m1, l1a, l1b, m2, l2, m3, l3}},
		"the item skips":    {item(true, all...), []string{m1, m2, m3}},
		"a package ignores": {image, []string{m1, l1a, l1b}},
		"a layer named too": {
			item(false, "docker-local/img/1/sha256__a", "docker-local/img/1/manifest.json"), []string{l1a, m1, l1b},
		},
	} {
		files, _, err := w.svc.Resolve(ctx, SourceRequest{Key: bundleKey("1"), FirstID: 1, Items: []SourceItem{c.item}})
		must(t, err)
		if got := resolved(files); !slices.Equal(got, c.want) {
			t.Errorf("%s: files %q, want %q", name, got, c.want)
		}
	}

	resolve := func(failFast bool, paths ...string) error {
		_, _, err := w.svc.Resolve(ctx, SourceRequest{
			Key: bundleKey("1"), FirstID: 1, FailFast: failFast, Items: []SourceItem{item(false, paths...)},
		})
		return err
	}
	const missing = "Release Bundle source artifact not found: docker-local:img/4/sha256__gone"
	wantRefusal(t, "a missing layer", resolve(true, "docker-local/img/4/manifest.json", "docker-local/img/1/manifest.json"), http.StatusNotFound, missing)
	// The named file that is not there is answered alone, before the
	// manifest beside it is followed.
	wantRefusal(t, "a missing layer and a missing file", resolve(false, "docker-local/img/4/manifest.json", "libs-local/none.txt"), http.StatusNotFound,
		"Release Bundle source artifact not found: libs-local:none.txt")
	wantFailures(t, "two missing layers", resolve(false, "docker-local/img/4/manifest.json", "docker-local/img/4/manifest.json"),
		"[404] "+missing+"; [404] "+missing, entry{404, missing}, entry{404, missing})
	wantRefusal(t, "a cached layer", resolve(true, "docker-local/img/6/manifest.json"), http.StatusBadRequest,
		"Invalid source artifact: docker-cache/img/6/sha256__c; only local and federated repositories can be a source")
	wantFault(t, "a link read that fails", resolve(true, "docker-local/img/5/manifest.json"))

	// A manifest a query, a build and a package found is resolved alike.
	w.sources.queries["images"] = []artifactsapi.BundleSource{oci}
	w.sources.builds = map[string]artifactsapi.BundleBuild{"||img/1": {Repository: "artifactory-build-info", Files: []artifactsapi.BundleSource{docker}}}
	w.sources.packages = map[string]artifactsapi.BundlePackage{
		"oci-local:img/3": {Name: "img", Version: "3", Files: []artifactsapi.BundleSource{bare}},
	}
	files, _, err := w.svc.Resolve(ctx, SourceRequest{Key: bundleKey("1"), FirstID: 1, Items: []SourceItem{
		{Type: TypeAQL, AQL: "images"},
		{Type: TypeBuilds, Builds: []SourceBuildRef{{Name: "img", Number: "1"}}},
		{Type: TypePackages, Packages: []SourcePackageRef{{Repository: "oci-local", Type: "oci", Name: "img", Version: "3"}}},
	}})
	must(t, err)
	want := []string{
		"docker-local/img/2/manifest.json [1]", "docker-local/img/2/sha256__a [1]",
		"docker-local/img/1/manifest.json [2]", "docker-local/img/1/sha256__a [2]", "docker-local/img/1/sha256__b [2]",
		"oci-local/img/3/manifest.json [3]", "oci-local/img/3/sha256__a [3]",
	}
	if got := resolved(files); !slices.Equal(got, want) {
		t.Fatalf("files %q, want %q", got, want)
	}
	// The linked file of a package is no file of the package index.
	if files[5].PackageName != "img" || files[6].PackageName != "" {
		t.Fatalf("package names %q and %q", files[5].PackageName, files[6].PackageName)
	}
}

// failingReader fails its read, or its close.
type failingReader struct {
	io.Reader
	closeErr error
}

func (f failingReader) Close() error { return f.closeErr }

type noRead struct{}

func (noRead) Read([]byte) (int, error) { return 0, errFault }

// TestUnitBundleV2SnapshotDocuments: a version made from builds gets each
// build's document put by its SHA-256 at
// builds/<repository>/<name>/<number>-<started millis>.json of its folder,
// after its files and before it is COMPLETED, and a second run puts them
// again at the same paths. A document whose content was collected fails
// the version as a collected file does. A fault of the statement's read
// or of a document's put leaves the version STARTED for the next run.
func TestUnitBundleV2SnapshotDocuments(t *testing.T) {
	ctx := caller(t)
	started := time.Date(2026, 12, 30, 10, 0, 0, 5_000_000, time.UTC)
	world := func(t *testing.T) (*createWorld, CreateRequest) {
		w := newCreateWorld(t)
		w.sources.builds = map[string]artifactsapi.BundleBuild{
			"||app/1": {
				Repository: "artifactory-build-info", Path: "app/1-x.json", SHA256: "doc-sha", Started: started,
				Files: []artifactsapi.BundleSource{w.sources.files["libs-local/app/a.txt"]},
			},
		}
		in := CreateRequest{
			Key: bundleKey("1.0.0"), FailFast: true,
			Items: []SourceItem{{Type: TypeBuilds, Builds: []SourceBuildRef{{Name: "app", Number: "1"}}}},
		}
		return w, in
	}
	const (
		folder   = "release-bundles-v2/app/1.0.0/"
		document = folder + "builds/artifactory-build-info/app/1-1798624800005.json"
	)

	w, in := world(t)
	in.Wait = true
	v, err := w.svc.Create(ctx, in)
	must(t, err)
	order := []string{folder + "release-bundle.json.evd", folder + "artifacts/generic/app/a.txt", document}
	if v.Status != model.VersionCompleted || !slices.Equal(w.items.order, order) {
		t.Fatalf("the version is %s and the puts are %q, want %q", v.Status, w.items.order, order)
	}
	if p := w.items.put[document]; p.SHA256 != "doc-sha" || p.Content != nil || len(p.Properties) != 0 {
		t.Fatalf("the document was put as %+v", p)
	}

	// A copy that stops at the document is taken up again.
	w, in = world(t)
	_, err = w.svc.Create(ctx, in)
	must(t, err)
	w.items.failAt = 3
	if err := w.svc.Snapshot.Run(ctx, in.Key); !errors.Is(err, errFault) {
		t.Fatalf("a copy interrupted at the document = %v", err)
	}
	if got := w.version(t, in.Key).Status; got != model.VersionStarted {
		t.Fatalf("after the interruption the version is %s", got)
	}
	w.items.failAt, w.items.order = 0, nil
	must(t, w.svc.Snapshot.Run(ctx, in.Key))
	if !slices.Equal(w.items.order, order[1:]) || w.version(t, in.Key).Status != model.VersionCompleted {
		t.Fatalf("the second run put %q", w.items.order)
	}

	for name, arm := range map[string]func(*fakeItems){
		"the statement is not stored":    func(f *fakeItems) { delete(f.put, folder+"release-bundle.json.evd") },
		"the statement cannot be opened": func(f *fakeItems) { f.openErr = errFault },
		"the statement cannot be read":   func(f *fakeItems) { f.reader = failingReader{Reader: noRead{}} },
		"the statement cannot be closed": func(f *fakeItems) { f.reader = failingReader{Reader: strings.NewReader("{}"), closeErr: errFault} },
		"the statement is no JSON":       func(f *fakeItems) { f.reader = io.NopCloser(strings.NewReader("{")) },
		"the payload is no base64":       func(f *fakeItems) { f.reader = io.NopCloser(strings.NewReader(`{"payload":"*"}`)) },
		"the payload is no statement":    func(f *fakeItems) { f.reader = io.NopCloser(strings.NewReader(`{"payload":"e30="}`)) },
	} {
		w, in := world(t)
		_, err := w.svc.Create(ctx, in)
		must(t, err)
		arm(w.items)
		if err := w.svc.Snapshot.Run(ctx, in.Key); err == nil || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %v, want a fault", name, err)
		}
		if got := w.version(t, in.Key).Status; got != model.VersionStarted {
			t.Errorf("%s: the version is %s", name, got)
		}
	}

	// The build was deleted and its document collected before the copy.
	w, in = world(t)
	_, err = w.svc.Create(ctx, in)
	must(t, err)
	w.items.gone = map[string]bool{"doc-sha": true}
	if err := w.svc.Snapshot.Run(ctx, in.Key); err == nil {
		t.Fatal("a collected document did not fail the copy")
	}
	failed := w.version(t, in.Key)
	text := "Release Bundle source artifact content is no longer stored: artifactory-build-info/app/1-1798624800005.json"
	if failed.Status != model.VersionFailed || !slices.Equal(failed.Messages, []string{text}) ||
		!slices.Equal(w.items.removed, []string{"release-bundles-v2/app/1.0.0"}) {
		t.Fatalf("the version is %+v, removed %q", failed, w.items.removed)
	}
}
