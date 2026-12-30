package leadfile_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/leadfile"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var errDown = errors.New("down")

// reader is a decider that may read every path but those in denied, each a
// repository, or a repository and path.
type reader struct {
	accessapi.Decider
	denied []string
}

func (d reader) Allows(_ accessapi.ResourceType, r accessapi.Repo, path string, _ accessapi.Actions) bool {
	for _, p := range d.denied {
		if p == r.Key || p == r.Key+":"+path {
			return false
		}
	}
	return true
}

func (d reader) AllowsFolder(rt accessapi.ResourceType, r accessapi.Repo, _ string, want accessapi.Actions) bool {
	return d.Allows(rt, r, "", want)
}

// index answers Files with one file a page, by repository.
type index struct {
	api.PackageIndex
	files map[string][]api.IndexFile
	err   error
}

func (x index) Files(
	_ context.Context, v api.IndexVersion, _ map[string][]string, p kernel.Page,
) ([]api.IndexFile, string, error) {
	if x.err != nil {
		return nil, "", x.err
	}
	files := x.files[v.Package.Repository.Key]
	at, _ := strconv.Atoi(p.After)
	if at >= len(files) {
		return nil, "", nil
	}
	next := ""
	if at+1 < len(files) {
		next = strconv.Itoa(at + 1)
	}
	return files[at : at+1], next, nil
}

// finder is a format whose lead is the file <name>/<version>.bin.
type finder struct{ format.Handler }

func (finder) FindLead(ctx context.Context, q format.LeadQuery) (string, error) {
	return q.File(ctx, q.Name+"/"+q.Version+".bin")
}

// store wraps the in-memory store's repositories and packages.
type store struct {
	*inmem.Store
	repos    port.RepoStore
	packages port.PackageStore
}

func (s store) Repos() port.RepoStore       { return s.repos }
func (s store) Packages() port.PackageStore { return s.packages }

// barePages is a repository store without the bounded index reader.
type barePages struct{ port.RepoStore }

// brokenPages is one whose bounded index reader fails.
type brokenPages struct {
	port.RepoStore
	port.RepositoryIndexPages
}

func (brokenPages) IndexRepository(context.Context, string) (api.IndexRepository, error) {
	return api.IndexRepository{}, errDown
}

// brokenRepos fails to read the repository broken.
type brokenRepos struct {
	port.RepoStore
	broken string
}

func (r brokenRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if key == r.broken {
		return repo.Config{}, errDown
	}
	return r.RepoStore.Get(ctx, key)
}

type brokenPackages struct {
	port.PackageStore
	find bool
}

func (p brokenPackages) Find(ctx context.Context, key, name string) (model.Package, error) {
	if p.find {
		return model.Package{}, errDown
	}
	return p.PackageStore.Find(ctx, key, name)
}

func (brokenPackages) Version(context.Context, int64, string) (model.PackageVersion, error) {
	return model.PackageVersion{}, errDown
}

func kinds(p repo.PackageType) format.LeadKind {
	switch p {
	case repo.NPM, repo.Maven, repo.Gradle:
		return format.LeadIndexed
	case repo.Generic, repo.Cargo:
		return format.LeadFound
	case repo.Ivy, repo.VCS:
		return format.LeadUnsupported
	}
	return format.LeadNone
}

// names has npm take a capital for its small letter.
func names(p repo.PackageType, name string) string {
	if p == repo.NPM {
		return strings.ToLower(name)
	}
	return name
}

// formats has a LeadFinder for generic and none for cargo.
func formats(p repo.PackageType) format.Handler {
	if p == repo.Generic {
		return finder{}
	}
	return nil
}

func lead(path string, single bool, rank int64, tie string) api.IndexFile {
	return api.IndexFile{Path: path, Lead: &api.IndexLead{Found: true, Single: single, Rank: rank, TieBreak: tie}}
}

type world struct {
	t  *testing.T
	db *inmem.Store
	r  leadfile.Resolver
	x  index
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, db: inmem.New(), x: index{files: map[string][]api.IndexFile{}}}
	for _, c := range []repo.Config{
		{Key: "npm-a", Class: repo.Local, PackageType: repo.NPM},
		{Key: "npm-b", Class: repo.Local, PackageType: repo.NPM},
		{Key: "npm-far", Class: repo.Remote, PackageType: repo.NPM, URL: "http://upstream.invalid"},
		{Key: "files", Class: repo.Local, PackageType: repo.Generic},
		{Key: "crates", Class: repo.Local, PackageType: repo.Cargo},
		{Key: "ivy-a", Class: repo.Local, PackageType: repo.Ivy},
		{Key: "gradle-a", Class: repo.Local, PackageType: repo.Gradle},
		{Key: "helm-a", Class: repo.Local, PackageType: repo.Helm},
		{Key: "npm-all", Class: repo.Virtual, PackageType: repo.NPM, Repositories: []string{"npm-a", "npm-b", "npm-far"}},
		{Key: "mvn-all", Class: repo.Virtual, PackageType: repo.Maven, Repositories: []string{"ivy-a", "gradle-a"}},
		{Key: "any-all", Class: repo.Virtual, PackageType: repo.Generic, Repositories: []string{"npm-a", "files"}},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	w.r = leadfile.Resolver{Store: w.db, Index: w.x, Formats: formats, Kinds: kinds, Names: names}
	return w
}

// version indexes app 1.0 in a repository with the files given.
func (w *world) version(key string, files ...api.IndexFile) {
	w.t.Helper()
	ctx := w.t.Context()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	p, err := w.db.Packages().Ensure(ctx, model.Package{RepoKey: key, Name: "app", Type: repo.NPM, Created: at})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.db.Packages().PutVersion(ctx, model.PackageVersion{PackageID: p.ID, Version: "1.0", Created: at}); err != nil {
		w.t.Fatal(err)
	}
	w.x.files[key] = files
}

func (w *world) file(key, dir, name string) {
	w.t.Helper()
	if _, err := w.db.Items().Put(w.t.Context(), model.Item{RepoKey: key, Path: dir, Name: name}); err != nil {
		w.t.Fatal(err)
	}
}

// ask returns the lead of app 1.0 as "<repo>:<path>", for a caller who may
// not read denied.
func (w *world) ask(r leadfile.Resolver, repository string, denied ...string) (string, error) {
	w.t.Helper()
	ctx := kernel.WithPrincipal(w.t.Context(), kernel.Principal{Name: "reader"})
	ctx = accessapi.WithDecider(ctx, reader{denied: denied})
	l, err := r.LeadFile(ctx, repository, "app", "1.0")
	if err != nil {
		if l != (api.LeadFile{}) {
			w.t.Errorf("%s: an error came with %+v", repository, l)
		}
		return "", err
	}
	return l.Repository + ":" + l.Path, nil
}

// TestUnitLeadFileReducesToOne: one lead of a version stands for it,
// whatever order the index lists them in: of a type that cleans up by one
// lead, cleanup's own; of a type with several, the bytewise smallest path.
func TestUnitLeadFileReducesToOne(t *testing.T) {
	for name, tc := range map[string]struct {
		files []api.IndexFile
		want  string
	}{
		"rank":      {[]api.IndexFile{lead("a", true, 1, "a"), lead("b", true, 2, "b"), lead("c", true, 1, "c")}, "npm-a:b"},
		"tie break": {[]api.IndexFile{lead("a", true, 1, "a"), lead("c", true, 1, "c"), lead("b", true, 1, "b")}, "npm-a:c"},
		"several":   {[]api.IndexFile{lead("b", false, 9, "z"), lead("B", false, 0, ""), lead("a", false, 5, "y")}, "npm-a:B"},
		"others passed over": {[]api.IndexFile{
			{Path: "0"}, {Path: "1", Lead: &api.IndexLead{}}, lead("2", false, 0, ""),
		}, "npm-a:2"},
	} {
		w := newWorld(t)
		w.version("npm-a", tc.files...)
		if got, err := w.ask(w.r, "npm-a"); err != nil || got != tc.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

// TestUnitLeadFileRepositories: which repositories are looked in, in what
// order, and what the caller's permissions leave of them.
func TestUnitLeadFileRepositories(t *testing.T) {
	w := newWorld(t)
	w.version("npm-a", lead("a.tgz", true, 0, ""))
	w.version("npm-b", lead("b.tgz", true, 0, ""), lead("b2.tgz", true, 1, ""))
	w.version("npm-far", lead(".evidence/far.json", false, 0, ""), lead("far.tgz", false, 0, ""))
	w.version("ivy-a", lead("ivy.xml", true, 0, ""))
	w.version("gradle-a", lead("app.pom", true, 0, ""))
	w.file("files", "app", "1.0.bin")
	for _, tc := range []struct {
		repository, want string
		denied           []string
	}{
		{"npm-a", "npm-a:a.tgz", nil},
		{"npm-a", "", []string{"npm-a"}},
		{"npm-a", "", []string{"npm-a:a.tgz"}},
		// The lead cleanup would take is not readable; the next one is.
		{"npm-b", "npm-b:b.tgz", []string{"npm-b:b2.tgz"}},
		// A remote's cache has the server's evidence folder too, which
		// holds no lead (P23 LIFE-01b).
		{"npm-far", "npm-far:far.tgz", nil},
		{"npm-far-cache", "npm-far:far.tgz", nil},
		{"npm-a-cache", "", nil},
		{"nowhere", "", nil},
		{"npm-all", "npm-a:a.tgz", nil},
		{"npm-all", "npm-b:b2.tgz", []string{"npm-a"}},
		{"npm-all", "npm-far:far.tgz", []string{"npm-a:a.tgz", "npm-b"}},
		{"npm-all", "", []string{"npm-a", "npm-b", "npm-far"}},
		// The Maven group shares a format; ivy, of the group, has no lead.
		{"mvn-all", "gradle-a:app.pom", nil},
		// An npm member's package is not a generic repository's.
		{"any-all", "files:app/1.0.bin", nil},
		{"files", "files:app/1.0.bin", nil},
		{"files", "", []string{"files:app/1.0.bin"}},
		// A type nobody classified.
		{"helm-a", "", nil},
	} {
		got, err := w.ask(w.r, tc.repository, tc.denied...)
		if got != tc.want || (tc.want == "") != errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s without %v: %q, %v; want %q", tc.repository, tc.denied, got, err, tc.want)
		}
	}
	if _, err := w.ask(w.r, "ivy-a"); !errors.Is(err, api.ErrNoLeadFile) {
		t.Errorf("a type without a lead file: %v", err)
	}
}

// TestUnitLeadFileTakesNoEvidenceFile: an evidence file the server stored in
// a local repository is never the lead of a package.
func TestUnitLeadFileTakesNoEvidenceFile(t *testing.T) {
	w := newWorld(t)
	w.version("npm-a", lead(".evidence/a.json", false, 0, ""), lead("z.tgz", false, 0, ""))
	if got, err := w.ask(w.r, "npm-a"); err != nil || got != "npm-a:z.tgz" {
		t.Errorf("%q, %v", got, err)
	}
}

// TestUnitLeadFileFaults: a caller nobody authorised and a store that fails
// are errors of their own, never a missing package.
func TestUnitLeadFileFaults(t *testing.T) {
	w := newWorld(t)
	w.version("npm-a", lead("a.tgz", true, 0, ""))
	with := func(repos port.RepoStore, packages port.PackageStore) leadfile.Resolver {
		r := w.r
		r.Store = store{Store: w.db, repos: repos, packages: packages}
		return r
	}
	repos, packages := w.db.Repos(), w.db.Packages()
	pages, ok := repos.(port.RepositoryIndexPages)
	if !ok {
		t.Fatalf("%T has no bounded index reader", repos)
	}
	brokenIndex := w.r
	brokenIndex.Index = index{err: errDown}
	for name, tc := range map[string]struct {
		r          leadfile.Resolver
		repository string
		want       error
	}{
		"repository": {with(brokenRepos{repos, "npm-a"}, packages), "npm-a", errDown},
		"member":     {with(brokenRepos{repos, "npm-b"}, packages), "npm-all", errDown},
		"package":    {with(repos, brokenPackages{packages, true}), "npm-a", errDown},
		"version":    {with(repos, brokenPackages{packages, false}), "npm-a", errDown},
		"no pages":   {with(barePages{repos}, packages), "npm-a", kernel.ErrStore},
		"pages":      {with(brokenPages{repos, pages}, packages), "npm-a", errDown},
		"files":      {brokenIndex, "npm-a", errDown},
	} {
		if got, err := w.ask(tc.r, tc.repository); !errors.Is(err, tc.want) || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %q, %v; want %v", name, got, err, tc.want)
		}
	}
	if _, err := w.ask(w.r, "crates"); err == nil || !strings.Contains(err.Error(), "no lead finder") {
		t.Errorf("a format without a finder: %v", err)
	}
	if _, err := w.r.LeadFile(t.Context(), "npm-a", "app", "1.0"); err == nil || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a context without a decider: %v", err)
	}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	ctx = accessapi.WithDecider(ctx, reader{})
	for _, q := range [][3]string{{"npm-a\x00", "app", "1.0"}, {"npm-a", "a\x00pp", "1.0"}, {"npm-a", "app", "1.0\x00"}} {
		if _, err := w.r.LeadFile(ctx, q[0], q[1], q[2]); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%q: %v", q, err)
		}
	}
}

// TestUnitLeadFileSpelling: a name is looked for as its type's index keeps
// it, by the member's own type.
func TestUnitLeadFileSpelling(t *testing.T) {
	w := newWorld(t)
	w.version("npm-a", lead("a.tgz", true, 0, ""))
	w.version("gradle-a", lead("app.pom", true, 0, ""))
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	ctx = accessapi.WithDecider(ctx, reader{})
	if l, err := w.r.LeadFile(ctx, "npm-all", "APP", "1.0"); err != nil || l.Path != "a.tgz" {
		t.Errorf("a type that ignores case: %+v, %v", l, err)
	}
	if l, err := w.r.LeadFile(ctx, "gradle-a", "APP", "1.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a type that regards case: %+v, %v", l, err)
	}
}
