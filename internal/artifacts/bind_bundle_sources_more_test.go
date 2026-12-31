package artifacts

import (
	"context"
	"crypto/sha1" //nolint:gosec // build-info's own checksum
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

// sourcesWorld is the module over a memory store and a blob store of its
// own, with a way to deploy files as a client would.
type sourcesWorld struct {
	t     *testing.T
	st    *inmem.Store
	blobs blob.Store
	m     *Module
}

func newSourcesWorld(t *testing.T, repos ...repo.Config) *sourcesWorld {
	t.Helper()
	st := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Deps{Store: st, Blobs: blobs, Access: accesstest.Over(t, st).API(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	for _, c := range repos {
		if err := st.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	return &sourcesWorld{t: t, st: st, blobs: blobs, m: m}
}

func (w *sourcesWorld) deploy(repository, path, content string, props model.Properties) {
	w.t.Helper()
	c, err := w.st.Repos().Get(w.t.Context(), repository)
	if err != nil {
		w.t.Fatal(err)
	}
	_, err = (&item.Service{Store: w.st, Blobs: w.blobs, Formats: ecosystem.For}).Deploy(w.t.Context(), item.Deploy{
		Target: item.Target{Repo: c, Path: path}, Body: strings.NewReader(content), Properties: props,
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *sourcesWorld) drop(repository, path string) {
	w.t.Helper()
	if _, err := w.st.Items().Delete(w.t.Context(), repository, false, path); err != nil {
		w.t.Fatal(err)
	}
}

func sha1Of(content string) string {
	sum := sha1.Sum([]byte(content)) //nolint:gosec // build-info's own checksum
	return hex.EncodeToString(sum[:])
}

func asAdmin(ctx context.Context) context.Context {
	return accessapi.WithCaller(ctx, kernel.Principal{Name: "admin", Admin: true}, &accessapitest.Decider{Admin: true})
}

// asUser is a caller whose decider answers every question with allow.
func asUser(ctx context.Context, allow func(accessapi.ResourceType, accessapi.Repo, string) bool) context.Context {
	answer := func(rt accessapi.ResourceType, r accessapi.Repo, p string, _ accessapi.Actions) bool {
		return allow(rt, r, p)
	}
	return accessapi.WithCaller(ctx, kernel.Principal{Name: "dev"}, &accessapitest.Decider{AllowsFunc: answer, AllowsFolderFunc: answer})
}

func sourcePaths(files []artifactsapi.BundleSource) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Repository+"/"+f.Path)
	}
	return out
}

// TestUnitBundleSourcesBuild: a build source is read from the project the
// build-info repository names, or from the request's project when none is
// named, with the run's stored document and its files as a promotion finds
// them. A build of another project, a repository that is no build-info
// one, a run the caller may not read in the build section and a run that
// does not exist are all not found; an artifact the caller may not read is
// named as missing; a context without a decider is a fault.
func TestUnitBundleSourcesBuild(t *testing.T) {
	w := newSourcesWorld(t,
		repo.Config{Key: accessapi.BuildInfoRepository, Class: repo.Local, PackageType: repo.BuildInfo},
		repo.Config{Key: "p1-build-info", Class: repo.Local, PackageType: repo.BuildInfo},
		repo.Config{Key: "libs", Class: repo.Local, PackageType: repo.Generic},
	)
	ctx := t.Context()
	w.deploy("libs", "app/a.bin", "artifact", model.Properties{"build.name": {"app"}, "build.number": {"1"}})
	w.deploy("libs", "svc/s.bin", "service", model.Properties{"build.name": {"svc"}, "build.number": {"7"}})
	w.deploy("libs", "deps/d.bin", "dependency", nil)
	builds := &build.Service{Store: w.st, Blobs: w.blobs, Formats: ecosystem.For}
	document := func(name, number, artifact, content string) []byte {
		return []byte(fmt.Sprintf(`{"name":%q,"number":%q,"started":"2026-01-02T03:04:05.000+0000","modules":[{"id":"m",`+
			`"artifacts":[{"name":%q,"sha1":%q}],"dependencies":[{"id":"dep","sha1":%q}]}]}`,
			name, number, artifact, sha1Of(content), sha1Of("dependency")))
	}
	if _, err := builds.Publish(ctx, "", document("app", "1", "a.bin", "artifact"), "ci", anyBuild{}); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.Publish(ctx, "p1", document("svc", "7", "s.bin", "service"), "ci", anyBuild{}); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	path := fmt.Sprintf("app/1-%d.json", started.UnixMilli())
	doc, err := w.st.Items().Get(ctx, accessapi.BuildInfoRepository, false, path)
	if err != nil {
		t.Fatal(err)
	}
	sources := w.m.API().BundleSources
	admin := asAdmin(ctx)

	got, err := sources.Build(admin, "", "", "app", "1", time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repository != accessapi.BuildInfoRepository || got.Path != path || got.SHA256 != doc.Actual.SHA256 || got.SHA256 == "" ||
		!got.Started.Equal(started) || len(got.Missing) != 0 || !slices.Equal(sourcePaths(got.Files), []string{"libs/app/a.bin"}) {
		t.Fatalf("Build = %+v", got)
	}
	if f := got.Files[0]; f.Class != repo.Local || f.PackageType != repo.Generic || f.Checksums.SHA1 != sha1Of("artifact") ||
		!slices.Equal(f.Properties["build.name"], []string{"app"}) || f.Size != int64(len("artifact")) {
		t.Fatalf("the build's file is %+v", f)
	}
	got, err = sources.Build(admin, "", "", "app", "1", started, true)
	if err != nil || !slices.Equal(sourcePaths(got.Files), []string{"libs/app/a.bin", "libs/deps/d.bin"}) {
		t.Fatalf("Build with dependencies = %+v, %v", got, err)
	}

	for name, c := range map[string]struct {
		project, repository, build, number string
		want                               string
	}{
		"the request's project":             {"p1", "", "svc", "7", "p1-build-info"},
		"the repository's project":          {"", "p1-build-info", "svc", "7", "p1-build-info"},
		"the repository over the project":   {"p1", accessapi.BuildInfoRepository, "app", "1", accessapi.BuildInfoRepository},
		"the default project by its name":   {"default", "", "app", "1", accessapi.BuildInfoRepository},
		"a build of another project":        {"", "", "svc", "7", ""},
		"a build of the repository's other": {"p1", accessapi.BuildInfoRepository, "svc", "7", ""},
		"a repository that holds no builds": {"", "libs", "app", "1", ""},
		"a run that does not exist":         {"", "", "app", "2", ""},
	} {
		got, err := sources.Build(admin, c.project, c.repository, c.build, c.number, time.Time{}, false)
		switch {
		case c.want == "" && !errors.Is(err, kernel.ErrNotFound):
			t.Errorf("%s: %+v, %v; want not found", name, got, err)
		case c.want != "" && (err != nil || got.Repository != c.want || len(got.Files) != 1):
			t.Errorf("%s: %+v, %v; want a run of %s", name, got, err, c.want)
		}
	}

	artifactsOnly := asUser(ctx, func(rt accessapi.ResourceType, _ accessapi.Repo, _ string) bool {
		return rt == accessapi.ResourceArtifact
	})
	if _, err := sources.Build(artifactsOnly, "", "", "app", "1", time.Time{}, false); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a caller without Read on the build: %v", err)
	}
	var asked []string
	buildsOnly := asUser(ctx, func(rt accessapi.ResourceType, r accessapi.Repo, p string) bool {
		asked = append(asked, fmt.Sprintf("%s %s %s %s", rt, r.Key, r.Class, p))
		return rt == accessapi.ResourceBuild
	})
	got, err = sources.Build(buildsOnly, "", "", "app", "1", time.Time{}, true)
	if err != nil || len(got.Files) != 0 || !slices.Equal(got.Missing, []string{"a.bin", "dep"}) {
		t.Errorf("a caller without Read on the files: %+v, %v", got, err)
	}
	for _, want := range []string{
		fmt.Sprintf("%s %s local %s", accessapi.ResourceBuild, accessapi.BuildInfoRepository, path),
		fmt.Sprintf("%s libs local app/a.bin", accessapi.ResourceArtifact),
	} {
		if !slices.Contains(asked, want) {
			t.Errorf("the decider was asked %q, without %q", asked, want)
		}
	}
	if _, err := sources.Build(ctx, "", "", "app", "1", time.Time{}, false); err == nil || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("without a decider: %v, want a fault", err)
	}

	// A file whose repository went after the run was read.
	gone := bundleSources{query: newBundleQueries(w.st, nil, Settings{}).query}
	if _, err := gone.stored(ctx, []model.Item{{RepoKey: "nowhere", Name: "f"}}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a file of a repository that is gone: %v", err)
	}
}

// fakeLeads answers LeadFile from a map keyed "<repository>:<name>/<version>".
type fakeLeads struct {
	leads map[string]artifactsapi.LeadFile
	errs  map[string]error
}

func (f fakeLeads) LeadFile(_ context.Context, repository, name, version string) (artifactsapi.LeadFile, error) {
	key := repository + ":" + name + "/" + version
	if err := f.errs[key]; err != nil {
		return artifactsapi.LeadFile{}, err
	}
	lead, ok := f.leads[key]
	if !ok {
		return artifactsapi.LeadFile{}, fmt.Errorf("package %s: %w", key, kernel.ErrNotFound)
	}
	return lead, nil
}

// fakeIndex answers the three reads a package source makes: the versions
// of a file by "<repository>/<path>", and the files of a version by
// "<package>@<version>", one to a page.
type fakeIndex struct {
	artifactsapi.PackageIndex
	versions                        map[string][]artifactsapi.IndexVersion
	files                           map[string][]string
	ofFileErr, versionErr, filesErr error
	// refreshed lists the versions Version was asked for.
	refreshed *[]string
}

func (f fakeIndex) VersionsOfFile(_ context.Context, repository, path string) ([]artifactsapi.IndexVersion, error) {
	return f.versions[repository+"/"+path], f.ofFileErr
}

func (f fakeIndex) Version(_ context.Context, v artifactsapi.IndexVersion, _ int) (artifactsapi.IndexVersion, error) {
	if f.versionErr != nil {
		return artifactsapi.IndexVersion{}, f.versionErr
	}
	*f.refreshed = append(*f.refreshed, v.Version)
	v.MutationRevision = "current"
	return v, nil
}

func (f fakeIndex) Files(
	_ context.Context, v artifactsapi.IndexVersion, _ map[string][]string, page kernel.Page,
) ([]artifactsapi.IndexFile, string, error) {
	if f.filesErr != nil {
		return nil, "", f.filesErr
	}
	if v.MutationRevision != "current" {
		return nil, "", errors.New("the version was not refreshed")
	}
	paths := f.files[v.Package.Name+"@"+v.Version]
	at := 0
	if page.After != "" {
		at = slices.Index(paths, page.After) + 1
	}
	if at >= len(paths) {
		return nil, "", nil
	}
	next := ""
	if at+1 < len(paths) {
		next = paths[at]
	}
	return []artifactsapi.IndexFile{{Version: v, Path: paths[at]}}, next, nil
}

// TestUnitBundleSourcesPackage: a package source is the files the package
// index links to the version its lead file belongs to: the version with
// the requested spelling when the file has several, else the first, read
// to the last page, under the name and version the index spells them by.
// A lead file of no indexed version is the package alone. A wrong package
// type names the repository's; a type without a lead file is invalid; a
// package that is not found, and one with a file the caller may not read,
// are not found; a lead in a remote repository comes alone with the
// remote's class, for the caller to refuse by name.
func TestUnitBundleSourcesPackage(t *testing.T) {
	w := newSourcesWorld(t,
		repo.Config{Key: "npm-local", Class: repo.Local, PackageType: repo.NPM},
		repo.Config{Key: "npm-remote", Class: repo.Remote, PackageType: repo.NPM, URL: "https://up.example"},
	)
	ctx := t.Context()
	// Put as rows: the package index is a fake here, and a deploy would ask
	// the npm format to read each file as a package.
	for _, p := range []string{"lib/-/lib-1.0.0.tgz", "lib/-/lib-1.0.0.sig", ".npm/lib/extra.json", "solo/-/solo-2.0.0.tgz", "hole/-/hole-1.0.0.tgz"} {
		if _, err := w.st.Items().Put(ctx, model.Item{
			RepoKey: "npm-local", Name: p, Size: int64(len(p)), Actual: kernel.Checksums{SHA256: sha256Hex(p)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.st.Items().Put(ctx, model.Item{
		RepoKey: "npm-remote", Cached: true, Path: "up/-", Name: "up-3.0.0.tgz", Size: 2, Actual: kernel.Checksums{SHA256: strings.Repeat("c", 64)},
	}); err != nil {
		t.Fatal(err)
	}
	lead := func(repository, path string) artifactsapi.LeadFile {
		return artifactsapi.LeadFile{Repository: repository, PackageType: repo.NPM, Path: path}
	}
	version := func(name, v string) artifactsapi.IndexVersion {
		return artifactsapi.IndexVersion{Package: artifactsapi.IndexPackage{Name: name}, Version: v}
	}
	var refreshed []string
	leads := fakeLeads{
		leads: map[string]artifactsapi.LeadFile{
			"npm-virtual:Lib/1.0.0":  lead("npm-local", "lib/-/lib-1.0.0.tgz"),
			"npm-virtual:Lib/1.0":    lead("npm-local", "lib/-/lib-1.0.0.tgz"),
			"npm-local:solo/2.0.0":   lead("npm-local", "solo/-/solo-2.0.0.tgz"),
			"npm-local:hole/1.0.0":   lead("npm-local", "hole/-/hole-1.0.0.tgz"),
			"npm-remote:up/3.0.0":    lead("npm-remote", "up/-/up-3.0.0.tgz"),
			"npm-remote:lost/3.0.0":  lead("npm-remote", "lost/-/lost-3.0.0.tgz"),
			"npm-local:orphan/1.0.0": lead("gone-local", "orphan/-/orphan-1.0.0.tgz"),
		},
		errs: map[string]error{"generic-local:lib/1.0.0": artifactsapi.ErrNoLeadFile, "npm-local:broken/1.0.0": errStoreFault},
	}
	index := fakeIndex{
		versions: map[string][]artifactsapi.IndexVersion{
			"npm-local/lib/-/lib-1.0.0.tgz":   {version("lib", "1.0.0-other"), version("lib", "1.0.0")},
			"npm-local/hole/-/hole-1.0.0.tgz": {version("hole", "1.0.0")},
		},
		files: map[string][]string{
			"lib@1.0.0":       {"lib/-/lib-1.0.0.tgz", "lib/-/lib-1.0.0.sig", ".npm/lib/extra.json"},
			"lib@1.0.0-other": {"lib/-/lib-1.0.0.tgz"},
			"hole@1.0.0":      {"hole/-/hole-1.0.0.tgz", "hole/-/gone.sig"},
		},
		refreshed: &refreshed,
	}
	sources := bundleSources{query: newBundleQueries(w.st, nil, Settings{}).query, store: w.st, leads: leads, index: index}
	admin := asAdmin(ctx)

	got, err := sources.Package(admin, "npm-virtual", "npm", "Lib", "1.0.0")
	if err != nil || got.Name != "lib" || got.Version != "1.0.0" ||
		!slices.Equal(sourcePaths(got.Files), []string{"npm-local/lib/-/lib-1.0.0.tgz", "npm-local/lib/-/lib-1.0.0.sig", "npm-local/.npm/lib/extra.json"}) {
		t.Fatalf("Package = %+v, %v", got, err)
	}
	if f := got.Files[0]; f.PackageType != repo.NPM || f.Class != repo.Local || f.Checksums.SHA256 == "" {
		t.Fatalf("the package's file is %+v", f)
	}
	// The requested spelling is no version of the file: the first is taken.
	got, err = sources.Package(admin, "npm-virtual", "NPM", "Lib", "1.0")
	if err != nil || got.Version != "1.0.0-other" || !slices.Equal(sourcePaths(got.Files), []string{"npm-local/lib/-/lib-1.0.0.tgz"}) {
		t.Fatalf("Package by a spelling the index lacks = %+v, %v", got, err)
	}
	if !slices.Equal(refreshed, []string{"1.0.0", "1.0.0-other"}) {
		t.Fatalf("the versions refreshed are %q", refreshed)
	}
	got, err = sources.Package(admin, "npm-local", "npm", "solo", "2.0.0")
	if err != nil || got.Name != "solo" || got.Version != "2.0.0" || !slices.Equal(sourcePaths(got.Files), []string{"npm-local/solo/-/solo-2.0.0.tgz"}) {
		t.Fatalf("Package of a lead file without a version = %+v, %v", got, err)
	}
	got, err = sources.Package(admin, "npm-remote", "npm", "up", "3.0.0")
	if err != nil || len(got.Files) != 1 || got.Files[0].Class != repo.Remote || got.Files[0].Repository != "npm-remote-cache" ||
		got.Files[0].Path != "up/-/up-3.0.0.tgz" {
		t.Fatalf("Package of a remote repository = %+v, %v", got, err)
	}

	var wrongType *artifactsapi.PackageTypeError
	_, err = sources.Package(admin, "npm-local", "maven", "solo", "2.0.0")
	if !errors.As(err, &wrongType) || wrongType.Type != repo.NPM || !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("the wrong package type: %v", err)
	}
	_, err = sources.Package(admin, "generic-local", "generic", "lib", "1.0.0")
	if !errors.Is(err, artifactsapi.ErrNoLeadFile) || !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a type without a lead file: %v", err)
	}
	onlyTarballs := asUser(ctx, func(_ accessapi.ResourceType, _ accessapi.Repo, p string) bool {
		return p == "" || strings.HasSuffix(p, ".tgz")
	})
	for name, c := range map[string]struct {
		caller                    context.Context
		repository, name, version string
	}{
		"an unknown package":                   {admin, "npm-local", "lib", "9.9.9"},
		"a linked file that is gone":           {admin, "npm-local", "hole", "1.0.0"},
		"a linked file the caller cannot read": {onlyTarballs, "npm-virtual", "Lib", "1.0.0"},
		"a lead whose repository is gone":      {admin, "npm-local", "orphan", "1.0.0"},
		"a cached lead that is gone":           {admin, "npm-remote", "lost", "3.0.0"},
	} {
		if _, err := sources.Package(c.caller, c.repository, "npm", c.name, c.version); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %v, want not found", name, err)
		}
	}
	if _, err := sources.Package(admin, "npm-local", "npm", "broken", "1.0.0"); !errors.Is(err, errStoreFault) {
		t.Errorf("a lead read that fails: %v", err)
	}
	for name, broken := range map[string]fakeIndex{
		"the versions of the file": {ofFileErr: errStoreFault},
		"the version":              {versions: index.versions, versionErr: errStoreFault},
		"the files":                {versions: index.versions, filesErr: errStoreFault, refreshed: &refreshed},
	} {
		s := sources
		s.index = broken
		if _, err := s.Package(admin, "npm-virtual", "npm", "Lib", "1.0.0"); !errors.Is(err, errStoreFault) || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("with %s failing: %v", name, err)
		}
	}
}

var errStoreFault = errors.New("the store is unavailable")

// TestUnitBundleSourcesManifestFiles: the files of a manifest are what the
// registry links to it, each read as the caller. A layer that is gone and
// one the caller may not read are the same missing file; a file that is no
// manifest has none; a manifest or repository that went is an error.
func TestUnitBundleSourcesManifestFiles(t *testing.T) {
	w := newSourcesWorld(t,
		repo.Config{Key: "oci-local", Class: repo.Local, PackageType: repo.OCI},
		repo.Config{Key: "libs", Class: repo.Local, PackageType: repo.Generic},
	)
	ctx := t.Context()
	const config, layer = `{"architecture":"amd64","os":"linux"}`, "layer a"
	descriptor := func(mediaType, content string) string {
		return fmt.Sprintf(`{"mediaType":%q,"digest":"sha256:%s","size":%d}`, mediaType, sha256Hex(content), len(content))
	}
	body := `{"schemaVersion":2,"config":` + descriptor("application/vnd.oci.image.config.v1+json", config) +
		`,"layers":[` + descriptor("application/vnd.oci.image.layer.v1.tar+gzip", layer) + `]}`
	configPath, layerPath := "img/1/sha256__"+sha256Hex(config), "img/1/sha256__"+sha256Hex(layer)
	w.deploy("oci-local", configPath, config, nil)
	w.deploy("oci-local", layerPath, layer, nil)
	w.deploy("oci-local", "img/1/manifest.json", body, nil)
	w.deploy("libs", "img/1/manifest.json", body, nil)
	sources := w.m.API().BundleSources
	admin := asAdmin(ctx)

	manifest, err := sources.File(admin, "oci-local", "img/1/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if is, docker := manifest.IsManifest(); !is || docker {
		t.Fatalf("the deployed manifest reads as manifest %v, Docker %v", is, docker)
	}
	got, err := sources.ManifestFiles(admin, manifest)
	if err != nil || !slices.Equal(sourcePaths(got), []string{"oci-local/" + configPath, "oci-local/" + layerPath}) {
		t.Fatalf("ManifestFiles = %q, %v", sourcePaths(got), err)
	}
	if got[1].Checksums.SHA256 != sha256Hex(layer) || got[1].Class != repo.Local || got[1].PackageType != repo.OCI {
		t.Fatalf("the layer is %+v", got[1])
	}

	plain, err := sources.File(admin, "libs", "img/1/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]artifactsapi.BundleSource{"a manifest of a generic repository": plain, "a layer": got[1]} {
		if linked, err := sources.ManifestFiles(admin, f); err != nil || linked != nil {
			t.Errorf("%s links %q, %v", name, sourcePaths(linked), err)
		}
	}

	wantMissing := func(step string, caller context.Context) {
		t.Helper()
		_, err := sources.ManifestFiles(caller, manifest)
		var missing *artifactsapi.MissingLinkedFileError
		if !errors.As(err, &missing) || missing.Repository != "oci-local" || missing.Path != layerPath {
			t.Errorf("%s: %v, want %s missing", step, err, layerPath)
		}
	}
	wantMissing("a layer the caller may not read", asUser(ctx, func(_ accessapi.ResourceType, _ accessapi.Repo, p string) bool {
		return p != layerPath
	}))
	if _, err := sources.ManifestFiles(ctx, manifest); err == nil || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("without a caller: %v, want a refusal that is no missing file", err)
	}
	w.drop("oci-local", layerPath)
	wantMissing("a layer that is gone", admin)

	absent := manifest
	absent.Path = "img/9/manifest.json"
	if _, err := sources.ManifestFiles(admin, absent); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a manifest that is gone: %v", err)
	}
	absent.Repository = "nowhere"
	if _, err := sources.ManifestFiles(admin, absent); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a manifest of a repository that is gone: %v", err)
	}
	// The registry cannot read a manifest whose content is not stored.
	if _, err := w.st.Items().Put(ctx, model.Item{
		RepoKey: "oci-local", Path: "img/8", Name: "manifest.json", Size: 2, Actual: kernel.Checksums{SHA256: sha256Hex("never stored")},
	}); err != nil {
		t.Fatal(err)
	}
	absent.Repository, absent.Path = "oci-local", "img/8/manifest.json"
	if _, err := sources.ManifestFiles(admin, absent); err == nil {
		t.Error("a manifest without content linked files")
	}
}
