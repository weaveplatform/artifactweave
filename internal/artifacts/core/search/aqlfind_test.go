package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// bundleWorld is an in-memory store with three repositories: libs, whose
// excludes pattern hides secret/**, other, and the remote up with one cached
// file. libs/a is a folder; libs/a/one.txt carries two properties.
func bundleWorld(t *testing.T) *inmem.Store {
	t.Helper()
	ctx := t.Context()
	st := inmem.New()
	for _, c := range []repo.Config{
		{Key: "libs", Class: repo.Local, PackageType: "generic", ExcludesPattern: new("secret/**")},
		{Key: "other", Class: repo.Local, PackageType: "generic"},
		{Key: "up", Class: repo.Remote, PackageType: "generic", URL: "https://up.example"},
	} {
		if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	put := func(it model.Item) model.Item {
		t.Helper()
		out, err := st.Items().Put(ctx, it)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	put(model.Item{RepoKey: "libs", Name: "a", Folder: true})
	one := put(model.Item{RepoKey: "libs", Name: "a/one.txt", Size: 3, Actual: sums("1")})
	if err := st.Items().SetProperties(ctx, one.ID,
		model.Properties{"k": {"v"}, "multi": {"x", "y"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	put(model.Item{RepoKey: "libs", Name: "a/two.txt", Size: 4, Actual: sums("2")})
	put(model.Item{RepoKey: "libs", Name: "secret/s.txt", Size: 5, Actual: sums("3")})
	put(model.Item{RepoKey: "other", Name: "o.txt", Size: 6, Actual: sums("4")})
	put(model.Item{RepoKey: "up", Cached: true, Name: "c.txt", Size: 7, Actual: sums("5")})
	return st
}

func sums(d string) kernel.Checksums {
	return kernel.Checksums{
		SHA256: strings.Repeat(d, 64), SHA1: strings.Repeat(d, 40), MD5: strings.Repeat(d, 32),
	}
}

func as(ctx context.Context, p kernel.Principal, d accessapi.Decider) context.Context {
	return accessapi.WithCaller(ctx, p, d)
}

var adminCaller = kernel.Principal{Name: "admin", Admin: true}

// onlyLibs reads libs and the remote, never other.
func onlyLibs() *accessapitest.Decider {
	allow := func(_ accessapi.ResourceType, r accessapi.Repo, _ string, want accessapi.Actions) bool {
		return r.Key != "other" && want == accessapi.ActionRead
	}
	return &accessapitest.Decider{AllowsFunc: allow, AllowsFolderFunc: allow}
}

func paths(hits []aql.Hit) []string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.Item.ReportedRepoKey()+"/"+h.Item.FullPath())
	}
	return out
}

// An administrator gets every file of a type-any query, folders dropped,
// ordered by repository and path, with every property although the query
// includes none, and with the checksums and size.
func TestUnitBundleQueryAdmin(t *testing.T) {
	st := bundleWorld(t)
	b := BundleQuery{Store: st}
	hits, err := b.Files(as(t.Context(), adminCaller, &accessapitest.Decider{Admin: true}),
		`items.find({"type":"any"}).sort({"$desc":["name"]})`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"libs/a/one.txt", "libs/a/two.txt", "libs/secret/s.txt", "other/o.txt", "up-cache/c.txt"}
	if got := paths(hits); !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
	one := hits[0]
	if !slices.Equal(one.Properties["multi"], []string{"x", "y"}) || !slices.Equal(one.Properties["k"], []string{"v"}) {
		t.Errorf("properties %v", one.Properties)
	}
	if one.Item.Actual != sums("1") || one.Item.Size != 3 {
		t.Errorf("item %+v", one.Item)
	}
}

// A non-administrator gets only what they may read that the patterns
// accept, and the restricted fields are refused with the endpoint's text.
func TestUnitBundleQueryNonAdmin(t *testing.T) {
	st := bundleWorld(t)
	ctx := as(t.Context(), kernel.Principal{Name: "dev"}, onlyLibs())
	b := BundleQuery{Store: st, ScanFactor: 3}
	hits, err := b.Files(ctx, `items.find()`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := paths(hits), []string{"libs/a/one.txt", "libs/a/two.txt", "up-cache/c.txt"}; !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
	// The scan factor reads ahead past rows the caller may not read, and
	// the query's own limit then applies.
	hits, err = b.Files(ctx, `items.find().sort({"$asc":["repo","name"]}).limit(1)`)
	if err != nil || !slices.Equal(paths(hits), []string{"libs/a/one.txt"}) {
		t.Fatalf("limited %v, %v", paths(hits), err)
	}
	_, err = b.Files(ctx, `items.find().include("name")`)
	if !errors.Is(err, kernel.ErrInvalid) || !errors.Is(err, aql.ErrRestricted) ||
		err.Error() != "aql: restricted: non-admin queries must include repo, path and name" {
		t.Fatalf("restricted: %v", err)
	}
}

// Every form but a plain items.find is refused as invalid, with the
// parser's message for malformed AQL; an anonymous or missing caller is
// forbidden.
func TestUnitBundleQueryRefused(t *testing.T) {
	b := BundleQuery{Store: bundleWorld(t)}
	ctx := as(t.Context(), adminCaller, &accessapitest.Decider{Admin: true})
	for query, msg := range map[string]string{
		`builds.find()`: "release bundle queries must be items.find queries, not builds.find",
		`build.promotions.find()`: "release bundle queries must be items.find queries, " +
			"not build.promotions.find",
		`items.delete()`: "release bundle queries must be items.find queries, not items.delete",
		`properties.update({"item.repo":"libs"}).keys("a").newValue("v")`: "release bundle queries must be " +
			"items.find queries, not properties.update",
		`items.find().transitive()`: "release bundle queries cannot be transitive",
		`items.find().include("repo","path","name","artifact.module.build.name")`: "release bundle " +
			"queries cannot include fields of other domains",
	} {
		if _, err := b.Files(ctx, query); !errors.Is(err, kernel.ErrInvalid) || err.Error() != msg {
			t.Errorf("%s: %v, want %q", query, err, msg)
		}
	}
	// Release rows are not read for a bundle: the parse error an items
	// query naming them had before #2090.
	_, err := b.Files(ctx, `items.find({"release_artifact.release.name":"app"})`)
	if want := `aql: unsupported: field "release_artifact.release.name" (a domain items do not relate to)`; !errors.Is(err, kernel.ErrInvalid) || err.Error() != want {
		t.Errorf("release criteria: %v, want %q", err, want)
	}
	// From the item a build path reaches, the unknown field it was before
	// #2142.
	_, err = b.Files(ctx, `items.find({"artifact.item.release_artifact.path":"a"})`)
	if want := `aql: syntax error at offset 12: unknown field "artifact.item.release_artifact.path"`; !errors.Is(err, kernel.ErrInvalid) || err.Error() != want {
		t.Errorf("build path release criteria: %v, want %q", err, want)
	}
	_, err = b.Files(ctx, `items.find(`)
	_, parse := aql.Parse(`items.find(`)
	if !errors.Is(err, kernel.ErrInvalid) || err.Error() != parse.Error() {
		t.Errorf("malformed: %v, want %v", err, parse)
	}
	_, err = b.Files(ctx, "items.find("+strings.Repeat(" ", aql.MaxLength)+")")
	if !errors.Is(err, aql.ErrTooLong) || err.Error() != aql.ErrTooLong.Error() {
		t.Errorf("too long: %v", err)
	}
	for _, c := range []context.Context{
		t.Context(),
		kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "anonymous", Anonymous: true}),
	} {
		if _, err := b.Files(c, `items.find()`); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("unauthenticated: %v", err)
		}
	}
}

// A query that selects more than the cap fails rather than being trimmed.
func TestUnitBundleQueryCap(t *testing.T) {
	b := BundleQuery{Store: bundleWorld(t), MaxResults: 4}
	ctx := as(t.Context(), adminCaller, &accessapitest.Decider{Admin: true})
	_, err := b.Files(ctx, `items.find()`)
	if !errors.Is(err, kernel.ErrInvalid) || err.Error() != "the query selects more than 4 items" {
		t.Fatalf("over the cap: %v", err)
	}
	b.MaxResults = 5
	if hits, err := b.Files(ctx, `items.find()`); err != nil || len(hits) != 5 {
		t.Fatalf("at the cap: %d, %v", len(hits), err)
	}
}

// blockingStore's search waits for its context to end, and its listing or
// search fails with err when that is set.
type blockingStore struct {
	*inmem.Store
	listErr, searchErr error
}

func (s blockingStore) Items() port.ItemStore { return blockingItems{s.Store.Items(), s.searchErr} }

func (s blockingStore) Repos() port.RepoStore {
	if s.listErr != nil {
		return failingRepos{s.Store.Repos(), s.listErr}
	}
	return s.Store.Repos()
}

type blockingItems struct {
	port.ItemStore
	err error
}

func (i blockingItems) Search(ctx context.Context, _ *aql.Query, _ aql.Options) ([]aql.Hit, error) {
	if i.err != nil {
		return nil, i.err
	}
	<-ctx.Done()
	return nil, errors.New("driver: statement cancelled")
}

type failingRepos struct {
	port.RepoStore
	err error
}

func (r failingRepos) List(context.Context, port.RepoFilter) ([]repo.Config, error) {
	return nil, r.err
}

// The AQL timeout cancels the reads with a deadline error, which a caller
// that went away does not get.
func TestUnitBundleQueryTimeout(t *testing.T) {
	b := BundleQuery{Store: blockingStore{Store: bundleWorld(t)}, Timeout: 10 * time.Millisecond}
	ctx := as(t.Context(), adminCaller, &accessapitest.Decider{Admin: true})
	_, err := b.Files(ctx, `items.find()`)
	if !errors.Is(err, context.DeadlineExceeded) ||
		err.Error() != "the query exceeded its timeout of 0.01 seconds: context deadline exceeded" {
		t.Fatalf("timeout: %v", err)
	}
	gone, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(5 * time.Millisecond); cancel() }()
	b.Timeout = time.Hour
	_, err = b.Files(gone, `items.find()`)
	var fe *AQLFindError
	if errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &fe) || fe.Op != OpAQLSearch {
		t.Fatalf("cancelled: %v", err)
	}
}

// Each step's failure is an AQLFindError naming it, and without a decider
// in the context the authorizer evaluates the caller.
func TestUnitAQLFindFailures(t *testing.T) {
	ctx := t.Context()
	st := bundleWorld(t)
	boom := errors.New("boom")
	q := func() *aql.Query {
		q, err := aql.Parse(`items.find()`)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	step := func(err error) string {
		var fe *AQLFindError
		if !errors.As(err, &fe) || !errors.Is(err, boom) || !strings.HasPrefix(fe.Error(), fe.Op+": ") {
			return ""
		}
		return fe.Op
	}
	f := AQLFind{Store: blockingStore{Store: st, listErr: boom}, Principal: adminCaller}
	if _, err := f.Scope(ctx, q()); step(err) != OpAQLRepositories {
		t.Errorf("listing: %v", err)
	}
	f = AQLFind{Store: blockingStore{Store: st, searchErr: boom}, Principal: adminCaller}
	if _, err := f.Find(ctx, ctx, q(), nil); step(err) != OpAQLSearch {
		t.Errorf("search: %v", err)
	}
	dev := kernel.Principal{Name: "dev"}
	f = AQLFind{Store: st, Principal: dev, Authorizer: &accessapitest.Authorizer{
		DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return nil, boom
		},
	}}
	configs, err := f.Scope(ctx, q())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Find(ctx, ctx, q(), configs); step(err) != OpAQLPermissions {
		t.Errorf("permissions: %v", err)
	}
	f.Authorizer = nil
	if _, err := f.Find(ctx, ctx, q(), configs); !errors.Is(err, errNoAuthorizer) {
		t.Errorf("no authorizer: %v", err)
	}
	f.Authorizer = &accessapitest.Authorizer{
		DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return onlyLibs(), nil
		},
	}
	found, err := f.Find(ctx, ctx, q(), configs)
	if err != nil || !slices.Equal(paths(found.Hits), []string{"libs/a/one.txt", "libs/a/two.txt", "up-cache/c.txt"}) {
		t.Errorf("evaluated: %v, %v", paths(found.Hits), err)
	}
	// A failure inside Scope or Find of a bundle query other than the
	// restriction is returned as it is.
	b := BundleQuery{Store: blockingStore{Store: st, listErr: boom}}
	if _, err := b.Files(as(ctx, adminCaller, &accessapitest.Decider{Admin: true}), `items.find()`); step(err) != OpAQLRepositories {
		t.Errorf("bundle listing: %v", err)
	}
}

// The endpoint's find trims at the cap and says so, and leaves an action's
// rows unfiltered for the action to check.
func TestUnitAQLFindTrimsAndLeavesActions(t *testing.T) {
	ctx := as(t.Context(), kernel.Principal{Name: "dev"}, onlyLibs())
	f := AQLFind{Store: bundleWorld(t), Principal: kernel.Principal{Name: "dev"}, MaxResults: 2}
	q, err := aql.Parse(`items.find()`)
	if err != nil {
		t.Fatal(err)
	}
	configs, err := f.Scope(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	found, err := f.Find(ctx, ctx, q, configs)
	if err != nil || !found.Trimmed || len(found.Hits) > 2 || found.Configs == nil {
		t.Fatalf("trimmed %+v, %v", found, err)
	}
	del, err := aql.Parse(`items.delete({"repo":"other"})`)
	if err != nil {
		t.Fatal(err)
	}
	f.MaxResults = 0
	found, err = f.Find(ctx, ctx, del, configs)
	if err != nil || !slices.Equal(paths(found.Hits), []string{"other/o.txt"}) {
		t.Fatalf("action rows %v, %v", paths(found.Hits), err)
	}
}

// ReadableHits asks AllowsFolder for a folder, also checks want when it
// names an action, and drops a row of an unknown repository.
func TestUnitReadableHits(t *testing.T) {
	c := *repo.Defaults(&repo.Config{Key: "libs", Class: repo.Local, PackageType: "generic"})
	configs := map[string]repo.Config{"libs": c}
	d := &accessapitest.Decider{
		AllowsFunc: func(_ accessapi.ResourceType, _ accessapi.Repo, path string, want accessapi.Actions) bool {
			return want == accessapi.ActionRead || path == "del.txt"
		},
		AllowsFolderFunc: func(_ accessapi.ResourceType, _ accessapi.Repo, path string, _ accessapi.Actions) bool {
			return path == "open"
		},
	}
	hits := []aql.Hit{
		{Item: model.Item{RepoKey: "libs", Path: ".", Name: "open", Folder: true}},
		{Item: model.Item{RepoKey: "libs", Path: ".", Name: "shut", Folder: true}},
		{Item: model.Item{RepoKey: "libs", Path: ".", Name: "del.txt"}},
		{Item: model.Item{RepoKey: "libs", Path: ".", Name: "keep.txt"}},
		{Item: model.Item{RepoKey: "gone", Path: ".", Name: "x.txt"}},
	}
	if got := paths(ReadableHits(d, configs, slices.Clone(hits), 0)); !slices.Equal(got,
		[]string{"libs/open", "libs/del.txt", "libs/keep.txt"}) {
		t.Errorf("read %v", got)
	}
	if got := paths(ReadableHits(d, configs, slices.Clone(hits), accessapi.ActionDelete)); !slices.Equal(got,
		[]string{"libs/del.txt"}) {
		t.Errorf("delete %v", got)
	}
}

func TestUnitArchiveReaderPreservesFindWindowAndFileScope(t *testing.T) {
	st := bundleWorld(t)
	read := ArchiveItemReader(st)
	got, err := read(t.Context(), artifactsapi.ArchiveItemQuery{
		AQL: `items.find({"type":"any"}).sort({"$asc":["repo","path","name"]}).offset(1).limit(2)`,
	})
	if err != nil || len(got) != 2 {
		t.Fatalf("query window = %+v, %v; want two stored files", got, err)
	}
	if got[0].Repository != "libs" || got[0].Path != "a/two.txt" || got[0].Parent != "a" ||
		got[0].ID == 0 || got[0].Size != 4 || got[1].Path != "secret/s.txt" {
		t.Fatalf("unexpected selected files: %+v", got)
	}
	// With no window, the four local files are visible. The folder and
	// remote cache are excluded even when the submitted query says any.
	all, err := read(t.Context(), artifactsapi.ArchiveItemQuery{AQL: `items.find({"type":"any"})`})
	if err != nil || len(all) != 4 {
		t.Fatalf("file scope = %+v, %v", all, err)
	}
}

func TestUnitArchiveReaderRejectsQueriesBeforeReadingIndex(t *testing.T) {
	read := ArchiveItemReader(nil)
	for _, query := range []string{
		"items.find(",
		`builds.find({})`,
		`items.delete({"repo":"libs"})`,
		`items.find({"created":{"$before":"100001y"}})`,
	} {
		if got, err := read(t.Context(), artifactsapi.ArchiveItemQuery{AQL: query}); got != nil || !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: got %+v, %v; want invalid", query, got, err)
		}
	}
}

type archiveFailingScope struct{ Store }

func (s archiveFailingScope) Repos() port.RepoStore {
	return archiveFailingRepos{s.Store.Repos()}
}

type archiveFailingRepos struct{ port.RepoStore }

func (archiveFailingRepos) Page(context.Context, port.RepoListing) (port.RepoPage, error) {
	return port.RepoPage{}, kernel.ErrConflict
}

func TestUnitArchiveReaderPreservesScopeAndQueryErrors(t *testing.T) {
	st := bundleWorld(t)
	for name, tc := range map[string]struct {
		store      Store
		want       error
		underlying error
	}{
		"scope_failure":           {archiveFailingScope{st}, kernel.ErrConflict, kernel.ErrConflict},
		"unsupported_index_query": {blockingStore{Store: st, searchErr: aql.ErrUnsupported}, kernel.ErrInvalid, aql.ErrUnsupported},
		"index_read_failure":      {blockingStore{Store: st, searchErr: kernel.ErrStore}, kernel.ErrStore, kernel.ErrStore},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ArchiveItemReader(tc.store)(t.Context(), artifactsapi.ArchiveItemQuery{AQL: "items.find({})"})
			if got != nil || !errors.Is(err, tc.want) || !errors.Is(err, tc.underlying) {
				t.Fatalf("archive reader = %+v, %v; want %v wrapping %v", got, err, tc.want, tc.underlying)
			}
		})
	}
}

// The walker applies the original position before visiting metadata pages. A
// revalidation probe keeps the predicates but addresses the exact path.
func TestUnitArchiveItemReaderWalkWindowAndProbe(t *testing.T) {
	t.Parallel()
	st := bundleWorld(t)
	ctx := t.Context()
	updated := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for n := range 145 {
		_, err := st.Items().Put(ctx, model.Item{
			RepoKey: "libs", Name: fmt.Sprintf("window/%03d.bin", n), Actual: sums("1"), Updated: updated,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	reader := ArchiveItemReader(st)
	criteria := `items.find({"path":"window"}).sort({"$asc":["name"]}).offset(3).limit(133)`
	var visited []string
	rows, err := reader(ctx, artifactsapi.ArchiveItemQuery{
		AQL: criteria,
		Visit: func(it artifactsapi.ArchiveItem) error {
			visited = append(visited, it.Path)
			return nil
		},
	})
	want := make([]string, 133)
	for n := range want {
		want[n] = fmt.Sprintf("window/%03d.bin", n+3)
	}
	if err != nil || len(rows) != 0 || !slices.Equal(visited, want) {
		t.Fatalf("walk returned %d rows and visited %v: %v", len(rows), visited, err)
	}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"window/140.bin", true},
		{"a/one.txt", false},
	} {
		rows, err := reader(ctx, artifactsapi.ArchiveItemQuery{
			AQL: criteria, Probe: &artifactsapi.ArchiveItem{Repository: "libs", Path: tc.path},
		})
		if err != nil || (len(rows) == 1) != tc.want {
			t.Fatalf("probe %s = %+v, %v", tc.path, rows, err)
		}
		if tc.want && (rows[0].Path != tc.path || rows[0].SHA256 != sums("1").SHA256 || !rows[0].Updated.Equal(updated)) {
			t.Fatalf("probe lost item identity: %+v", rows[0])
		}
	}
}

func TestUnitArchiveItemReaderLiteralProbeAndVisitFailure(t *testing.T) {
	st := bundleWorld(t)
	ctx := t.Context()
	read := ArchiveItemReader(st)
	query := artifactsapi.ArchiveItemQuery{AQL: `items.find({"repo":"libs"})`}

	t.Run("literal asterisk", func(t *testing.T) {
		item, err := st.Items().Put(ctx, model.Item{RepoKey: "libs", Name: "*", Actual: sums("1")})
		if err != nil {
			t.Fatal(err)
		}
		probe := query
		probe.Probe = &artifactsapi.ArchiveItem{Repository: "libs", Path: "*"}
		rows, err := read(ctx, probe)
		if err != nil || len(rows) != 1 || rows[0].ID != item.ID || rows[0].Path != "*" {
			t.Fatalf("literal path probe = %+v, %v; want only item %d", rows, err, item.ID)
		}
	})

	t.Run("invalid path", func(t *testing.T) {
		probe := query
		probe.Probe = &artifactsapi.ArchiveItem{Repository: "libs", Path: "../one.txt"}
		rows, err := read(ctx, probe)
		if rows != nil || !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("invalid path probe = %+v, %v", rows, err)
		}
	})

	t.Run("worker stops selection", func(t *testing.T) {
		walk := query
		calls := 0
		walk.Visit = func(artifactsapi.ArchiveItem) error {
			calls++
			return context.Canceled
		}
		rows, err := read(ctx, walk)
		if rows != nil || !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatalf("canceled walk = %+v, %v after %d visits", rows, err, calls)
		}
	})
}
